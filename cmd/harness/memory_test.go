package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"harness/internal/registry"
	"harness/internal/store"
)

func TestN3bComandi(t *testing.T) {
	b := nuovoBanco(t)
	b.write(b.cli, turno("a", b.lavoro, "quale database", "sqlite"))
	b.run(1)
	id := b.current()[0].Identity.ExchangeID
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		c := cli{in: strings.NewReader(""), out: &out, diag: io.Discard}
		if err := c.dispatch(t.Context(), args[0], args[1:]); err != nil {
			t.Fatal(args, err)
		}
		return out.String()
	}
	run("categories", "add", "Tecnica", "--description", "scelte tecniche")
	run("classify", id, "tecnica", "--kind", "decision")
	if out := run("search", "--category", "Tecnica"); !strings.Contains(out, id) || !strings.Contains(out, `"kind":"decision"`) {
		t.Fatal(out)
	}
	// Il turno cresce: la scelta dell'utente passa alla versione nuova.
	b.write(b.cli, turno("a", b.lavoro, "quale database", "sqlite")+seguito("e basta"))
	b.run(1)
	if out := run("search", "--category", "Tecnica"); strings.Contains(out, `"exchange_id":"`+id) || !strings.Contains(out, `"category_chosen":true`) {
		t.Fatal(out)
	}
	id = b.current()[0].Identity.ExchangeID
	add := func(text string) string {
		p, err := b.s.Propose(t.Context(), store.Proposal{Project: store.DefaultProject, Text: text, Actor: "agente", Interface: "agent", Sources: []store.Source{{ID: id}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	first, second := add("si usa sqlite"), add("si usa altro")
	if out := run("proposals"); !strings.Contains(out, first) || !strings.Contains(out, second) {
		t.Fatal(out)
	}
	var out bytes.Buffer
	list, err := b.s.Proposals(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = renderTable(&out, "proposals", list); err != nil || !strings.Contains(out.String(), "Testo: si usa sqlite") || !strings.Contains(out.String(), "Fonte: "+id) {
		t.Fatal(out.String(), err)
	}
	run("proposals", "accept", first, "--replaces", id)
	run("proposals", "reject", second)
	if list := b.current(); len(list) != 1 || list[0].Execution.Engine != "memoria" || list[0].Identity.ParentExchangeID != id {
		t.Fatal(list)
	}
	// Il turno sostituito dall'utente non rientra, nemmeno se cresce ancora.
	b.write(b.cli, turno("a", b.lavoro, "quale database", "sqlite")+seguito("e basta")+seguito("davvero"))
	b.run(0)
	run("categories", "rm", "Tecnica")
	if out := run("categories"); strings.TrimSpace(out) != "[]" {
		t.Fatal(out)
	}
	for text, ok := range map[string]bool{`{"semantic":{"url":"http://localhost:9","category_threshold":0.4,"similar_threshold":0.9}}`: true, `{"semantic":{"url":"http://localhost:9","category_threshold":1.4}}`: false} {
		if _, err := registry.ParseSettings([]byte(text)); (err == nil) != ok {
			t.Fatal(text, err)
		}
	}
}
