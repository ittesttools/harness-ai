package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"harness/internal/semantic"
	"harness/internal/store"
)

// Uno scambio a lungo termine di un altro progetto deve arrivare fino al commit.
func TestR15LongtermAltroProgetto(t *testing.T) {
	o, _ := runnerN3(t)
	s := o.Store
	id := salvaN3(t, o, "vettura")
	salvaN3(t, o, "vettura di progetto")
	if _, err := s.Promote(id, "longterm"); err != nil {
		t.Fatal(err)
	}
	if err := s.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	other, err := s.SaveProject(store.Project{Name: "Altro", Cloud: "deny"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := o.Run(t.Context(), Request{Prompt: "automobile", Project: other.ID, Engine: "mock", UseContext: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Solo i dati dello scambio promosso, non quelli rimasti nel suo progetto.
	x, err := s.Exchange(id)
	if err != nil {
		t.Fatal(err)
	}
	refs := r.Envelopes[0].Data.Inputs
	if len(refs) != 2 || refs[1].FileID != x.Envelope.Data.Inputs[0].FileID && refs[1].FileID != x.Envelope.Data.Outputs[0].FileID {
		t.Fatal(refs)
	}
	if _, err = o.Rerun(t.Context(), r.Envelopes[0].Identity.ExchangeID, Request{Engine: "mock"}, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.Verify(); err != nil {
		t.Fatal(err)
	}
}

// Le memorie che il motore non può ricevere non tolgono posto a quelle ammesse.
func TestR15MemorieVietate(t *testing.T) {
	o, cloud := setup(t)
	s := o.Store
	mine := project(t, o, store.Project{Name: "Mio", Cloud: "allow"})
	denied := project(t, o, store.Project{Name: "Vietato", Cloud: "deny"})
	runOK(t, o, Request{Prompt: "router utile", Engine: "mock", Project: mine.ID})
	for i := range 60 {
		runOK(t, o, Request{Prompt: fmt.Sprint("router router router ", i), Engine: "mock", Project: denied.ID, MemoryLevel: "longterm"})
	}
	runOK(t, o, Request{Prompt: "router", Engine: "codex", Project: mine.ID, UseContext: true})
	if !strings.Contains(cloud.prompt, "utile") || strings.Contains(cloud.prompt, "router router") {
		t.Fatal(cloud.prompt)
	}
	if err := s.Verify(); err != nil {
		t.Fatal(err)
	}
}

type modelloFermo struct{ modelloN3 }

func (m *modelloFermo) Embed(ctx context.Context, _ semantic.Kind, _ []string) ([][]float32, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// Un servizio che non risponde non deve trattenere una corsa annullata.
func TestR15AnnulloDuranteIlModello(t *testing.T) {
	o, _ := runnerN3(t)
	salvaN3(t, o, "vettura")
	o.Store.UseModel(&modelloFermo{modelloN3{nome: "finto"}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := o.Run(ctx, Request{Prompt: "vettura", Engine: "mock", UseContext: true}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("corsa ancora ferma dopo l'annullamento")
	}
}
