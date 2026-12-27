package txn

import (
	"errors"
	"slices"
	"testing"

	"harness/internal/store"
)

func TestApprove(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	one := begin(t, s)
	_, answer, source := exchange(t, one, store.DefaultProject, "domanda", "origine")
	commit(t, one)
	two := begin(t, s)
	oldPrompt, oldAnswer, old := exchange(t, two, store.DefaultProject, "ricordo vecchio", "da sostituire")
	commit(t, two)
	oldID, sourceID := old.Identity.ExchangeID, source.Identity.ExchangeID
	propose := func(text string, sources ...store.Source) store.Proposal {
		p, err := s.Propose(t.Context(), store.Proposal{Project: store.DefaultProject, Text: text, Kind: "decision", Actor: "agente", Interface: "agent", Sources: sources}, nil)
		check(t, err)
		return p
	}
	// La risposta del ricordo vecchio è una fonte: deve restare aperta.
	p := propose("ricordo nuovo", store.Source{ID: sourceID}, store.Source{ID: answer.ID, Version: 1}, store.Source{ID: oldAnswer.ID, Version: 1})
	hits, err := s.Search(store.Filter{Query: "ricordo nuovo"})
	if check(t, err); len(hits) != 0 {
		t.Fatal("proposta trovata prima dell'approvazione")
	}
	before, err := s.Revision()
	check(t, err)
	id, err := Approve(t.Context(), s, store.Approval{Proposal: p, Replaces: oldID, By: "utente"}, "longterm")
	check(t, err)
	if rev, err := s.Revision(); err != nil || rev != before+1 {
		t.Fatal("più di un commit", rev, before, err)
	}
	hits, err = s.Search(store.Filter{Query: "ricordo"})
	check(t, err)
	if len(hits) != 1 || hits[0].Envelope.Identity.ExchangeID != id || hits[0].Kind != "decision" || hits[0].Level != "longterm" || hits[0].Envelope.Context.Actor != "agente" {
		t.Fatal(hits)
	}
	g, err := s.Provenance(id)
	check(t, err)
	for _, want := range []store.Edge{{From: id, To: sourceID, Kind: "derived_from"}, {From: id, To: answer.ID, ToVersion: 1, Kind: "used"}, {From: id, To: oldID, Kind: "derived_from"}} {
		if !slices.Contains(g.Edges, want) {
			t.Fatal("manca", want, g.Edges)
		}
	}
	if _, err = s.File(oldAnswer.ID, 0); err != nil {
		t.Fatal("chiuso un file in uso", err)
	}
	// Anche la richiesta resta: la risposta in uso ne deriva.
	if _, err = s.File(oldPrompt.ID, 0); err != nil {
		t.Fatal(err)
	}
	if usage, err := s.Usage(1); err != nil || usage.Totals.Calls != 2 {
		t.Fatal("consumo inventato", usage.Totals, err)
	}
	if _, err = Approve(t.Context(), s, store.Approval{Proposal: p, By: "utente"}, ""); !errors.Is(err, store.ErrDecided) {
		t.Fatal(err)
	}
	if err = s.RejectProposal(p.ID, "utente"); !errors.Is(err, store.ErrDecided) {
		t.Fatal(err)
	}

	// Una fonte sostituita va bene, una scartata no; dopo l'errore si può rifiutare.
	check(t, func() error {
		_, err := Approve(t.Context(), s, store.Approval{Proposal: propose("nato dal vecchio", store.Source{ID: sourceID}), By: "utente"}, "")
		return err
	}())
	three := begin(t, s)
	a, b, gone := exchange(t, three, store.DefaultProject, "effimero", "passeggero")
	commit(t, three)
	late := propose("tardi", store.Source{ID: gone.Identity.ExchangeID})
	_, err = s.Discard([]string{a.ID, b.ID, gone.Identity.ExchangeID})
	check(t, err)
	if _, err = Approve(t.Context(), s, store.Approval{Proposal: late, By: "utente"}, ""); !errors.Is(err, store.ErrSource) {
		t.Fatal(err)
	}
	check(t, s.RejectProposal(late.ID, "utente"))
	if list, err := s.Proposals(nil); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	check(t, s.Verify())
}

// La fonte può crescere fra proposta e approvazione.
func TestApproveReplacedSource(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	tx := begin(t, s)
	_, _, x := exchange(t, tx, store.DefaultProject, "uno", "due")
	commit(t, tx)
	id := x.Identity.ExchangeID
	add := func(text string) store.Proposal {
		p, err := s.Propose(t.Context(), store.Proposal{Project: store.DefaultProject, Text: text, Actor: "agente", Interface: "agent", Sources: []store.Source{{ID: id}}}, nil)
		check(t, err)
		return p
	}
	first, second := add("primo"), add("secondo")
	_, err := Approve(t.Context(), s, store.Approval{Proposal: first, Replaces: id, By: "utente"}, "")
	check(t, err)
	if _, err = s.Exchange(id); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	_, err = Approve(t.Context(), s, store.Approval{Proposal: second, By: "utente"}, "")
	check(t, err)
	// Il testo può arrivare in A per altra via prima dell'approvazione.
	third := add("terzo")
	tx = begin(t, s)
	exchange(t, tx, store.DefaultProject, "terzo", "altro")
	commit(t, tx)
	var double *store.DuplicateError
	if _, err = Approve(t.Context(), s, store.Approval{Proposal: third, By: "utente"}, ""); !errors.As(err, &double) {
		t.Fatal(err)
	}
	if p, err := s.Proposal(third.ID, nil); err != nil || p.Status != "pending" || p.Text != "terzo" {
		t.Fatal("approvazione a metà", p, err)
	}
	check(t, s.Verify())
}
