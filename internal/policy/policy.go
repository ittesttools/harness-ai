// Package policy applica i vincoli a ogni tentativo, incluso il ripiego.
package policy

import (
	"errors"
	"strings"
	"time"

	"harness/internal/adapter"
	"harness/internal/envelope"
	"harness/internal/registry"
	"harness/internal/store"
)

var (
	ErrDenied   error = &store.Fault{Code: "cloud_denied", Text: "invio al cloud vietato dal progetto"}
	ErrConsent  error = &store.Fault{Code: "consent", Text: "cloud_consent_required: usare --allow-cloud per autorizzare il cloud"}
	ErrPrivate  error = &store.Fault{Code: "private_data", Text: "un file privato non può essere inviato al cloud"}
	ErrDisabled error = &store.Fault{Code: "engine_disabled", Text: "motore disattivato in config.json"}
	ErrArchived error = &store.Fault{Code: "project_archived", Text: "progetto archiviato"}
	ErrFallback error = &store.Fault{Code: "fallback_denied", Text: "ripiego da locale a cloud vietato"}
)

func Is(err error) bool {
	for _, e := range []error{ErrDenied, ErrConsent, ErrPrivate, ErrDisabled, ErrArchived, ErrFallback, store.ErrLimit, store.ErrOverLimit} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}
func Private(f store.File) bool {
	for _, label := range f.Labels {
		if strings.EqualFold(strings.TrimSpace(label), "private") {
			return true
		}
	}
	return false
}
func Check(p store.Project, e registry.Entry, allow, private bool) error {
	if p.Archived {
		return ErrArchived
	}
	if e.Disabled {
		return ErrDisabled
	}
	if e.Local {
		return nil
	}
	if private {
		return ErrPrivate
	}
	switch p.Cloud {
	case "allow":
		return nil
	case "ask":
		if allow {
			return nil
		}
		return ErrConsent
	default:
		return ErrDenied
	}
}
func Fallback(p store.Project, from, to registry.Entry, allow, private bool) error {
	if p.FallbackEngine != to.ID || from.Local && !to.Local {
		return ErrFallback
	}
	return Check(p, to, allow, private)
}

// Estimate è il consumo massimo previsto, usato finché manca il consuntivo.
func Estimate(e registry.Entry, r adapter.Request) envelope.Usage {
	output := e.OutputTokens
	if e.Type == adapter.Mock {
		output = adapter.Estimate("Mock: " + r.Prompt)
	}
	return envelope.Usage{InputTokens: r.Tokens(), OutputTokens: output, Estimated: true}
}
func Reserve(s *store.Store, tx, id string, e registry.Entry, start time.Time, r adapter.Request) error {
	u := Estimate(e, r)
	return s.Reserve(tx, id, e.ID, start, e.Timeout(), u.InputTokens+u.OutputTokens, e.Cost, e.Limits)
}
