package txn

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/store"
)

func TestCommitGuards(t *testing.T) {
	for _, name := range []string{"restore", "input_futuro", "altro_progetto", "ciclo", "padre_invisibile", "output_vecchio", "durata"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := open(t, t.TempDir())
			project := envelope.NewID("pr")
			seed := begin(t, s)
			_, _, parent := exchange(t, seed, project, "base", "base")
			f := put(t, seed, store.File{Project: project, Name: "test", MediaType: "text/plain"}, "uno")
			rev := commit(t, seed)
			if name == "restore" {
				change := begin(t, s)
				put(t, change, store.File{ID: f.ID}, "due")
				commit(t, change)
				tx := begin(t, s)
				put(t, tx, store.File{ID: f.ID}, "tre")
				_, err := s.Restore(rev)
				check(t, err)
				if _, err = tx.Commit(); !errors.Is(err, store.ErrConflict) {
					t.Fatal(err)
				}
				return
			}
			if name == "padre_invisibile" {
				_, err := s.Restore(0)
				check(t, err)
			}
			tx := begin(t, s)
			_, output, _ := exchange(t, tx, project, "test", "test")
			e := &tx.batch.Exchanges[0]
			var want error
			var message string
			switch name {
			case "input_futuro":
				other := begin(t, s)
				later := put(t, other, store.File{Project: project, Name: "futuro", MediaType: "text/plain"}, "futuro")
				commit(t, other)
				e.Data.Inputs = append(e.Data.Inputs, later.Ref("attachment"))
				want = store.ErrConflict
			case "altro_progetto":
				foreign := put(t, tx, store.File{Project: envelope.NewID("pr"), Name: "altro", MediaType: "text/plain"}, "altro")
				e.Data.Inputs = append(e.Data.Inputs, foreign.Ref("attachment"))
				want = store.ErrReferenced
			case "ciclo":
				e.Data.Inputs = append(e.Data.Inputs, output.Ref("attachment"))
				message = "ciclo nella provenienza"
			case "padre_invisibile":
				e.Identity.ParentExchangeID = parent.Identity.ExchangeID
				want = store.ErrReferenced
			case "output_vecchio":
				// Supera il controllo preliminare di durata per isolare il vincolo SQL.
				tx.batch.Checkpoint = func(point string) error {
					if point == store.AfterBlobs {
						e.Data.Outputs[0] = f.Ref("response")
					}
					return nil
				}
				message = "output esterno alla transazione"
			case "durata":
				// Un'operazione non persistente non arriva ai controlli degli archi SQL.
				tx.batch.Files[0].Level = "step"
				tx.batch.Files[1].Level = "operation"
				e.Context.MemoryLevel = "operation"
				want = store.ErrReferenced
			}
			_, err := tx.Commit()
			if err == nil || want != nil && !errors.Is(err, want) || message != "" && !strings.Contains(err.Error(), message) {
				t.Fatal(err)
			}
		})
	}
}

func TestStepIsolation(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	tx := begin(t, s)
	_, r, _ := exchange(t, tx, envelope.NewID("pr"), "test", "contenuto")
	for _, file := range []string{"owner", "call-log.json", "call-falso.json", r.StageName()} {
		data := "[]"
		if file == "call-falso.json" {
			data = `{"Engine":"falso","Status":"ok","StartedAt":"2026-01-01T00:00:00Z","EndedAt":"2026-01-01T00:00:01Z"}`
		}
		check(t, os.WriteFile(filepath.Join(tx.Dir(), file), []byte(data), 0600))
	}
	commit(t, tx)
	got, err := s.ReadFile(r.ID, 1)
	check(t, err)
	if string(got) != "contenuto" {
		t.Fatal(string(got))
	}
	var n int
	check(t, dbReader(t, s.Dir()).QueryRow("SELECT count(*) FROM engine_usage").Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
}
func TestOnlyIndexUTF8Text(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	for _, media := range []string{"image/png", "text/plain"} {
		tx := begin(t, s)
		raw := "marcatore"
		if media == "text/plain" {
			raw += "\xff"
		}
		_, _, e := exchange(t, tx, envelope.NewID("pr"), "richiesta", raw)
		tx.batch.Files[1].MediaType = media
		tx.batch.Exchanges[0].Data.Outputs[0].MediaType = media
		commit(t, tx)
		x, err := s.Exchange(e.Identity.ExchangeID)
		check(t, err)
		if x.ExcerptResponse != "" || x.ExcerptPrompt != "richiesta" {
			t.Fatal(x)
		}
	}
	xs, err := s.Search(store.Filter{Query: "marcatore"})
	check(t, err)
	if len(xs) != 0 {
		t.Fatal(xs)
	}
	if _, err = s.Search(store.Filter{Query: "a\x00b"}); err == nil || !strings.Contains(err.Error(), "NUL") {
		t.Fatal(err)
	}
	tx := begin(t, s)
	f := put(t, tx, store.File{Project: envelope.NewID("pr"), Name: "x", MediaType: "text/plain"}, "x")
	commit(t, tx)
	_, err = s.Discard([]string{f.ID, f.ID})
	check(t, err)
}
func TestEffectWait(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	other := open(t, s.Dir())
	makeEffect := func() string {
		tx := begin(t, s)
		check(t, tx.Effect(store.Effect{Type: "test", Payload: json.RawMessage("{}")}))
		commit(t, tx)
		return tx.ID()
	}
	a := makeEffect()
	started, release := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- s.RunEffects(a, func(store.Effect) error { close(started); <-release; return nil }) }()
	<-started
	b := makeEffect()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	err := other.CompensateContext(ctx, 1, func(store.Effect) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		close(release)
		t.Fatal(err)
	}
	go func() { second <- other.RunEffects(b, func(store.Effect) error { return nil }) }()
	select {
	case err := <-second:
		close(release)
		t.Fatal("uscita prematura", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	check(t, <-first)
	check(t, <-second)
	effects, err := s.Effects("")
	check(t, err)
	if len(effects) != 2 || effects[0].Status != "done" || effects[1].Status != "done" {
		t.Fatal(effects)
	}
}
