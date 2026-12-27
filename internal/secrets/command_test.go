package secrets

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

func parsed(t *testing.T, text string) Config {
	t.Helper()
	var c Config
	if err := json.Unmarshal([]byte(text), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// fake scrive una CLI finta e la configura come cassaforte.
func fake(t *testing.T, script string) (string, Config) {
	t.Helper()
	keyring.MockInit()
	t.Cleanup(keyring.MockRestore)
	dir := t.TempDir()
	cli := filepath.Join(dir, "cli")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir, Config{Type: "command", Get: []string{cli, "get", "id={ref}"}, Refs: map[string]string{"backup": "UUID", "altro": "a b;$(x)"}}
}

func TestConfig(t *testing.T) {
	const get = `"type":"command","get":["bws","secret","get","{ref}"]`
	for _, text := range []string{`{}`, `null`, `{"type":"keychain"}`, `{` + get + `}`,
		`{` + get + `,"field":"value","refs":{"backup":"UUID"},"env":{"BWS_ACCESS_TOKEN":"keychain:bws","X":"env:Y"},"timeout_seconds":20}`} {
		c := parsed(t, text)
		if err := c.Validate(); err != nil {
			t.Error(text, err)
		}
		// Il backup riscrive la configurazione: deve restare la stessa.
		raw, _ := json.Marshal(c)
		if again := parsed(t, string(raw)); again.Validate() != nil || again.Field != c.Field || len(again.Env) != len(c.Env) || again.External() != c.External() {
			t.Error(string(raw))
		}
	}
	for _, text := range []string{`1`, `{"type":"altro"}`, `{"get":["bws","{ref}"]}`, `{"type":"command"}`, `{"type":"command","get":["bws","x"]}`,
		`{"type":"command","get":["{ref}","x"]}`, `{` + get + `,"feild":"value"}`, `{` + get + `,"timeout_seconds":-1}`, `{` + get + `,"refs":{"a":"--opzione"}}`,
		`{` + get + `,"env":{"T":"CHIARO"}}`, `{` + get + `,"env":{"T":"env:CHIARO=="}}`, `{` + get + `,"env":{"T":"keychain:backup-password"}}`,
		`{` + get + `,"refs":{"a":"1"},"env":{"T":"keychain:a"}}`} {
		if err := parsed(t, text).Validate(); err == nil || strings.Contains(err.Error(), "CHIARO") {
			t.Error(text, err)
		}
	}
}

func TestCommandGet(t *testing.T) {
	dir, c := fake(t, `[ -z "$ESTRANEA" ] || exit 9
printf '{"value":"%s|%s|%s|%s","n":1}' "$1" "$2" "$TOKEN" "$ALTRA"`)
	t.Setenv("ESTRANEA", "x")
	t.Setenv("ORIGINE", "ambiente")
	c.Field, c.Env = "value", map[string]string{"TOKEN": "keychain:bws", "ALTRA": "env:ORIGINE"}
	v := c.Open(dir)
	if _, err := v.Get(t.Context(), "altro"); !errors.Is(err, ErrCommand) || !strings.Contains(err.Error(), "secrets set bws") {
		t.Fatal(err)
	}
	if err := New(dir).Set(t.Context(), "bws", "gettone"); err != nil {
		t.Fatal(err)
	}
	// L'identificativo resta un solo argomento: nessuna shell lo interpreta.
	if got, err := v.Get(t.Context(), "altro"); err != nil || got != "get|id=a b;$(x)|gettone|ambiente" {
		t.Fatal(got, err)
	}
	// Il nome breve dell'esempio vale per la password delle copie.
	if got, err := v.Get(t.Context(), Backup); err != nil || !strings.Contains(got, "id=UUID") {
		t.Fatal(got, err)
	}
	if err := c.Check(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"n", "assente"} {
		c.Field = field
		if got, err := c.Open(dir).Get(t.Context(), "altro"); err == nil || got != "" || strings.Contains(err.Error(), "gettone") {
			t.Fatal(got, err)
		}
	}
	if _, err := v.Get(t.Context(), "ignoto"); !errors.Is(err, ErrCommand) {
		t.Fatal(err)
	}
}

func TestCommandReadOnly(t *testing.T) {
	dir, c := fake(t, "exit 1")
	v := c.Open(dir)
	for _, err := range []error{v.Set(t.Context(), "altro", "x"), v.Remove(t.Context(), "altro"), v.Keep(t.Context(), Backup, "x", true)} {
		if err != ErrReadOnly {
			t.Fatal(err)
		}
	}
	if names, err := v.List(t.Context()); err != nil || !slices.Equal(names, []string{"altro", "backup"}) {
		t.Fatal(names, err)
	}
	if names, err := New(dir).List(t.Context()); err != nil || len(names) != 0 {
		t.Fatal("scritto nel Portachiavi", names, err)
	}
}

func TestCommandOutput(t *testing.T) {
	for script, want := range map[string]string{
		`printf 'riga\n\n'`:                      "riga\n",
		`echo SEGRETO; echo SEGRETO >&2; exit 3`: "",
		`exit 0`:                                 "",
		`while :; do echo SEGRETO; done`:         "",
		`printf SEGRETO; head -c 3000 /dev/zero`: "",
		`sleep 30 & printf valore`:               "valore",
		`cat; printf senza-ingresso; exit 0`:     "senza-ingresso",
	} {
		dir, c := fake(t, script)
		got, err := c.Open(dir).Get(t.Context(), "altro")
		if got != want || (err == nil) != (want != "") || err != nil && (!errors.Is(err, ErrCommand) || strings.Contains(err.Error(), "SEGRETO")) {
			t.Errorf("%s: %q %v", script, got, err)
		}
	}
}

func TestCommandTimeout(t *testing.T) {
	dir, c := fake(t, "")
	pids := filepath.Join(dir, "pid")
	c.Get[1] = pids
	c.TimeoutSeconds = 3 // con la macchina carica la CLI può partire in ritardo
	if err := os.WriteFile(c.Get[0], []byte("#!/bin/sh\nsleep 60 &\necho $! > \"$1\"\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := c.Open(dir).Get(t.Context(), "altro")
	if !errors.Is(err, ErrCommand) || !strings.Contains(err.Error(), "entro 3 secondi") || time.Since(start) > 10*time.Second {
		t.Fatal(err, time.Since(start))
	}
	raw, err := os.ReadFile(pids)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for limit := time.Now().Add(3 * time.Second); !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("processo figlio superstite")
		}
	}
}
