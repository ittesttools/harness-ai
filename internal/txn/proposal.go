package txn

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"harness/internal/envelope"
	"harness/internal/policy"
	"harness/internal/store"
)

// Approve scrive in A una proposta, in un solo commit. Level vuoto conserva il
// livello richiesto. Restituisce lo scambio nuovo.
func Approve(ctx context.Context, s *store.Store, a store.Approval, level string) (string, error) {
	p := a.Proposal
	if p.Status != "pending" {
		return "", store.ErrDecided
	}
	if level == "" {
		level = p.Level
	}
	if level != "project" && level != "longterm" {
		return "", fmt.Errorf("%w: il livello è project o longterm", store.ErrMemory)
	}
	project, err := s.Project(p.Project)
	if err != nil {
		return "", err
	}
	if project.Archived {
		return "", policy.ErrArchived
	}
	if a.Replaces != "" {
		old, err := s.Exchange(a.Replaces)
		if err != nil {
			return "", err
		}
		if old.Envelope.Context.Project != p.Project {
			return "", fmt.Errorf("%w: il ricordo da sostituire è di un altro progetto", store.ErrMemory)
		}
	}
	tx, err := Begin(s)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(errors.New("approvazione interrotta"))
	// Il testo sta nella richiesta, che fa da titolo in elenchi e anteprime. La
	// busta vuole anche una risposta: resta vuota, così il testo si trova una volta.
	prompt, err := tx.Put(store.File{Project: p.Project, Name: "ricordo.txt", MediaType: "text/plain", Level: level}, []byte(p.Text))
	if err != nil {
		return "", err
	}
	response, err := tx.Put(store.File{Project: p.Project, Name: "risposta.txt", MediaType: "text/plain", Level: level}, nil)
	if err != nil {
		return "", err
	}
	id, at := envelope.NewID("ex"), time.Now().UTC()
	trace := strings.ReplaceAll(id[3:], "-", "")
	e := envelope.Envelope{
		SchemaVersion: envelope.Version,
		Identity:      envelope.Identity{ExchangeID: id, TransactionID: tx.ID(), ParentExchangeID: a.Replaces, TraceID: trace, SpanID: trace[16:]},
		Context:       envelope.Context{Interface: p.Interface, Actor: p.Actor, Project: p.Project, MemoryLevel: level},
		Intent:        envelope.Intent{Purpose: "create", InputTypes: []string{"text"}, OutputType: "text"},
		Execution: envelope.Execution{Engine: "memoria", Provider: "harness", Model: "nessuno", Local: true, Extensions: []any{}, RoutingReason: "proposta approvata",
			Params: map[string]any{"proposal": p.ID, "approved_by": a.By, "sources": p.Sources}},
		Data:    envelope.Data{Inputs: []envelope.FileRef{prompt.Ref("prompt")}, Outputs: []envelope.FileRef{response.Ref("response")}},
		Outcome: envelope.Outcome{Status: "ok", StartedAt: at, EndedAt: at, Cost: envelope.Cost{Currency: "EUR", Basis: "local"}, ContentCredentials: []any{}},
	}
	// Come per un'importazione, nessun motore ha lavorato: niente consumi.
	tx.batch.Approval, tx.batch.Exchanges = &a, []envelope.Envelope{e}
	if _, err = tx.CommitContext(ctx); err != nil {
		return "", err
	}
	return id, nil
}
