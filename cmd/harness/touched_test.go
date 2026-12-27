package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadThroughSearchOnlyDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "solo-ricerca")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "nota.txt")
	if err := os.WriteFile(path, []byte("prova"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err = os.ReadDir(dir); err == nil {
		t.Skip("l'utente può leggere anche senza il permesso")
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := load(path, info)
	if err != nil || string(raw) != "prova" {
		t.Fatalf("contenuto %q, errore %v", raw, err)
	}
}
