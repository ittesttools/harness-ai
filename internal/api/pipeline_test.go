package api

import (
	"strings"
	"testing"
)

// Un passo riceve la risposta del precedente; il consenso si chiede prima di
// partire, un motore alla volta, e vale solo per quello.
func TestPipeline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const path = "/api/v1/pipelines"
	open, ask := f.project("Aperto", "deny"), f.project("Chiedi", "ask")
	step := func(prompt, engine string) map[string]any { return map[string]any{"prompt": prompt, "engine": engine} }
	run := f.call(202, "POST", path, map[string]any{"project": open, "steps": []any{step("mandorla", "mock"), step("rivedi", "mock")}})["run_id"].(string)
	var steps, texts int
	var last map[string]any
	for _, e := range f.follow(testToken, run, "") {
		switch e.data["name"] {
		case "pipeline_step":
			steps++
			if at(e.data["value"].(map[string]any), "index") != float64(steps) {
				t.Fatal(e.data)
			}
		case "envelope":
			texts++
			last = e.data["value"].(map[string]any)
		}
	}
	if steps != 2 || texts != 2 {
		t.Fatal(steps, texts)
	}
	if got := f.read(200, f.as(testToken, "GET", "/api/v1/exchanges/"+exchangeOf(last), nil)); !strings.Contains(got["excerpt_response"].(string), "mandorla") {
		t.Fatal("il secondo passo non ha visto il primo", got)
	}
	if n := at(f.call(200, "GET", "/api/v1/status", nil), "counts", "exchanges"); n != 2.0 {
		t.Fatal(n)
	}
	mixed := map[string]any{"project": ask, "steps": []any{step("a", "mock"), step("b", "codex"), step("c", "claude")}}
	if got := f.call(409, "POST", path, mixed); at(got, "error", "engine") != "codex" {
		t.Fatal(got)
	}
	mixed["cloud_engines"] = []string{"codex"}
	if got := f.call(409, "POST", path, mixed); at(got, "error", "engine") != "claude" {
		t.Fatal(got)
	}
	f.read(403, f.as(f.token("read,run"), "POST", path, mixed))
	mixed["cloud_engines"] = []string{"ignoto"}
	f.call(400, "POST", path, mixed)
	f.call(400, "POST", path, map[string]any{"steps": []any{step("uno", "mock")}})
	f.read(404, f.as(f.token("read,run", ask), "POST", path, map[string]any{"project": open, "steps": []any{step("a", "mock"), step("b", "mock")}}))
	if n := at(f.call(200, "GET", "/api/v1/status", nil), "counts", "exchanges"); n != 2.0 {
		t.Fatal(n)
	}
}

// Un allegato nato altrove vincola anche i passi dopo: la domanda arriva subito.
func TestPipelineInherited(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "ask"), f.project("B", "allow")
	moved := f.rerunInto(exchangeOf(f.ask(map[string]any{"project": a, "prompt": "zafferano", "engine": "mock"})), b)
	body := map[string]any{"project": b, "steps": []any{
		map[string]any{"prompt": "leggi", "engine": "mock", "file_ids": []string{answerOf(moved)}},
		map[string]any{"prompt": "continua", "engine": "codex"},
	}}
	if got := f.call(409, "POST", "/api/v1/pipelines", body); at(got, "error", "engine") != "codex" {
		t.Fatal(got)
	}
}

// Vale anche per ciò che un passo prende dalla memoria del progetto.
func TestPipelineContext(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "ask"), f.project("B", "allow")
	f.rerunInto(exchangeOf(f.ask(map[string]any{"project": a, "prompt": "zafferano", "engine": "mock"})), b)
	steps := func(context bool) map[string]any {
		return map[string]any{"project": b, "steps": []any{
			map[string]any{"prompt": "zafferano", "engine": "mock", "use_context": context},
			map[string]any{"prompt": "continua", "engine": "codex"},
		}}
	}
	if got := f.call(409, "POST", "/api/v1/pipelines", steps(true)); at(got, "error", "engine") != "codex" {
		t.Fatal(got)
	}
}
