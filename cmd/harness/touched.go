package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"harness/internal/ingest"
	"harness/internal/store"
	"harness/internal/txn"
)

// maxTouched è la dimensione massima di un file preso durante l'importazione.
const maxTouched = 32 << 20

// area sono le cartelle ammesse viste da un turno, che lavora in root.
type area struct {
	data, root string
	roots      []string
	folders    map[string]string // cartella → progetto, vuoto se da creare
}

// note è ciò che resta scritto con il turno per ogni file indicato.
type note struct {
	Path, Op string
	File     string `json:",omitempty"`
	Version  int64  `json:",omitempty"`
	Link     string `json:",omitempty"`
	Skipped  string `json:",omitempty"`
}

// skip è il motivo per cui un file resta fuori: non ferma l'importazione.
type skip string

func (s skip) Error() string { return string(s) }

const (
	errIgnored = skip("ignorato da git")
	errGit     = skip("git non dice se è ignorato")
	errLarge   = skip("oltre 32 MiB")
	errMoving  = skip("cambiato durante la lettura")
)

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// nextVersion prepara la versione successiva di un file, o la prima.
func nextVersion(old store.File, project, root, rel string, mine []string, data []byte) store.File {
	if old.ID != "" {
		return store.File{ID: old.ID}
	}
	return store.File{Project: project, Folder: label(root, mine), Name: rel, MediaType: contentType(rel, data)}
}

// touched mette in B i file indicati dal turno, com'è il contenuto adesso. In
// prova tx manca e si contano soltanto.
func (in area) touched(ctx context.Context, s *store.Store, tx *txn.Tx, v *visit, i *store.Import, t ingest.Turn) error {
	notes := []note{}
	mine, err := in.projectRoots(s, i.Project)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, f := range t.Files {
		n := note{Path: f.Path, Op: f.Op}
		data, root, rel, changed, err := in.read(ctx, mine, t.Dir, f.Path)
		key := fileKey(root, rel)
		if err == nil && seen[key] {
			err = skip("già preso con un altro percorso")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			n.Skipped = reason(err)
			notes = append(notes, n)
			continue
		}
		seen[key] = true
		n.Link = "observed"
		// Un orario di modifica dentro il turno dice che nessuno l'ha toccato dopo.
		// Senza inizio noto vale solo la fine.
		if !changed.After(t.Ended) && (t.Started.Equal(t.Ended) || !changed.Before(t.Started)) {
			n.Link = "generated"
		}
		file, fresh, err := v.head(s, i.Project, root, rel, digest(data))
		if err != nil {
			return err
		}
		if fresh && v.dry {
			v.heads[key] = digest(data)
		} else if fresh {
			if file, err = tx.Put(nextVersion(file, i.Project, root, rel, mine, data), data); errors.Is(err, store.ErrPath) {
				n.Link, n.Skipped = "", "nome non ammesso"
				notes = append(notes, n)
				continue
			} else if err != nil {
				return err
			}
		}
		n.File, n.Version = file.ID, file.Version
		i.Touched = append(i.Touched, store.Touched{ID: file.ID, Version: file.Version, Folder: root, Path: rel, Kind: n.Link, New: fresh})
		notes = append(notes, n)
	}
	raw, err := json.Marshal(notes)
	i.Files = string(raw)
	return err
}

// projectRoots sono le cartelle ammesse che danno lo stesso progetto, comprese
// quelle senza progetto indicato a cui l'importazione lo ha già assegnato.
func (in area) projectRoots(s *store.Store, project string) ([]string, error) {
	given, err := s.ProjectFolders(project)
	var out []string
	for _, root := range in.roots {
		if root == in.root || in.folders[root] == project || in.folders[root] == "" && slices.Contains(given, root) {
			out = append(out, root)
		}
	}
	return out, err
}

// label è l'inizio del percorso logico: vuoto se il progetto ha una sola cartella,
// altrimenti il suo nome, con le cartelle superiori che servono a distinguerlo.
func label(root string, mine []string) string {
	if len(mine) < 2 {
		return ""
	}
	parts := func(path string) []string {
		return strings.Split(strings.Trim(filepath.ToSlash(path), "/"), "/")
	}
	last := func(path string, n int) string {
		p := parts(path)
		return strings.Join(p[max(0, len(p)-n):], "/")
	}
	for n := 1; ; n++ {
		name := last(root, n)
		if n >= len(parts(root)) || !slices.ContainsFunc(mine, func(other string) bool { return other != root && strings.EqualFold(last(other, n), name) }) {
			return name
		}
	}
}

// reason non riporta percorsi: quello indicato dalla CLI è già accanto.
func reason(err error) string {
	var why skip
	switch {
	case errors.As(err, &why):
		return string(why)
	case missing(err):
		return "non c'è più"
	}
	return "illeggibile"
}

// read apre il file senza uscire dalla cartella ammessa, anche se un collegamento
// cambia nel frattempo, e restituisce anche cartella, percorso relativo e ora di modifica.
func (in area) read(ctx context.Context, mine []string, dir, path string) ([]byte, string, string, time.Time, error) {
	var none time.Time
	if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
		return nil, "", "", none, skip("fuori dalle cartelle ammesse")
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	} else {
		path = filepath.Clean(path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, "", "", none, err
	}
	root, err := allowedFolder(real, in.data, in.roots)
	if err != nil {
		return nil, "", "", none, err
	}
	if root == "" {
		return nil, "", "", none, skip("fuori dalle cartelle ammesse")
	}
	if !slices.Contains(mine, root) {
		return nil, "", "", none, skip("in una cartella di un altro progetto")
	}
	rel := relative(root, real)
	if !filepath.IsLocal(rel) {
		return nil, "", "", none, skip("fuori dalle cartelle ammesse")
	}
	if inGit(rel) || inGit(path) {
		return nil, "", "", none, skip("dentro .git")
	}
	expected, err := os.Lstat(real)
	if err != nil {
		return nil, "", "", none, err
	}
	paths := []string{real}
	if path != real {
		paths = append(paths, path)
	}
	refused := ignored(ctx, paths)
	for _, path := range paths {
		if err = refused[path]; err != nil {
			return nil, "", "", none, err
		}
	}
	data, changed, err := load(filepath.Join(root, rel), expected)
	return data, root, filepath.ToSlash(rel), changed, err
}

// openIngest apre il percorso già risolto, un componente per volta. Ogni
// apertura parte dal descrittore del genitore e rifiuta nuovi collegamenti.
func openIngest(path string, flags int) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errMoving
	}
	dirFlags := ingestSearch | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", dirFlags, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if path != "/" {
		for i, name := range parts {
			openFlags := dirFlags
			if i == len(parts)-1 {
				openFlags = flags | unix.O_NOFOLLOW | unix.O_CLOEXEC
			}
			next, err := unix.Openat(fd, name, openFlags, 0)
			unix.Close(fd)
			if err != nil {
				return nil, &os.PathError{Op: "openat", Path: path, Err: err}
			}
			fd = next
		}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func sameIngestFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// load legge soltanto il file selezionato, se è regolare e ancora invariato.
func load(path string, expected os.FileInfo) ([]byte, time.Time, error) {
	var none time.Time
	// Senza attesa: una pipe con nome bloccherebbe l'apertura.
	f, err := openIngest(path, unix.O_RDONLY|unix.O_NONBLOCK)
	if err != nil {
		return nil, none, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return nil, none, err
	}
	if !before.Mode().IsRegular() {
		return nil, none, skip("non è un file")
	}
	if !sameIngestFile(before, expected) {
		return nil, none, errMoving
	}
	if before.Size() > maxTouched {
		return nil, none, errLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTouched+1))
	if err != nil {
		return nil, none, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, none, err
	}
	if !sameIngestFile(before, after) || int64(len(data)) != after.Size() {
		return nil, none, errMoving
	}
	current, err := openIngest(path, unix.O_RDONLY|unix.O_NONBLOCK)
	if err != nil {
		return nil, none, errMoving
	}
	defer current.Close()
	info, err := current.Stat()
	if err != nil || !sameIngestFile(after, info) {
		return nil, none, errMoving
	}
	return data, after.ModTime(), nil
}

func inGit(rel string) bool {
	return slices.ContainsFunc(strings.Split(filepath.ToSlash(rel), "/"), func(p string) bool { return strings.EqualFold(p, ".git") })
}

// relative toglie la radice confrontando le cartelle, come enclosing.
func relative(root, path string) string {
	rel := ""
	for !sameDir(root, path) {
		if filepath.Dir(path) == path {
			return ".." // la radice è sparita nel frattempo: non si apre nulla
		}
		rel = filepath.Join(filepath.Base(path), rel)
		path = filepath.Dir(path)
	}
	return rel
}

// ignored chiede a git, un processo per repository, con le regole del più vicino
// a ciascun file. Fuori da un repository non c'è nulla da ignorare; se git non
// risponde i file restano fuori, perché tra quelli ignorati ci sono spesso le
// credenziali. Nella risposta mancano i file ammessi.
func ignored(ctx context.Context, paths []string) map[string]error {
	out := map[string]error{}
	repos := map[string]string{} // cartella → repository, vuoto se non c'è
	var repo func(dir string) (string, error)
	repo = func(dir string) (string, error) {
		top, ok := repos[dir]
		if ok {
			return top, nil
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			top = dir
		} else if !missing(err) {
			return "", err
		} else if up := filepath.Dir(dir); up != dir {
			if top, err = repo(up); err != nil {
				return "", err
			}
		}
		repos[dir] = top
		return top, nil
	}
	lots := map[string][]string{}
	for _, path := range paths {
		if top, err := repo(filepath.Dir(path)); err != nil {
			out[path] = err
		} else if top != "" {
			lots[top] = append(lots[top], path)
		}
	}
	for top, list := range lots {
		hits, err := checkIgnore(ctx, top, list)
		for _, path := range list {
			if err != nil {
				out[path] = errGit
			} else if hits[path] {
				out[path] = errIgnored
			}
		}
	}
	return out
}

func checkIgnore(ctx context.Context, repo string, paths []string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var in, out, diag bytes.Buffer
	for _, path := range paths {
		rel, err := filepath.Rel(repo, path)
		if err != nil {
			return nil, err
		}
		// ./ toglie il significato speciale a un nome che comincia con i due punti.
		in.WriteString("./" + rel + "\x00")
	}
	// fsmonitor è un comando scelto dal repository: qui non deve partire.
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "check-ignore", "--stdin", "-z")
	cmd.Dir = repo
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") }), "GIT_OPTIONAL_LOCKS=0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = &in, &out, &diag
	err := cmd.Run()
	var exit *exec.ExitError
	// Uno vuol dire nessun file ignorato.
	if errors.As(err, &exit) && exit.ExitCode() == 1 && diag.Len() == 0 {
		err = nil
	}
	hits := map[string]bool{}
	for rel := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\x00"), "\x00") {
		hits[filepath.Join(repo, rel)] = true
	}
	return hits, err
}

// contentType usa l'estensione solo se non contraddice il contenuto: per il
// sistema .ts può essere un video.
func contentType(name string, data []byte) string {
	media, _, _ := mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(name)))
	text := utf8.Valid(data) && !bytes.ContainsRune(data, 0)
	switch {
	case media == "" && !text:
		return "application/octet-stream"
	case text && !store.TextMedia(media):
		return "text/plain"
	}
	return media
}
