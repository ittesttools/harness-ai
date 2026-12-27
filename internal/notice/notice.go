// Package notice porta gli avvisi all'utente. Un avviso che non parte non tocca
// mai il lavoro che lo ha causato.
package notice

import (
	"context"
	"html"
	"log/slog"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"harness/internal/store"
)

// Eventi che config.json può scegliere.
const (
	Job       = "job"       // lavoro finito, fallito o annullato
	Quota     = "quota"     // quota o tetto esauriti
	Recovered = "recovered" // servizio tornato
	Failing   = "failing"   // tre errori di fila
	Stalled   = "stalled"   // importazione o indice fermi
)

var Events = []string{Job, Quota, Recovered, Failing, Stalled}

type Notifier interface {
	Notify(ctx context.Context, title, text string) error
}

// None non avvisa nessuno.
type None struct{}

func (None) Notify(context.Context, string, string) error { return nil }

type system struct {
	path string
	args func(title, text string) []string
}

func (s system) Notify(ctx context.Context, title, text string) error {
	return exec.CommandContext(ctx, s.path, s.args(title, text)...).Run()
}

// System usa le notifiche del sistema, None se non ci sono.
func System() Notifier {
	switch runtime.GOOS {
	case "darwin":
		return system{"/usr/bin/osascript", macArgs}
	case "linux":
		if path, err := exec.LookPath("notify-send"); err == nil {
			return system{path, linuxArgs}
		}
	}
	return None{}
}

// macArgs passa titolo e testo come argomenti: non diventano mai codice AppleScript.
func macArgs(title, text string) []string {
	return []string{"-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", title, text}
}

// linuxArgs protegge il testo, che i servizi di notifica leggono come marcatura.
func linuxArgs(title, text string) []string {
	return []string{"--app-name=Harness", "--", title, html.EscapeString(text)}
}

const every = time.Hour

// Center filtra gli avvisi: solo gli eventi voluti, e lo stesso una volta all'ora.
type Center struct {
	To    Notifier
	Wants func(event string) bool

	mu   sync.Mutex
	last map[[2]string]time.Time
}

// Send non aspetta. Evento e soggetto insieme dicono se l'avviso è lo stesso.
func (c *Center) Send(event, subject, title, text string) {
	if !c.Wants(event) || !c.due([2]string{event, subject}) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.To.Notify(ctx, title, text); err != nil {
			slog.Warn("avviso non mostrato", "component", "avvisi", store.Logged(err))
		}
	}()
}

func (c *Center) due(key [2]string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, at := range c.last {
		if now.Sub(at) >= every {
			delete(c.last, k)
		}
	}
	if _, sent := c.last[key]; sent {
		return false
	}
	if c.last == nil {
		c.last = map[[2]string]time.Time{}
	}
	c.last[key] = now
	return true
}
