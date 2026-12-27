package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
	"harness/internal/notice"
	"harness/internal/registry"
	"harness/internal/store"
)

func TestStatsLog(t *testing.T) {
	_, call := testCLI(t)
	call(0, "", "run", "--engine", "mock", "frase riservata")
	var r registry.MetricsReport
	if raw := call(0, "", "stats", "--days", "2", "--json"); json.Unmarshal([]byte(raw), &r) != nil || len(r.Engines) != 1 || r.Engines[0].Calls != 1 || r.Engines[0].Failed != 0 {
		t.Fatal(raw)
	}
	raw := call(0, "", "log", "--limit", "1")
	if !strings.Contains(raw, `"event":"chiamata al motore riuscita"`) || strings.Contains(raw, "riservata") {
		t.Fatal(raw)
	}
	if raw = call(0, "", "log", "--level", "error"); raw != "[]\n" {
		t.Fatal(raw)
	}
	call(2, "", "log", "--level", "altro")
	call(2, "", "stats", "x")
	if out := renderToString(t, "stats", r); !strings.Contains(out, "mock") || !strings.Contains(out, "Lavori in coda: 0") {
		t.Fatal(out)
	}
	if out := renderToString(t, "log", []map[string]string{{"time": "2026-01-01T00:00:00Z", "level": "WARN", "event": "prova"}}); !strings.Contains(out, "prova") {
		t.Fatal(out)
	}
}

type shown chan string

func (s shown) Notify(_ context.Context, title, _ string) error { s <- title; return nil }

func TestSentinel(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		cat, err := registry.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		var index trouble
		got := make(shown, 10)
		g := &sentinel{store: s, catalog: cat, center: &notice.Center{To: got, Wants: (*registry.Notices)(nil).Wants}, tasks: map[string]*trouble{"indicizzazione": &index}}
		expect := func(want ...string) {
			t.Helper()
			g.check()
			synctest.Wait()
			var titles []string
			for len(got) > 0 {
				titles = append(titles, <-got)
			}
			if !slices.Equal(titles, want) {
				t.Fatal(titles, want)
			}
		}
		expect() // lo stato iniziale non è una novità
		if err = s.Exhaust("", "codex", time.Now(), time.Time{}); !errors.Is(err, adapter.Quota) {
			t.Fatal(err)
		}
		index.report("indicizzazione", errors.New("riservato"))
		expect("Harness: quota di Codex esaurita")
		expect()
		time.Sleep(10 * time.Minute)
		index.report("indicizzazione", errors.New("riservato"))
		expect("Harness: indicizzazione ferma")
		time.Sleep(10 * time.Minute)
		index.report("indicizzazione", errors.New("riservato"))
		expect("Harness: servizio tornato") // la quota è scaduta, l'indice no
		index.report("indicizzazione", nil)
		expect("Harness: servizio tornato")
	})
}

func TestJobNoticeOmitsPrompt(t *testing.T) {
	j := store.Job{ID: "job_finto", Status: store.JobDone, Title: "riunione riservata"}
	title, body := jobNotice(j)
	if title != "Harness: lavoro finito" || body != j.ID {
		t.Fatalf("avviso %q, %q", title, body)
	}
}
