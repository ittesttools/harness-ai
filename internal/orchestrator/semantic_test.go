package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"harness/internal/registry"
	"harness/internal/semantic"
	"harness/internal/store"
)

type modelloN3 struct {
	nome   string
	guasto bool
}

func (m *modelloN3) ID() string   { return m.nome }
func (m *modelloN3) Close() error { return nil }
func (m *modelloN3) Embed(_ context.Context, _ semantic.Kind, texts []string) ([][]float32, error) {
	if m.guasto {
		return nil, semantic.Unavailable
	}
	var vs [][]float32
	for _, text := range texts {
		v := []float32{0, 1}
		if strings.Contains(text, "vettura") || strings.Contains(text, "automobile") {
			v = []float32{1, 0}
		}
		vs = append(vs, v)
	}
	return vs, nil
}

func runnerN3(t *testing.T) (*Runner, *modelloN3) {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	catalog, err := registry.Load(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	model := &modelloN3{nome: "finto"}
	s.UseModel(model)
	return &Runner{Store: s, Catalog: catalog}, model
}

func salvaN3(t *testing.T, o *Runner, text string) string {
	t.Helper()
	r, err := o.Run(t.Context(), Request{Prompt: text, Engine: "mock"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r.Envelopes[0].Identity.ExchangeID
}

func TestN3Indice(t *testing.T) {
	o, m := runnerN3(t)
	s := o.Store
	m.guasto = true
	id := salvaN3(t, o, "vettura")
	if !errors.Is(s.Index(t.Context(), false), semantic.Unavailable) {
		t.Fatal("guasto ignorato")
	}
	if st, err := s.IndexStatus(); err != nil || st.Total != 1 || st.Missing != 1 {
		t.Fatal(st, err)
	}
	m.guasto = false
	for _, name := range []string{"finto", "secondo"} {
		m.nome = name
		if err := s.Index(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if st, err := s.IndexStatus(); err != nil || st.Dimension != 2 || st.Model != name || st.Missing != 0 {
			t.Fatal(st, err)
		}
	}
	x, err := s.Exchange(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Discard([]string{id, x.Envelope.Data.Inputs[0].FileID, x.Envelope.Data.Outputs[0].FileID}); err != nil {
		t.Fatal(err)
	}
	if xs, err := s.Search(store.Filter{Mode: "meaning", Query: "automobile"}); err != nil || len(xs) != 0 {
		t.Fatal(xs, err)
	}
}

func TestN3Ricerca(t *testing.T) {
	o, m := runnerN3(t)
	s := o.Store
	id := salvaN3(t, o, "vettura")
	salvaN3(t, o, "treno")
	if err := s.Index(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"meaning", "auto"} {
		r, err := s.SearchContext(t.Context(), store.Filter{Mode: mode, Query: "automobile", Limit: 1})
		if err != nil || len(r.Items) != 1 || r.Items[0].Envelope.Identity.ExchangeID != id || r.Fallback {
			t.Fatal(r, err)
		}
	}
	if xs, err := s.Search(store.Filter{Query: "treno"}); err != nil || len(xs) != 2 || xs[0].ExcerptPrompt != "treno" {
		t.Fatal(xs, err)
	}
	m.guasto = true
	r, err := s.SearchContext(t.Context(), store.Filter{Query: "treno"})
	if err != nil || !r.Fallback || r.Mode != "words" || len(r.Items) != 1 {
		t.Fatal(r, err)
	}
}

func TestN3Contesto(t *testing.T) {
	o, _ := runnerN3(t)
	s := o.Store
	id := salvaN3(t, o, "inizio "+strings.Repeat("città ", 240)+"vettura")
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
	rev, err := s.Revision()
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []bool{true, false} {
		req := Request{Prompt: "automobile", Project: other.ID}
		if hidden {
			req.Visible = []string{other.ID}
		}
		d := newInputs(req, other)
		if err = o.recall(t.Context(), &d, req, other, o.Catalog["mock"], rev); err != nil {
			t.Fatal(err)
		}
		if hidden && d.count != 0 || !hidden && (d.count != 1 || !strings.Contains(d.render(), "vettura") || strings.Contains(d.render(), "inizio")) {
			t.Fatal(d.render())
		}
	}
}

func TestN3Server(t *testing.T) {
	o, _ := runnerN3(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	go func() { defer close(done); o.Store.RunIndex(ctx, nil) }()
	salvaN3(t, o, "vettura")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		st, err := o.Store.IndexStatus()
		if err != nil {
			t.Fatal(err)
		}
		if st.Total == 1 && st.Missing == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("indicizzazione in ritardo")
}
