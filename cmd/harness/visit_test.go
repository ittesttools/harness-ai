package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/internal/store"
)

var oraN4c = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

// altra scrive una seconda sessione, contemporanea alla prima.
func (b *banco) altra(rows string) { b.write(filepath.Join(filepath.Dir(b.cli), "altra.jsonl"), rows) }

// osservati descrive i file in B: percorso → collegamento, produttore e richiesta.
func (b *banco) osservati() map[string]string {
	b.t.Helper()
	out := map[string]string{}
	for _, f := range b.files() {
		out[strings.TrimPrefix(f.Folder+"/"+f.Name, "/")] = strings.TrimSpace(f.Link + " " + f.Producer + " " + f.Request)
	}
	return out
}

func (b *banco) attesi(want map[string]string) {
	b.t.Helper()
	if got := b.osservati(); fmt.Sprint(got) != fmt.Sprint(want) {
		b.t.Fatalf("%v\nattesi %v", got, want)
	}
}

// La shell non dice che cosa scrive: conta l'ora di modifica. Il file indicato
// resta generated e un giro senza turni nuovi non visita nulla.
func TestN4cFinestra(t *testing.T) {
	b := nuovoBanco(t)
	in := oraN4c.Add(5 * time.Second)
	said := b.file("detto.txt", "a", in)
	b.file("sub/shell.txt", "b", in)
	b.file("prima.txt", "c", oraN4c.Add(-time.Second))
	b.file("dopo.txt", "d", oraN4c.Add(11*time.Second))
	rows := scritto("a", b.lavoro, oraN4c, said)
	b.write(b.cli, rows)
	if r := b.run(1); r.Files != 2 || r.Note != "" {
		t.Fatalf("%+v", r)
	}
	want := map[string]string{"detto.txt": "generated engine richiesta a", "sub/shell.txt": "observed unknown richiesta a"}
	b.attesi(want)
	if f := b.files(); f[0].Engine != "claude" || f[1].Engine != "claude" {
		t.Fatalf("%+v", f)
	}
	b.file("tardi.txt", "e", in)
	b.run(0)
	b.attesi(want)
	// Il secondo turno cambia con la shell un file del primo: versione nuova, sua.
	b.file("detto.txt", "a2", oraN4c.Add(65*time.Second))
	b.write(b.cli, rows+scritto("b", b.lavoro, oraN4c.Add(time.Minute)))
	b.run(1)
	v, err := b.s.Versions(b.idOf("detto.txt"), nil)
	if err != nil || len(v) != 2 || v[0].Link != "observed" || v[0].Request != "richiesta b" || v[1].Link != "generated" {
		t.Fatalf("%+v %v", v, err)
	}
	if err := b.s.Verify(); err != nil {
		t.Fatal(err)
	}
}

func (b *banco) idOf(name string) string {
	b.t.Helper()
	for _, f := range b.files() {
		if f.Name == name {
			return f.ID
		}
	}
	b.t.Fatal("manca ", name)
	return ""
}

// Un file indicato da un turno ma scritto durante un altro è del secondo.
func TestN4cIndicatoPoiCambiato(t *testing.T) {
	b := nuovoBanco(t)
	path := b.file("x.txt", "due", oraN4c.Add(65*time.Second))
	b.write(b.cli, scritto("a", b.lavoro, oraN4c, path)+scritto("b", b.lavoro, oraN4c.Add(time.Minute)))
	b.run(2)
	b.attesi(map[string]string{"x.txt": "observed unknown richiesta b"})
}

func TestN4cContemporanei(t *testing.T) {
	b := nuovoBanco(t)
	in := oraN4c.Add(5 * time.Second)
	b.file("sopra.txt", "a", in)
	b.file("sub/dentro.txt", "b", in)
	b.write(b.cli, scritto("a", b.lavoro, oraN4c))
	b.altra(scritto("b", filepath.Join(b.lavoro, "sub"), oraN4c))
	b.run(2)
	want := map[string]string{"sopra.txt": "observed unknown richiesta a", "sub/dentro.txt": "observed unknown richiesta b"}
	b.attesi(want)

	// Stessa cartella, stesso momento: nessun autore e nessuno scambio.
	later := oraN4c.Add(time.Minute)
	b.file("pari.txt", "c", later.Add(5*time.Second))
	b.write(b.cli, scritto("a", b.lavoro, oraN4c)+scritto("c", b.lavoro, later))
	b.altra(scritto("b", filepath.Join(b.lavoro, "sub"), oraN4c) + scritto("d", b.lavoro, later))
	b.run(2)
	want["pari.txt"] = "unknown"
	b.attesi(want)
	for _, f := range b.files() {
		if f.Name == "pari.txt" && (f.Engine != "" || f.Exchange != "") {
			t.Fatalf("%+v", f)
		}
	}
	// Una versione fatta poi dall'utente è dell'utente.
	if _, err := b.s.Promote(b.idOf("pari.txt"), "longterm"); err != nil {
		t.Fatal(err)
	}
	b.attesi(want)

	// Vince un turno ancora in corso: il file aspetta che finisca.
	third := oraN4c.Add(2 * time.Minute)
	b.file("sub/attesa.txt", "d", third.Add(5*time.Second))
	b.write(b.cli, scritto("a", b.lavoro, oraN4c)+scritto("c", b.lavoro, later)+scritto("e", b.lavoro, third))
	old := scritto("b", filepath.Join(b.lavoro, "sub"), oraN4c) + scritto("d", b.lavoro, later)
	whole := scritto("f", filepath.Join(b.lavoro, "sub"), third)
	first, _, _ := strings.Cut(whole, "\n")
	b.altra(old + first + "\n")
	b.run(1)
	b.attesi(want)
	b.altra(old + whole)
	b.run(1)
	want["sub/attesa.txt"] = "observed unknown richiesta f"
	b.attesi(want)
}

func TestN4cSaltati(t *testing.T) {
	b := nuovoBanco(t)
	in := oraN4c.Add(5 * time.Second)
	nested := filepath.Join(b.lavoro, "interno")
	for _, repo := range []string{b.lavoro, nested} {
		if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
			t.Skipf("git: %s", out)
		}
	}
	b.file(".gitignore", "*.env\nbuild/\n", in)
	b.file("interno/.gitignore", "privato\n", in)
	for _, name := range []string{".nascosto", ".cache/x", "node_modules/x", "a/vendor/x", "build/x", "chiave.env", "interno/privato", ".git/x"} {
		b.file(name, "no", in)
	}
	for _, name := range []string{"si.txt", ":(top)strano", "due\nrighe", "interno/chiave.env", "interno/si"} {
		b.file(name, name, in)
	}
	outside := filepath.Join(b.base, "fuori")
	b.write(outside, "fuori")
	for name, target := range map[string]string{"link": outside, "giro": b.lavoro, "alias": "si.txt"} {
		path := filepath.Join(b.lavoro, name)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		// Conta l'ora del collegamento, non quella del file.
		touch := exec.Command("touch", "-h", "-t", "202601011000.05", path)
		touch.Env = append(os.Environ(), "TZ=UTC")
		if out, err := touch.CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	big := b.file("grande", "", in)
	if err := os.Truncate(big, maxTouched+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(big, in, in); err != nil {
		t.Fatal(err)
	}
	// La cartella dati dentro quella ammessa e una cartella di un altro progetto.
	b.cfg.Folders = map[string]string{b.base: store.DefaultProject, filepath.Join(b.lavoro, "altro"): ""}
	b.file("altro/x", "no", in)
	b.write(filepath.Join(b.base, "dati", "x"), "no")
	if err := os.Chtimes(filepath.Join(b.base, "dati", "x"), in, in); err != nil {
		t.Fatal(err)
	}
	b.write(b.cli, scritto("a", b.base, oraN4c)+scritto("b", b.lavoro, oraN4c.Add(-time.Hour)))
	r := b.run(2)
	got := b.osservati()
	for _, name := range []string{"Lavoro/si.txt", "Lavoro/:(top)strano", "Lavoro/interno/chiave.env", "Lavoro/interno/si"} {
		if got[name] != "observed unknown richiesta a" {
			t.Errorf("%s: %q", name, got[name])
		}
	}
	if len(got) != 4 || !strings.Contains(r.Note, "oltre 32 MiB: 1") || !strings.Contains(r.Note, "nome non ammesso: 1") {
		t.Fatal(got, r.Note)
	}
}

func TestN4cLimiti(t *testing.T) {
	b := nuovoBanco(t)
	in := oraN4c.Add(5 * time.Second)
	for i := range 12 {
		b.file(fmt.Sprintf("f%02d", i), fmt.Sprint(i), in.Add(time.Duration(i)*time.Millisecond))
	}
	visited, entered := maxVisited, maxEntered
	t.Cleanup(func() { maxVisited, maxEntered = visited, entered })
	status := func() string {
		t.Helper()
		x, err := b.s.IngestStatus(visitSource)
		if err != nil {
			t.Fatal(err)
		}
		return x.Errors
	}
	maxEntered = 5
	rows := scritto("a", b.lavoro, oraN4c)
	b.write(b.cli, rows)
	if r := b.run(1); r.Files != 5 || !strings.Contains(r.Note, "limite di 5 file") || status() != r.Note {
		t.Fatalf("%+v %q", r, status())
	}
	if got := b.osservati(); got["f11"] == "" || got["f00"] != "" {
		t.Fatal(got) // restano i più recenti
	}
	maxEntered, maxVisited = entered, 8
	for i := range 12 {
		b.file(fmt.Sprintf("f%02d", i), fmt.Sprint("bis", i), in.Add(time.Minute))
	}
	rows += scritto("b", b.lavoro, oraN4c.Add(time.Minute))
	b.write(b.cli, rows)
	if r := b.run(1); r.Files != 8 || !strings.Contains(r.Note, "limite di 8 voci") || status() != r.Note {
		t.Fatalf("%+v %q", r, status())
	}
}

// Un file della finestra illeggibile e uno fuori: il primo si annota, il secondo
// non si prova nemmeno ad aprire. I turni entrano comunque.
func TestN4cNonBlocca(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root legge tutto")
	}
	b := nuovoBanco(t)
	for name, at := range map[string]time.Time{"dentro": oraN4c.Add(time.Second), "fuori": oraN4c.Add(time.Hour)} {
		if err := os.Chmod(b.file(name, "x", at), 0); err != nil {
			t.Fatal(err)
		}
	}
	b.write(b.cli, scritto("a", b.lavoro, oraN4c))
	if r := b.run(1); r.Files != 0 || !strings.HasSuffix(r.Note, "illeggibile: 1") {
		t.Fatalf("%+v", r)
	}
}

func TestN4cProva(t *testing.T) {
	b := nuovoBanco(t)
	b.cfg.Folders[b.lavoro] = "" // il progetto non esiste ancora
	in := oraN4c.Add(5 * time.Second)
	said := b.file("detto", "a", in)
	b.file("shell", "b", in)
	b.write(b.cli, scritto("a", b.lavoro, oraN4c, said)+scritto("b", b.lavoro, oraN4c.Add(time.Minute), said))
	view, err := store.OpenIngestView(b.s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer view.Close()
	before, _ := b.s.Revision()
	r, err := importSessions(context.Background(), view, b.cfg, "", time.Time{}, b.now, true, false)
	if err != nil || r.Imported != 2 || r.Files != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	if after, _ := b.s.Revision(); after != before || len(b.files()) != 0 {
		t.Fatal("la prova ha scritto")
	}
	if r := b.run(2); r.Files != 2 {
		t.Fatalf("%+v", r)
	}
}
