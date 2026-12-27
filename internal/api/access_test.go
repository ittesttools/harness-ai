package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/store"
)

// rerunInto rilancia uno scambio in un altro progetto e restituisce la busta.
func (f *fixture) rerunInto(id, project string) map[string]any {
	f.t.Helper()
	run := f.call(202, "POST", "/api/v1/exchanges/"+id+"/rerun", map[string]any{"project": project, "engine": "mock"})["run_id"].(string)
	for _, e := range f.follow(testToken, run, "") {
		if e.data["name"] == "envelope" {
			return e.data["value"].(map[string]any)
		}
	}
	f.t.Fatal("rilancio senza busta")
	return nil
}
func exchangeOf(env map[string]any) string { return at(env, "identity", "exchange_id").(string) }
func answerOf(env map[string]any) string {
	return env["data"].(map[string]any)["outputs"].([]any)[0].(map[string]any)["file_id"].(string)
}

// Chi vede solo B non ricava nulla di A da uno scambio di B nato da A, neanche
// attraverso ciò che ne deriva.
func TestHiddenOrigins(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withQueue(t.Context())
	const secret = "zafferano"
	a, b := f.project("A", "deny"), f.project("B", "deny")
	first := f.ask(map[string]any{"project": a, "prompt": secret + strings.Repeat(" x", 200) + " codaestrema", "engine": "mock"})
	moved := f.rerunInto(exchangeOf(first), b)
	again := f.rerunInto(exchangeOf(moved), b)
	// Un allegato di B che porta il testo di A.
	attached := f.ask(map[string]any{"project": b, "prompt": "riassumi pulito", "engine": "mock", "file_ids": []string{answerOf(moved)}})
	jobRun := f.call(202, "POST", "/api/v1/exchanges/"+exchangeOf(first)+"/rerun", map[string]any{"project": b, "engine": "mock", "background": true})["job_id"].(string)
	if j := f.job(jobRun, "done", "failed"); j.Status != "done" {
		t.Fatal(j)
	}
	mine := f.ask(map[string]any{"project": b, "prompt": "ricetta propria", "engine": "mock"})
	run := f.call(202, "POST", "/api/v1/exchanges/"+exchangeOf(first)+"/rerun", map[string]any{"project": b, "engine": "mock"})["run_id"].(string)
	f.follow(testToken, run, "")

	only := f.token("read,run,curate", b)
	hidden := []string{secret, "codaestrema", a, exchangeOf(first), exchangeOf(moved), exchangeOf(again), exchangeOf(attached), answerOf(first), answerOf(moved), jobRun}
	for path, want := range map[string]int{"/exchanges": 1, "/exchanges?limit=1": 1, "/exchanges?q=codaestrema": 0, "/exchanges?q=ricetta": 1, "/transactions": 1, "/revisions": 1, "/jobs": 0, "/files?q=risposta": 0, "/files?q=risposta&all=true": 1} {
		w := f.as(only, "GET", "/api/v1"+path, nil)
		if got := list(f.read(200, w)); len(got) != want {
			t.Errorf("%s: %d elementi, attesi %d", path, len(got), want)
		}
		for _, x := range hidden {
			if strings.Contains(w.Body.String(), x) {
				t.Errorf("%s rivela %q", path, x)
			}
		}
	}
	if got := list(f.read(200, f.as(only, "GET", "/api/v1/exchanges", nil))); exchangeOf(got[0]["envelope"].(map[string]any)) != exchangeOf(mine) {
		t.Fatal(got)
	}
	for _, route := range []string{"GET /exchanges/" + exchangeOf(moved), "GET /exchanges/" + exchangeOf(attached), "POST /exchanges/" + exchangeOf(moved) + "/rerun",
		"GET /files/" + answerOf(moved), "GET /files/" + answerOf(moved) + "/content", "GET /files/" + answerOf(attached) + "/provenance",
		"GET /runs/" + run + "/events", "POST /runs/" + run + "/cancel", "POST /jobs/" + jobRun + "/cancel", "POST /jobs/" + jobRun + "/retry"} {
		method, path, _ := strings.Cut(route, " ")
		f.read(404, f.as(only, method, "/api/v1"+path, "{}"))
	}
	f.read(404, f.as(only, "POST", "/api/v1/runs", map[string]any{"prompt": "x", "engine": "mock", "file_ids": []string{answerOf(moved)}}))
	f.read(404, f.as(only, "POST", "/api/v1/promote", map[string]any{"kind": "exchange", "id": exchangeOf(moved), "level": "longterm"}))
	if m := f.read(200, f.as(only, "GET", "/api/v1/status", nil)); at(m, "counts", "exchanges") != 1.0 || at(m, "counts", "jobs") != 0.0 {
		t.Fatal(m)
	}

	// La memoria del progetto non fa da tramite, né subito né in coda.
	body := map[string]any{"prompt": "riassumi zafferano ricetta", "engine": "mock", "use_context": true}
	seen := func(w map[string]any) string {
		raw := fmt.Sprint(w)
		if !strings.Contains(raw, "propria") || strings.Contains(raw, "codaestrema") || strings.Contains(raw, secret+" x") {
			t.Fatal(raw)
		}
		return raw
	}
	own := f.read(202, f.as(only, "POST", "/api/v1/runs", body))["run_id"].(string)
	text := map[string]any{}
	for _, e := range f.follow(only, own, "") {
		text[e.id] = e.data
	}
	seen(text)
	body["background"] = true
	id := f.read(202, f.as(only, "POST", "/api/v1/runs", body))["job_id"].(string)
	j := f.job(id, "done", "failed")
	x := f.read(200, f.as(only, "GET", "/api/v1/exchanges/"+j.ExchangeID, nil))
	seen(map[string]any{"testo": f.as(only, "GET", "/api/v1/files/"+answerOf(x["envelope"].(map[string]any))+"/content", nil).Body.String()})
	if got := list(f.read(200, f.as(only, "GET", "/api/v1/jobs", nil))); len(got) != 1 || got[0]["id"] != id {
		t.Fatal(got)
	}

	// Chi vede entrambi i progetti vede tutto.
	both := f.token("read", a, b)
	if got := list(f.read(200, f.as(both, "GET", "/api/v1/exchanges?q=codaestrema", nil))); len(got) < 4 {
		t.Fatal(len(got))
	}
	f.read(200, f.as(both, "GET", "/api/v1/exchanges/"+exchangeOf(moved), nil))
}

// Anche il curatore tace su ciò che nasce altrove.
func TestHiddenCandidates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "deny"), f.project("B", "deny")
	first := f.ask(map[string]any{"project": a, "prompt": "zafferano", "engine": "mock"})
	moved := f.rerunInto(exchangeOf(first), b)
	mine := f.ask(map[string]any{"project": b, "prompt": "propria", "engine": "mock"})
	f.old(b)
	only := f.token("read,curate", b)
	w := f.as(only, "GET", "/api/v1/curator/candidates", nil)
	if got := list(f.read(200, w)); len(got) != 3 || strings.Contains(w.Body.String(), "zafferano") || strings.Contains(w.Body.String(), exchangeOf(moved)) {
		t.Fatal(w.Body)
	}
	for _, id := range []string{exchangeOf(moved), "ex_inesistente"} {
		f.read(404, f.as(only, "POST", "/api/v1/curator/discard", map[string]any{"ids": []string{id}}))
	}
	if m := f.read(409, f.as(only, "POST", "/api/v1/curator/discard", map[string]any{"ids": []string{exchangeOf(mine)}})); code(m) != "incomplete_selection" {
		t.Fatal(m)
	}
}

// Il limite dell'elenco vale dopo il filtro: i lavori altrui non lo consumano.
func TestJobsLimitAfterFilter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "deny"), f.project("B", "deny")
	add := func(project string) string {
		j, err := f.s.Store.AddJob(store.Job{Project: project, Lane: "local", Request: []byte(`{"request":{"prompt":"x"}}`)})
		if err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	id := add(b)
	for range 3 {
		add(a)
	}
	only := f.token("read", b)
	if got := list(f.read(200, f.as(only, "GET", "/api/v1/jobs?limit=2", nil))); len(got) != 1 || got[0]["id"] != id {
		t.Fatal(got)
	}
	mine := f.ask(map[string]any{"project": b, "prompt": "propria", "engine": "mock"})
	f.ask(map[string]any{"project": a, "prompt": "altra", "engine": "mock"})
	txs, err := f.s.Store.TransactionsFor([]string{b}, 1)
	if err != nil || len(txs) != 1 || txs[0].ID != at(mine, "identity", "transaction_id") {
		t.Fatal(txs, err)
	}
}

// «Riprova» vale come una richiesta di chi preme.
func TestRetryIsANewRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	calls := 0
	f.engine("claude", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		if calls++; calls == 1 {
			return adapter.Result{}, adapter.Auth
		}
		return adapter.Result{Text: "ok", Model: "m"}, nil
	})
	f.withQueue(t.Context())
	a, b := f.project("A", "ask"), f.project("B", "ask")
	first := f.ask(map[string]any{"project": a, "prompt": "zafferano", "engine": "mock"})
	queue := func(path string, body map[string]any) string {
		body["project"], body["engine"], body["allow_cloud"], body["background"] = b, "claude", true, true
		return f.call(202, "POST", path, body)["job_id"].(string)
	}
	// Il rilancio da A è invisibile a chi vede solo B, anche con ogni ambito.
	moved := queue("/api/v1/exchanges/"+exchangeOf(first)+"/rerun", map[string]any{})
	f.job(moved, "failed")
	path := "/api/v1/jobs/" + moved + "/retry"
	f.read(404, f.as(f.token("read,run", b), "POST", path, "{}"))
	f.read(404, f.as(f.token("admin,cloud", b), "POST", path, `{"cloud_engine":"claude"}`))

	calls = 0
	own := queue("/api/v1/runs", map[string]any{"prompt": "propria"})
	f.job(own, "failed")
	path = "/api/v1/jobs/" + own + "/retry"
	// Il consenso della prima richiesta non passa a chi riprova.
	weak := f.token("read,run", b)
	for _, body := range []string{"{}", `{"cloud_engine":"claude"}`} {
		if m := f.read(403, f.as(weak, "POST", path, body)); code(m) != "cloud_consent_required" {
			t.Fatal(m)
		}
	}
	for _, body := range []any{nil, "{}", `{"cloud_engine":"gemini"}`} {
		if m := f.call(409, "POST", path, body); code(m) != "cloud_consent_required" || at(m, "error", "engine") != "claude" {
			t.Fatal(m)
		}
	}
	f.call(400, "POST", path, `{"allow_cloud":true}`)
	if j := f.job(own, "failed"); calls != 1 || !strings.Contains(string(j.Request), "propria") {
		t.Fatal("ripartito senza consenso", calls, j)
	}
	strong := f.token("read,run,cloud", b)
	f.read(200, f.as(strong, "POST", path, `{"cloud_engine":"claude"}`))
	j := f.job(own, "done", "failed")
	x := f.read(200, f.as(strong, "GET", "/api/v1/exchanges/"+j.ExchangeID, nil))
	if at(x, "envelope", "context", "actor") != "prova" || at(x, "envelope", "context", "interface") != "ide" || calls != 2 {
		t.Fatal(x, calls)
	}
	// Finito il lavoro, il testo resta solo nello scambio.
	if string(j.Request) != "{}" {
		t.Fatal(string(j.Request))
	}
}

// Una risposta che non resta in memoria non può finire in coda.
func TestNoTemporaryJobs(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withQueue(t.Context())
	for _, level := range []string{"step", "operation"} {
		m := f.call(400, "POST", "/api/v1/runs", map[string]any{"prompt": "x", "engine": "mock", "memory_level": level, "background": true})
		if message, _ := at(m, "error", "message").(string); !strings.Contains(message, "coda") {
			t.Fatal(m)
		}
		f.ask(map[string]any{"prompt": "x", "engine": "mock", "memory_level": level})
	}
	if got := list(f.call(200, "GET", "/api/v1/jobs", nil)); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestStreamNamesRealEngine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p, err := f.s.Store.SaveProject(store.Project{Name: "Ripiego", Cloud: "allow", DefaultEngine: "codex", FallbackEngine: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	f.engine("codex", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		return adapter.Result{}, adapter.Unavailable
	})
	for _, model := range []string{"codex", "auto"} {
		w := f.as(f.token("run", p.ID), "POST", "/v1/chat/completions", map[string]any{"model": model, "stream": true, "stream_options": map[string]any{"include_usage": true}, "messages": []any{map[string]any{"role": "user", "content": "x"}}})
		n := 0
		for block := range strings.SplitSeq(strings.TrimSpace(w.Body.String()), "\n\n") {
			var c struct{ Model string }
			if raw := strings.TrimPrefix(block, "data: "); raw != "[DONE]" {
				if err := json.Unmarshal([]byte(raw), &c); err != nil || c.Model != "claude" {
					t.Fatal(model, block, err)
				}
				n++
			}
		}
		if n < 4 {
			t.Fatal(w.Body)
		}
	}
}

func TestUsageByProject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "deny"), f.project("B", "deny")
	first := f.ask(map[string]any{"project": a, "prompt": "x", "engine": "mock"})
	f.rerunInto(exchangeOf(first), b)
	f.ask(map[string]any{"project": b, "prompt": "x", "engine": "mock"})
	only := f.token("read", b)
	for token, want := range map[string]float64{testToken: 3, only: 1} {
		if m := f.read(200, f.as(token, "GET", "/api/v1/usage", nil)); at(m, "totals", "calls") != want {
			t.Errorf("%v chiamate, attese %v", at(m, "totals", "calls"), want)
		}
		var engines []map[string]any
		if w := f.as(token, "GET", "/api/v1/engines", nil); json.Unmarshal(w.Body.Bytes(), &engines) != nil || at(engines[4], "usage_today", "calls") != want {
			t.Errorf("motori: %s", w.Body)
		}
	}
}

// Allentare la regola del cloud è già un uso dell'ambito cloud.
func TestCloudRuleNeedsScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.project("P", "deny")
	path := "/api/v1/projects/" + p
	admin, cloud := f.token("admin"), f.token("admin,cloud")
	for _, rule := range []string{"ask", "allow"} {
		f.read(403, f.as(admin, "PATCH", path, map[string]any{"cloud": rule}))
		f.read(200, f.as(cloud, "PATCH", path, map[string]any{"cloud": rule}))
		// La stessa regola, inviata con gli altri campi, non è un cambiamento.
		f.read(200, f.as(admin, "PATCH", path, map[string]any{"cloud": rule, "name": "Q"}))
		f.read(200, f.as(admin, "PATCH", path, map[string]any{"cloud": "deny"}))
	}
	f.call(200, "PATCH", path, map[string]any{"cloud": "allow"})
	f.read(403, f.as(admin, "POST", "/api/v1/projects", map[string]any{"name": "Nuovo", "cloud": "allow"}))
	f.read(201, f.as(admin, "POST", "/api/v1/projects", map[string]any{"name": "Nuovo", "cloud": "ask"}))
}
