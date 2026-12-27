package backup_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/internal/skills"
)

// La copia ricomposta è una cartella dati completa, skill comprese; quella in
// uso e una destinazione esistente non si toccano.
func TestRestore(t *testing.T) {
	b := newBench(t)
	dir := filepath.Join(b.s.Dir(), "skills")
	for name, text := range map[string]string{"breve": "---\nname: breve\ndescription: x\n---\nSii breve.", "rotta": "senza intestazione"} {
		check(t, os.MkdirAll(filepath.Join(dir, name), 0o700))
		check(t, os.WriteFile(filepath.Join(dir, name, skills.FileName), []byte(text), 0o600))
	}
	check(t, os.WriteFile(filepath.Join(dir, "breve", "script.sh"), []byte("exit 1"), 0o700))
	id := b.create()
	if list, err := b.cfg.List(t.Context()); err != nil || list[0].Bytes == 0 {
		t.Fatal("dimensione assente", list, err)
	}
	check(t, b.cfg.Verify(t.Context(), id))
	if err := b.cfg.Restore(t.Context(), id, b.s.Dir()); err == nil || !strings.Contains(err.Error(), "esiste già") {
		t.Fatal(err)
	}
	dest := filepath.Join(b.root, "nuova")
	check(t, b.cfg.Restore(t.Context(), id, dest))
	s := openStore(t, dest)
	check(t, s.Verify())
	want, err := b.s.Revision()
	check(t, err)
	if got, err := s.Revision(); err != nil || got != want {
		t.Fatal(got, want, err)
	}
	before, err := skills.List(dir)
	check(t, err)
	after, err := skills.List(filepath.Join(dest, "skills"))
	check(t, err)
	if len(after) != 1 || after[0].Name != "breve" || after[0].SHA256 != before[0].SHA256 {
		t.Fatal(after)
	}
	if _, err = os.Stat(filepath.Join(dest, "skills", "breve", "script.sh")); err == nil {
		t.Fatal("copiato anche lo script")
	}
	left, err := filepath.Glob(filepath.Join(b.root, ".harness-ripristino-*"))
	if err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
}
