package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"harness/internal/backup"
	"harness/internal/registry"
	"harness/internal/secrets"
	"harness/internal/store"
)

// startTestServer usa una porta libera di 127.0.0.1 e restituisce l'arresto.
func startTestServer(t *testing.T, dir string) (port int, stop func() error) {
	t.Helper()
	// Nessuna notifica vera durante i test.
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"notifications":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := registry.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := serverLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip("rete locale non disponibile:", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	c := cli{in: strings.NewReader(""), out: io.Discard, diag: io.Discard, store: s, catalog: cat}
	go func() {
		err := c.serveOn(ctx, ln, lock)
		lock.Close()
		s.Close()
		done <- err
	}()
	var once bool
	var result error
	stop = func() error {
		if !once {
			once = true
			cancel()
			select {
			case result = <-done:
			case <-time.After(stopWithin + 5*time.Second):
				t.Error("il server non si ferma")
			}
		}
		return result
	}
	t.Cleanup(func() { stop() })
	for range 200 {
		if port = runningPort(dir); port != 0 {
			return port, stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("il server non parte")
	return 0, nil
}

func TestServe(t *testing.T) {
	dir, call := testCLI(t)
	_, stop := startTestServer(t, dir)
	if got := call(1, "", "serve", "--port", "65000"); !strings.Contains(got, "già attivo") {
		t.Fatal(got)
	}
	info, err := os.Stat(filepath.Join(dir, "token"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}

	var opened string
	previous := openURL
	openURL = func(_ context.Context, address string) error { opened = address; return nil }
	t.Cleanup(func() { openURL = previous })
	call(0, "", "open")
	raw, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimSpace(string(raw))
	// L'indirizzo porta un codice che vale una volta sola, mai il token.
	enter := func() []int {
		t.Helper()
		base, one, ok := strings.Cut(opened, "/#token=")
		if !ok || !strings.HasPrefix(base, "http://127.0.0.1:") || one == "" || strings.Contains(opened, token) {
			t.Fatal(opened)
		}
		var got []int
		for range 2 {
			req, _ := http.NewRequest("POST", base+"/api/v1/session", nil)
			req.Header.Set("Authorization", "Bearer "+one)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			got = append(got, res.StatusCode)
		}
		http.DefaultClient.CloseIdleConnections()
		return got
	}
	if got := enter(); got[0] != 200 || got[1] != 401 {
		t.Fatal(got)
	}
	if err = stop(); err != nil {
		t.Fatal(err)
	}
	if runningPort(dir) != 0 {
		t.Fatal("lock ancora preso")
	}
	// A server fermo open lo avvia prima di chiedere il codice.
	asked := 0
	old := startServer
	startServer = func(_ context.Context, _ string, port int) (int, error) {
		asked = port
		active, _ := startTestServer(t, dir)
		return active, nil
	}
	t.Cleanup(func() { startServer = old })
	call(0, "", "open", "--port", "7799")
	if got := enter(); asked != 7799 || got[0] != 200 || got[1] != 401 {
		t.Fatal(asked, got)
	}
	call(2, "", "serve", "--port", "70000")
}

func TestMainToken(t *testing.T) {
	dir := t.TempDir()
	first, err := mainToken(dir)
	if err != nil || len(first) < 40 {
		t.Fatal(first, err)
	}
	path := filepath.Join(dir, "token")
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	second, err := mainToken(dir)
	info, _ := os.Stat(path)
	if err != nil || second != first || info.Mode().Perm() != 0600 {
		t.Fatal(second, err, info.Mode())
	}
	// Un collegamento non dà il contenuto né cambia i permessi del bersaglio.
	target := filepath.Join(t.TempDir(), "altro")
	os.WriteFile(target, []byte(strings.Repeat("segreto-altrui-", 4)), 0644)
	os.Remove(path)
	if err = os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	got, err := mainToken(dir)
	if info, _ = os.Stat(target); err == nil || got != "" || info.Mode().Perm() != 0644 {
		t.Fatal("collegamento seguito", err, info.Mode())
	}
	os.Remove(path)
	if err = syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = mainToken(dir); err == nil {
		t.Fatal("accettata una coda al posto del file")
	}
	os.Remove(path)
	if os.Geteuid() != 0 {
		if _, err = readToken("/private/etc/hosts"); err == nil || !strings.Contains(err.Error(), "questo utente") {
			t.Fatal("accettato il file di un altro utente", err)
		}
	}
	os.WriteFile(path, []byte("\n"), 0600)
	if _, err = mainToken(dir); err == nil {
		t.Fatal("accettato un token vuoto")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".token-*")); len(left) != 0 {
		t.Fatal(left)
	}
}

func TestTokensCommand(t *testing.T) {
	_, call := testCLI(t)
	var made struct {
		store.Token
		Value string `json:"token"`
	}
	if err := json.Unmarshal([]byte(call(0, "", "tokens", "add", "Editor", "--scope", "read,run", "--interface", "ide", "--days", "3")), &made); err != nil {
		t.Fatal(err)
	}
	if made.Value == "" || made.Interface != "ide" || len(made.Scopes) != 2 || made.ExpiresAt == "" {
		t.Fatal(made)
	}
	if got := call(0, "", "tokens"); !strings.Contains(got, made.ID) || strings.Contains(got, made.Value) {
		t.Fatal(got)
	}
	call(0, "", "tokens", "revoke", made.ID)
	call(1, "", "tokens", "revoke", made.ID)
	call(1, "", "tokens", "add", "X", "--scope", "tutto")
	call(1, "", "tokens", "add", "X")
	call(2, "", "tokens", "altro")
}

func TestJobsAndCuratorCommands(t *testing.T) {
	_, call := testCLI(t)
	if got := call(0, "", "jobs"); got != "[]\n" {
		t.Fatal(got)
	}
	call(2, "", "jobs", "cancel", "x")
	call(2, "", "jobs", "altro")
	if got := call(0, "", "curator"); got != "[]\n" {
		t.Fatal(got)
	}
	call(2, "", "curator", "discard")
	call(1, "", "curator", "discard", "ex_ignoto", "--yes")
	// Senza terminale la password del backup non si mostra.
	if got := call(1, "", "backup", "export-key"); !strings.Contains(got, "terminale") {
		t.Fatal(got)
	}
}

// Con copie già presenti un Portachiavi muto non deve produrre una chiave nuova.
func TestBackupPassword(t *testing.T) {
	dir, _ := testCLI(t)
	v := vault{keys: secrets.New(dir)}
	v.Repo = filepath.Join(dir, "repo")
	os.MkdirAll(v.Repo, 0700)
	os.WriteFile(filepath.Join(v.Repo, "config"), []byte("x"), 0600)
	if _, err := v.password(t.Context()); err == nil {
		t.Fatal("password nuova per un repository esistente")
	}
	os.Remove(filepath.Join(v.Repo, "config"))
	first, err := v.password(t.Context())
	if err != nil || len(first) < 40 {
		t.Fatal(first, err)
	}
	if again, err := v.password(t.Context()); err != nil || again != first {
		t.Fatal(again, err)
	}
	if list, err := v.List(t.Context()); err != nil || list == nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}

// Giro completo con restic vero e Portachiavi finto.
func TestBackupCommand(t *testing.T) {
	restic, err := filepath.Abs("../../.toolchain/tools/restic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(restic); err != nil {
		t.Skip("restic assente")
	}
	dir, call := testCLI(t)
	raw, _ := json.Marshal(map[string]any{"backup": map[string]string{"restic": restic, "repo": filepath.Join(t.TempDir(), "copie")}})
	if err = os.WriteFile(filepath.Join(dir, "config.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if got := call(0, "", "backup", "list"); got != "[]\n" {
		t.Fatal(got)
	}
	call(0, "contenuto", "files", "add", "-", "--name", "x")
	var made backup.Item
	if err = json.Unmarshal([]byte(call(0, "", "backup", "create")), &made); err != nil || made.ID == "" {
		t.Fatal(made, err)
	}
	call(0, "", "backup", "verify", made.ID)
	if got := call(0, "", "backup", "list"); !strings.Contains(got, `"verify_ok":true`) {
		t.Fatal(got)
	}
	call(1, "", "backup", "verify", "zz")

	// La copia ricomposta continua a usare lo stesso repository, anche dove il
	// Portachiavi non conosce ancora la password.
	key, err := secrets.New(dir).Get(t.Context(), backupKey)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "nuova")
	call(0, "", "backup", "restore", made.ID, dest)
	t.Setenv("HARNESS_DATA", dest)
	if got := call(0, "", "backup", "list"); !strings.Contains(got, made.ID) {
		t.Fatal(got)
	}
	if err = secrets.New(dest).Remove(t.Context(), backupKey); err != nil {
		t.Fatal(err)
	}
	call(1, "", "backup", "list")
	call(1, "sbagliata\n", "backup", "import-key")
	call(1, "", "backup", "list")
	call(0, key+"\n", "backup", "import-key")
	if err = secrets.New(dest).Set(t.Context(), backupKey, "altra"); err != nil {
		t.Fatal(err)
	}
	if err = (vault{keys: secrets.New(dir)}).copyKey(t.Context(), dest); err == nil {
		t.Fatal("sostituzione della chiave ammessa senza conferma")
	}
	if diag := call(1, key+"\n", "backup", "import-key"); !strings.Contains(diag, "--replace") {
		t.Fatal(diag)
	}
	if got, err := secrets.New(dest).Get(t.Context(), backupKey); err != nil || got != "altra" {
		t.Fatal("chiave sovrascritta", err)
	}
	call(0, key+"\n", "backup", "import-key", "--replace")
	call(0, "", "backup", "create")
}

func TestLaunchAgent(t *testing.T) {
	out, err := launchAgent("/Uno & due/harness", "/dati/<x>", "/usr/bin", 7788)
	if err != nil || !strings.Contains(out, "/Uno &amp; due/harness") || !strings.Contains(out, "/dati/&lt;x&gt;") {
		t.Fatal(out, err)
	}
	dec := xml.NewDecoder(strings.NewReader(out))
	for {
		if _, err = dec.Token(); errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestRenderService(t *testing.T) {
	for command, c := range map[string]struct {
		value any
		want  string
	}{
		"jobs":    {[]store.Job{{ID: "jb_1", Status: "failed", Title: "a\nb", Engine: "qwen"}}, "Fallito"},
		"curator": {[]store.Candidate{{ID: "ex_1", Level: "project", Deletable: true}}, "sì"},
		"tokens":  {[]store.Token{{ID: "tk_1", Name: "N", Scopes: []string{"read"}, RevokedAt: "x"}}, "revocato"},
		"backup":  {[]map[string]any{{"id": "ab", "created_at": "2026-01-01T00:00:00Z"}}, "mai provato"},
	} {
		var b bytes.Buffer
		if err := renderTable(&b, command, c.value); err != nil || !strings.Contains(b.String(), c.want) || strings.Count(b.String(), "\n") != 2 {
			t.Errorf("%s: %v %s", command, err, b.String())
		}
		b.Reset()
		if err := renderTable(&b, command, []any{}); err != nil || !strings.HasPrefix(b.String(), "N") {
			t.Errorf("%s vuoto: %v %s", command, err, b.String())
		}
	}
}

// A server fermo l'annullamento di un lavoro interrotto si conserva.
func TestCancelJobWithoutServer(t *testing.T) {
	dir, call := testCLI(t)
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j, err := s.AddJob(store.Job{Project: store.DefaultProject, Lane: "local", Request: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.NextJob(t.Context(), "local"); err != nil {
		t.Fatal(err)
	}
	if got := call(0, "", "jobs", "cancel", j.ID); !strings.Contains(got, `"cancel_requested":true`) {
		t.Fatal(got)
	}
	if err = s.RecoverJobs(); err != nil {
		t.Fatal(err)
	}
	if j, err = s.Job(j.ID); err != nil || j.Status != store.JobCancelled {
		t.Fatal(j, err)
	}
}

// La chiave dei backup non si elenca, non si sostituisce e non si cancella.
func TestBackupKeyReserved(t *testing.T) {
	dir, call := testCLI(t)
	v := vault{keys: secrets.New(dir)}
	key, err := v.password(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	call(0, "x\n", "secrets", "set", "altro")
	if got := call(0, "", "secrets", "list"); got != "[\"altro\"]\n" {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"rm", "backup-password"}, {"set", "backup-password"}, {"rm", "Backup-Password"}} {
		if got := call(1, "x\n", append([]string{"secrets"}, args...)...); !strings.Contains(got, "backup export-key") {
			t.Fatal(got)
		}
	}
	if again, err := v.password(t.Context()); err != nil || again != key {
		t.Fatal("chiave cambiata", err)
	}
}

// Anche dal terminale chi riprova dà il suo consenso.
func TestRetryJobCommand(t *testing.T) {
	dir, call := testCLI(t)
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j, err := s.AddJob(store.Job{Project: store.DefaultProject, Lane: "cloud", Engine: "claude",
		Request: []byte(`{"request":{"prompt":"x","engine":"claude","allow_cloud":true},"interface":"ide","actor":"altri"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	if got := call(3, "", "jobs", "retry", j.ID); !strings.Contains(got, "--allow-cloud") {
		t.Fatal(got)
	}
	call(0, "", "jobs", "retry", j.ID, "--allow-cloud")
	if j, err = s.Job(j.ID); err != nil || j.Status != store.JobQueued {
		t.Fatal(j, err)
	}
	for _, want := range []string{`"interface":"cli"`, `"actor":"utente"`, `"cloud_engine":"claude"`, `"allow_cloud":false`} {
		if !strings.Contains(string(j.Request), want) {
			t.Fatal(string(j.Request))
		}
	}
	call(1, "", "jobs", "retry", j.ID)
}
