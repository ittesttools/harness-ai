package api

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestMemoryGraphScopesAndOrigins(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "deny"), f.project("B", "deny")
	ask := func(project, prompt string) map[string]any {
		return f.ask(map[string]any{"project": project, "prompt": prompt, "engine": "mock"})
	}
	own, other := ask(a, "origine A"), ask(b, "ricordo B")
	moved := f.rerunInto(exchangeOf(own), b)
	for _, id := range []string{exchangeOf(own), exchangeOf(moved)} {
		f.call(200, "POST", "/api/v1/promote", map[string]any{"kind": "exchange", "id": id, "level": "longterm"})
	}
	f.call(200, "POST", "/api/v1/promote", map[string]any{"kind": "file", "id": answerOf(other), "level": "longterm"})
	get := func(token, query string) store.MemoryGraph {
		t.Helper()
		w := f.as(token, "GET", "/api/v1/memory/graph?"+query, nil)
		f.read(200, w)
		var g store.MemoryGraph
		if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	node := func(g store.MemoryGraph, id string, selected bool) bool {
		return slices.ContainsFunc(g.Nodes, func(n store.MemoryGraphNode) bool { return n.ID == id && n.Selected == selected })
	}
	relation := func(g store.MemoryGraph, from, to, kind string) bool {
		return slices.ContainsFunc(g.Edges, func(e store.Edge) bool { return e.From == from && e.To == to && e.Kind == kind })
	}
	global := get(testToken, "level=longterm")
	if !node(global, exchangeOf(own), true) || !node(global, answerOf(own), false) ||
		!node(global, answerOf(other), true) || !relation(global, answerOf(own), exchangeOf(own), "generated") ||
		!relation(global, exchangeOf(moved), exchangeOf(own), "derived_from") {
		t.Fatal(global)
	}
	only := f.token("read", b)
	project := get(only, "level=project&project="+b)
	if !node(project, exchangeOf(other), true) || !node(project, answerOf(other), false) {
		t.Fatal(project)
	}
	global = get(only, "level=longterm")
	if !node(global, answerOf(other), true) || !node(global, exchangeOf(other), false) {
		t.Fatal(global)
	}
	for _, g := range []store.MemoryGraph{project, global} {
		for _, n := range g.Nodes {
			if n.Project != b || n.ID == exchangeOf(moved) || n.ID == answerOf(moved) {
				t.Fatal("origine fuori dallo scope", n)
			}
		}
	}
	f.read(404, f.as(only, "GET", "/api/v1/memory/graph?level=project&project="+a, nil))
}

func TestContinueChatKeepsEngineAndPreviousTurns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	project := f.project("Chat", "ask")
	recorded := make(chan string, 4)
	f.engine("claude", func(_ context.Context, req adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
		recorded <- req.Prompt
		reply := "risposta a " + strings.SplitN(req.Prompt, "\n", 2)[0]
		emit(adapter.Delta{Text: reply})
		return adapter.Result{Text: reply, Model: "prova"}, nil
	})
	first := f.ask(map[string]any{"project": project, "prompt": "primo messaggio", "engine": "claude", "allow_cloud": true})
	path := func(id string) string { return "/api/v1/exchanges/" + id + "/continue" }
	if got := <-recorded; got != "primo messaggio" {
		t.Fatal(got)
	}
	refused := f.call(409, "POST", path(exchangeOf(first)), map[string]any{"prompt": "secondo messaggio"})
	if code(refused) != "cloud_consent_required" {
		t.Fatal(refused)
	}
	f.read(404, f.as(f.token("run,read", f.project("Altro", "deny")), "POST", path(exchangeOf(first)), map[string]any{"prompt": "fuori progetto"}))
	start := func(parent, prompt string) map[string]any {
		t.Helper()
		run := f.call(202, "POST", path(parent), map[string]any{"prompt": prompt, "cloud_engine": "claude"})["run_id"].(string)
		var env map[string]any
		for _, e := range f.follow(testToken, run, "") {
			if e.kind == "RUN_ERROR" {
				t.Fatal(e.data)
			}
			if e.data["name"] == "envelope" {
				env = e.data["value"].(map[string]any)
			}
		}
		if env == nil || at(env, "execution", "engine") != "claude" || at(env, "identity", "parent_exchange_id") != parent ||
			at(env, "context", "project") != project || at(env, "context", "memory_level") != "project" {
			t.Fatal(env)
		}
		return env
	}
	second := start(exchangeOf(first), "secondo messaggio")
	if got := <-recorded; !strings.HasPrefix(got, "secondo messaggio\n") || !strings.Contains(got, "risposta a primo messaggio") {
		t.Fatal(got)
	}
	third := start(exchangeOf(second), "terzo messaggio")
	got := <-recorded
	if !strings.HasPrefix(got, "terzo messaggio\n") || !strings.Contains(got, "risposta a primo messaggio") ||
		!strings.Contains(got, "risposta a secondo messaggio") {
		t.Fatal(got)
	}
	details := f.call(200, "GET", "/api/v1/exchanges/"+exchangeOf(third), nil)
	if details["excerpt_prompt"] != "terzo messaggio" {
		t.Fatal(details)
	}
}
