package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/internal/skills"
)

func TestSkillsCommand(t *testing.T) {
	dir, call := testCLI(t)
	if got := call(0, "", "skills"); got != "[]\n" {
		t.Fatal(got)
	}
	folder := filepath.Join(t.TempDir(), "breve")
	write := func(body string) {
		os.MkdirAll(folder, 0700)
		if err := os.WriteFile(filepath.Join(folder, "SKILL.md"), []byte("---\nname: breve\ndescription: Prova\n---\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Sii breve.")
	os.WriteFile(filepath.Join(folder, "avvio.sh"), []byte("exit 1"), 0700)
	call(0, "", "skills", "add", folder)
	if _, err := os.Stat(filepath.Join(dir, "skills", "breve", "avvio.sh")); err == nil {
		t.Fatal("copiato uno script")
	}
	if got := call(0, "", "skills", "show", "breve"); !strings.Contains(got, "Sii breve.") || !strings.Contains(got, `"sha256"`) {
		t.Fatal(got)
	}
	write("Sii lungo.")
	if got := call(1, "", "skills", "add", folder); !strings.Contains(got, "--yes") {
		t.Fatal(got)
	}

	raw := call(0, "", "run", "domanda", "--engine", "mock", "--skill", "breve", "--json")
	_, rest, _ := strings.Cut(raw, `"exchange_id":"`)
	id, _, _ := strings.Cut(rest, `"`)
	if !strings.Contains(raw, "Sii breve.") || !strings.Contains(raw, `"kind":"skill"`) {
		t.Fatal(raw)
	}
	call(0, "", "rerun", id, "--engine", "mock")
	call(0, "", "skills", "add", folder, "--yes")
	if got := call(1, "", "rerun", id, "--engine", "mock"); !strings.Contains(got, "breve") {
		t.Fatal(got)
	}
	if got := call(0, "", "rerun", id, "--engine", "mock", "--skill", "breve"); !strings.Contains(got, "Sii lungo.") {
		t.Fatal(got)
	}
	if got := call(0, "", "rerun", id, "--engine", "mock", "--skill="); got != "Mock: domanda\n" {
		t.Fatal(got)
	}
	call(2, "", "run", "x", "--engine", "mock", "--skill", "assente")
	call(2, "", "skills", "altro")
	var b strings.Builder
	if err := renderTable(&b, "skills", []skills.Skill{{Name: "rotta", Error: "manca"}}); err != nil || !strings.Contains(b.String(), "non valida: manca") {
		t.Fatal(b.String(), err)
	}
}
