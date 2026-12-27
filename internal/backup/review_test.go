package backup_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"harness/internal/backup"
	"harness/internal/store"
	"harness/internal/txn"
)

type bench struct {
	t    *testing.T
	root string
	s    *store.Store
	cfg  backup.Config
}

func newBench(t *testing.T) *bench {
	t.Helper()
	t.Parallel()
	bin, root := restic(t), t.TempDir()
	b := &bench{t: t, root: root, s: openStore(t, filepath.Join(root, "data"))}
	b.cfg = backup.Config{Restic: bin, Repo: filepath.Join(root, "repo"), DataDir: filepath.Join(root, "cfg"), Password: static(password)}
	archive(t, b.s)
	blank, err := blankRepo()
	check(t, err)
	check(t, os.CopyFS(b.cfg.Repo, os.DirFS(blank)))
	return b
}

// blankRepo crea una volta sola il repository vuoto: è il passo più lento di
// restic e lo prova già TestBackup. Lo toglie TestMain.
var blankRepo = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "harness-repo-")
	if err != nil {
		return "", err
	}
	blank = dir
	bin, err := filepath.Abs("../../.toolchain/tools/restic")
	if err != nil {
		return "", err
	}
	cmd := exec.Command(bin, "init")
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+dir, "RESTIC_PASSWORD="+password, "RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"))
	return dir, cmd.Run()
})
var blank string

func TestMain(m *testing.M) {
	code := m.Run()
	if blank != "" {
		os.RemoveAll(blank)
	}
	os.Exit(code)
}

// restic esegue il programma vero sul repository della prova.
func (b *bench) restic(dir string, args ...string) string {
	b.t.Helper()
	cmd := exec.Command(b.cfg.Restic, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+b.cfg.Repo, "RESTIC_PASSWORD="+password, "RESTIC_CACHE_DIR="+filepath.Join(b.root, "cache"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		b.t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func (b *bench) create() string {
	b.t.Helper()
	item, err := b.cfg.Create(b.t.Context(), b.s)
	check(b.t, err)
	return item.ID
}

// restore ripristina una copia con restic, senza passare da Verify.
func (b *bench) restore(id string) string {
	b.t.Helper()
	dir := filepath.Join(b.root, "ripristino")
	b.restic("", "restore", id, "--target", dir)
	return dir
}

// store salva una cartella preparata a mano come se fosse una copia.
func (b *bench) store(dir string) string {
	b.t.Helper()
	b.restic(dir, "backup", "--tag", "harness", ".")
	list, err := b.cfg.List(b.t.Context())
	check(b.t, err)
	return list[0].ID
}

func (b *bench) rejected(id, reason string) {
	b.t.Helper()
	if err := b.cfg.Verify(b.t.Context(), id); err == nil || !strings.Contains(err.Error(), reason) {
		b.t.Fatalf("atteso %q: %v", reason, err)
	}
	if verified(b.t, b.cfg, id) {
		b.t.Fatal("esito registrato come riuscito")
	}
}

func TestVerifyEmptyDatabase(t *testing.T) {
	b := newBench(t)
	b.create()
	dir := filepath.Join(b.root, "vuota")
	check(t, os.MkdirAll(filepath.Join(dir, "blobs"), 0700))
	check(t, os.WriteFile(filepath.Join(dir, "harness.db"), nil, 0600))
	b.rejected(b.store(dir), "database SQLite")
}

func TestVerifyManifest(t *testing.T) {
	b := newBench(t)
	dir := b.restore(b.create())
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	check(t, err)
	var m struct {
		Format, Schema int
		Revision       int64
		Config         bool
		Counts         map[string]int64
	}
	if json.Unmarshal(raw, &m) != nil || m.Format != 1 || m.Schema < 6 || m.Revision != 1 || m.Config || m.Counts["files"] != 1 {
		t.Fatal(string(raw))
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "harness.db"))
	check(t, err)
	_, err = db.Exec("INSERT INTO revisions(created_at,kind) VALUES('2026-01-01','restore')")
	check(t, errors.Join(err, db.Close()))
	b.rejected(b.store(dir), "manifesto")

	// Le copie senza manifesto, più vecchie, restano verificabili.
	check(t, os.Remove(filepath.Join(dir, "manifest.json")))
	check(t, b.cfg.Verify(t.Context(), b.store(dir)))
}

func TestVerifyConfig(t *testing.T) {
	b := newBench(t)
	conf := filepath.Join(b.s.Dir(), "config.json")
	check(t, os.WriteFile(conf, []byte("{"), 0600))
	if _, err := b.cfg.Create(t.Context(), b.s); err == nil {
		t.Fatal("copia creata con una configurazione illeggibile")
	}
	check(t, os.WriteFile(conf, []byte(`{"cloud_jobs":3,"ignoto":"x","engines":{"codex":{"path":"/finto"}}}`), 0600))
	dir := b.restore(b.create())
	copied := filepath.Join(dir, "config.json")
	raw, err := os.ReadFile(copied)
	if err != nil || strings.Contains(string(raw), "ignoto") || !strings.Contains(string(raw), "/finto") || !strings.Contains(string(raw), "cloud_jobs") {
		t.Fatal(string(raw), err)
	}
	check(t, os.WriteFile(copied, []byte("{"), 0600))
	b.rejected(b.store(dir), "config.json")
	check(t, os.Remove(copied))
	b.rejected(b.store(dir), "manifesto")
}

func TestLinksRefused(t *testing.T) {
	b := newBench(t)
	id := b.create()
	outside := filepath.Join(b.root, "fuori")
	found, err := filepath.Glob(filepath.Join(b.s.Dir(), "blobs", "*", "*"))
	if err != nil || len(found) != 1 {
		t.Fatal(found, err)
	}
	check(t, os.Rename(found[0], outside))
	check(t, os.Symlink(outside, found[0]))
	if _, err = b.cfg.Create(t.Context(), b.s); err == nil || !strings.Contains(err.Error(), "collegamento") {
		t.Fatal(err)
	}
	check(t, os.Remove(found[0]))
	if _, err = b.cfg.Create(t.Context(), b.s); !errors.Is(err, store.ErrCorrupt) || !strings.Contains(err.Error(), filepath.Base(found[0])) {
		t.Fatal(err)
	}
	check(t, os.Symlink(outside, found[0]))
	// Una copia che contiene già il collegamento non è autonoma.
	dir := b.restore(id)
	link, err := filepath.Glob(filepath.Join(dir, "*", "*"))
	check(t, err)
	if len(link) == 0 {
		t.Fatal("cartella dei contenuti assente")
	}
	check(t, os.Symlink(outside, filepath.Join(filepath.Dir(link[0]), "collegamento")))
	b.rejected(b.store(dir), "collegamento")

	check(t, os.Remove(found[0]))
	check(t, os.Rename(filepath.Join(b.s.Dir(), "blobs"), filepath.Join(b.root, "spostati")))
	if _, err = b.cfg.Create(t.Context(), b.s); err == nil {
		t.Fatal("copia creata senza i contenuti")
	}
	check(t, os.Rename(filepath.Join(b.root, "spostati"), filepath.Join(b.s.Dir(), "blobs")))
}

func TestTokenNeverCopied(t *testing.T) {
	b := newBench(t)
	const secret = "hrm_valore-fittizio-del-token-principale"
	token, conf := filepath.Join(b.s.Dir(), "token"), filepath.Join(b.s.Dir(), "config.json")
	check(t, os.WriteFile(token, []byte(secret+"\n"), 0600))
	for name, prepare := range map[string]func() error{
		"simbolico": func() error { return os.Symlink(token, conf) },
		"fisico":    func() error { return os.Link(token, conf) },
		"contenuto": func() error { return os.WriteFile(conf, []byte(`{"backup":{"repo":"`+secret+`"}}`), 0600) },
	} {
		os.Remove(conf)
		check(t, prepare())
		if _, err := b.cfg.Create(t.Context(), b.s); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal(name, err)
		}
	}
	list, err := b.cfg.List(t.Context())
	if err != nil || len(list) != 0 {
		t.Fatal("copia creata", list, err)
	}
}

func TestRestoredTokensRevoked(t *testing.T) {
	b := newBench(t)
	_, value, err := b.s.AddToken("prova", []string{"admin"}, nil, "cli", time.Time{})
	check(t, err)
	dir := b.restore(b.create())
	if _, err = b.s.CheckToken(value); err != nil {
		t.Fatal("il backup ha toccato l'archivio in uso", err)
	}
	copied := openStore(t, dir)
	if _, err = copied.CheckToken(value); !errors.Is(err, store.ErrToken) {
		t.Fatal("token riattivato dal ripristino", err)
	}
	if list, err := copied.Tokens(); err != nil || len(list) != 1 || list[0].RevokedAt == "" {
		t.Fatal(list, err)
	}
}

// Anche un guasto prima di restic sostituisce un vecchio esito positivo.
func TestFailureRecorded(t *testing.T) {
	b := newBench(t)
	id := b.create()
	check(t, b.cfg.Verify(t.Context(), id))
	work := filepath.Join(b.cfg.DataDir, "work")
	check(t, os.RemoveAll(work))
	check(t, os.WriteFile(work, nil, 0600))
	b.rejected(id, "")

	check(t, os.WriteFile(filepath.Join(b.cfg.DataDir, "backups", "verify", id+".json"), []byte("{"), 0600))
	list, err := b.cfg.List(t.Context())
	if err != nil || list[0].VerifyError == "" || list[0].VerifyOK {
		t.Fatal(list, err)
	}
}

func TestOnlySnapshotBlobs(t *testing.T) {
	b := newBench(t)
	const private = "contenuto privato aggiunto dopo lo snapshot"
	foreign := fmt.Sprintf("%x", sha256.Sum256([]byte(private)))
	// Il repository esiste già: la prima chiamata a restic è backup.
	added := false
	b.cfg.Password = func(context.Context) (string, error) {
		if added {
			return password, nil
		}
		added = true
		other := openStore(t, b.s.Dir())
		tx, err := txn.Begin(other)
		check(t, err)
		_, err = tx.Put(store.File{Project: store.DefaultProject, Name: "privato", MediaType: "text/plain", Labels: []string{"private"}}, []byte(private))
		check(t, err)
		_, err = tx.Commit()
		check(t, err)
		return password, nil
	}
	id := b.create()
	if strings.Contains(b.restic("", "ls", id), foreign) {
		t.Error("blob estraneo nella copia")
	}
	dir := b.restore(id)
	// Simula le vecchie copie che portavano con sé tutta la cartella.
	path := filepath.Join("blobs", foreign[:2], foreign)
	check(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0700))
	check(t, os.WriteFile(filepath.Join(dir, path), []byte(private), 0600))
	dest := filepath.Join(b.root, "dati-nuovi")
	check(t, b.cfg.Restore(t.Context(), b.store(dir), dest))
	if _, err := os.Stat(filepath.Join(dest, path)); !os.IsNotExist(err) {
		t.Fatal("blob estraneo nel ripristino", err)
	}
}
