package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
	"harness/internal/envelope"
)

func openAt(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// spend chiude una chiamata con il consumo indicato.
func spend(t *testing.T, s *Store, tokens int64, amount float64) {
	t.Helper()
	w, err := s.Begin()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err = w.Record(Call{ID: envelope.NewID("ex"), Engine: "mock", StartedAt: at, EndedAt: at, Status: "ok", Usage: envelope.Usage{InputTokens: tokens}, Cost: envelope.Cost{Amount: amount}}); err != nil {
		t.Fatal(err)
	}
	if err = w.Rollback(nil); err != nil {
		t.Fatal(err)
	}
}

// Un rifiuto riguarda la richiesta che non ci sta, mai il motore.
func TestLocalLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openAt(t)
		time.Sleep(10*24*time.Hour + 10*time.Hour) // 11/01/2000, ore 10
		w, err := s.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer w.Rollback(nil)
		reserve := func(tokens int64, amount float64, l Limits) error {
			return s.Reserve(w.ID(), envelope.NewID("ex"), "mock", time.Now(), time.Hour, tokens, envelope.Cost{Amount: amount}, l)
		}
		l := Limits{DailyTokens: 1000, MonthlyAmount: 10}
		for _, err := range []error{reserve(1001, 0, l), reserve(1, 11, l)} {
			if !errors.Is(err, ErrOverLimit) || errors.Is(err, ErrLimit) {
				t.Fatal(err)
			}
		}
		if err = reserve(900, 0, l); err != nil {
			t.Fatal("la richiesta grande ha bloccato il motore:", err)
		}
		var wait *EngineWait
		if err = reserve(200, 0, l); !errors.As(err, &wait) || time.Until(wait.ResetAt) != time.Minute {
			t.Fatal("spazio occupato da una chiamata in corso", err)
		}
		if err = reserve(50, 0, l); err != nil {
			t.Fatal(err)
		}
		if e, err := s.EngineStatus("mock", l, envelope.Cost{}); err != nil || e.State != "available" {
			t.Fatal(e, err)
		}
		spend(t, s, 1000, 0)
		day := time.Date(2000, 1, 12, 0, 0, 0, 0, time.UTC)
		if err = reserve(1, 0, l); !errors.Is(err, ErrLimit) || !errors.As(err, &wait) || !wait.ResetAt.Equal(day) || strings.Contains(err.Error(), "reset") {
			t.Fatal(err)
		}
		if e, err := s.EngineStatus("mock", l, envelope.Cost{}); err != nil || e.State != "exhausted" || e.Source != "local_limit" || !e.ResetAt.Equal(day) {
			t.Fatal(e, err)
		}
		// Un tetto alzato vale subito.
		if err = reserve(1, 0, Limits{DailyTokens: 5000}); err != nil {
			t.Fatal(err)
		}
		spend(t, s, 0, 10)
		if err = reserve(1, 1, l); !errors.As(err, &wait) || !wait.ResetAt.Equal(time.Date(2000, 2, 1, 0, 0, 0, 0, time.UTC)) {
			t.Fatal(err)
		}
		if e, err := s.EngineState("mock"); err != nil || e.State != "available" {
			t.Fatal("tetto locale salvato", e, err)
		}
	})
}

func TestLateOutcomes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := openAt(t)
		started := time.Now()
		time.Sleep(time.Second)
		for range 2 { // due chiamate insieme, un solo esaurimento
			if err := s.Exhaust("", "codex", started, time.Time{}); !errors.Is(err, adapter.Quota) || !strings.Contains(err.Error(), "harness engines reset codex") {
				t.Fatal(err)
			}
		}
		e, err := s.EngineState("codex")
		if err != nil || time.Until(e.ResetAt) != 15*time.Minute {
			t.Fatal(e, err)
		}
		if err = s.Recovered("codex", started); err != nil {
			t.Fatal(err)
		}
		if e, err = s.EngineState("codex"); err != nil || e.State != "exhausted" {
			t.Fatal("cancellato da una chiamata precedente", e, err)
		}
		if err = s.Recovered("codex", time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if e, err = s.EngineState("codex"); err != nil || e.State != "available" || e.streak != 0 {
			t.Fatal(e, err)
		}
		// L'ora del fornitore è certa: nessun comando da suggerire.
		if err = s.Exhaust("", "codex", time.Now(), time.Now().Add(time.Hour)); strings.Contains(err.Error(), "reset") {
			t.Fatal(err)
		}
	})
}

// Dopo la correzione di un orologio avanti ripartono motore e lavori.
func TestClockBack(t *testing.T) {
	for _, local := range []bool{false, true} {
		s := openAt(t)
		j, err := s.AddJob(Job{Project: DefaultProject, Engine: "mock", Lane: LaneLocal, Request: json.RawMessage("{}")})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = s.NextJob(t.Context(), j.Lane); err != nil {
			t.Fatal(err)
		}
		wait := &EngineWait{Engine: "mock", ResetAt: time.Now().Add(time.Hour), Cause: ErrLimit}
		if !local {
			if err = s.Exhaust("", "mock", time.Now(), wait.ResetAt); !errors.As(err, &wait) {
				t.Fatal(err)
			}
		}
		if err = s.WaitJob(j, wait); err != nil {
			t.Fatal(err)
		}
		if x, _, err := s.NextJob(t.Context(), j.Lane); err != nil || x.ID != "" {
			t.Fatal(x, err)
		}
		future := time.Now().AddDate(1, 0, 0).UTC().Format(time.RFC3339Nano)
		if _, err = s.db.Exec("UPDATE engine_state SET updated_at=?1,reset_at=?1; UPDATE jobs SET updated_at=?1; UPDATE goqite SET timeout=?1", future); err != nil {
			t.Fatal(err)
		}
		if x, _, err := s.NextJob(t.Context(), j.Lane); err != nil || x.ID != j.ID || x.Error != "" {
			t.Fatal(local, x, err)
		}
	}
}

// Un riavvio, necessario per cambiare config.json, ricontrolla i tetti.
func TestRestartRechecksLimit(t *testing.T) {
	s := openAt(t)
	j, err := s.AddJob(Job{Project: DefaultProject, Engine: "mock", Lane: LaneLocal, Request: json.RawMessage("{}")})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.NextJob(t.Context(), j.Lane); err != nil {
		t.Fatal(err)
	}
	if err = s.WaitJob(j, &EngineWait{Engine: "mock", ResetAt: time.Now().Add(time.Hour), Cause: ErrLimit}); err != nil {
		t.Fatal(err)
	}
	if err = s.RecoverJobs(); err != nil {
		t.Fatal(err)
	}
	if x, _, err := s.NextJob(t.Context(), j.Lane); err != nil || x.ID != j.ID || x.Attempts != 1 {
		t.Fatal(x, err)
	}
}
