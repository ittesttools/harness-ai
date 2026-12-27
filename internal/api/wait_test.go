package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

// pair crea un progetto con codex, esaurito, e qwen come ripiego.
func pair(t *testing.T, qwen error) (*fixture, func() string) {
	f := newFixture(t)
	p, err := f.s.Store.SaveProject(store.Project{Name: "p", Cloud: "allow", DefaultEngine: "codex", FallbackEngine: "qwen"})
	if err != nil {
		t.Fatal(err)
	}
	f.s.Store.Exhaust("", "codex", time.Now(), time.Now().Add(time.Hour))
	if qwen != nil {
		f.engine("qwen", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
			return adapter.Result{}, qwen
		})
	}
	return f, func() string {
		return f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": "x", "background": true, "project": p.ID})["job_id"].(string)
	}
}

func TestQueuedFallback(t *testing.T) {
	t.Parallel()
	f, add := pair(t, nil)
	stop := f.withQueue(t.Context())
	j := f.job(add(), "done", "waiting", "failed")
	x, err := f.s.Store.Exchange(j.ExchangeID)
	if j.Status != "done" || err != nil || x.Envelope.Execution.Engine != "qwen" {
		t.Fatal(j, err)
	}
	// La scelta resta automatica anche riprovando un lavoro.
	stop()
	id := add()
	f.call(200, "POST", "/api/v1/jobs/"+id+"/cancel", nil)
	f.call(200, "POST", "/api/v1/jobs/"+id+"/retry", nil)
	f.withQueue(t.Context())
	if j = f.job(id, "done", "waiting", "failed"); j.Status != "done" {
		t.Fatal(j)
	}
}

func TestQueuedFallbackWaits(t *testing.T) {
	t.Parallel()
	f, add := pair(t, adapter.Unavailable)
	f.withQueue(t.Context())
	id := add()
	if j := f.job(id, "failed", "waiting"); j.Attempts != 0 || !strings.HasPrefix(j.Error, "in attesa di codex") {
		t.Fatal(j)
	}
	f.call(404, "POST", "/api/v1/engines/ignoto/reset", nil)
	if w := f.as(f.token("read,run"), "POST", "/api/v1/engines/codex/reset", nil); w.Code != 403 {
		t.Fatal(w.Code)
	}
	f.call(200, "POST", "/api/v1/engines/codex/reset", nil)
	f.job(id, "done")
}

// Il motore scelto sveglia il lavoro anche se si aspettava il ripiego.
func TestResetWakesFallbackWait(t *testing.T) {
	t.Parallel()
	f, add := pair(t, nil)
	f.s.Store.Exhaust("", "qwen", time.Now(), time.Now().Add(time.Minute))
	f.withQueue(t.Context())
	id := add()
	if j := f.job(id, "failed", "waiting"); !strings.HasPrefix(j.Error, "in attesa di qwen") {
		t.Fatal(j)
	}
	f.call(200, "POST", "/api/v1/engines/codex/reset", nil)
	f.job(id, "done")
}

func TestOverLimitJob(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	e := f.s.Catalog["qwen"]
	e.Limits.DailyTokens, e.OutputTokens = 1000, 100
	f.s.Catalog["qwen"] = e
	f.withQueue(t.Context())
	add := func(prompt string) string {
		return f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": prompt, "background": true, "engine": "qwen"})["job_id"].(string)
	}
	if j := f.job(add(strings.Repeat("parola ", 5000)), "failed", "waiting"); j.Status != "failed" || !strings.Contains(j.Error, "supera da sola") {
		t.Fatal(j)
	}
	f.job(add("ciao"), "done")
	if w := f.as(testToken, "GET", "/api/v1/engines", nil); strings.Contains(w.Body.String(), "exhausted") {
		t.Fatal(w.Body)
	}
}
