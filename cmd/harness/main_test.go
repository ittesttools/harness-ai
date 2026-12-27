package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
	"harness/internal/orchestrator"
	"harness/internal/store"
)

func testCLI(t *testing.T) (string, func(int, string, ...string) string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HARNESS_DATA", dir)
	// Una regressione del consenso non deve mai avviare un motore reale.
	t.Setenv("PATH", dir)
	keyring.MockInit()
	t.Cleanup(keyring.MockRestore)
	return dir, func(want int, input string, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		c := cli{in: strings.NewReader(input), out: &out, diag: &diag}
		code := c.execute(t.Context(), args)
		if code != want {
			t.Fatalf("codice %d, atteso %d, comando %s, diagnostica %s", code, want, args[0], diag.String())
		}
		if code == 0 {
			return out.String()
		}
		if out.Len() != 0 || diag.Len() == 0 {
			t.Fatal("canali di uscita")
		}
		return diag.String()
	}
}

func TestCommands(t *testing.T) {
	dir, call := testCLI(t)
	var p store.Project
	if err := json.Unmarshal([]byte(call(0, "", "projects", "add", "P", "--cloud", "deny", "--default-engine", "mock")), &p); err != nil {
		t.Fatal(err)
	}
	if p.ID == "" || p.Cloud != "deny" {
		t.Fatal(p)
	}
	call(0, "", "projects", "set", p.ID, "--name", "P2")
	var f store.File
	if err := json.Unmarshal([]byte(call(0, "allegato", "files", "add", "-", "--name", "x", "--project", p.ID)), &f); err != nil {
		t.Fatal(err)
	}
	if got := call(0, "", "files", "get", f.ID, "--version", "1"); got != "allegato" {
		t.Fatal(got)
	}
	var result orchestrator.Result
	raw := call(0, "", "run", "richiesta", "--project", p.ID, "--json", "--file", f.ID)
	if err := json.Unmarshal([]byte(raw), &result); err != nil || !strings.Contains(result.Text, "allegato") {
		t.Fatal(err, raw)
	}
	id := result.Envelopes[0].Identity.ExchangeID
	call(0, "", "files", "provenance", result.Envelopes[0].Data.Outputs[0].FileID)
	call(0, "", "rerun", id, "--purpose", "analyze", "--type", "code", "--engine", "mock")
	call(0, "", "promote", id)
	call(0, "", "show", id)
	if !strings.Contains(call(0, "", "search", "richiesta", "--project", p.ID), id) {
		t.Fatal(id)
	}
	call(0, "", "transactions")
	call(0, "", "revisions")
	call(0, "", "usage", "--days", "1")
	call(0, "", "restore", "0")
	if got := call(0, "--opzioni\n$HOME\n", "run", "--engine", "mock"); got != "Mock: --opzioni\n$HOME\n\n" {
		t.Fatal(got)
	}
	if got := call(0, "", "run", "--engine", "mock", "--", "--opzioni"); got != "Mock: --opzioni\n" {
		t.Fatal(got)
	}
	file := filepath.Join(dir, "pipeline.json")
	if err := os.WriteFile(file, []byte(`{"steps":[{"prompt":"prima","engine":"mock"},{"prompt":"dopo","engine":"mock"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	call(0, "", "pipeline", "run", file, "--json")
	call(0, "", "pipeline", "save", "Due passi", file)
	if got := call(0, "", "pipeline"); !strings.Contains(got, `"name":"Due passi"`) {
		t.Fatal(got)
	}
	if got := call(0, "", "pipeline", "run", "due passi", "coda", "di", "prova"); !strings.Contains(got, "coda di prova") {
		t.Fatal(got)
	}
	call(0, "da stdin", "pipeline", "run", "due passi", "-", "--json")
	call(0, "", "pipeline", "run", file, "testo")
	call(1, "", "pipeline", "run", file, "--project", "assente")
	if err := os.WriteFile(file, []byte(`{"memory_level":"operation","steps":[{"prompt":"{testo}","engine":"mock"},{"prompt":"b","engine":"mock"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	call(1, "", "pipeline", "run", file)
	call(1, "", "pipeline", "save", "altra", file)
	var closed store.Project
	if err := json.Unmarshal([]byte(call(0, "", "projects", "add", "Chiuso", "--cloud", "deny")), &closed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"steps":[{"prompt":"a","engine":"mock"},{"prompt":"b","engine":"claude"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	call(3, "", "pipeline", "run", file, "--project", closed.ID, "--allow-cloud")
	call(0, "", "pipeline", "rm", "due passi")
	call(1, "", "pipeline", "run", "due passi")
	if !strings.Contains(call(3, "", "run", "x", "--engine", "claude"), "--allow-cloud") {
		t.Fatal("manca il consenso")
	}
	call(3, "", "run", "x", "--engine", "claude", "--project", p.ID, "--allow-cloud")
	call(4, "", "run", "x", "--engine", "inesistente")
	call(2, "", "run", "x", "--flag-ignoto")
	call(2, "", "run", "x", "--purpose", "errato")
	call(1, "", "show", "assente")
}

func TestImageFile(t *testing.T) {
	_, call := testCLI(t)
	const png = "\x89PNG\r\n\x1a\n\x00"
	add := func(want int, data string) (f store.File) {
		if out := call(want, data, "files", "add", "-", "--name", "foto"); want == 0 && json.Unmarshal([]byte(out), &f) != nil {
			t.Fatal(out)
		}
		return f
	}
	// Sopra il limite dei testi, sotto quello delle immagini.
	f := add(0, png+strings.Repeat("\x00", orchestrator.MaxInput))
	if f.MediaType != "image/png" {
		t.Fatal(f)
	}
	add(2, strings.Repeat("a", orchestrator.MaxInput+1))
	if got := call(2, "", "run", "guarda", "--engine", "mock", "--file", f.ID); !strings.Contains(got, "mock non accetta immagini") {
		t.Fatal(got)
	}
}

func TestNoLeaks(t *testing.T) {
	dir, call := testCLI(t)
	const value = "SENTINEL-M2-607321"
	t.Setenv("OPENAI_API_KEY", value)
	if got := call(0, value+"\n", "secrets", "set", "demo"); got != "" {
		t.Fatal("eco")
	}
	var logs strings.Builder
	logs.WriteString(call(0, "", "secrets", "list"))
	logs.WriteString(call(2, "", "secrets", "set", "demo", value))
	path := filepath.Join(t.TempDir(), "finto")
	cfg, _ := json.Marshal(map[string]any{"engines": map[string]any{"codex": map[string]string{"path": path}}})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{"echo '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}'\necho '{\"type\":\"turn.completed\"}'", "exit 1"} {
		script := fmt.Sprintf("#!/bin/sh\ntest -z \"$OPENAI_API_KEY\" || exit 1\necho '%s' >&2\n%s\n", value, body)
		if err := os.WriteFile(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		logs.WriteString(call(i, "", "run", "test", "--engine", "codex", "--allow-cloud", "--json"))
	}
	for _, cmd := range []string{"transactions", "usage", "search"} {
		logs.WriteString(call(0, "", cmd))
	}
	if !strings.Contains(logs.String(), "demo") || strings.Contains(logs.String(), value) {
		t.Fatal("segreto nei log")
	}
	call(0, "", "secrets", "rm", "demo")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(value)) {
			t.Fatal("segreto su disco", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInterrupt(t *testing.T) {
	if os.Getenv("HARNESS_TEST_INTERRUPT") == "1" {
		os.Args = []string{"harness", "run", "prompt", "--engine", "codex", "--allow-cloud"}
		main()
		return
	}
	for _, test := range []struct {
		name  string
		send  os.Signal
		cause string
	}{
		{"SIGINT", os.Interrupt, "cancelled"},
		{"SIGHUP", syscall.SIGHUP, "cancelled"},
		{"stdout chiuso", nil, "cancelled"},
		{"SIGKILL", os.Kill, "processo interrotto"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.send == syscall.SIGHUP && signal.Ignored(syscall.SIGHUP) {
				t.Skip("SIGHUP ignorato dal processo che esegue i test")
			}
			t.Parallel()
			interrupt(t, test.send, test.cause)
		})
	}
}

// interrupt ferma harness durante la generazione. Con send nullo chiude stdout.
func interrupt(t *testing.T, send os.Signal, cause string) {
	// Il motore sta fuori dalla cartella dati, che la gabbia gli vieta.
	dir, bin := t.TempDir(), t.TempDir()
	path, ready := filepath.Join(bin, "finto"), filepath.Join(bin, "avvio")
	mark, text := "echo $$ > '"+ready+"'\n", `echo '{"type":"item.completed","item":{"type":"agent_message","text":"parziale"}}'`+"\n"
	// Scrivere a un harness già morto ucciderebbe il motore: il segnale viene dopo
	// il testo, salvo quando è proprio il testo a fermare harness.
	body := "#!/bin/sh\n" + text + mark + "sleep 25\n"
	if send == nil {
		body = "#!/bin/sh\n" + mark + text + "sleep 25\n"
	}
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"engines": map[string]any{"codex": map[string]any{"path": path, "limits": map[string]int{"daily_calls": 1}}}})
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var diag bytes.Buffer
	command := func() *exec.Cmd {
		diag.Reset()
		cmd := exec.CommandContext(ctx, program, "-test.run=^TestInterrupt$")
		cmd.Env = append(os.Environ(), "HARNESS_DATA="+dir, "HARNESS_TEST_INTERRUPT=1")
		cmd.Stderr = &diag
		return cmd
	}
	cmd := command()
	if send == nil {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
		defer w.Close()
		cmd.Stdout = w
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var pid int
	for range 1000 {
		data, _ := os.ReadFile(ready)
		if pid, _ = strconv.Atoi(strings.TrimSpace(string(data))); pid > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid <= 0 {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatal("manca il segnale di avvio", diag.String())
	}
	// Con SIGKILL il motore sopravvive: lo chiude il test.
	defer syscall.Kill(-pid, syscall.SIGKILL)
	if send != nil {
		if err = cmd.Process.Signal(send); err != nil {
			t.Fatal(err)
		}
	}
	if err = cmd.Wait(); err == nil || send != os.Kill && (cmd.ProcessState.ExitCode() != 1 || !strings.Contains(diag.String(), cause)) {
		t.Fatal(cmd.ProcessState, diag.String())
	}
	if alive := syscall.Kill(-pid, 0) == nil; alive != (send == os.Kill) {
		t.Fatal("motore ancora vivo", alive)
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	txs, err := s.Transactions()
	if err != nil || len(txs) != 1 || txs[0].Status != "rolled_back" || !strings.HasPrefix(txs[0].Error, cause) {
		t.Fatal(txs, err)
	}
	if rev, err := s.Revision(); err != nil || rev != 0 {
		t.Fatal(rev, err)
	}
	u, err := s.Usage(1)
	if err != nil || u.Totals.Calls != 1 || u.Totals.Errors != 1 || u.Totals.Estimated != 1 || u.Totals.InputTokens == 0 {
		t.Fatal(u, err)
	}
	if send == os.Kill && u.Totals.OutputTokens != 4096 {
		t.Fatal("manca la stima prudente", u)
	}
	// La chiamata interrotta conta per il tetto giornaliero.
	if cmd = command(); cmd.Run() == nil || cmd.ProcessState.ExitCode() != 3 || !strings.Contains(diag.String(), "tetto") {
		t.Fatal(cmd.ProcessState, diag.String())
	}
}

// Un ripiego non lascia una riga vuota al posto del motore che non è partito.
func TestFallbackOutput(t *testing.T) {
	_, call := testCLI(t)
	var p store.Project
	if err := json.Unmarshal([]byte(call(0, "", "projects", "add", "P", "--cloud", "allow", "--fallback-engine", "mock")), &p); err != nil {
		t.Fatal(err)
	}
	// Una modifica parziale non tocca gli altri campi.
	if err := json.Unmarshal([]byte(call(0, "", "projects", "set", p.ID, "--name", "Q")), &p); err != nil || p.Name != "Q" || p.Cloud != "allow" || p.FallbackEngine != "mock" {
		t.Fatal(p, err)
	}
	call(2, "", "projects", "set", p.ID, "--name", " ")
	call(2, "", "projects", "set", p.ID, "--cloud", "forse")
	call(2, "", "projects", "set", p.ID, "--fallback-engine", "inesistente")
	call(1, "", "projects", "set", "pr_assente", "--name", "Q")
	if got := call(0, "", "run", "x", "--engine", "claude", "--project", p.ID); got != "Mock: x\n" {
		t.Fatalf("%q", got)
	}
}

func TestChainRejectsConsent(t *testing.T) {
	for _, name := range []string{"allow_cloud", "cloud_engine", "cloud_engines", "ALLOW_cloud"} {
		field := `"` + name + `":null,`
		for _, body := range []string{`{` + field + `"steps":[]}`, `{"steps":[{` + field + `"prompt":"test"}]}`} {
			path := filepath.Join(t.TempDir(), "catena.json")
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if err := readJSON(path, new(orchestrator.Pipeline)); err == nil || !strings.Contains(err.Error(), "--allow-cloud") {
				t.Fatal(body, err)
			}
		}
	}
}
