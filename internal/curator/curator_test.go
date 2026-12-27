package curator

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/store"
)

// tx raccoglie i contenuti da pubblicare in un'unica transazione.
type tx struct {
	w      *store.Workspace
	files  []store.File
	exs    []envelope.Envelope
	closed bool
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}

func begin(t *testing.T, s *store.Store) *tx {
	t.Helper()
	w, err := s.Begin()
	check(t, err)
	x := &tx{w: w}
	t.Cleanup(func() {
		if !x.closed {
			_ = x.w.Rollback(nil) // una pubblicazione fallita ha già chiuso il workspace
		}
	})
	return x
}

func (x *tx) put(t *testing.T, f store.File, content string) store.File {
	t.Helper()
	if f.ID == "" {
		f.ID = envelope.NewID("fl") // gli ID dei file seguono lo schema dell'envelope
	}
	v, err := x.w.NextVersion(f.ID)
	check(t, err)
	f.Version = v
	p := x.w.StagePath(f)
	check(t, os.MkdirAll(filepath.Dir(p), 0o755))
	check(t, os.WriteFile(p, []byte(content), 0o644))
	x.files = append(x.files, f)
	return f
}

func (x *tx) commit(t *testing.T) int64 {
	t.Helper()
	r, err := x.w.Commit(store.Batch{Files: x.files, Exchanges: x.exs})
	check(t, err)
	x.closed = true
	return r
}

// exchange pubblica uno scambio con un prompt, una risposta e le origini dirette.
func exchange(t *testing.T, x *tx, project, q, a string) (store.File, store.File, string) {
	t.Helper()
	f := store.File{Project: project, Name: "testo", MediaType: "text/plain", Level: "project"}
	p := x.put(t, f, q)
	r := x.put(t, f, a)
	ts := time.Now().UTC()
	e := envelope.Envelope{
		SchemaVersion: "1.0",
		Identity:      envelope.Identity{ExchangeID: envelope.NewID("ex"), TransactionID: x.w.ID(), TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("a", 16)},
		Context:       envelope.Context{Interface: "cli", Actor: "io", Project: project, MemoryLevel: "project"},
		Intent:        envelope.Intent{Purpose: "analyze", InputTypes: []string{"text"}, OutputType: "text"},
		Execution:     envelope.Execution{Engine: "mock", Provider: "locale", Model: "prova", Local: true, Params: map[string]any{}, Extensions: []any{}, RoutingReason: "test"},
		Data:          envelope.Data{Inputs: []envelope.FileRef{p.Ref("prompt")}, Outputs: []envelope.FileRef{r.Ref("response")}},
		Outcome:       envelope.Outcome{Status: "ok", StartedAt: ts, EndedAt: ts, Usage: envelope.Usage{InputTokens: 17, OutputTokens: 19}, Cost: envelope.Cost{Basis: "local", Currency: "EUR"}, ContentCredentials: []any{}},
	}
	x.exs = append(x.exs, e)
	return p, r, e.Identity.ExchangeID
}

func byID(list []store.Candidate) map[string]store.Candidate {
	out := map[string]store.Candidate{}
	for _, c := range list {
		out[c.ID] = c
	}
	return out
}

// TestStepRule: il livello step è sempre candidato, senza attendere alcun giorno.
func TestStepRule(t *testing.T) {
	c := store.Candidate{ID: "fi_step", Kind: "file", Level: "step", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	reason, ok := reasonFor(c, Defaults(), nil, time.Now())
	if !ok || reason != "Dato di uno step concluso" {
		t.Fatalf("atteso candidato da step, ottenuto %q %v", reason, ok)
	}
	c.Level = "operation"
	if _, ok := reasonFor(c, Defaults(), nil, time.Now()); ok {
		t.Fatal("un dato nuovo non è candidato")
	}
	c.Level = "longterm"
	if _, ok := reasonFor(c, Defaults(), nil, time.Now()); ok {
		t.Fatal("un longterm nuovo non è candidato")
	}
}

// TestOperationRule: il livello operazione scade dopo OperationDays.
func TestOperationRule(t *testing.T) {
	now := time.Now().UTC()
	c := store.Candidate{ID: "fi_op", Kind: "file", Level: "operation", CreatedAt: now.Add(-8 * 24 * time.Hour).Format(time.RFC3339Nano)}
	reason, ok := reasonFor(c, Defaults(), nil, now)
	if !ok || !strings.HasPrefix(reason, "Livello operazione, scaduto da") {
		t.Fatalf("atteso motivo operazione, ottenuto %q %v", reason, ok)
	}
	c.CreatedAt = now.Add(-2 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, ok := reasonFor(c, Defaults(), nil, now); ok {
		t.Fatal("operazione troppo recente non è candidata")
	}
}

// TestArchivedProject: un progetto archiviato rende candidati i suoi dati.
func TestArchivedProject(t *testing.T) {
	s := open(t, t.TempDir())
	p, err := s.SaveProject(store.Project{Name: "Da archiviare"})
	check(t, err)
	x := begin(t, s)
	x.put(t, store.File{Project: p.ID, Name: "vecchio.txt", MediaType: "text/plain", Level: "project"}, "dati vecchi")
	x.commit(t)
	// il progetto si archivia dopo la pubblicazione: i dati non si scrivono in un progetto archiviato
	p.Archived = true
	if _, err = s.SaveProject(p); err != nil {
		t.Fatal(err)
	}

	list, err := Candidates(s, Defaults(), time.Now().Add(40*24*time.Hour))
	check(t, err)
	if len(list) != 1 || list[0].Reason != "Progetto archiviato" || list[0].Kind != "file" {
		t.Fatalf("atteso un candidato da progetto archiviato, ottenuto %+v", list)
	}
	if list[0].Preview != "vecchio.txt" || list[0].Bytes <= 0 {
		t.Fatalf("anteprima o dimensione errate: %+v", list[0])
	}
}

// TestLongtermReview: il longterm va rivisto dopo LongtermReviewDays.
func TestLongtermReview(t *testing.T) {
	s := open(t, t.TempDir())
	x := begin(t, s)
	f := x.put(t, store.File{Project: store.DefaultProject, Name: "lungo.txt", MediaType: "text/plain", Level: "project"}, "conservato")
	x.commit(t)
	_, err := s.Promote(f.ID, "longterm")
	check(t, err)

	list, err := Candidates(s, Defaults(), time.Now().Add(200*24*time.Hour))
	check(t, err)
	if len(list) != 1 || !strings.HasPrefix(list[0].Reason, "Da rivedere: conservato da") {
		t.Fatalf("atteso un candidato da rivedere, ottenuto %+v", list)
	}
	recent, err := Candidates(s, Defaults(), time.Now())
	check(t, err)
	if len(recent) != 0 {
		t.Fatalf("un longterm nuovo non è candidato: %+v", recent)
	}
}

// TestNotDeletable: un file vecchio usato da uno scambio conservato non si scarta.
func TestNotDeletable(t *testing.T) {
	s := open(t, t.TempDir())
	x := begin(t, s)
	_, p, id := exchange(t, x, store.DefaultProject, "domanda", "risposta")
	x.commit(t)
	_, err := s.Promote(id, "longterm")
	check(t, err)

	list, err := Candidates(s, Defaults(), time.Now().Add(200*24*time.Hour))
	check(t, err)
	c := byID(list)
	cand, ok := c[id]
	if !ok {
		t.Fatalf("atteso lo scambio tra i candidati: %+v", list)
	}
	if cand.Deletable {
		t.Fatal("lo scambio è usato da un file conservato: non eliminabile")
	}
	if !slices.Contains(cand.UsedBy, p.ID) {
		t.Fatalf("attesa origine diretta %s in %+v", p.ID, cand.UsedBy)
	}
	if _, err := Closure(list, []string{id}); !errors.Is(err, ErrNotDeletable) {
		t.Fatalf("atteso ErrNotDeletable, ottenuto %v", err)
	}
	if _, err := Closure(list, []string{"fi_sconosciuto"}); !errors.Is(err, ErrNotCandidate) {
		t.Fatalf("atteso ErrNotCandidate, ottenuto %v", err)
	}
}

// TestDeletableClosure: file e scambio scaduti si scartano insieme.
func TestDeletableClosure(t *testing.T) {
	s := open(t, t.TempDir())
	p, err := s.SaveProject(store.Project{Name: "Da archiviare"})
	check(t, err)
	x := begin(t, s)
	in, out, id := exchange(t, x, p.ID, "domanda", "risposta")
	x.commit(t)
	p.Archived = true
	if _, err = s.SaveProject(p); err != nil {
		t.Fatal(err)
	}

	list, err := Candidates(s, Defaults(), time.Now().Add(40*24*time.Hour))
	check(t, err)
	c := byID(list)
	for _, id := range []string{in.ID, out.ID, id} {
		if cand, ok := c[id]; !ok || !cand.Deletable {
			t.Fatalf("atteso %s eliminabile tra i candidati: %+v", id, list)
		}
	}
	if !slices.Contains(c[in.ID].UsedBy, id) {
		t.Fatalf("atteso %s tra chi usa %s: %+v", id, in.ID, c[in.ID].UsedBy)
	}
	group, err := Closure(list, []string{id})
	check(t, err)
	if len(group) != 2 || slices.Contains(group, in.ID) {
		t.Fatalf("attesi solo scambio e risposta, ottenuto %v", group)
	}
	orphans := Orphans(list, group)
	if !slices.Equal(orphans, []string{in.ID}) {
		t.Fatalf("attesa la richiesta tra le origini proposte, ottenuto %v", orphans)
	}
	group = append(group, orphans...)
	if _, err := s.Discard(group); err != nil {
		t.Fatalf("scarto insieme fallito: %v", err)
	}
	rest, err := s.Visible()
	check(t, err)
	for _, c := range rest {
		if slices.Contains(group, c.ID) {
			t.Fatalf("%s ancora visibile dopo lo scarto", c.ID)
		}
	}
}

// Un file conservato deriva da uno scaduto: l'origine non si propone come eliminabile.
func TestDerivedFileKeepsOrigin(t *testing.T) {
	s := open(t, t.TempDir())
	x := begin(t, s)
	in, out, id := exchange(t, x, store.DefaultProject, "domanda", "risposta")
	x.commit(t)
	for _, v := range []string{in.ID, id} {
		_, err := s.Promote(v, "longterm")
		check(t, err)
	}
	list, err := Candidates(s, Defaults(), time.Now().Add(200*24*time.Hour))
	check(t, err)
	c := byID(list)[in.ID]
	if c.Deletable || !slices.Contains(c.UsedBy, out.ID) || !slices.Contains(c.UsedBy, id) {
		t.Fatalf("origine di un file conservato proposta per lo scarto: %+v", c)
	}
}

// Scegliere solo la richiesta porta con sé chi la usa.
func TestClosureFollowsUsers(t *testing.T) {
	s := open(t, t.TempDir())
	x := begin(t, s)
	in, _, _ := exchange(t, x, store.DefaultProject, "domanda", "risposta")
	x.commit(t)
	list, err := s.Visible()
	check(t, err)
	for i := range list {
		list[i].Deletable = true
	}
	group, err := Closure(list, []string{in.ID})
	check(t, err)
	if len(group) != 3 {
		t.Fatalf("chiusura incompleta: %v", group)
	}
	_, err = s.Discard(group)
	check(t, err)
}

// In un progetto archiviato il lungo termine segue comunque la sua soglia.
func TestArchivedLongterm(t *testing.T) {
	now := time.Now()
	c := store.Candidate{Level: "longterm", Project: "p", CreatedAt: now.AddDate(0, 0, -40).UTC().Format(time.RFC3339Nano)}
	if reason, ok := reasonFor(c, Defaults(), map[string]bool{"p": true}, now); ok {
		t.Fatalf("lungo termine proposto troppo presto: %s", reason)
	}
}
