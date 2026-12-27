package semantic

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Il programma di test fa anche da llama-server e da harness.
func TestMain(m *testing.M) {
	switch {
	case len(os.Args) > 1 && os.Args[1] == "--model":
		fakeServer()
	case os.Getenv("SEMANTIC_PADRE") != "":
		e, err := New(Config{Server: os.Args[0], Model: os.Getenv("SEMANTIC_PADRE")})
		if err == nil {
			_, err = e.Embed(context.Background(), Query, []string{"a"})
		}
		fmt.Println("pronto", err)
		time.Sleep(time.Minute)
	default:
		os.Exit(m.Run())
	}
}

// Il file del modello finto contiene il comportamento voluto.
type behaviour struct {
	Log   string        // una riga "pid pid-del-figlio porta" per ogni avvio
	Delay time.Duration // /health risponde 503 per questo tempo
	Exit  string        // messaggio di errore e uscita immediata
	Crash bool          // esce alla prima richiesta di vettori
}

func fakeServer() {
	f := flag.NewFlagSet("llama-server", flag.ExitOnError)
	values := map[string]*string{}
	for _, name := range []string{"model", "alias", "host", "port", "pooling", "parallel", "ctx-size", "batch-size", "ubatch-size"} {
		values[name] = f.String(name, "", "")
	}
	f.Bool("embedding", false, "")
	f.Parse(os.Args[1:])
	var b behaviour
	data, _ := os.ReadFile(*values["model"])
	if err := json.Unmarshal(data, &b); err != nil {
		panic(err)
	}
	child := exec.Command("sleep", "60")
	child.Start()
	log, _ := os.OpenFile(b.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	fmt.Fprintln(log, os.Getpid(), child.Process.Pid, *values["port"])
	log.Close()
	if b.Exit != "" {
		fmt.Fprintln(os.Stderr, strings.Repeat("rumore ", 1000)+b.Exit)
		os.Exit(1)
	}
	l, err := net.Listen("tcp", *values["host"]+":"+*values["port"])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	start := time.Now()
	http.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(start) < b.Delay {
			w.WriteHeader(503)
		}
	})
	http.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"id":%q}]}`, *values["alias"])
	})
	http.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, _ *http.Request) {
		if b.Crash {
			fmt.Fprintln(os.Stderr, "memoria esaurita")
			os.Exit(1)
		}
		fmt.Fprint(w, `{"data":[{"index":0,"embedding":[3,4]}]}`)
	})
	http.Serve(l, nil)
}

func managed(t *testing.T, b behaviour) (*client, string) {
	t.Helper()
	dir := t.TempDir()
	b.Log = filepath.Join(dir, "avvii")
	model := filepath.Join(dir, "modello.gguf")
	data, _ := json.Marshal(b)
	if err := os.WriteFile(model, data, 0600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Server: self, Model: model})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e.(*client), b.Log
}

func launches(t *testing.T, log string) [][]int {
	t.Helper()
	data, _ := os.ReadFile(log)
	var out [][]int
	for line := range strings.Lines(string(data)) {
		var row []int
		for _, field := range strings.Fields(line) {
			n, _ := strconv.Atoi(field)
			row = append(row, n)
		}
		out = append(out, row)
	}
	return out
}

// gone attende che il gruppo del server, figli compresi, sia scomparso.
func gone(t *testing.T, row []int) {
	t.Helper()
	for range 500 {
		if errors.Is(syscall.Kill(-row[0], 0), syscall.ESRCH) && errors.Is(syscall.Kill(row[1], 0), syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	syscall.Kill(-row[0], syscall.SIGKILL)
	t.Fatal("gruppo ancora vivo", row)
}

func TestManaged(t *testing.T) {
	t.Parallel()
	e, log := managed(t, behaviour{Delay: 200 * time.Millisecond})
	if len(launches(t, log)) != 0 {
		t.Fatal("avviato prima dell'uso")
	}
	// Chi rinuncia non ferma l'avvio degli altri.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := e.Embed(ctx, Query, []string{"a"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for range 12 {
		wait.Go(func() {
			if out, err := e.Embed(t.Context(), Query, []string{"a"}); err != nil || out[0][0] != 0.6 {
				t.Error(out, err)
			}
		})
	}
	wait.Wait()
	rows := launches(t, log)
	if len(rows) != 1 {
		t.Fatal("avvii", rows)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	gone(t, rows[0])
	if _, err := e.Embed(t.Context(), Query, []string{"a"}); !errors.Is(err, Unavailable) || len(launches(t, log)) != 1 {
		t.Fatal(err)
	}
}

func TestIdle(t *testing.T) {
	t.Parallel()
	e, log := managed(t, behaviour{})
	e.server.idle = 100 * time.Millisecond
	for i := range 2 {
		if _, err := e.Embed(t.Context(), Query, []string{"a"}); err != nil {
			t.Fatal(err)
		}
		rows := launches(t, log)
		if len(rows) != i+1 {
			t.Fatal(rows)
		}
		gone(t, rows[i])
	}
}

func TestCloseWhileStarting(t *testing.T) {
	t.Parallel()
	e, log := managed(t, behaviour{Delay: time.Hour})
	ch := make(chan error, 1)
	go func() { _, err := e.Embed(t.Context(), Query, []string{"a"}); ch <- err }()
	for range 1000 {
		if len(launches(t, log)) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-ch; !errors.Is(err, Unavailable) {
		t.Fatal(err)
	}
	gone(t, launches(t, log)[0])
}

// Un estraneo occupa la porta e risponde a tutto: si passa a un'altra.
func TestBusyPort(t *testing.T) {
	t.Parallel()
	stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/embeddings" {
			t.Error("testo inviato a un estraneo")
		}
		fmt.Fprint(w, `{"data":[{"id":"altro"}]}`)
	}))
	defer stranger.Close()
	e, log := managed(t, behaviour{})
	busy := stranger.Listener.Addr().(*net.TCPAddr).Port
	calls := 0
	e.server.port = func() (int, error) {
		if calls++; calls == 1 {
			return busy, nil
		}
		return freePort()
	}
	if _, err := e.Embed(t.Context(), Query, []string{"a"}); err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
	if rows := launches(t, log); rows[len(rows)-1][2] == busy {
		t.Fatal(rows)
	}
	e, _ = managed(t, behaviour{})
	e.server.port = func() (int, error) { return busy, nil }
	if _, err := e.Embed(t.Context(), Query, []string{"a"}); !errors.Is(err, portBusy) || !errors.Is(err, Unavailable) {
		t.Fatal(err)
	}
}

func TestFailures(t *testing.T) {
	t.Parallel()
	e, log := managed(t, behaviour{Exit: "modello rotto"})
	_, err := e.Embed(t.Context(), Query, []string{"a"})
	if !errors.Is(err, Unavailable) || !strings.Contains(err.Error(), "modello rotto") || len(err.Error()) > 700 {
		t.Fatal(err)
	}
	rows := launches(t, log)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	gone(t, rows[0])

	e, log = managed(t, behaviour{Crash: true})
	for i := range 2 {
		if _, err = e.Embed(t.Context(), Query, []string{"a"}); !errors.Is(err, Unavailable) || !strings.Contains(err.Error(), "memoria esaurita") || len(launches(t, log)) != i+1 {
			t.Fatal(err, launches(t, log))
		}
	}

	e, _ = managed(t, behaviour{})
	e.server.cfg.Server += "-assente"
	if _, err = e.Embed(t.Context(), Query, []string{"a"}); !errors.Is(err, Unavailable) {
		t.Fatal(err)
	}

	e, log = managed(t, behaviour{})
	if err = os.WriteFile(e.cfg.Model, []byte("altro modello"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Embed(t.Context(), Query, []string{"a"}); !errors.Is(err, Unavailable) || len(launches(t, log)) != 0 {
		t.Fatal(err)
	}
}

// Il server non sopravvive a harness, nemmeno se questo non può reagire al segnale.
func TestParentSignal(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		e, log := managed(t, behaviour{})
		cmd := exec.Command(e.cfg.Server)
		cmd.Env = append(os.Environ(), "SEMANTIC_PADRE="+e.cfg.Model)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		line, _ := bufio.NewReader(out).ReadString('\n')
		cmd.Process.Signal(signal)
		cmd.Wait()
		if line != "pronto <nil>\n" {
			t.Fatal(line)
		}
		gone(t, launches(t, log)[0])
	}
}
