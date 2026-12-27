// Package backup conserva copie dell'archivio tramite l'eseguibile esterno restic.
// La password viaggia solo nell'ambiente del processo figlio: non compare mai in
// argomenti, log o errori.
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"harness/internal/registry"
	"harness/internal/skills"
	"harness/internal/store"
)

// Config indica l'eseguibile restic, il repository e la cartella dei dati locali.
var (
	ErrLocked   = errors.New("i backup sono in uso, o un'operazione interrotta li ha lasciati bloccati: riprovare tra mezz'ora")
	ErrPassword = errors.New("questa password non apre i backup")
)

type Config struct {
	Restic, Repo, DataDir string
	Password              func(context.Context) (string, error)
}

// Item descrive una copia conservata.
type Item struct {
	ID         string `json:"id"`
	CreatedAt  string `json:"created_at"`
	Bytes      int64  `json:"bytes"`
	VerifiedAt string `json:"verified_at,omitempty"`
	VerifyOK   bool   `json:"verify_ok"`
	// VerifyError dice perché l'esito dell'ultima prova non è leggibile.
	VerifyError string `json:"verify_error,omitempty"`
}

// manifest accompagna ogni copia e ne dichiara il contenuto.
type manifest struct {
	Format int               `json:"format"`
	Config bool              `json:"config"`
	Skills map[string]string `json:"skills,omitempty"` // nome e impronta di SKILL.md
	store.Summary
}

const (
	format       = 1
	manifestName = "manifest.json"
	configName   = "config.json"
	dbName       = "harness.db"
	blobsName    = "blobs"
	skillsName   = "skills"
	maxConfig    = 1 << 20
)

type record struct {
	At string `json:"at"`
	OK bool   `json:"ok"`
}

var idRe = regexp.MustCompile(`^[0-9a-fA-F]{8,64}$`)

const maxStderr = 300

// Create conserva lo stato corrente dell'archivio e restituisce la copia prodotta.
func (c Config) Create(ctx context.Context, s *store.Store) (Item, error) {
	if err := c.init(ctx); err != nil {
		return Item{}, err
	}
	tmp, cleanup, err := store.BackupWork(s.Dir(), "backup")
	if err != nil {
		return Item{}, err
	}
	defer cleanup()
	dir, err := filepath.Abs(s.Dir())
	if err != nil {
		return Item{}, err
	}
	// Fino alla fine di restic nessuno deve togliere i contenuti citati dall'istantanea.
	release, err := s.Maintenance()
	if err != nil {
		return Item{}, err
	}
	defer release()
	conf, err := readConfig(dir)
	if err != nil {
		return Item{}, err
	}
	m := manifest{Format: format, Config: conf != nil}
	if m.Summary, err = s.Snapshot(filepath.Join(tmp, dbName)); err != nil {
		return Item{}, err
	}
	if m.Skills, err = copySkills(filepath.Join(dir, skillsName), filepath.Join(tmp, skillsName)); err != nil {
		return Item{}, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Item{}, err
	}
	if err = os.WriteFile(filepath.Join(tmp, manifestName), raw, 0o600); err != nil {
		return Item{}, err
	}
	args := []string{"backup", "--json", "--tag", "harness", "--exclude", ".blob-*", dbName, manifestName}
	if conf != nil {
		if err = os.WriteFile(filepath.Join(tmp, configName), conf, 0o600); err != nil {
			return Item{}, err
		}
		args = append(args, configName)
	}
	if len(m.Skills) > 0 {
		args = append(args, skillsName)
	}
	// restic salva un collegamento come tale: la copia dipenderebbe dall'originale.
	blobs := filepath.Join(dir, blobsName)
	if err = plain(blobs); err != nil {
		return Item{}, err
	}
	if err = store.LinkSnapshotBlobs(filepath.Join(tmp, dbName), blobs, filepath.Join(tmp, blobsName)); err != nil {
		return Item{}, err
	}
	args = append(args, blobsName)
	out, err := c.run(ctx, tmp, args...)
	if err != nil {
		return Item{}, err
	}
	id, err := snapshotID(out)
	if err != nil {
		return Item{}, err
	}
	item := Item{ID: id}
	if list, err := c.List(ctx); err == nil {
		for _, it := range list {
			if it.ID == id {
				item = it
				break
			}
		}
	}
	return item, nil
}

// List elenca le copie conservate, dal più recente.
func (c Config) List(ctx context.Context) ([]Item, error) {
	out, err := c.run(ctx, "", "snapshots", "--json", "--tag", "harness")
	if err != nil {
		return nil, err
	}
	var snaps []struct {
		ID      string `json:"id"`
		Time    string `json:"time"`
		Summary struct {
			TotalBytes int64 `json:"total_bytes_processed"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(out, &snaps); err != nil {
		return nil, err
	}
	old := c.legacy()
	list := make([]Item, 0, len(snaps))
	for _, s := range snaps {
		it := Item{ID: s.ID, CreatedAt: s.Time, Bytes: s.Summary.TotalBytes}
		v, err := c.outcome(it.ID)
		switch {
		case err == nil:
			it.VerifiedAt, it.VerifyOK = v.At, v.OK
		case !errors.Is(err, fs.ErrNotExist):
			it.VerifyError = err.Error()
		default:
			it.VerifiedAt, it.VerifyOK = old[it.ID].At, old[it.ID].OK
		}
		list = append(list, it)
	}
	slices.Reverse(list) // restic elenca dal più vecchio
	return list, nil
}

// Verify rilegge i dati del repository e controlla la copia ripristinata.
func (c Config) Verify(ctx context.Context, id string) error {
	id, err := c.find(ctx, id)
	if err != nil {
		return err
	}
	err = c.prove(ctx, id)
	if ctx.Err() != nil || errors.Is(err, ErrLocked) || errors.Is(err, ErrPassword) {
		return err // la prova non c'è stata: non dice nulla sulla copia
	}
	return c.record(id, err)
}

// Restore ricompone una copia, con gli stessi controlli della prova, in una
// cartella dati nuova. Non tocca mai quella in uso.
func (c Config) Restore(ctx context.Context, id, dest string) error {
	id, err := c.find(ctx, id)
	if err != nil {
		return err
	}
	if dest, err = filepath.Abs(dest); err != nil {
		return err
	}
	if _, err = os.Lstat(dest); err == nil {
		return errors.New("la cartella di destinazione esiste già: indicarne una nuova")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Accanto alla destinazione: la rinomina finale resta sullo stesso volume.
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".harness-ripristino-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// Niente controllo dell'intero repository: un danno in un'altra copia non deve
	// impedire di recuperare questa. Ogni contenuto viene comunque verificato.
	data, err := c.rebuild(ctx, id, tmp)
	if err != nil {
		return err
	}
	return os.Rename(data, dest)
}

func (c Config) find(ctx context.Context, id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", errors.New("identificativo di snapshot non valido")
	}
	// Un identificativo abbreviato vale come quello intero; uno sconosciuto si ferma qui.
	list, err := c.List(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(list, func(it Item) bool { return strings.HasPrefix(it.ID, strings.ToLower(id)) })
	if i < 0 {
		return "", errors.New("backup non trovato")
	}
	return list[i].ID, nil
}

// prove ripristina la copia in una cartella temporanea.
func (c Config) prove(ctx context.Context, id string) error {
	tmp, cleanup, err := store.BackupWork(c.DataDir, "verify")
	if err != nil {
		return err
	}
	defer cleanup()
	if _, err = c.run(ctx, "", "check", "--read-data"); err != nil {
		return err
	}
	_, err = c.rebuild(ctx, id, tmp)
	return err
}

// rebuild ricompone la cartella dati dentro tmp. I controlli in sola lettura
// vengono prima dell'apertura, che crea ciò che manca e aggiorna lo schema.
func (c Config) rebuild(ctx context.Context, id, tmp string) (data string, err error) {
	root := filepath.Join(tmp, "copia")
	data = filepath.Join(tmp, "dati")
	if _, err = c.run(ctx, "", "restore", id, "--target", root); err != nil {
		return "", err
	}
	if err = plain(root); err != nil {
		return "", err
	}
	if err = inspect(root); err != nil {
		return "", err
	}
	if err = assemble(root, data); err != nil {
		return "", err
	}
	s, err := store.Open(data)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	if err = s.Verify(); err != nil {
		return "", err
	}
	return data, s.CloseRestoredJobs()
}

// init apre il repository o lo crea se non esiste.
func (c Config) init(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(c.Repo, "config")); err == nil {
		return nil
	}
	if err := os.MkdirAll(c.Repo, 0o700); err != nil {
		return err
	}
	_, err := c.run(ctx, "", "init")
	return err
}

// run esegue restic con un ambiente minimo e la password solo nel processo figlio.
func (c Config) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	out, err := c.once(ctx, dir, args...)
	if err == nil || ctx.Err() != nil || !errors.Is(err, ErrLocked) {
		return out, err
	}
	// Un arresto improvviso lascia il lucchetto. unlock toglie solo quelli di
	// processi che non ci sono più.
	if !c.canUnlock(ctx) {
		return nil, err
	}
	if _, err := c.once(ctx, "", "unlock"); err != nil {
		return nil, err
	}
	return c.once(ctx, dir, args...)
}

// canUnlock evita un danno ad altri programmi: per sapere se chi ha lasciato il
// lucchetto esiste ancora, restic manda SIGHUP al suo numero di processo, che dopo
// un riavvio può essere di chiunque. Oltre mezz'ora non lo manda più.
func (c Config) canUnlock(ctx context.Context) bool {
	host, err := os.Hostname()
	if err != nil {
		return false
	}
	list, err := c.once(ctx, "", "list", "locks", "--no-lock")
	if err != nil {
		return false
	}
	for _, id := range strings.Fields(string(list)) {
		raw, err := c.once(ctx, "", "cat", "lock", id, "--no-lock")
		if err != nil {
			return false
		}
		var l struct {
			Time     time.Time `json:"time"`
			Hostname string    `json:"hostname"`
			PID      int       `json:"pid"`
		}
		if json.Unmarshal(raw, &l) != nil || l.PID <= 0 {
			return false
		}
		if l.Hostname != host || time.Since(l.Time) > 31*time.Minute || syscall.Kill(l.PID, 0) != nil {
			continue
		}
		name, err := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(l.PID), "-o", "comm=").Output()
		if err != nil || filepath.Base(strings.TrimSpace(string(name))) != "restic" {
			return false
		}
	}
	return true
}
func (c Config) once(ctx context.Context, dir string, args ...string) ([]byte, error) {
	pw, err := c.Password(ctx)
	if err != nil {
		return nil, err
	}
	cache := filepath.Join(c.DataDir, "backups", "cache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, c.Restic, args...)
	cmd.Dir = dir
	// restic toglie da sé il lucchetto se può chiudere con ordine.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = []string{
		"HOME=" + c.DataDir,
		"TMPDIR=" + os.TempDir(),
		"PATH=/usr/bin:/bin",
		"RESTIC_REPOSITORY=" + c.Repo,
		"RESTIC_PASSWORD=" + pw,
		"RESTIC_CACHE_DIR=" + cache,
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		// Codici di uscita documentati da restic.
		if ctx.Err() == nil && cmd.ProcessState != nil {
			switch cmd.ProcessState.ExitCode() {
			case 11:
				return nil, ErrLocked
			case 12:
				return nil, ErrPassword
			}
		}
		name := "restic"
		if len(args) > 0 {
			name += " " + args[0]
		}
		return nil, fmt.Errorf("%s: %s", name, sanitize(errb.String(), pw))
	}
	return out.Bytes(), nil
}

// sanitize tiene le ultime 300 lettere di stderr, senza caratteri di controllo né la password.
func sanitize(s, pw string) string {
	if pw != "" {
		s = strings.ReplaceAll(s, pw, "***")
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	if len(s) > maxStderr {
		s = strings.ToValidUTF8(s[len(s)-maxStderr:], "")
	}
	return s
}

// snapshotID legge lo snapshot_id dal messaggio summary.
func snapshotID(out []byte) (string, error) {
	for _, line := range bytes.Split(out, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var msg struct {
			Summary *struct {
				SnapshotID string `json:"snapshot_id"`
			} `json:"summary"`
			SnapshotID string `json:"snapshot_id"`
		}
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.Summary != nil && msg.Summary.SnapshotID != "" {
			return msg.Summary.SnapshotID, nil
		}
		if msg.SnapshotID != "" {
			return msg.SnapshotID, nil
		}
	}
	return "", errors.New("snapshot non creato")
}

// plain ammette solo cartelle e file regolari, a ogni livello.
func plain(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s non è una cartella", filepath.Base(root))
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return fmt.Errorf("collegamento o file speciale non ammesso: %s", filepath.Base(p))
		}
		return nil
	})
}

// readRegular legge un file senza seguire collegamenti. Un file assente dà fs.ErrNotExist.
func readRegular(path string) ([]byte, os.FileInfo, error) {
	name := filepath.Base(path)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, nil, fmt.Errorf("%s è un collegamento", name)
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s non è un file regolare", name)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err == nil && len(raw) > maxConfig {
		err = fmt.Errorf("%s è troppo grande", name)
	}
	return raw, info, err
}

// readConfig prepara config.json per la copia: solo i campi previsti e mai il
// token del server. Restituisce nil se il file non c'è.
func readConfig(dir string) ([]byte, error) {
	raw, info, err := readRegular(filepath.Join(dir, configName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	token, secret, err := readRegular(filepath.Join(dir, "token"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if value := bytes.TrimSpace(token); err == nil && (os.SameFile(info, secret) || len(value) > 0 && bytes.Contains(raw, value)) {
		return nil, errors.New("config.json contiene il token del server: toglierlo prima del backup")
	}
	settings, err := registry.Parse(raw)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(settings, "", "  ")
}

// copySkills copia solo i SKILL.md validi: il resto della cartella non si usa mai.
func copySkills(from, to string) (map[string]string, error) {
	list, err := skills.List(from)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	// Come il lettore delle skill: collegamenti ammessi solo dentro la cartella.
	root, err := os.OpenRoot(from)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, k := range list {
		if k.Error != "" {
			continue
		}
		raw, err := root.ReadFile(filepath.Join(k.Name, skills.FileName))
		if err != nil {
			return nil, err
		}
		if err = os.MkdirAll(filepath.Join(to, k.Name), 0o700); err != nil {
			return nil, err
		}
		if err = os.WriteFile(filepath.Join(to, k.Name, skills.FileName), raw, 0o600); err != nil {
			return nil, err
		}
	}
	return hashes(to)
}

func hashes(dir string) (map[string]string, error) {
	list, err := skills.List(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, k := range list {
		if k.Error != "" {
			return nil, fmt.Errorf("skill %s non valida nella copia", k.Name)
		}
		out[k.Name] = k.SHA256
	}
	return out, nil
}

// inspect confronta la copia ripristinata con il suo manifesto. Le copie nate
// prima del manifesto passano gli altri controlli.
func inspect(root string) error {
	raw, _, err := readRegular(filepath.Join(root, manifestName))
	old := errors.Is(err, fs.ErrNotExist)
	if err != nil && !old {
		return err
	}
	var want manifest
	if !old && json.Unmarshal(raw, &want) != nil {
		return errors.New("manifesto della copia non leggibile")
	}
	if !old && want.Format != format {
		return fmt.Errorf("formato della copia non riconosciuto: %d", want.Format)
	}
	got, err := store.Inspect(filepath.Join(root, dbName))
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("snapshot non completo")
	}
	if err != nil {
		return err
	}
	conf, _, err := readRegular(filepath.Join(root, configName))
	present := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if present {
		if _, err = registry.Parse(conf); err != nil {
			return err
		}
	}
	found, err := hashes(filepath.Join(root, skillsName))
	if err != nil {
		return err
	}
	if !old && (got.Schema != want.Schema || got.Revision != want.Revision || !maps.Equal(got.Counts, want.Counts) || present != want.Config || !maps.Equal(found, want.Skills)) {
		return errors.New("la copia non corrisponde al suo manifesto")
	}
	return nil
}

// assemble ricompone una cartella dati di prova. I contenuti stanno sotto il
// percorso di origine: la loro cartella è l'ultima con quel nome.
func assemble(root, data string) error {
	var blobs string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && p == filepath.Join(root, skillsName) {
			return filepath.SkipDir // una skill può chiamarsi come la cartella cercata
		}
		if err == nil && d.IsDir() && d.Name() == blobsName {
			blobs = p
		}
		return err
	})
	if err != nil {
		return err
	}
	if blobs == "" {
		return errors.New("snapshot non completo")
	}
	if err = os.Mkdir(data, 0o700); err != nil {
		return err
	}
	for src, name := range map[string]string{filepath.Join(root, dbName): dbName, filepath.Join(root, configName): configName, filepath.Join(root, skillsName): skillsName} {
		if err = os.Rename(src, filepath.Join(data, name)); err != nil && !((name == configName || name == skillsName) && errors.Is(err, fs.ErrNotExist)) {
			return err
		}
	}
	// Le copie precedenti potevano includere blob estranei all'istantanea.
	return store.LinkSnapshotBlobs(filepath.Join(data, dbName), blobs, filepath.Join(data, blobsName))
}

// Un file per copia: due prove contemporanee non si cancellano l'esito a vicenda.
func (c Config) outcomePath(id string) string {
	return filepath.Join(c.DataDir, "backups", "verify", id+".json")
}

func (c Config) outcome(id string) (record, error) {
	var r record
	raw, err := os.ReadFile(c.outcomePath(id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return r, err
		}
		return r, errors.New("esito della prova non leggibile")
	}
	if json.Unmarshal(raw, &r) != nil || r.At == "" {
		return record{}, errors.New("esito della prova danneggiato")
	}
	return r, nil
}

// legacy legge gli esiti del vecchio file unico, che non si scrive più.
func (c Config) legacy() map[string]record {
	var m map[string]record
	if raw, err := os.ReadFile(filepath.Join(c.DataDir, "backups", "verify.json")); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// record conserva l'esito della prova, qualunque sia.
func (c Config) record(id string, outcome error) error {
	if err := c.save(id, outcome == nil); err != nil {
		return errors.Join(outcome, fmt.Errorf("esito della prova non registrato: %w", err))
	}
	return outcome
}

func (c Config) save(id string, ok bool) error {
	raw, err := json.Marshal(record{At: time.Now().UTC().Format(time.RFC3339), OK: ok})
	if err != nil {
		return err
	}
	path := c.outcomePath(id)
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// CreateTemp crea già il file con permessi 0600.
	f, err := os.CreateTemp(filepath.Dir(path), ".verify-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(raw, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
