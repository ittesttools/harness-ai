package backup_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/internal/backup"
	"harness/internal/envelope"
	"harness/internal/store"
)

const password = "corretto-harness"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func static(pw string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return pw, nil }
}

func restic(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs("../../.toolchain/tools/restic")
	check(t, err)
	if _, err := os.Stat(p); err != nil {
		t.Skip("restic non disponibile in ../../.toolchain/tools/restic")
	}
	return p
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}

// archive crea un archivio con un file conservato. L'identificativo e le
// impronte sono assegnati dall'archivio: si stagea solo il contenuto.
func archive(t *testing.T, s *store.Store) {
	t.Helper()
	w, err := s.Begin()
	check(t, err)
	f := store.File{
		ID:        envelope.NewID("fl"),
		Version:   1,
		Level:     "project",
		Project:   store.DefaultProject,
		Name:      "nota.txt",
		MediaType: "text/plain",
		Labels:    []string{"private"},
	}
	p := w.StagePath(f)
	check(t, os.MkdirAll(filepath.Dir(p), 0o700))
	check(t, os.WriteFile(p, []byte("contenuto di prova"), 0o600))
	_, err = w.Commit(store.Batch{Files: []store.File{f}})
	check(t, err)
}

func verified(t *testing.T, cfg backup.Config, id string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.DataDir, "backups", "verify", id+".json"))
	check(t, err)
	var v struct {
		At string `json:"at"`
		OK bool   `json:"ok"`
	}
	check(t, json.Unmarshal(data, &v))
	if v.At == "" {
		t.Fatalf("verifica non registrata per %s", id)
	}
	return v.OK
}

// corrupt danneggia un pack dentro repo/data.
func corrupt(t *testing.T, dir string) {
	t.Helper()
	var target string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || target != "" {
			return err
		}
		target = p
		return nil
	})
	check(t, err)
	if target == "" {
		t.Fatal("nessun pack nel repository")
	}
	data, err := os.ReadFile(target)
	check(t, err)
	if len(data) == 0 {
		t.Fatal("pack vuoto")
	}
	data[len(data)-1] ^= 0xff
	check(t, os.Chmod(target, 0o600))
	check(t, os.WriteFile(target, data, 0o600))
}

func TestBackup(t *testing.T) {
	t.Parallel()
	bin := restic(t)
	root := t.TempDir()
	s := openStore(t, filepath.Join(root, "data"))
	archive(t, s)
	cfg := backup.Config{
		Restic:   bin,
		Repo:     filepath.Join(root, "repo"),
		DataDir:  filepath.Join(root, "cfg"),
		Password: static(password),
	}
	ctx := context.Background()
	item, err := cfg.Create(ctx, s)
	check(t, err)
	if item.ID == "" {
		t.Fatal("snapshot senza identificativo")
	}
	list, err := cfg.List(ctx)
	check(t, err)
	if len(list) != 1 || list[0].ID != item.ID {
		t.Fatalf("elenco inatteso: %+v", list)
	}
	check(t, cfg.Verify(ctx, item.ID))
	if !verified(t, cfg, item.ID) {
		t.Fatal("verifica non registrata come riuscita")
	}
	corrupt(t, filepath.Join(root, "repo", "data"))
	if err := cfg.Verify(ctx, item.ID); err == nil {
		t.Fatal("verifica dovuta fallire su archivio corrotto")
	}
	if verified(t, cfg, item.ID) {
		t.Fatal("esito non riuscito non registrato")
	}
}

func TestVerifyID(t *testing.T) {
	t.Parallel()
	bin := restic(t)
	root := t.TempDir()
	cfg := backup.Config{
		Restic:   bin,
		Repo:     filepath.Join(root, "repo"),
		DataDir:  filepath.Join(root, "cfg"),
		Password: static(password),
	}
	for _, id := range []string{"", "corto", "XYZ", "gh123456", strings.Repeat("a", 65), "../../etc/passwd"} {
		if err := cfg.Verify(context.Background(), id); err == nil {
			t.Fatalf("identificativo accettato: %q", id)
		}
	}
}

func TestWrongPassword(t *testing.T) {
	t.Parallel()
	bin := restic(t)
	root := t.TempDir()
	s := openStore(t, filepath.Join(root, "data"))
	archive(t, s)
	cfg := backup.Config{
		Restic:   bin,
		Repo:     filepath.Join(root, "repo"),
		DataDir:  filepath.Join(root, "cfg"),
		Password: static(password),
	}
	_, err := cfg.Create(context.Background(), s)
	check(t, err)
	bad := backup.Config{
		Restic:   bin,
		Repo:     filepath.Join(root, "repo"),
		DataDir:  filepath.Join(root, "cfg"),
		Password: static("sbagliata-xyz"),
	}
	_, err = bad.Create(context.Background(), s)
	if err == nil {
		t.Fatal("backup riuscito con password errata")
	}
	if strings.Contains(err.Error(), "sbagliata-xyz") {
		t.Fatalf("password nell'errore: %v", err)
	}
}
