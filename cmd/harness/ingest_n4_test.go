package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"harness/internal/store"
)

func (b *banco) file(name, text string, at time.Time) string {
	b.t.Helper()
	path := filepath.Join(b.lavoro, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		b.t.Fatal(err)
	}
	b.write(path, text)
	if err := os.Chtimes(path, at, at); err != nil {
		b.t.Fatal(err)
	}
	return path
}

// scritto è un turno, dalle ore indicate, che modifica i file.
func scritto(id, dir string, start time.Time, paths ...string) string {
	at := func(n int) string { return start.Add(time.Duration(n) * time.Second).Format(time.RFC3339) }
	out := fmt.Sprintf(`{"type":"user","uuid":%q,"cwd":%q,"timestamp":%q,"message":{"content":"richiesta %s"}}`+"\n", id, dir, at(0), id)
	for _, p := range paths {
		out += fmt.Sprintf(`{"type":"user","uuid":"r","cwd":%q,"timestamp":%q,"message":{"content":[{"type":"tool_result","content":"ok"}]},"toolUseResult":{"type":"create","filePath":%q,"structuredPatch":[]}}`+"\n", dir, at(5), p)
	}
	return out + fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"m%s","stop_reason":"end_turn","content":"fatto %s"}}`+"\n", at(10), id, id)
}

func (b *banco) files() []store.FileInfo {
	b.t.Helper()
	r, err := b.s.ListFiles(context.Background(), store.FileFilter{})
	if err != nil {
		b.t.Fatal(err)
	}
	return r.Items
}

func TestN4FileToccati(t *testing.T) {
	b := nuovoBanco(t)
	first, second := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC)
	path := b.file("doc/nota.md", "uno", first.Add(5*time.Second))
	rows := scritto("a", b.lavoro, first, path)
	b.write(b.cli, rows)
	b.run(1)
	list := b.files()
	if len(list) != 1 || list[0].Folder != "doc" || list[0].Name != "nota.md" || list[0].Producer != "engine" || list[0].Link != "generated" || list[0].Request != "richiesta a" {
		t.Fatalf("%+v", list)
	}
	id, old := list[0].ID, list[0].Exchange

	// Il turno cresce: file uguale, nessuna versione, scambio corrente.
	rows += seguito("ancora")
	b.write(b.cli, rows)
	b.run(1)
	if v, err := b.s.Versions(id, nil); err != nil || len(v) != 1 || v[0].Exchange == old || v[0].Exchange != b.current()[0].Identity.ExchangeID {
		t.Fatalf("%+v %v", v, err)
	}

	// Il secondo turno ha scritto, poi qualcun altro ha cambiato il file.
	b.file("doc/nota.md", "due", second.Add(time.Minute))
	rows += scritto("b", b.lavoro, second, "doc/nota.md")
	b.write(b.cli, rows)
	b.run(1)
	v, err := b.s.Versions(id, nil)
	if err != nil || len(v) != 2 || v[0].Link != "observed" || v[0].Producer != "unknown" || v[1].Link != "generated" || v[0].Exchange == v[1].Exchange {
		t.Fatalf("%+v %v", v, err)
	}
	// Il cambiamento era di un terzo turno: la versione resta una, ora attribuita.
	b.file("doc/nota.md", "due", second.Add(time.Minute))
	b.write(b.cli, rows+scritto("c", b.lavoro, second.Add(55*time.Second), path))
	b.run(1)
	if v, err = b.s.Versions(id, nil); err != nil || len(v) != 2 || v[0].Link != "generated" || v[0].Request != "richiesta c" {
		t.Fatalf("%+v %v", v, err)
	}
	if err = b.s.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestN4FileSaltati(t *testing.T) {
	b := nuovoBanco(t)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if out, err := exec.Command("git", "init", "-q", b.lavoro).CombinedOutput(); err != nil {
		t.Skipf("git: %s", out)
	}
	b.file(".gitignore", "*.env\n", at)
	outside := filepath.Join(b.base, "fuori.txt")
	b.write(outside, "fuori")
	link, pipe, big := filepath.Join(b.lavoro, "link"), filepath.Join(b.lavoro, "pipe"), b.file("grande", "", at)
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, maxTouched+1); err != nil {
		t.Fatal(err)
	}
	closed := b.file("chiuso", "x", at)
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		outside: "fuori dalle cartelle ammesse", link: "fuori dalle cartelle ammesse", "../fuori.txt": "fuori dalle cartelle ammesse",
		pipe: "non è un file", big: "oltre 32 MiB", closed: "illeggibile", filepath.Join(b.lavoro, "manca"): "non c'è più",
		b.file("chiave.env", "segreto", at): "ignorato da git", filepath.Join(b.lavoro, ".git", "config"): "dentro .git",
		b.file("buono.go", "package x", at): "",
	}
	var paths []string
	for p := range want {
		paths = append(paths, p)
	}
	b.write(b.cli, scritto("a", b.lavoro, at, paths...))
	b.run(1)
	if list := b.files(); len(list) != 1 || list[0].Name != "buono.go" || !strings.HasPrefix(list[0].MediaType, "text/") {
		t.Fatalf("%+v", list)
	}
	db, err := sql.Open("sqlite", filepath.Join(b.base, "dati", "harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw string
	err = db.QueryRow("SELECT files FROM ingested").Scan(&raw)
	var notes []note
	if err != nil || json.Unmarshal([]byte(raw), &notes) != nil || len(notes) != len(want) {
		t.Fatal(raw, err)
	}
	for _, n := range notes {
		if closed == n.Path && os.Getuid() == 0 {
			continue
		}
		if n.Skipped != want[n.Path] {
			t.Errorf("%s: %q, atteso %q", n.Path, n.Skipped, want[n.Path])
		}
	}
}

func TestR16LeggeSoloIlFileSelezionato(t *testing.T) {
	b := nuovoBanco(t)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	path := b.file("nota.txt", "prima", at)
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if data, _, err := load(path, expected); err != nil || string(data) != "prima" {
		t.Fatal(string(data), err)
	}
	if err := os.Rename(path, path+".vecchia"); err != nil {
		t.Fatal(err)
	}
	b.file("nota.txt", "nuova", at)
	if data, _, err := load(path, expected); err != errMoving || data != nil {
		t.Fatalf("file sostituito: %q, %v", data, err)
	}
	dir := filepath.Dir(path)
	if err := os.Rename(dir, dir+".spostata"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+".spostata", dir); err != nil {
		t.Fatal(err)
	}
	if f, err := openIngest(path, os.O_RDONLY); err == nil {
		f.Close()
		t.Fatal("la radice del percorso ora è un collegamento")
	}
}

func TestR16AliasIgnorato(t *testing.T) {
	b := nuovoBanco(t)
	if out, err := exec.Command("git", "init", "-q", b.lavoro).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	b.file(".gitignore", "alias.txt\n", at)
	b.file("nota.txt", "testo inventato", at.Add(-time.Hour))
	alias := filepath.Join(b.lavoro, "alias.txt")
	if err := os.Symlink("nota.txt", alias); err != nil {
		t.Fatal(err)
	}
	b.write(b.cli, scritto("a", b.lavoro, at, b.lavoro+"//alias.txt"))
	b.run(1)
	if list := b.files(); len(list) != 0 {
		t.Fatal(list)
	}
	status, err := b.s.IngestStatus("claude-code")
	if err != nil || status.Skipped["ignorato da git"] != 1 {
		t.Fatal(status, err)
	}
}

func TestN4Comandi(t *testing.T) {
	dir, call := testCLI(t)
	path := filepath.Join(dir, "nota.md")
	var f store.FileInfo
	read := func(raw string) {
		t.Helper()
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatal(raw, err)
		}
	}
	list := func(args ...string) (out []store.FileInfo) {
		t.Helper()
		if err := json.Unmarshal([]byte(call(0, "", append([]string{"files"}, args...)...)), &out); err != nil {
			t.Fatal(err)
		}
		return
	}
	for i, text := range []string{"uno\ndue\ntre\n", "uno\nDUE\ntre\n"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"files", "add", path, "--folder", "/a//b/"}
		if i == 1 {
			args = []string{"files", "add", path, "--id", f.ID}
		}
		read(call(0, "", args...))
	}
	if f.Folder != "a/b" || f.Version != 2 || f.Producer != "user" {
		t.Fatalf("%+v", f)
	}
	if got := call(0, "", "files", "diff", f.ID, "1", "2"); !strings.Contains(got, "@@ -1,3 +1,3 @@\n uno\n-due\n+DUE\n tre\n") {
		t.Fatal(got)
	}
	read(call(0, "", "files", "move", f.ID, "c/altro.md"))
	read(call(0, "", "files", "move", f.ID, "d/"))
	if f.Folder != "d" || f.Name != "altro.md" || f.Version != 4 {
		t.Fatalf("%+v", f)
	}
	call(1, "", "files", "move", f.ID, "../x")
	read(call(0, "", "files", "label", f.ID, "--label", "bozza"))
	call(0, "", "run", "domanda", "--engine", "mock")
	if len(list()) != 1 || len(list("--all")) != 3 || len(list("--label", "bozza", "--folder", "d", "--type", "text", "--name", "ALTRO")) != 1 || len(list("--folder", "a")) != 0 {
		t.Fatal("elenco")
	}
	if got := list("search", "DUE"); len(got) != 1 || got[0].ID != f.ID {
		t.Fatal(got)
	}
	read(call(0, "", "files", "restore", f.ID, "1"))
	if v := list("versions", f.ID); len(v) != 6 || v[0].SHA256 != v[5].SHA256 || v[0].Folder != "a/b" || v[0].Name != "nota.md" || len(v[0].Labels) != 0 {
		t.Fatalf("%+v", v)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// Due cartelle dello stesso progetto tengono separati i file con lo stesso percorso.
func TestN4bDueCartelle(t *testing.T) {
	b := nuovoBanco(t)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	other := filepath.Join(b.base, "Altro")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	b.cfg.Folders[other] = store.DefaultProject
	mine, its := b.file("README.md", "uno", at), b.file("../Altro/README.md", "due", at)
	// Un turno può toccare anche l'altra cartella del progetto.
	rows := scritto("a", b.lavoro, at, mine, its)
	b.write(b.cli, rows)
	b.run(1)
	check := func(versions int64) {
		t.Helper()
		got := map[string]int64{}
		for _, f := range b.files() {
			got[f.Folder+"/"+f.Name] = f.Version
		}
		if len(got) != 2 || got["Lavoro/README.md"] != 1 || got["Altro/README.md"] != versions {
			t.Fatal(got)
		}
	}
	check(1)
	b.file("../Altro/README.md", "tre", at.Add(time.Minute))
	b.write(b.cli, rows+scritto("b", other, at.Add(time.Minute), "README.md"))
	b.run(1)
	check(2)

	for _, x := range []struct {
		root, want string
		mine       []string
	}{{"/a/src", "", []string{"/a/src"}}, {"/a/src", "a/src", []string{"/a/src", "/b/src"}}, {"/a/x", "x", []string{"/a/x", "/a/y"}}} {
		if got := label(x.root, x.mine); got != x.want {
			t.Errorf("%s: %q, atteso %q", x.root, got, x.want)
		}
	}
}

func TestN4bSaltatiNelloStato(t *testing.T) {
	b := nuovoBanco(t)
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	b.write(b.cli, scritto("a", b.lavoro, at, "manca", "manca2", "../fuori", b.file("c", "x", at)))
	b.write(filepath.Join(b.base, "fuori"), "x")
	b.run(1)
	var out strings.Builder
	c := cli{out: &out, store: b.s}
	if err := c.ingest(context.Background(), options{args: []string{"status"}}); err != nil {
		t.Fatal(err)
	}
	var list []store.IngestStatus
	if err := json.Unmarshal([]byte(out.String()), &list); err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.Source != "claude-code" {
			if x.Skipped != nil {
				t.Fatal(x)
			}
			continue
		}
		if x.Skipped["non c'è più"] != 2 || x.Skipped["fuori dalle cartelle ammesse"] != 1 || len(x.SkippedFiles) != 3 || x.SkippedFiles[0].Path != "manca" || x.SkippedFiles[0].Turn != "a" {
			t.Fatalf("%+v", x)
		}
	}
	out.Reset()
	c.table = "ingest"
	if err := c.ingest(context.Background(), options{args: []string{"status"}}); err != nil || !strings.Contains(out.String(), "FILE SALTATI") || !strings.Contains(out.String(), "non c'è più") {
		t.Fatal(out.String(), err)
	}
}
