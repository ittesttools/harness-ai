package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// deadline evita che un errore blocchi la prova.
func deadline(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func collect(t *testing.T, h *Hub, id string) []Record {
	t.Helper()
	var out []Record
	if err := h.Follow(deadline(t), id, 0, func(r Record) error { out = append(out, r); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFollowResume(t *testing.T) {
	t.Parallel()
	const total = 2000
	h := NewHub(t.Context())
	half := make(chan struct{})
	resume := make(chan struct{})
	h.Start("a", func(_ context.Context, emit func(string, any)) {
		for i := range total {
			if i == total/2 {
				close(half)
				<-resume
			}
			emit("N", i+1)
		}
	})
	<-half
	ctx := deadline(t)
	stop := errors.New("scollegato")
	var wg sync.WaitGroup
	for client := range 3 {
		wg.Go(func() {
			var seen int64
			// Ogni cliente si scollega a un punto diverso e riprende dall'ultimo ID.
			cut := int64(400 * (client + 1))
			receive := func(r Record) error {
				if r.ID != seen+1 || string(r.Data) != fmt.Sprint(r.ID) || r.Type != "N" {
					return fmt.Errorf("dopo %d ricevuto %d (%s)", seen, r.ID, r.Data)
				}
				seen = r.ID
				if seen == cut {
					return stop
				}
				return nil
			}
			if err := h.Follow(ctx, "a", 0, receive); err != stop {
				t.Error(client, err)
				return
			}
			if err := h.Follow(ctx, "a", seen, receive); err != nil {
				t.Error(client, err)
			}
			if seen != total {
				t.Errorf("cliente %d: %d eventi", client, seen)
			}
		})
	}
	close(resume)
	wg.Wait()
	// Un ID oltre la fine non è un errore: non c'è altro da inviare.
	if err := h.Follow(ctx, "a", total+5, func(r Record) error { return fmt.Errorf("evento %d", r.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := h.Follow(ctx, "assente", 0, nil); err != ErrRun {
		t.Fatal(err)
	}
}

func TestClientLeaves(t *testing.T) {
	t.Parallel()
	h := NewHub(t.Context())
	left := make(chan struct{})
	h.Start("a", func(ctx context.Context, emit func(string, any)) {
		emit("N", 1)
		<-left
		if ctx.Err() != nil {
			emit("ANNULLATA", nil)
		}
		emit("N", 2)
	})
	ctx, cancel := context.WithCancel(deadline(t))
	err := h.Follow(ctx, "a", 0, func(Record) error { cancel(); return nil })
	if err != context.Canceled {
		t.Fatal(err)
	}
	close(left)
	h.Wait()
	if got := collect(t, h, "a"); len(got) != 2 || string(got[1].Data) != "2" {
		t.Fatal(got)
	}
}

func TestSlowClient(t *testing.T) {
	t.Parallel()
	h := NewHub(t.Context())
	h.Start("a", func(_ context.Context, emit func(string, any)) {
		for i := range 100 {
			emit("N", i)
		}
	})
	count := 0
	err := h.Follow(deadline(t), "a", 0, func(Record) error {
		if count == 0 {
			h.Wait() // la corsa finisce mentre il cliente è fermo sul primo evento
		}
		count++
		return nil
	})
	if err != nil || count != 100 {
		t.Fatal(count, err)
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	server, stop := context.WithCancel(t.Context())
	defer stop()
	h := NewHub(server)
	wait := func(ctx context.Context, emit func(string, any)) {
		<-ctx.Done()
		emit("FINE", nil)
	}
	h.Start("a", wait)
	h.Start("b", wait)
	if err := h.Cancel("a"); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, h, "a"); len(got) != 1 || got[0].Type != "FINE" {
		t.Fatal(got)
	}
	if err := h.Cancel("a"); err != nil {
		t.Fatal("corsa già finita", err)
	}
	if err := h.Cancel("assente"); err != ErrRun {
		t.Fatal(err)
	}
	h.mu.Lock()
	active := h.active
	h.mu.Unlock()
	if active != 1 {
		t.Fatal("annullata anche l'altra corsa")
	}
	stop() // la chiusura del server ferma le altre
	h.Wait()
}

func TestRunError(t *testing.T) {
	t.Parallel()
	const internal = `{"message":"errore interno","type":"RUN_ERROR"}`
	h := NewHub(t.Context())
	h.Start("panic", func(_ context.Context, emit func(string, any)) {
		emit("N", 1)
		panic("dettaglio riservato")
	})
	h.Start("json", func(ctx context.Context, emit func(string, any)) {
		emit("N", 1)
		emit("N", func() {})
		<-ctx.Done()
		emit("N", 2)
	})
	for _, id := range []string{"panic", "json"} {
		got := collect(t, h, id)
		if len(got) != 2 || got[1].ID != 2 || got[1].Type != "RUN_ERROR" || string(got[1].Data) != internal {
			t.Fatalf("%s: %+v", id, got)
		}
	}
}

func TestLimit(t *testing.T) {
	t.Parallel()
	h := NewHub(t.Context())
	chunk := strings.Repeat("x", 1<<20-2) // più le virgolette: 1 MiB esatto
	h.Start("a", func(ctx context.Context, emit func(string, any)) {
		for range 7 {
			emit("N", chunk)
		}
		emit("N", chunk[maxFinal:]) // riempie tutto lo spazio non riservato
		if ctx.Err() != nil {
			emit("PRESTO", nil)
		}
		emit("N", 1)
		<-ctx.Done()
		emit("N", 2)
		panic("dopo il limite")
	})
	got := collect(t, h, "a")
	if len(got) != 9 || got[8].Type != "RUN_ERROR" || string(got[8].Data) != `{"message":"risposta troppo grande","type":"RUN_ERROR"}` {
		t.Fatal(len(got), got[len(got)-1].Type)
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	h := NewHub(t.Context())
	quick := func(_ context.Context, emit func(string, any)) { emit("N", 1) }
	release := make(chan struct{})
	h.Start("attiva", func(context.Context, func(string, any)) { <-release })
	for i := range maxFinished + 5 {
		id := fmt.Sprint(i)
		h.Start(id, quick)
		collect(t, h, id)
	}
	h.Start("ultima", quick)
	collect(t, h, "ultima")
	for id, want := range map[string]error{"0": ErrRun, "5": ErrRun, "6": nil, "204": nil, "attiva": nil} {
		if err := h.Cancel(id); err != want {
			t.Errorf("corsa %s: %v", id, err)
		}
	}
	// Un ID già presente non riavvia la corsa.
	h.Start("ultima", func(_ context.Context, emit func(string, any)) { emit("ALTRA", 1) })
	if got := collect(t, h, "ultima"); len(got) != 1 || got[0].Type != "N" {
		t.Fatal(got)
	}
	h.keep = 0
	h.Start("nuova", quick)
	if err := h.Cancel("ultima"); err != ErrRun {
		t.Fatal("corsa scaduta ancora presente", err)
	}
	if err := h.Cancel("attiva"); err != nil {
		t.Fatal("tolta una corsa in atto", err)
	}
	close(release)
	h.Wait()
}

// Le corse finite hanno anche un tetto complessivo di spazio.
func TestRetentionSize(t *testing.T) {
	t.Parallel()
	h := NewHub(t.Context())
	h.room = 250
	for i := range 4 {
		id := fmt.Sprint(i)
		h.StartFor(id, "progetto", func(_ context.Context, emit func(string, any)) { emit("N", strings.Repeat("a", 98)) })
		h.Wait()
	}
	for id, want := range map[string]bool{"0": false, "1": false, "2": true, "3": true} {
		if owner, ok := h.Owner(id); ok != want || ok && owner != "progetto" {
			t.Errorf("corsa %s: %v %q", id, ok, owner)
		}
	}
}
