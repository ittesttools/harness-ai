package api

import (
	"strings"
	"testing"
	"time"

	"harness/internal/store"
)

func (f *fixture) agent(scopes string, projects ...string) string {
	f.t.Helper()
	_, value, err := f.s.Store.AddToken("agente", strings.Split(scopes, ","), projects, "agent", time.Time{})
	if err != nil {
		f.t.Fatal(err)
	}
	return value
}

func TestMemoryLabels(t *testing.T) {
	f := newFixture(t)
	other := f.project("altro", "ask")
	id := exchangeOf(f.ask(map[string]any{"prompt": "ciao", "engine": "mock"}))
	path := "/api/v1/exchanges/" + id + "/classify"
	reader, curator, limited, agent := f.token("read"), f.token("read,curate"), f.token("read,curate", other), f.agent("read,run,curate,admin")
	body := map[string]any{"name": "Saluti", "description": "saluti e auguri"}
	f.read(403, f.as(reader, "POST", "/api/v1/categories", body))
	f.read(403, f.as(limited, "POST", "/api/v1/categories", body)) // vale per tutti
	f.read(200, f.as(curator, "POST", "/api/v1/categories", body))
	choice := map[string]any{"category": "saluti", "kind": "fact"}
	f.read(403, f.as(reader, "POST", path, choice))
	f.read(403, f.as(agent, "POST", path, choice))
	f.read(404, f.as(limited, "POST", path, choice))
	if x := f.read(200, f.as(curator, "POST", path, choice)); x["category"] != "Saluti" || x["kind"] != "fact" || x["category_chosen"] != true {
		t.Fatal(x)
	}
	f.call(400, "POST", path, map[string]any{"category": "mancante"})
	f.call(400, "POST", path, map[string]any{"kind": "altro"})
	if got := list(f.call(200, "GET", "/api/v1/exchanges?category=SALUTI", nil)); len(got) != 1 {
		t.Fatal(got)
	}
	if got := list(f.call(200, "GET", "/api/v1/exchanges?category=altra", nil)); len(got) != 0 {
		t.Fatal(got)
	}
	if got := list(f.read(200, f.as(limited, "GET", "/api/v1/categories", nil))); len(got) != 1 || got[0]["count"] != 0.0 {
		t.Fatal("conteggio di dati nascosti", got)
	}
	f.read(204, f.as(curator, "DELETE", "/api/v1/categories/Saluti", nil))
	f.call(404, "DELETE", "/api/v1/categories/Saluti", nil)
}

func TestR16CategoriaSceltaProtetta(t *testing.T) {
	f := newFixture(t)
	id := exchangeOf(f.ask(map[string]any{"prompt": "tema", "engine": "mock"}))
	f.call(200, "POST", "/api/v1/categories", map[string]any{"name": "Tema"})
	f.call(200, "POST", "/api/v1/categories", map[string]any{"name": "Tema", "project": store.DefaultProject})
	classify := "/api/v1/exchanges/" + id + "/classify"
	f.call(200, "POST", classify, map[string]any{"category": "Tema"})
	path := "/api/v1/categories/Tema"
	f.read(403, f.as(f.agent("read,curate", store.DefaultProject), "DELETE", path+"?project="+store.DefaultProject, nil))
	f.read(403, f.as(f.agent("read,curate"), "DELETE", path, nil))
	if x := f.call(200, "GET", "/api/v1/exchanges/"+id, nil); x["category"] != "Tema" || x["category_chosen"] != true {
		t.Fatal(x)
	}
	f.call(204, "DELETE", path, nil)
}

func TestProposals(t *testing.T) {
	f := newFixture(t)
	other := f.project("altro", "ask")
	mine := exchangeOf(f.ask(map[string]any{"prompt": "scelta del database", "engine": "mock"}))
	hidden := exchangeOf(f.ask(map[string]any{"prompt": "nascosto", "engine": "mock", "project": other}))
	// Tutti gli ambiti, ma resta un agente.
	agent := f.agent("read,run,curate,admin,cloud", store.DefaultProject)
	propose := func(want int, token, text string, sources ...string) map[string]any {
		t.Helper()
		return f.read(want, f.as(token, "POST", "/api/v1/proposals", map[string]any{"text": text, "kind": "decision", "level": "longterm", "sources": sources}))
	}
	propose(400, agent, "senza fonti")
	propose(400, agent, "fonte errata", "x")
	propose(404, agent, "fonte altrui", hidden)
	propose(403, f.token("read"), "sola lettura", mine)
	if x := propose(409, agent, "scelta del database", mine); code(x) != "duplicate" {
		t.Fatal(x)
	}
	id := propose(201, agent, "usiamo SQLite", mine)["id"].(string)
	if got := list(f.call(200, "GET", "/api/v1/exchanges?q=SQLite", nil)); len(got) != 0 {
		t.Fatal("proposta nella ricerca", got)
	}
	path := "/api/v1/proposals/" + id
	f.read(403, f.as(agent, "POST", path+"/accept", map[string]any{}))
	f.read(403, f.as(agent, "POST", path+"/reject", nil))
	// Una sessione aperta con quel token non cambia chi è.
	session := f.open(agent)
	f.read(403, f.as(session, "POST", path+"/accept", map[string]any{}))
	f.read(403, f.as(f.token("read,run"), "POST", path+"/accept", map[string]any{}))
	stranger := f.token("read,curate", other)
	f.read(404, f.as(stranger, "POST", path+"/accept", map[string]any{}))
	if got := list(f.read(200, f.as(stranger, "GET", "/api/v1/proposals", nil))); len(got) != 0 {
		t.Fatal(got)
	}
	if got := list(f.read(200, f.as(agent, "GET", "/api/v1/proposals", nil))); len(got) != 1 {
		t.Fatal(got)
	}
	// Chi non vede una fonte non vede la proposta, anche se è nel suo progetto.
	veiled := propose(201, testToken, "da una fonte nascosta", hidden)["id"].(string)
	if got := list(f.read(200, f.as(agent, "GET", "/api/v1/proposals", nil))); len(got) != 1 {
		t.Fatal(got)
	}
	f.call(200, "POST", "/api/v1/proposals/"+veiled+"/reject", nil)
	curator := f.token("read,curate", store.DefaultProject)
	f.read(404, f.as(curator, "POST", path+"/accept", map[string]any{"replaces": hidden}))
	f.call(400, "POST", path+"/accept", map[string]any{"replaces": hidden}) // altro progetto
	done := f.read(200, f.as(curator, "POST", path+"/accept", map[string]any{"replaces": mine}))
	got := list(f.call(200, "GET", "/api/v1/exchanges?q=SQLite", nil))
	if len(got) != 1 || exchangeOf(got[0]["envelope"].(map[string]any)) != done["exchange_id"] || got[0]["level"] != "longterm" || got[0]["kind"] != "decision" {
		t.Fatal(got)
	}
	f.call(404, "GET", "/api/v1/exchanges/"+mine, nil)
	f.call(409, "POST", path+"/accept", map[string]any{})
	second := propose(201, agent, "altra idea", done["exchange_id"].(string))["id"].(string)
	f.call(200, "POST", "/api/v1/proposals/"+second+"/reject", nil)
	if got := list(f.call(200, "GET", "/api/v1/proposals", nil)); len(got) != 0 {
		t.Fatal(got)
	}
}
