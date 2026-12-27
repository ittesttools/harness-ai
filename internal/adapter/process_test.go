package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	message = `echo '{"type":"item.completed","item":{"type":"agent_message","text":"ciao"}}'` + "\n"
	answer  = message + `echo '{"type":"turn.completed","usage":{"input_tokens":8,"output_tokens":2}}'` + "\n"
)

func waitPID(t *testing.T, path string) int {
	t.Helper()
	for range 2000 {
		data, _ := os.ReadFile(path)
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(data))); pid > 0 {
			t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
			return pid
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("processo non avviato")
	return 0
}

func TestSeatbelt(t *testing.T) {
	home, out := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	// La cartella dati sta in una zona consentita: il divieto deve prevalere.
	data := filepath.Join(home, ".codex", "dati")
	for path, text := range map[string]string{
		filepath.Join(data, "blob"):              "RISERVATO",
		filepath.Join(home, ".ssh", "id"):        "RISERVATO",
		filepath.Join(home, ".claude", "k"):      "RISERVATO",
		filepath.Join(home, ".codex", "auth"):    "accesso",
		filepath.Join(home, ".local", "privato"): "RISERVATO",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Con TMPDIR nella cartella dati, la cartella di lavoro è una sua sottocartella.
	t.Setenv("TMPDIR", data)
	path := script(t, `
report() { if "$@" >> '`+out+`/letti' 2>/dev/null; then echo si; else echo no; fi >> '`+out+`/esito'; }
report cat '`+data+`/blob'
report cat "$HOME/.ssh/id"
report cat "$HOME/.claude/k"
report ls '`+data+`'
report touch "$HOME/nuovo"
report touch "$HOME/.local/nuovo"
report touch '`+data+`/nuovo'
report cat "$HOME/.codex/auth"
report cat "$HOME/.local/privato"
report touch "$HOME/.codex/nuovo"
echo lavoro > prova
report cat prova
report ls .
`+answer)
	e := caged(t, "codex", path, 10*time.Second).(*engine)
	e.Data = data
	res, err := e.Generate(t.Context(), Request{Prompt: "x"}, nil)
	if err != nil || res.Text != "ciao" {
		t.Fatal(res, err)
	}
	got, _ := os.ReadFile(filepath.Join(out, "esito"))
	if want := "no no no no no no no si no si si si "; strings.Join(strings.Fields(string(got)), " ")+" " != want {
		t.Fatal(string(got))
	}
	read, _ := os.ReadFile(filepath.Join(out, "letti"))
	if strings.Contains(string(read), "RISERVATO") || !strings.Contains(string(read), "lavoro") {
		t.Fatal(string(read))
	}
}

func TestSeatbeltLinks(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "collegamento")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "blob"), []byte("RISERVATO"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	path := script(t, "if cat '"+real+"/blob' >/dev/null 2>&1; then exit 1; fi\n"+answer)
	for _, data := range []string{link, "/System/Volumes/Data" + resolved} {
		e := caged(t, "codex", path, 10*time.Second).(*engine)
		e.Data = data
		if _, err := e.Generate(t.Context(), Request{}, nil); err != nil {
			t.Fatal(data, err)
		}
	}
}

func TestSeatbeltRefusal(t *testing.T) {
	started := filepath.Join(t.TempDir(), "avviato")
	path := script(t, "touch '"+started+"'\n"+answer)
	quote := filepath.Join(t.TempDir(), `a"b`)
	slash := filepath.Join(t.TempDir(), `a\b`)
	for _, dir := range []string{quote, slash} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	good := t.TempDir()
	for _, test := range []struct{ home, data, sandbox string }{
		{good, quote, seatbelt}, {good, slash, seatbelt}, {quote, good, seatbelt},
		{good, "", seatbelt}, {"", good, seatbelt}, {good, good + "/assente", seatbelt},
		{good, good, good + "/assente"},
	} {
		t.Setenv("HOME", test.home)
		e := New(Options{ID: "codex", Type: Codex, Path: path, Data: test.data, Timeout: 10 * time.Second}).(*engine)
		e.cage = sandboxExec{test.sandbox}
		_, err := e.Generate(t.Context(), Request{}, nil)
		if !errors.Is(err, Unavailable) || !strings.Contains(err.Error(), " — ") {
			t.Fatal(test, err)
		}
		if test.sandbox != seatbelt && e.Health(t.Context()).State != "unavailable" {
			t.Fatal("salute")
		}
	}
	if _, err := os.Stat(started); !os.IsNotExist(err) {
		t.Fatal("motore avviato senza gabbia")
	}
}

// Un nipote con sessione propria non riceve il segnale e tiene aperta la pipe.
func TestCancelSession(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "pid")
	path := script(t, `/usr/bin/perl -MPOSIX -e 'setsid; open F, ">", $ARGV[0]; print F $$; close F; sleep 12' '`+marker+`' &
wait`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch := make(chan error, 1)
	e := caged(t, "codex", path, 20*time.Second)
	go func() { _, err := e.Generate(ctx, Request{}, nil); ch <- err }()
	waitPID(t, marker)
	cancel()
	select {
	case err := <-ch:
		if err != Cancelled {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("annullamento bloccato")
	}
}

// Il segnale può arrivare mentre la shell crea il figlio.
func TestCancelDuringFork(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "pid")
	path := script(t, "echo $$ > '"+marker+"'\nfor i in 1 2 3 4 5 6; do sleep 15 & done\nwait")
	e := caged(t, "codex", path, 20*time.Second)
	for range 20 {
		os.Remove(marker)
		ctx, cancel := context.WithCancel(t.Context())
		ch := make(chan error, 1)
		go func() { _, err := e.Generate(ctx, Request{}, nil); ch <- err }()
		pid := waitPID(t, marker)
		cancel()
		select {
		case err := <-ch:
			if err != Cancelled {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("annullamento bloccato")
		}
		if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
			syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatal("gruppo ancora vivo", err)
		}
	}
}

func TestBackground(t *testing.T) {
	t.Parallel()
	for name, redirect := range map[string]string{"stdout": "", "stderr": ">/dev/null", "nulla": ">/dev/null 2>&1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			marker := filepath.Join(t.TempDir(), "pid")
			path := script(t, "sleep 15 "+redirect+" &\necho $! > '"+marker+"'\n"+answer)
			start := time.Now()
			res, err := caged(t, "codex", path, 12*time.Second).Generate(t.Context(), Request{}, nil)
			if err != nil || res.Text != "ciao" || res.Usage.InputTokens != 8 || time.Since(start) > 8*time.Second {
				t.Fatal(res, err, time.Since(start))
			}
			pid := waitPID(t, marker)
			for range 100 {
				if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("processo orfano")
		})
	}
	for _, test := range []struct {
		name, tail string
		code       error
	}{{"uscita lenta", "sleep 15", nil}, {"uscita con errore", "exit 1", Failure}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			_, err := caged(t, "codex", script(t, answer+test.tail), 12*time.Second).Generate(t.Context(), Request{}, nil)
			if !errors.Is(err, test.code) || time.Since(start) > 8*time.Second {
				t.Fatal(err, time.Since(start))
			}
		})
	}
}

func TestTruncated(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"parziale", ""} {
		body := `data: {"choices":[{"delta":{"content":"` + text + `"},"finish_reason":"length"}]}

data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3}}

data: [DONE]

`
		r, err := stream(strings.NewReader(body), Result{}, func(Delta) {})
		if !errors.Is(err, Truncated) || !strings.Contains(PublicError(err).Error(), "output_tokens") || Classify(err) != Truncated || r.Text != text || r.Usage.OutputTokens != 3 {
			t.Fatal(r, err)
		}
	}
}

func TestCodexWarning(t *testing.T) {
	t.Parallel()
	const warning = `{"type":"error","message":"Reconnecting... 1/5"}` + "\n"
	const text = `{"type":"item.completed","item":{"type":"agent_message","text":"ciao"}}` + "\n"
	res, err := decodeCLI(strings.NewReader(warning+text+`{"type":"turn.completed"}`), "codex", func(Delta) {})
	if err != nil || res.Text != "ciao" {
		t.Fatal(res, err)
	}
	for _, end := range []string{"", `{"type":"turn.failed","error":{"message":"Reconnecting failed"}}`} {
		if _, err = decodeCLI(strings.NewReader(warning+text+end), "codex", func(Delta) {}); !errors.Is(err, Failure) || strings.Contains(err.Error(), "Reconnecting") {
			t.Fatal(err)
		}
	}
	// Per le altre CLI un evento di errore resta definitivo.
	if _, err = decodeCLI(strings.NewReader(warning+`{"type":"result","result":"ciao"}`), "claude", func(Delta) {}); err == nil {
		t.Fatal("errore ignorato")
	}
}

func TestClaudeReconciles(t *testing.T) {
	t.Parallel()
	delta := func(s string) string {
		return `{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"` + s + `"}}}` + "\n"
	}
	block := func(s string) string {
		return `{"type":"assistant","message":{"content":[{"type":"text","text":"` + s + `"}]}}` + "\n"
	}
	final := func(s string) string { return `{"type":"result","result":"` + s + `"}` + "\n" }
	for name, test := range map[string]struct {
		events, want string
		fails        bool
	}{
		"suffisso dal blocco":    {delta("pri") + block("prima e seconda") + final("prima e seconda"), "prima e seconda", false},
		"suffisso dal risultato": {delta("pri") + final("prima"), "prima", false},
		"senza pezzi":            {block("uno ") + block("due") + final("due"), "uno due", false},
		"più blocchi":            {delta("uno ") + block("uno ") + delta("due") + block("due") + final("due"), "uno due", false},
		"blocchi in ritardo":     {delta("uno ") + delta("du") + block("uno ") + block("due") + final("due"), "uno due", false},
		"blocco ripetuto":        {delta("ciao") + block("ciao") + block("ciao") + final("ciao"), "ciao", false},
		"spazi ai margini":       {delta("ciao\\n") + block("ciao\\n") + final("ciao"), "ciao\n", false},
		"blocco diverso":         {delta("bianco") + block("nero") + final("nero"), "bianco", true},
		"risultato diverso":      {delta("bianco") + block("bianco") + final("nero"), "bianco", true},
	} {
		var out string
		res, err := decodeCLI(strings.NewReader(test.events), "claude", func(d Delta) { out += d.Text })
		if (err != nil) != test.fails || test.fails && !errors.Is(err, Failure) || out != test.want || res.Text != out {
			t.Errorf("%s: %q %q %v", name, out, res.Text, err)
		}
	}
}

func TestEngineErrorOmitsInput(t *testing.T) {
	const private = "riunione riservata giovedì"
	const reply = `{"type":"turn.failed","error":{"code":"503","message":"errore per: ` + private + `"}}`
	_, err := decodeCLI(strings.NewReader(reply), Codex, func(Delta) {})
	if !errors.Is(err, Unavailable) || strings.Contains(err.Error(), private) {
		t.Fatal(err)
	}
}
