package api

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

// Il consenso confermato per un motore non passa al ripiego, né in una corsa né
// in un rilancio. Quello generale sì.
func TestConsentBoundToEngine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	st, err := f.s.Store.SaveProject(store.Project{Name: "Chiedi", Cloud: "ask", FallbackEngine: "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	down, fallback := false, 0
	f.engine("claude", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		if down {
			return adapter.Result{}, adapter.Unavailable
		}
		return adapter.Result{Text: "ok", Model: "m"}, nil
	})
	f.engine("gemini", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		fallback++
		return adapter.Result{Text: "ok", Model: "m"}, nil
	})
	last := func(path string, body map[string]any) sse {
		run := f.call(202, "POST", path, body)["run_id"].(string)
		events := f.follow(testToken, run, "")
		return events[len(events)-1]
	}
	id := at(f.ask(map[string]any{"project": st.ID, "prompt": "x", "engine": "mock"}), "identity", "exchange_id").(string)
	for _, path := range []string{"/api/v1/runs", "/api/v1/exchanges/" + id + "/rerun"} {
		body := map[string]any{"project": st.ID, "engine": "claude"}
		if path == "/api/v1/runs" {
			body["prompt"] = "x"
		}
		if m := f.call(409, "POST", path, body); code(m) != "cloud_consent_required" || at(m, "error", "engine") != "claude" {
			t.Fatal(m)
		}
		body["cloud_engine"] = "gemini"
		if m := f.call(409, "POST", path, body); at(m, "error", "engine") != "claude" {
			t.Fatal(m)
		}
		body["cloud_engine"] = "ignoto"
		f.call(400, "POST", path, body)
		body["cloud_engine"] = "claude"
		f.read(403, f.as(f.token("run,read"), "POST", path, body))
		down = false
		if e := last(path, body); e.kind != "RUN_FINISHED" {
			t.Fatal(e)
		}
		down, fallback = true, 0
		if e := last(path, body); e.kind != "RUN_ERROR" || e.data["code"] != "cloud_consent_required" || fallback != 0 {
			t.Fatal("ripiego senza consenso", e, fallback)
		}
		body["allow_cloud"] = true
		if e := last(path, body); e.kind != "RUN_FINISHED" || fallback != 1 {
			t.Fatal(e, fallback)
		}
	}
}

// Appena sotto e appena sopra il limite l'esito comunicato è quello dell'archivio.
func TestBigAnswerOutcome(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	size := 0
	f.engine("qwen", func(_ context.Context, _ adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
		text := strings.Repeat("a", size)
		emit(adapter.Delta{Text: text})
		return adapter.Result{Text: text, Model: "m"}, nil
	})
	try := func(n int) (last Record, total int, committed bool) {
		size = n
		before, err := f.s.Store.Revision()
		if err != nil {
			t.Fatal(err)
		}
		run := f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": "x", "memory_level": "operation"})["run_id"].(string)
		f.s.hub.Wait() // niente indice di ricerca né scadenza: conta solo l'esito
		for _, r := range collect(t, f.s.hub, run) {
			last, total = r, total+len(r.Data)
		}
		after, err := f.s.Store.Revision()
		if err != nil {
			t.Fatal(err)
		}
		return last, total, after > before
	}
	last, total, _ := try(1000)
	edge := maxData - maxFinal - (total - len(last.Data) - 1000)
	seen := map[bool]bool{}
	for _, n := range []int{edge - 64, edge, edge + 1, edge + 64, edge + maxFinal/2, edge + maxFinal, maxData} {
		last, total, committed := try(n)
		if committed != (last.Type == "RUN_FINISHED") || total > maxData {
			t.Fatal(n-edge, last.Type, committed, total)
		}
		seen[committed] = true
	}
	if len(seen) != 2 {
		t.Fatal("limite non attraversato", seen)
	}
}

func TestHubExpiresOnRead(t *testing.T) {
	t.Parallel()
	h := NewHub(t.Context())
	h.keep = 50 * time.Millisecond
	h.Start("a", func(_ context.Context, emit func(string, any)) { emit("N", 1); emit("N", 2) })
	h.Wait()
	n := 0
	err := h.Follow(deadline(t), "a", 0, func(Record) error {
		if n++; n == 1 {
			time.Sleep(2 * h.keep) // scade mentre qualcuno la sta leggendo
		}
		return nil
	})
	if err != nil || n != 2 {
		t.Fatal("lettore già collegato interrotto", n, err)
	}
	if _, ok := h.Owner("a"); ok {
		t.Fatal("corsa scaduta ancora visibile")
	}
	if err = h.Follow(deadline(t), "a", 0, nil); err != ErrRun {
		t.Fatal(err)
	}
}

// Non è parallelo: sostituisce il log del processo.
func TestPanicValueNotLogged(t *testing.T) {
	var b bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&b)
	defer log.SetOutput(previous)
	h := NewHub(t.Context())
	h.Start("corsa-prova", func(context.Context, func(string, any)) { panic("testo riservato") })
	h.Wait()
	if got := b.String(); strings.Contains(got, "riservato") || !strings.Contains(got, "corsa-prova") || !strings.Contains(got, "string") {
		t.Fatal(got)
	}
}

// Il motivo conservato con il lavoro non riporta il messaggio del motore.
func TestJobReason(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w — frase riservata", adapter.Failure)
	if got := Reason(err); got != "Il motore ha restituito un errore." {
		t.Fatal(got)
	}
	if got := describe(err).message; !strings.Contains(got, "riservata") {
		t.Fatal("dettaglio perso per chi ha fatto la richiesta", got)
	}
}

// Il lavoro si chiude con il commit: un arresto subito dopo non lo ripete, e
// uno scambio c'è solo se il lavoro risulta finito.
func TestJobClosedByCommit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := fixtureAt(t, t.Context(), dir)
	for _, level := range []string{"project", "operation"} {
		j, err := f.s.Store.AddJob(store.Job{Project: store.DefaultProject, Lane: "local", Engine: "mock",
			Request: []byte(`{"request":{"prompt":"x","engine":"mock","memory_level":"` + level + `"},"interface":"web","actor":"io"}`)})
		if err != nil {
			t.Fatal(err)
		}
		job, _, err := f.s.Store.NextJob(t.Context(), "local")
		if err != nil || job.ID != j.ID {
			t.Fatal(job, err)
		}
		id, err := f.s.Exec(t.Context(), job)
		if err != nil {
			t.Fatal(err)
		}
		// Qui il processo potrebbe morire: EndJob non è mai stato chiamato.
		if err = f.s.Store.RecoverJobs(); err != nil {
			t.Fatal(err)
		}
		if job, err = f.s.Store.Job(j.ID); err != nil || job.Status != "done" || job.ExchangeID != id || (id == "") != (level == "operation") {
			t.Fatal(level, job, id, err)
		}
		// Un lavoro non più in esecuzione non può salvare un secondo scambio.
		if _, err = f.s.Exec(t.Context(), job); err == nil {
			t.Fatal("scambio doppio")
		}
	}
	if got := list(f.call(200, "GET", "/api/v1/exchanges", nil)); len(got) != 1 {
		t.Fatal(len(got))
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "harness.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var linked int
	if err = db.QueryRow("SELECT count(*) FROM jobs JOIN transactions t ON t.id=transaction_id WHERE t.status='committed'").Scan(&linked); err != nil || linked != 2 {
		t.Fatal(linked, err)
	}
}

// Il lavoro cambia stato fra il controllo della rotta e l'azione: è un conflitto.
func TestJobStateConflict(t *testing.T) {
	t.Parallel()
	for _, err := range []error{store.ErrJobEnded, store.ErrJobRetry} {
		if p := describe(err); p.status != 409 || p.code != "conflict" {
			t.Fatal(p)
		}
	}
}
