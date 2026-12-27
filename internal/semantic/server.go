package semantic

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	contextSize = "4096"
	startLimit  = 2 * time.Minute
	stopLimit   = 3 * time.Second
	portTries   = 4
)

var portBusy = errors.New("porta occupata")

// server avvia llama-server alla prima richiesta e lo ferma quando non serve più.
type server struct {
	cfg   Config
	print string // impronta del modello su cui è calcolato l'ID
	http  *http.Client
	idle  time.Duration
	port  func() (int, error)

	mu      sync.Mutex
	current *process
	users   int
	last    time.Time
	closed  bool
}

// process è un avvio, condiviso da tutte le richieste in attesa.
// child ed err si leggono solo dopo la chiusura di ready.
type process struct {
	cancel context.CancelFunc
	ready  chan struct{}
	child  *child
	err    error
}

func newServer(c Config, print string, h *http.Client) *server {
	return &server{cfg: c, print: print, http: h, idle: time.Duration(c.IdleSeconds) * time.Second, port: freePort}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// acquire attende il server pronto; a ogni successo segue release.
func (s *server) acquire(ctx context.Context) (*process, error) {
	if err := ctx.Err(); err != nil {
		return nil, unavailable(ctx, err)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: chiuso", Unavailable)
	}
	if s.current != nil && s.current.dead() {
		s.current = nil
	}
	p := s.current
	if p == nil {
		// L'avvio non dipende dalla richiesta: se questa è annullata, le altre proseguono.
		start, cancel := context.WithTimeout(context.Background(), startLimit)
		p = &process{cancel: cancel, ready: make(chan struct{})}
		s.current = p
		go s.launch(start, p)
	}
	s.users++
	s.mu.Unlock()

	select {
	case <-p.ready:
		if p.err == nil {
			return p, nil
		}
		s.release()
		return nil, p.err
	case <-ctx.Done():
		s.release()
		return nil, unavailable(ctx, ctx.Err())
	}
}

func (s *server) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users--
	s.last = time.Now()
	if s.users == 0 && s.current != nil {
		time.AfterFunc(s.idle, s.expire)
	}
}

func (s *server) expire() {
	s.mu.Lock()
	p := s.current
	if p == nil || s.users > 0 || time.Since(s.last) < s.idle {
		s.mu.Unlock()
		return
	}
	s.current = nil
	s.mu.Unlock()
	p.stop()
}

func (s *server) close() error {
	s.mu.Lock()
	p := s.current
	s.current, s.closed = nil, true
	s.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.stop()
}

func (p *process) dead() bool {
	select {
	case <-p.ready:
		return p.err != nil || p.child.exited()
	default:
		return false
	}
}

func (p *process) stop() error {
	p.cancel()
	<-p.ready
	if p.child == nil {
		return nil
	}
	return p.child.stop()
}

func (s *server) launch(ctx context.Context, p *process) {
	defer close(p.ready)
	defer p.cancel()
	if print, err := fingerprint(s.cfg.Model); err != nil {
		p.err = fmt.Errorf("%w: modello non leggibile: %v", Unavailable, err)
		return
	} else if print != s.print {
		p.err = fmt.Errorf("%w: il file del modello è cambiato, riavviare harness", Unavailable)
		return
	}
	for range portTries {
		port, err := s.port()
		if err != nil {
			p.err = fmt.Errorf("%w: nessuna porta libera: %v", Unavailable, err)
			return
		}
		c, err := s.start(port)
		if err == nil {
			if err = s.await(ctx, c); err == nil {
				p.child, p.err = c, nil
				return
			}
			c.stop()
		}
		p.err = err
		if !errors.Is(err, portBusy) {
			return
		}
	}
}

// child è un llama-server a capo del proprio gruppo di processi.
type child struct {
	base, name string
	pid        int
	life       *os.File // finché è aperto il gruppo vive
	output     *tail
	done       chan struct{}
}

// La sentinella chiude il gruppo quando harness termina, in qualunque modo:
// anche con SIGKILL il sistema chiude il descrittore 3 e la lettura finisce.
const guarded = `( read _; kill -KILL 0 ) <&3 3<&- >/dev/null 2>&1 &
exec "$@" 3<&-`

func (s *server) start(port int) (*child, error) {
	path, err := exec.LookPath(s.cfg.Server)
	if err != nil {
		return nil, fmt.Errorf("%w: llama-server: %v", Unavailable, err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer read.Close()
	c := &child{
		base: "http://127.0.0.1:" + strconv.Itoa(port), name: "harness-" + rand.Text(),
		life: write, output: &tail{}, done: make(chan struct{}),
	}
	cmd := exec.Command("sh", "-c", guarded, "sh", path,
		"--model", s.cfg.Model, "--alias", c.name, "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--embedding", "--pooling", s.cfg.Pooling, "--parallel", "1",
		"--ctx-size", contextSize, "--batch-size", contextSize, "--ubatch-size", contextSize)
	// Le variabili LLAMA_* cambierebbero opzioni che qui non si vedono.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "LLAMA_") })
	cmd.ExtraFiles = []*os.File{read}
	cmd.Stderr = c.output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		write.Close()
		return nil, fmt.Errorf("%w: llama-server non avviato: %v", Unavailable, err)
	}
	c.pid = cmd.Process.Pid
	go func() {
		cmd.Wait()
		// Un segnale può perdersi mentre un figlio nasce: si ripete finché il gruppo è vuoto.
		for range 100 {
			if errors.Is(syscall.Kill(-c.pid, syscall.SIGKILL), syscall.ESRCH) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		write.Close()
		close(c.done)
	}()
	return c, nil
}

func (c *child) exited() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// exitsSoon: la connessione cade un attimo prima che l'uscita sia registrata.
// Senza attesa la richiesta seguente userebbe ancora il processo morto.
func (c *child) exitsSoon(ctx context.Context) bool {
	select {
	case <-c.done:
		return true
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	return false
}

func (c *child) stop() error {
	if c.exited() {
		return nil
	}
	syscall.Kill(-c.pid, syscall.SIGKILL)
	select {
	case <-c.done:
		return nil
	case <-time.After(stopLimit):
		return errors.New("llama-server non si è fermato in tempo")
	}
}

func (c *child) failure(what string) error {
	return fmt.Errorf("%w: llama-server %s: %s", Unavailable, what, c.output)
}

// await attende /health e poi riconosce il processo dal nome casuale del modello:
// sulla stessa porta potrebbe rispondere un estraneo.
func (s *server) await(ctx context.Context, c *child) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, ok := s.get(ctx, c.base+"/health"); ok && !c.exited() {
			if data, ok := s.get(ctx, c.base+"/v1/models"); ok && !c.exited() {
				var models struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if json.Unmarshal(data, &models) == nil && len(models.Data) > 0 && models.Data[0].ID == c.name {
					return nil
				}
				return fmt.Errorf("%w: %w da un altro servizio", Unavailable, portBusy)
			}
		}
		select {
		case <-c.done:
			// Uscito subito: colpa della porta solo se qualcun altro la occupa.
			conn, err := net.DialTimeout("tcp", strings.TrimPrefix(c.base, "http://"), time.Second)
			if err == nil {
				conn.Close()
				return fmt.Errorf("%w: %w", Unavailable, portBusy)
			}
			return c.failure("terminato all'avvio")
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return c.failure("non pronto in tempo")
			}
			return fmt.Errorf("%w: avvio interrotto", Unavailable)
		case <-tick.C:
		}
	}
}

func (s *server) get(ctx context.Context, url string) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, false
	}
	res, err := s.http.Do(req)
	if err != nil {
		return nil, false
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return data, err == nil && res.StatusCode == http.StatusOK
}

// tail conserva solo la fine di ciò che il processo scrive.
type tail struct {
	mu   sync.Mutex
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p[max(0, len(p)-500):]...)
	t.data = append([]byte(nil), t.data[max(0, len(t.data)-500):]...)
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := strings.TrimSpace(strings.ToValidUTF8(string(t.data), "")); s != "" {
		return s
	}
	return "nessun messaggio"
}
