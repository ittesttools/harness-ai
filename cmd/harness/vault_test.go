package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/internal/backup"
	"harness/internal/secrets"
)

// external configura una CLI finta che risponde solo con il gettone giusto.
func external(t *testing.T, dir string, more map[string]any) {
	t.Helper()
	cli := filepath.Join(t.TempDir(), "finta")
	script := "#!/bin/sh\n[ \"$TOKEN\" = gettone ] || { echo RISERVATO; echo RISERVATO >&2; exit 7; }\nprintf '{\"value\":\"valore-%s\"}' \"$1\"\n"
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"vault": map[string]any{"type": "command", "get": []string{cli, "{ref}"}, "field": "value",
		"refs": map[string]string{"backup": "UUID"}, "env": map[string]string{"TOKEN": "keychain:bws"}}}
	for k, v := range more {
		cfg[k] = v
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestExternalSecretsAndDoctor(t *testing.T) {
	dir, call := testCLI(t)
	if got := call(0, "", "doctor"); !strings.Contains(got, `"vault":{"name":"Portachiavi","state":"ok"}`) {
		t.Fatal(got)
	}
	external(t, dir, nil)
	if got := call(0, "", "secrets", "list"); got != "[\"backup\"]\n" {
		t.Fatal(got)
	}
	for _, name := range []string{"backup", "backup-password", "nuovo"} {
		if got := call(1, "x\n", "secrets", "set", name); !strings.Contains(got, "cassaforte esterna") {
			t.Fatal(got)
		}
		call(1, "", "secrets", "rm", name)
	}
	if got := call(0, "", "doctor"); !strings.Contains(got, `"name":"comando finta","state":"unavailable"`) || strings.Contains(got, "RISERVATO") {
		t.Fatal(got)
	}
	// La chiave che apre la cassaforte resta nel Portachiavi.
	call(0, "gettone\n", "secrets", "set", "bws")
	got := call(0, "", "doctor")
	if !strings.Contains(got, `"name":"comando finta","state":"ok"}`) || strings.Contains(got, "valore-") || strings.Contains(got, "gettone") {
		t.Fatal(got)
	}
	var doc any
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if text := renderToString(t, "doctor", doc); !strings.Contains(text, "Segreti: comando finta, risponde\n") {
		t.Fatal(text)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"vault":{"type":"command","get":["x","{ref}"],"env":{"T":"RISERVATO"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"doctor"}, {"secrets"}, {"backup"}} {
		if got := call(1, "", args...); !strings.Contains(got, "keychain:NOME") || strings.Contains(got, "RISERVATO") {
			t.Fatal(got)
		}
	}
}

// Una cassaforte muta non deve produrre una password, nemmeno senza copie.
func TestExternalPassword(t *testing.T) {
	dir, _ := testCLI(t)
	external(t, dir, nil)
	cfg, err := loadSettings(dir)
	if err != nil {
		t.Fatal(err)
	}
	v := vault{keys: cfg.Vault.Open(dir)}
	v.Repo = filepath.Join(dir, "repo")
	if got, err := v.password(t.Context()); err == nil || got != "" || strings.Contains(err.Error(), "RISERVATO") {
		t.Fatal(got, err)
	}
	if names, err := secrets.New(dir).List(t.Context()); err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}
	if err = secrets.New(dir).Set(t.Context(), "bws", "gettone"); err != nil {
		t.Fatal(err)
	}
	if got, err := v.password(t.Context()); err != nil || got != "valore-UUID" {
		t.Fatal(got, err)
	}
}

// Giro completo con restic vero: anche la copia ricomposta apre la cassaforte.
func TestExternalBackup(t *testing.T) {
	restic, err := filepath.Abs("../../.toolchain/tools/restic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(restic); err != nil {
		t.Skip("restic assente")
	}
	dir, call := testCLI(t)
	external(t, dir, map[string]any{"backup": map[string]string{"restic": restic, "repo": filepath.Join(t.TempDir(), "copie")}})
	if got := call(1, "", "backup", "create"); !strings.Contains(got, "cassaforte esterna") || strings.Contains(got, "RISERVATO") {
		t.Fatal(got)
	}
	call(0, "gettone\n", "secrets", "set", "bws")
	var made backup.Item
	if err = json.Unmarshal([]byte(call(0, "", "backup", "create")), &made); err != nil || made.ID == "" {
		t.Fatal(made, err)
	}
	if got := call(1, "valore-UUID\n", "backup", "import-key"); !strings.Contains(got, "cassaforte esterna") {
		t.Fatal(got)
	}
	dest := filepath.Join(t.TempDir(), "nuova")
	call(0, "", "backup", "restore", made.ID, dest)
	t.Setenv("HARNESS_DATA", dest)
	if got := call(0, "", "backup", "list"); !strings.Contains(got, made.ID) {
		t.Fatal(got)
	}
	if names, err := secrets.New(dest).List(t.Context()); err != nil || len(names) != 1 || names[0] != "bws" {
		t.Fatal(names, err)
	}
}
