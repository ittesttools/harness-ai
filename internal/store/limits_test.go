package store

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"harness/internal/envelope"
)

func TestReservations(t *testing.T) {
	for name, l := range map[string]Limits{"chiamate": {DailyCalls: 3}, "token": {DailyTokens: 30}, "importo": {MonthlyAmount: 0.3}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			a, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			b, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			at := time.Now().UTC()
			cost := envelope.Cost{Basis: "subscription", Currency: "USD", Amount: .1}
			var admitted atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range 16 {
				s := []*Store{a, b}[i%2]
				w, err := s.Begin()
				if err != nil {
					t.Fatal(err)
				}
				wg.Go(func() {
					<-start
					defer func() {
						if err := w.Rollback(errors.New("prova")); err != nil {
							t.Error(err)
						}
					}()
					id := envelope.NewID("ex")
					err := s.Reserve(w.ID(), id, "codex", at, time.Minute, 10, cost, l)
					if errors.Is(err, ErrLimit) {
						return
					}
					if err != nil {
						t.Error(err)
						return
					}
					admitted.Add(1)
					time.Sleep(10 * time.Millisecond)
					u := envelope.Usage{InputTokens: 6, OutputTokens: 4}
					if err = s.Adjust(id, u, cost); err != nil {
						t.Error(err)
					}
					if err = w.Record(Call{Engine: "codex", StartedAt: at, EndedAt: at, Status: "error", Usage: u, Cost: cost}); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			wg.Wait()
			var n int
			if err = a.db.QueryRow("SELECT count(*) FROM reservations").Scan(&n); err != nil || n != 0 || admitted.Load() != 3 {
				t.Fatal(err, n, admitted.Load())
			}
			report, err := b.Usage(1)
			if err != nil || report.Totals.Calls != 3 || report.Totals.InputTokens != 18 || report.Totals.Errors != 3 {
				t.Fatal(report, err)
			}
		})
	}
}
func TestRecoveryResetsReservation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Reserve(w.ID(), "prenotazione", "mock", time.Now(), time.Hour, 99, envelope.Cost{}, Limits{}); err != nil {
		t.Fatal(err)
	}
	w.owner.Close()
	s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err = s.db.QueryRow("SELECT count(*) FROM reservations").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err = s.db.QueryRow("SELECT count(*) FROM events WHERE transaction_id=? AND kind='rolled_back'", w.ID()).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

// Prenotazione e stima della stessa chiamata in corso contano una volta sola.
func TestRunningCallCountsOnce(t *testing.T) {
	t.Parallel()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback(nil)
	at := time.Now().UTC()
	for i, want := range []error{nil, nil, ErrLimit} {
		id := envelope.NewID("ex")
		err = s.Reserve(w.ID(), id, "codex", at, time.Minute, 10, envelope.Cost{}, Limits{DailyCalls: 2})
		if !errors.Is(err, want) {
			t.Fatal(i, err)
		}
		if err == nil {
			if err = w.Start(Call{ID: id, Engine: "codex", StartedAt: at, Usage: envelope.Usage{InputTokens: 10}}); err != nil {
				t.Fatal(err)
			}
		}
	}
}
