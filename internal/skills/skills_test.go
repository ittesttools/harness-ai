package skills

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListValida(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "zeta/SKILL.md", "---\nname: zeta\ndescription: Prima skill\ntags: ignorato\n---\n\n# Zeta\n\nCorpo.\n")
	write(t, dir, "alpha/SKILL.md", "---\nname: alpha\ndescription: Seconda skill\nlicense: MIT\nallowed-tools: Read, Bash\nmetadata:\n  autore: team\n  versione: \"2\"\n---\nCorpo alpha.\n")
	write(t, dir, "README.md", "ignorato")

	got, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("attese 2 skill, ottenute %d", len(got))
	}
	if got[0].Name != "alpha" || got[1].Name != "zeta" {
		t.Fatalf("ordine non alfabetico: %q, %q", got[0].Name, got[1].Name)
	}
	a := got[0]
	if a.Error != "" {
		t.Fatalf("alpha non valida: %s", a.Error)
	}
	if a.Description != "Seconda skill" || a.License != "MIT" {
		t.Fatalf("campi sbagliati: %+v", a)
	}
	if strings.Join(a.AllowedTools, "|") != "Read|Bash" {
		t.Fatalf("allowed_tools: %v", a.AllowedTools)
	}
	if a.Metadata["autore"] != "team" || a.Metadata["versione"] != "2" {
		t.Fatalf("metadata: %v", a.Metadata)
	}
	if a.Bytes == 0 || !strings.HasSuffix(a.Path, filepath.Join("alpha", "SKILL.md")) {
		t.Fatalf("path/bytes: %+v", a)
	}
	if got[1].Error != "" {
		t.Fatalf("zeta non valida: %s", got[1].Error)
	}
}

func TestListSenzaName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "rotta/SKILL.md", "---\ndescription: ciao\n---\nCorpo\n")

	got, err := List(dir)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("attesa 1 skill, ottenute %d", len(got))
	}
	if got[0].Error == "" || !strings.Contains(got[0].Error, "name") {
		t.Fatalf("atteso errore su «name», ottenuto %q", got[0].Error)
	}
}

func TestNomeDiversoDallaCartella(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "cartella/SKILL.md", "---\nname: altro\ndescription: x\n---\nCorpo\n")

	if _, _, err := Load(dir, "cartella"); err == nil || !strings.Contains(err.Error(), "cartella") {
		t.Fatalf("atteso errore di coincidenza, ottenuto %v", err)
	}
}

func TestVirgoletteBlocchiMetadata(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "blocchi/SKILL.md", "---\n"+
		"name: blocchi\n"+
		"description: |\n  Prima riga\n  Seconda riga\n"+
		"license: 'MIT'\n"+
		"compatibility: \"Go 1.24\"\n"+
		"allowed-tools: >\n  Read\n  Bash\n"+
		"metadata:\n  nota: 'ciao'\n  num: 3\n"+
		"---\n# Corpo\n")

	s, body, err := Load(dir, "blocchi")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s.Description != "Prima riga\nSeconda riga" {
		t.Fatalf("description a blocco: %q", s.Description)
	}
	if s.License != "MIT" || s.Compatibility != "Go 1.24" {
		t.Fatalf("virgolette: %+v", s)
	}
	if strings.Join(s.AllowedTools, "|") != "Read|Bash" {
		t.Fatalf("allowed-tools piegato: %v", s.AllowedTools)
	}
	if s.Metadata["nota"] != "ciao" || s.Metadata["num"] != "3" {
		t.Fatalf("metadata: %v", s.Metadata)
	}
	if body != "# Corpo" {
		t.Fatalf("corpo: %q", body)
	}
}

func TestCollegamentoVersoEsterno(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "est/SKILL.md", "---\nname: est\ndescription: fuori\n---\nCorpo\n")

	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "est"), filepath.Join(dir, "link")); err != nil {
		t.Skip("collegamenti simbolici non supportati:", err)
	}
	if _, _, err := Load(dir, "link"); err == nil {
		t.Fatal("atteso rifiuto del collegamento verso l'esterno")
	}
}

func TestPuntoPuntoRelativo(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "ok/SKILL.md", "---\nname: ok\ndescription: x\n---\nCorpo\n")

	if _, _, err := Load(dir, "../x"); err == nil {
		t.Fatal("atteso errore per «../x»")
	}
	if _, _, err := Load(dir, "/etc"); err == nil {
		t.Fatal("atteso errore per percorso assoluto")
	}
}

func TestFileTroppoGrande(t *testing.T) {
	dir := t.TempDir()
	big := "---\nname: grande\ndescription: x\n---\n" + strings.Repeat("a", MaxSKILL+1)
	write(t, dir, "grande/SKILL.md", big)

	_, _, err := Load(dir, "grande")
	if err == nil || !strings.Contains(err.Error(), "KiB") {
		t.Fatalf("atteso errore di dimensione, ottenuto %v", err)
	}
}

func TestUTF8NonValido(t *testing.T) {
	dir := t.TempDir()
	data := append([]byte("---\nname: utf\ndescription: x\n---\nCorpo\n"), 0xff, 0xfe)
	if err := os.MkdirAll(filepath.Join(dir, "utf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "utf", "SKILL.md"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(dir, "utf"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("atteso errore UTF-8, ottenuto %v", err)
	}
}

func TestCostruttoNonCapito(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "rotto/SKILL.md", "---\nname: rotto\ndescription: x\nquesta riga non va bene\n---\nCorpo\n")

	_, _, err := Load(dir, "rotto")
	if err == nil || !strings.Contains(err.Error(), "riga 4") {
		t.Fatalf("atteso errore con numero di riga, ottenuto %v", err)
	}
}

func TestFrontespizioNonChiuso(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "aperta/SKILL.md", "---\nname: aperta\ndescription: x\nCorpo\n")

	if _, _, err := Load(dir, "aperta"); err == nil || !strings.Contains(err.Error(), "chiuso") {
		t.Fatalf("atteso errore di frontespizio non chiuso, ottenuto %v", err)
	}
}

func TestCartellaAssente(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "manca")
	got, err := List(dir)
	if err != nil {
		t.Fatalf("List su cartella assente: %v", err)
	}
	if got == nil {
		t.Fatal("elenco nil")
	}
	if len(got) != 0 {
		t.Fatalf("atteso elenco vuoto, ottenuto %d", len(got))
	}
}

func TestApply(t *testing.T) {
	got := Apply("Corpo della skill", "Fai X")
	want := "Segui queste istruzioni di lavoro:\n\nCorpo della skill\n\n---\nRichiesta:\nFai X"
	if got != want {
		t.Fatalf("atteso %q, ottenuto %q", want, got)
	}
}

func TestSplitTools(t *testing.T) {
	got := splitTools("Read, Bash(git log *) Write")
	if strings.Join(got, "|") != "Read|Bash(git log *)|Write" {
		t.Fatalf("voci: %q", got)
	}
}

// Si copia il solo SKILL.md, dopo la convalida e senza sostituire da soli.
func TestInstall(t *testing.T) {
	from, dir := t.TempDir(), filepath.Join(t.TempDir(), "skills")
	text := "---\nname: breve\ndescription: x\n---\nSii breve.\n"
	write(t, from, "breve/SKILL.md", text)
	write(t, from, "breve/scripts/avvio.sh", "exit 1")
	s, err := Install(filepath.Join(from, "breve"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	loaded, body, err := Load(dir, "breve")
	if err != nil || body != "Sii breve." || s.SHA256 != loaded.SHA256 || s.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(text))) {
		t.Fatal(loaded, body, err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "breve"))
	if len(entries) != 1 || entries[0].Name() != FileName {
		t.Fatal(entries)
	}
	write(t, from, "breve/SKILL.md", strings.Replace(text, "breve.", "brevissimo.", 1))
	if _, err = Install(filepath.Join(from, "breve"), dir, false); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if again, _, err := Load(dir, "breve"); err != nil || again.SHA256 != s.SHA256 {
		t.Fatal("sostituita senza conferma", err)
	}
	if again, err := Install(filepath.Join(from, "breve"), dir, true); err != nil || again.SHA256 == s.SHA256 {
		t.Fatal(again, err)
	}
	write(t, from, "rotta/SKILL.md", "senza frontespizio")
	if _, err = Install(filepath.Join(from, "rotta"), dir, false); err == nil {
		t.Fatal("copiata una skill non valida")
	}
	if entries, _ = os.ReadDir(dir); len(entries) != 1 {
		t.Fatal(entries)
	}
}
