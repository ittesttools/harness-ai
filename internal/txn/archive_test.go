package txn

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"harness/internal/envelope"
	"harness/internal/store"
)

func TestR16RipristinaProvenienza(t *testing.T) {
	s := open(t, t.TempDir())
	f := store.File{Project: store.DefaultProject, Name: "nota", MediaType: "text/plain"}
	a := begin(t, s)
	first := put(t, a, f, "prima versione")
	at := commit(t, a)
	second, err := Save(t.Context(), s, store.File{ID: first.ID}, []byte("seconda versione"))
	check(t, err)
	_, err = Restore(s, at)
	check(t, err)
	restored, err := RestoreFile(t.Context(), s, first.ID, second.Version)
	check(t, err)
	g, err := s.Provenance(first.ID)
	check(t, err)
	if !slices.Contains(g.Edges, store.Edge{From: first.ID, FromVersion: restored.Version, To: first.ID, ToVersion: second.Version, Kind: "derived_from"}) {
		t.Fatal(g)
	}
	result, err := s.ListFiles(t.Context(), store.FileFilter{Text: "seconda versione", Mode: "words"})
	check(t, err)
	if len(result.Items) != 1 || result.Items[0].Version != restored.Version || restored.SHA256 != second.SHA256 {
		t.Fatal(restored, result)
	}
	check(t, s.Verify())
}

func TestHistory(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	pr := envelope.NewID("pr")
	a := begin(t, s)
	p, r, e := exchange(t, a, pr, "caffè", "bicchiere")
	one := commit(t, a)
	g, err := s.Provenance(r.ID)
	check(t, err)
	if len(g.Nodes) != 3 || len(g.Edges) != 3 {
		t.Fatal(g)
	}
	kinds := map[string]bool{}
	for _, edge := range g.Edges {
		kinds[edge.Kind] = true
	}
	if !kinds["generated"] || !kinds["used"] || !kinds["derived_from"] {
		t.Fatal(g)
	}
	if !slices.ContainsFunc(g.Nodes, func(n store.Node) bool { return n.ID == e.Identity.ExchangeID && n.Model == "prova" }) {
		t.Fatal(g)
	}
	for _, q := range []string{"CAFFE", "bicchiere"} {
		list, err := s.Search(store.Filter{Project: pr, Engine: "mock", Query: q, Level: "project"})
		check(t, err)
		if len(list) != 1 || list[0].ExcerptPrompt != "caffè" || list[0].ExcerptResponse != "bicchiere" {
			t.Fatal(list)
		}
	}
	if _, err = s.Discard([]string{r.ID}); !errors.Is(err, store.ErrReferenced) {
		t.Fatal(err)
	}
	if _, err = s.Discard([]string{p.ID}); !errors.Is(err, store.ErrReferenced) {
		t.Fatal(err)
	}
	if _, err = s.Discard([]string{p.ID, e.Identity.ExchangeID}); !errors.Is(err, store.ErrReferenced) {
		t.Fatal(err)
	}
	if rev, err := s.Revision(); err != nil || rev != one {
		t.Fatal(rev, err)
	}
	b := begin(t, s)
	put(t, b, store.File{ID: r.ID}, "nuovo")
	_, _, second := exchange(t, b, pr, "altra", "risposta")
	two := commit(t, b)
	before, err := s.Files(pr, "")
	check(t, err)
	old, err := Restore(s, one)
	check(t, err)
	if old <= two {
		t.Fatal(old)
	}
	f, err := s.File(r.ID, 0)
	check(t, err)
	if f.Version != 1 || !slices.Contains(f.Labels, "private") {
		t.Fatal(f)
	}
	if _, err := s.Exchange(second.Identity.ExchangeID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	hits, err := s.Search(store.Filter{Query: "risposta"})
	check(t, err)
	if len(hits) != 0 {
		t.Fatal(hits)
	}
	undone, err := Restore(s, two)
	check(t, err)
	if undone <= old {
		t.Fatal(undone)
	}
	after, err := s.Files(pr, "")
	check(t, err)
	if !reflect.DeepEqual(before, after) {
		t.Fatal(before, after)
	}
	data, err := s.ReadFile(r.ID, 0)
	check(t, err)
	if string(data) != "nuovo" {
		t.Fatal(string(data))
	}
	hits, err = s.Search(store.Filter{Query: "risposta"})
	check(t, err)
	if len(hits) != 1 {
		t.Fatal(hits)
	}
	if _, err = s.Discard([]string{p.ID, e.Identity.ExchangeID}); !errors.Is(err, store.ErrReferenced) {
		t.Fatal(err)
	}
	_, err = s.Restore(one)
	check(t, err)
	branch := begin(t, s)
	newFile := put(t, branch, store.File{ID: r.ID}, "ramo")
	if newFile.Version != 3 {
		t.Fatal(newFile)
	}
	commit(t, branch)
	graph, err := s.Provenance(r.ID)
	check(t, err)
	if slices.ContainsFunc(graph.Nodes, func(n store.Node) bool { return n.ID == r.ID && n.Version == 2 }) {
		t.Fatal(graph)
	}
	_, err = s.Promote(e.Identity.ExchangeID, "longterm")
	check(t, err)
	x, err := s.Exchange(e.Identity.ExchangeID)
	check(t, err)
	if x.Level != "longterm" || x.Envelope.Context.MemoryLevel != "project" {
		t.Fatal(x)
	}
	_, err = s.Discard([]string{r.ID, p.ID, e.Identity.ExchangeID})
	check(t, err)
	if files, err := s.Files(pr, ""); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	if n, err := s.GC(); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	_, err = s.Restore(two)
	check(t, err)
	check(t, s.Verify())
}

func TestCorruption(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	tx := begin(t, s)
	p, r, _ := exchange(t, tx, envelope.NewID("pr"), "uguale", "uguale")
	commit(t, tx)
	pf, err := s.File(p.ID, 0)
	check(t, err)
	rf, err := s.File(r.ID, 0)
	check(t, err)
	matches, err := filepath.Glob(filepath.Join(s.Dir(), "blobs", "*", "*"))
	check(t, err)
	if len(matches) != 1 || pf.SHA256 != rf.SHA256 {
		t.Fatal(matches)
	}
	check(t, s.Verify())
	check(t, os.WriteFile(matches[0], []byte("guasto"), 0600))
	if err = s.Verify(); !errors.Is(err, store.ErrCorrupt) {
		t.Fatal(err)
	}
	if _, err = s.ReadFile(r.ID, 0); !errors.Is(err, store.ErrCorrupt) {
		t.Fatal(err)
	}
	fix := begin(t, s)
	put(t, fix, store.File{ID: r.ID}, "uguale")
	commit(t, fix)
	check(t, s.Verify())
}

func TestConflict(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	other := open(t, dir)
	tx := begin(t, s)
	_, r, _ := exchange(t, tx, envelope.NewID("pr"), "domanda", "base")
	commit(t, tx)
	a, b := begin(t, s), begin(t, other)
	put(t, a, store.File{ID: r.ID}, "primo")
	commit(t, a)
	content, err := b.Read(r.ID)
	check(t, err)
	if string(content) != "base" {
		t.Fatal("lettura fuori snapshot")
	}
	put(t, b, store.File{ID: r.ID}, "secondo")
	if _, err = b.Commit(); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	content, err = s.ReadFile(r.ID, 0)
	check(t, err)
	if string(content) != "primo" {
		t.Fatal(string(content))
	}
}

func TestConcurrentCommits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	other := open(t, dir)
	const n = 20
	pr := envelope.NewID("pr")
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		db := s
		if i%2 == 1 {
			db = other
		}
		tx := begin(t, db)
		exchange(t, tx, pr, "uguale", fmt.Sprint("risposta ", i))
		wg.Go(func() {
			<-start
			if _, err := tx.Commit(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		<-start
		for range 3 {
			if n, err := other.GC(); err != nil || n != 0 {
				t.Error(n, err)
			}
		}
	})
	close(start)
	wg.Wait()
	rev, err := s.Revision()
	check(t, err)
	if rev != n {
		t.Fatal(rev)
	}
	list, err := s.Search(store.Filter{Project: pr, Query: "risposta"})
	check(t, err)
	if len(list) != n {
		t.Fatal(len(list))
	}
	check(t, other.Verify())
}

func TestEffects(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	tx := begin(t, s)
	for _, kind := range []string{"ok", "errore"} {
		check(t, tx.Effect(store.Effect{Type: kind, Payload: json.RawMessage(`{"a":1}`), Compensation: json.RawMessage(`{"a":0}`)}))
	}
	check(t, s.RunEffects("", func(store.Effect) error { t.Fatal("effetto prematuro"); return nil }))
	commit(t, tx)
	sentinel := errors.New("fallimento")
	calls := 0
	err := s.RunEffects(tx.ID(), func(e store.Effect) error {
		rev, err := s.Revision()
		check(t, err)
		if rev != 1 {
			t.Fatal(rev)
		}
		calls++
		if e.Type == "errore" {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) || calls != 2 {
		t.Fatal(err, calls)
	}
	list, err := s.Effects("")
	check(t, err)
	if len(list) != 2 || list[0].Status != "done" || list[1].Status != "failed" {
		t.Fatal(list)
	}
	check(t, s.Compensate(list[0].ID, func(e store.Effect) error {
		if string(e.Compensation) != `{"a":0}` {
			t.Fatal(e)
		}
		return nil
	}))
	check(t, s.RunEffects("", func(store.Effect) error { t.Fatal("ripetizione"); return nil }))
	list, err = s.Effects("")
	check(t, err)
	if list[0].Status != "compensated" {
		t.Fatal(list)
	}
}

func TestLevelsAndRollback(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	tx := begin(t, s)
	pr := envelope.NewID("pr")
	f := store.File{Project: pr, Name: "test", MediaType: "text/plain", Level: "step"}
	st := put(t, tx, f, "step")
	f.Level = "operation"
	op := put(t, tx, f, "operation")
	check(t, tx.EndStep())
	if _, err := tx.Read(st.ID); err == nil {
		t.Fatal("step rimasto")
	}
	if b, err := tx.Read(op.ID); err != nil || string(b) != "operation" {
		t.Fatal(err)
	}
	commit(t, tx)
	if files, err := s.Files("", ""); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	tx = begin(t, s)
	_, _, e := exchange(t, tx, pr, "uno", "due")
	e.Identity.ExchangeID = envelope.NewID("ex")
	e.Execution.Engine = ""
	if tx.Add(e) == nil {
		t.Fatal("busta non valida accettata")
	}
	check(t, tx.Rollback(errors.New("errore")))
	assertRollback(t, dbReader(t, s.Dir()), tx.ID())
	if rev, err := s.Revision(); err != nil || rev != 1 {
		t.Fatal(rev, err)
	}
	if files, err := s.Files("", ""); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestStepDependencies(t *testing.T) {
	t.Parallel()
	s := open(t, t.TempDir())
	tx := begin(t, s)
	project := envelope.NewID("pr")
	_, _, e := exchange(t, tx, project, "richiesta", "risposta")
	source := put(t, tx, store.File{Project: project, Name: "origine", MediaType: "text/plain", Level: "step"}, "fonte")
	output := put(t, tx, store.File{Project: project, Name: "uscita", MediaType: "text/plain"}, "prodotto")
	e.Identity.ParentExchangeID = e.Identity.ExchangeID
	e.Identity.ExchangeID = envelope.NewID("ex")
	e.Data.Inputs = []envelope.FileRef{source.Ref("prompt")}
	e.Data.Outputs = []envelope.FileRef{output.Ref("response")}
	check(t, tx.Add(e))
	if err := tx.EndStep(); !errors.Is(err, store.ErrReferenced) {
		t.Fatal(err)
	}
	check(t, tx.Promote(source.ID, "project"))
	check(t, tx.EndStep())
	commit(t, tx)
	graph, err := s.Provenance(output.ID)
	check(t, err)
	if !slices.ContainsFunc(graph.Nodes, func(n store.Node) bool { return n.ID == e.Identity.ParentExchangeID }) {
		t.Fatal(graph)
	}
}
