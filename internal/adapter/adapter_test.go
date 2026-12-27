package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "finto con spazi")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// caged usa la gabbia vera. Un processo già isolato non può crearne un'altra.
func caged(t *testing.T, id, path string, timeout time.Duration) Engine {
	t.Helper()
	if out, err := exec.Command(seatbelt, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput(); err != nil {
		t.Skipf("sandbox-exec non utilizzabile qui: %s", out)
	}
	kind := id
	if id == "gemini" {
		kind = Antigravity
	}
	return New(Options{ID: id, Type: kind, Path: path, Data: t.TempDir(), Timeout: timeout})
}
func TestCLI(t *testing.T) {
	t.Setenv("HARNESS_TEST_SECRET", "non-esporre")
	for _, test := range []struct {
		id, events string
		tokens     int64
		required   []string
	}{
		{"codex", `{"type":"item.completed","item":{"type":"reasoning","text":"nascosto"}}
{"type":"item.completed","item":{"type":"agent_message","text":"ciao"}}
{"type":"turn.completed","usage":{"input_tokens":8,"output_tokens":2}}`, 8, []string{"exec", "--ephemeral", "--sandbox\nread-only", "--json", "-C", "--skip-git-repo-check"}},
		{"claude", `{"type":"stream_event","event":{"delta":{"type":"text_delta","text":"ciao"}}}
{"type":"assistant","message":{"content":[{"type":"text","text":"ciao"}]}}
{"type":"result","result":"ciao","usage":{"input_tokens":6,"cache_read_input_tokens":3,"output_tokens":2}}`, 9, []string{"--tools\n\n", "--strict-mcp-config", "--safe-mode", "--no-session-persistence", "--permission-mode\ndefault", "stream-json"}},
		{"gemini", `{"event":"step_update","step_update":{"step_type":"thinking","text_delta":"nascosto"}}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"ci"}}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"ao"}}
{"event":"result","result":{"status":"SUCCESS","response":"ciao","model":"gemini-2.5-pro","usage":{"input_tokens":11,"output_tokens":1,"thinking_tokens":1}}}`, 11, []string{"--print=", "--sandbox", "--output-format\nstream-json", "--input-format\nstream-json"}},
	} {
		t.Run(test.id, func(t *testing.T) {
			dir := t.TempDir()
			input := "--opzioni\n$(touch " + dir + "/iniettato) ' \" ; $HOME `env`\n🙂\n"
			path := script(t, fmt.Sprintf(`
test -z "$(ls -A)"
test -z "${HARNESS_TEST_SECRET-}"
printf '%%s\n' "$@" > '%s/args'
cat > '%s/stdin'
cat <<'EOF'
%s
EOF`, dir, dir, test.events))
			var out string
			res, err := caged(t, test.id, path, 10*time.Second).Generate(t.Context(), Request{Prompt: input}, func(d Delta) { out += d.Text })
			if err != nil || res.Text != "ciao" || out != "ciao" {
				t.Fatal(res, err, out)
			}
			if test.tokens == 0 && !res.Usage.Estimated || test.tokens != 0 && (res.Usage.Estimated || res.Usage.InputTokens != test.tokens || res.Usage.OutputTokens != 2) {
				t.Fatal(res.Usage)
			}
			raw, err := os.ReadFile(dir + "/stdin")
			if test.id == "gemini" {
				var event struct {
					Event   string
					Message struct{ Role, Content string }
				}
				if err != nil || json.Unmarshal(raw, &event) != nil || strings.Count(string(raw), "\n") != 1 || event.Event != "user" || event.Message.Role != "user" || event.Message.Content != input || res.Model != "gemini-2.5-pro" {
					t.Fatal(string(raw), err, res)
				}
			} else if err != nil || string(raw) != input {
				t.Fatal(err, string(raw))
			}
			args, err := os.ReadFile(dir + "/args")
			if err != nil || strings.Contains(string(args), "opzioni") || strings.Contains(string(args), "dangerously") || strings.Contains(string(args), "--bare") {
				t.Fatal(string(args), err)
			}
			for _, part := range test.required {
				if !strings.Contains(string(args), part) {
					t.Fatal(part, string(args))
				}
			}
			if _, err = os.Stat(dir + "/iniettato"); !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}
func TestCLIError(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		body string
		code Error
	}{
		{"echo 'SENTINEL quota exhausted' >&2; exit 1", Quota},
		{"echo 'SENTINEL not logged in' >&2; exit 1", Auth},
		{"echo 'SENTINEL' >&2; exit 1", Failure},
		{"echo 'SENTINEL connection refused' >&2; exit 1", Unavailable},
		{"echo '{\"type\":\"error\",\"message\":\"quota SENTINEL\"}'", Failure},
		{"echo '{\"type\":\"turn.failed\",\"error\":{\"message\":\"usage limit reached\"}}'", Quota},
		// L'avviso generico non copre la causa scritta su stderr.
		{"echo '{\"type\":\"error\",\"message\":\"Reconnecting... 5/5\"}'; echo 'not logged in' >&2; exit 1", Auth},
	} {
		_, err := caged(t, "codex", script(t, test.body), 10*time.Second).Generate(t.Context(), Request{}, nil)
		if !errors.Is(err, test.code) {
			t.Fatal(err, test)
		}
	}
	_, err := caged(t, "codex", script(t, "sleep 12"), 100*time.Millisecond).Generate(t.Context(), Request{}, nil)
	if err != Timeout {
		t.Fatal(err)
	}
}
func TestOutputLimit(t *testing.T) {
	t.Parallel()
	path := script(t, `printf '{"result":"'
dd if=/dev/zero bs=65536 count=512 2>/dev/null | tr '\000' x
printf '"}'`)
	got, err := caged(t, "gemini", path, 10*time.Second).Generate(t.Context(), Request{}, nil)
	if err != Failure || len(got.Text) > MaxOutput {
		t.Fatal(err, len(got.Text))
	}
}
func TestCancelGroup(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "pid")
	path := script(t, "sleep 30 &\necho $! > '"+marker+"'\nwait")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch := make(chan error, 1)
	go func() { _, err := caged(t, "codex", path, 6*time.Second).Generate(ctx, Request{}, nil); ch <- err }()
	pid := waitPID(t, marker)
	cancel()
	select {
	case err := <-ch:
		if err != Cancelled {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("annullamento bloccato")
	}
	for range 100 {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("nipote ancora vivo")
}

const sse = ": ping\r\n\r\n" + `data: {"choices":[{"delta":{"reasoning_content":"invisibile","content":"è"}}]}

data: {"choices":[
data: {"delta":{"content":"!"},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3}}

data: [DONE]

`

func TestStream(t *testing.T) {
	t.Parallel()
	for _, reader := range []io.Reader{iotest.OneByteReader(strings.NewReader(sse)), iotest.HalfReader(strings.NewReader(sse))} {
		var out string
		r, err := stream(reader, Result{}, func(d Delta) { out += d.Text })
		if err != nil || out != "è!" || r.Text != out || r.Usage.InputTokens != 12 || r.Usage.OutputTokens != 3 || r.Usage.Estimated {
			t.Fatal(out, r, err)
		}
	}
	if _, err := stream(strings.NewReader("data: {\"choices\":[]}\n\n"), Result{}, func(Delta) {}); err == nil {
		t.Fatal("flusso interrotto accettato")
	}
}
func TestLoopback(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("la sandbox vieta l'ascolto su loopback")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var redirected atomic.Bool
	var limit atomic.Int64
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"modello"}]}`)
		case "/v1/chat/completions":
			var req struct {
				Model    string
				Stream   bool
				Messages []struct{ Content string }
				Max      int64 `json:"max_tokens"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "modello" || !req.Stream || len(req.Messages) != 1 {
				t.Error("richiesta")
				return
			}
			if req.Messages[0].Content == "redirect" {
				http.Redirect(w, r, "/vietato", 302)
				return
			}
			limit.Store(req.Max)
			fmt.Fprint(w, sse)
		default:
			redirected.Store(true)
		}
	})}
	go srv.Serve(listener)
	defer srv.Close()
	e := New(Options{ID: "qwen", Type: OpenAI, Timeout: time.Second}).(*engine)
	e.http.base = "http://" + listener.Addr().String()
	if h := e.Health(t.Context()); h.Detail != "modello" {
		t.Fatal(h)
	}
	r, err := e.Generate(t.Context(), Request{Prompt: "ok", MaxTokens: 77}, nil)
	if err != nil || limit.Load() != 77 || r.MaxTokens != 77 || r.Model != "modello" || r.Text != "è!" {
		t.Fatal(r, err)
	}
	if _, err = e.Generate(t.Context(), Request{Prompt: "redirect"}, nil); err == nil || redirected.Load() {
		t.Fatal("redirect seguito")
	}
	e.http.base = "http://example.invalid:8080"
	if _, err = e.http.model(t.Context()); err != Unavailable {
		t.Fatal(err)
	}
}
