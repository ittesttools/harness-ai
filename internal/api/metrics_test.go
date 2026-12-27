package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/journal"
	"harness/internal/orchestrator"
	"harness/internal/store"
)

func TestMetricsRoute(t *testing.T) {
	f := newFixture(t)
	f.engine("qwen", func(_ context.Context, r adapter.Request, _ func(adapter.Delta)) (adapter.Result, error) {
		if r.Prompt == "male" {
			return adapter.Result{}, adapter.Timeout
		}
		return adapter.Result{Text: "bene", Model: "q"}, nil
	})
	other, err := f.s.Store.SaveProject(store.Project{Name: "altro"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []orchestrator.Request{{Prompt: "bene"}, {Prompt: "male"}, {Prompt: "male", Project: other.ID}} {
		r.Engine = "qwen"
		f.s.runner.Run(t.Context(), r, nil)
	}
	calls := func(token string) (calls, timeouts int64) {
		t.Helper()
		w := f.as(token, "GET", "/api/v1/metrics?days=2", nil)
		var out struct{ Engines []store.EngineMetrics }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || !strings.Contains(w.Body.String(), `"exhausted":[]`) {
			t.Fatal(w.Code, w.Body)
		}
		for _, e := range out.Engines {
			calls, timeouts = calls+e.Calls, timeouts+e.Errors["timeout"]
		}
		return
	}
	if n, bad := calls(testToken); n != 3 || bad != 2 {
		t.Fatal(n, bad)
	}
	if n, bad := calls(f.token("read", other.ID)); n != 1 || bad != 1 {
		t.Fatal("progetto nascosto contato", n, bad)
	}
}

// Non è parallelo: il registro è del processo.
func TestLogRoute(t *testing.T) {
	f := newFixture(t)
	stop, err := journal.Start(f.s.Store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	known(context.DeadlineExceeded)
	w := f.as(testToken, "GET", "/api/v1/log?level=error&limit=1", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"event":"errore interno","code":"timeout"`) {
		t.Fatal(w.Code, w.Body)
	}
	for path, token := range map[string]string{"/api/v1/log": f.token("read"), "/api/v1/log?limit=2": f.token("admin", store.DefaultProject)} {
		if w = f.as(token, "GET", path, nil); w.Code != 403 {
			t.Fatal(path, w.Code)
		}
	}
	for _, q := range []string{"level=x", "before=ieri", "limit=0"} {
		if w = f.as(testToken, "GET", "/api/v1/log?"+q, nil); w.Code != 400 {
			t.Fatal(q, w.Code)
		}
	}
}

// Le chiamate importate contano nell'uso e non nel tetto.
func TestLimitCalls(t *testing.T) {
	f := newFixture(t)
	f.engine("qwen", nil)
	if _, err := f.s.runner.Run(t.Context(), orchestrator.Request{Prompt: "x", Engine: "qwen"}, nil); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.s.Store.Dir(), "harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO engine_usage(transaction_id,exchange_id,engine,model,started_at,ended_at,status,input_tokens,output_tokens,estimated,amount,currency,basis,error,call_id)
 SELECT transaction_id,exchange_id,engine,model,started_at,ended_at,status,1,1,0,0,currency,basis,'','cli:'||exchange_id FROM engine_usage`); err != nil {
		t.Fatal(err)
	}
	var list []engineView
	w := f.as(testToken, "GET", "/api/v1/engines", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.ID == "qwen" && (e.Today.Calls != 2 || e.LimitCalls != 1) {
			t.Fatal(e.Today.Calls, e.LimitCalls)
		}
	}
}
