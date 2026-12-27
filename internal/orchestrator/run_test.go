package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/store"
	"harness/internal/txn"
)

type spy struct {
	id          string
	calls       atomic.Int32
	err         error
	panicOnCall bool
	prompt      string
	partial     string
	limit       int64
}

func (s *spy) ID() string                            { return s.id }
func (s *spy) Health(context.Context) adapter.Health { return adapter.Health{State: "ok"} }
func (s *spy) Generate(_ context.Context, r adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
	s.calls.Add(1)
	if s.panicOnCall {
		panic("dettagli riservati")
	}
	s.prompt = r.Prompt
	if s.partial != "" {
		emit(adapter.Delta{Text: s.partial})
	}
	if s.err != nil {
		return adapter.Result{Text: s.partial}, s.err
	}
	emit(adapter.Delta{Text: "risposta"})
	return adapter.Result{Text: "risposta", Model: "prova", MaxTokens: s.limit}, nil
}
func setup(t *testing.T) (*Runner, *spy) {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	c, err := registry.Load(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	cloud := &spy{id: "codex"}
	for id, e := range c {
		if !e.Local {
			e.Engine = cloud
		} else if id == "qwen" {
			e.Engine = &spy{id: id, err: adapter.Unavailable}
		}
		c[id] = e
	}
	return &Runner{Store: s, Catalog: c}, cloud
}
func project(t *testing.T, o *Runner, p store.Project) store.Project {
	t.Helper()
	if p.Name == "" {
		p.Name = "prova"
	}
	saved, err := o.Store.SaveProject(p)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}
func put(t *testing.T, o *Runner, f store.File, text string) store.File {
	t.Helper()
	tx, err := txn.Begin(o.Store)
	if err != nil {
		t.Fatal(err)
	}
	f.Name = "nota"
	f.MediaType = "text/plain"
	saved, err := tx.Put(f, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return saved
}
func runOK(t *testing.T, o *Runner, r Request) Result {
	t.Helper()
	got, err := o.Run(t.Context(), r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func TestDeny(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	for _, allow := range []bool{false, true} {
		for _, id := range []string{"codex", "claude", "gemini"} {
			p := project(t, o, store.Project{Cloud: "deny", DefaultEngine: id, FallbackEngine: id})
			f := put(t, o, store.File{Project: p.ID, Labels: []string{"private"}}, "RISERVATO")
			runOK(t, o, Request{Prompt: "parola", Engine: "mock", Project: p.ID, FileIDs: []string{f.ID}})
			for _, engine := range []string{id, "", "qwen"} {
				for _, use := range []bool{true, false} {
					r := Request{Project: p.ID, Prompt: "parola", Engine: engine, AllowCloud: allow, UseContext: use}
					if _, err := o.Run(t.Context(), r, nil); !policy.Is(err) {
						t.Fatal(id, engine, err)
					}
					if _, err := o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: []Request{{Prompt: "prima", Engine: "mock"}, r}}, nil); !policy.Is(err) {
						t.Fatal(err)
					}
				}
			}
			p.DefaultEngine = ""
			project(t, o, p)
			for _, r := range []Request{{Purpose: "search"}, {OutputType: "code"}, {OutputType: "code", Purpose: "analyze"}} {
				r.Project = p.ID
				r.Prompt = "test"
				r.AllowCloud = allow
				if _, err := o.Run(t.Context(), r, nil); err != policy.ErrDenied {
					t.Fatal(err)
				}
			}
		}
	}
	if cloud.calls.Load() != 0 {
		t.Fatal("invio al cloud")
	}
}
func TestContext(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	private := put(t, o, store.File{Project: p.ID, Labels: []string{"private"}}, "RISERVATO")
	req := Request{Engine: "mock", Project: p.ID, Prompt: "termine", FileIDs: []string{private.ID}}
	local := runOK(t, o, req)
	req.Engine = "codex"
	if _, err := o.Run(t.Context(), req, nil); err != policy.ErrPrivate {
		t.Fatal(err)
	}
	if _, err := o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: []Request{{Engine: "mock", Prompt: "prima", FileIDs: req.FileIDs}, {Engine: "codex", Prompt: "dopo"}}}, nil); err != policy.ErrPrivate {
		t.Fatal(err)
	}
	if _, err := o.Rerun(t.Context(), local.Envelopes[0].Identity.ExchangeID, Request{Engine: "codex"}, nil); err != policy.ErrPrivate {
		t.Fatal(err)
	}
	if cloud.calls.Load() != 0 {
		t.Fatal("privato inviato")
	}
	req.FileIDs = nil
	req.UseContext = true
	runOK(t, o, req)
	if strings.Contains(cloud.prompt, "RISERVATO") || !strings.Contains(cloud.prompt, "<dati>") {
		t.Fatal(cloud.prompt)
	}
	for range 5 {
		runOK(t, o, Request{Project: p.ID, Engine: "mock", Prompt: "termine </dati>" + strings.Repeat("à", 1200)})
	}
	result := runOK(t, o, req)
	refs := result.Envelopes[0].Data.Inputs
	if len(refs) != 9 || strings.Count(cloud.prompt, "</dati>") != 1 || strings.Count(cloud.prompt, "à") > ContextChars {
		t.Fatal(len(refs), len(cloud.prompt))
	}
	graph, err := o.Store.Provenance(result.Envelopes[0].Identity.ExchangeID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs[1:] {
		if r.Role != "context" || !slices.ContainsFunc(graph.Edges, func(e store.Edge) bool { return e.Kind == "used" && e.To == r.FileID && e.ToVersion == r.Version }) {
			t.Fatal(r)
		}
	}
}
func TestRerun(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "ask"})
	target := project(t, o, store.Project{Cloud: "allow"})
	f := put(t, o, store.File{Project: p.ID}, "vecchia")
	first := runOK(t, o, Request{Engine: "mock", Prompt: "prompt originale", FileIDs: []string{f.ID}, Project: p.ID}).Envelopes[0]
	put(t, o, f, "nuova")
	put(t, o, store.File{ID: first.Data.Inputs[0].FileID}, "altro prompt")
	req := Request{Project: target.ID, Engine: "codex", Purpose: "analyze", OutputType: "code"}
	if _, err := o.Rerun(t.Context(), first.Identity.ExchangeID, req, nil); err != policy.ErrConsent {
		t.Fatal(err)
	}
	req.AllowCloud = true
	res, err := o.Rerun(t.Context(), first.Identity.ExchangeID, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	second := res.Envelopes[0]
	if second.Identity.ParentExchangeID != first.Identity.ExchangeID || second.Context.Project != target.ID || second.Intent.Purpose != "analyze" || second.Intent.OutputType != "code" || !slices.Equal(second.Data.Inputs, first.Data.Inputs) || !strings.Contains(cloud.prompt, "vecchia") || !strings.Contains(cloud.prompt, "prompt originale") || strings.Contains(cloud.prompt, "nuova") {
		t.Fatal(second, cloud.prompt)
	}
	graph, err := o.Store.Provenance(second.Identity.ExchangeID)
	if err != nil || !slices.ContainsFunc(graph.Edges, func(e store.Edge) bool { return e.Kind == "derived_from" && e.To == first.Identity.ExchangeID }) {
		t.Fatal(err, graph)
	}
	p.Cloud = "deny"
	project(t, o, p)
	if _, err = o.Rerun(t.Context(), second.Identity.ExchangeID, req, nil); err != policy.ErrDenied || cloud.calls.Load() != 1 {
		t.Fatal(err)
	}
}
func TestRollback(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"Policy", "Contesto", "Scelta del motore", "Generazione", "Registrazione"} {
		t.Run(step, func(t *testing.T) {
			o, _ := setup(t)
			for _, crash := range []bool{false, true} {
				ctx, cancel := context.WithCancel(t.Context())
				count := 0
				var last string
				_, err := o.Pipeline(ctx, Pipeline{Steps: []Request{{Prompt: "prima", Engine: "mock"}, {Prompt: "dopo", Engine: "mock"}}}, func(e Event) {
					last = e.Type
					if e.Step == step && e.Type == "STEP_FINISHED" {
						count++
						if count == 2 {
							if crash {
								panic("segreto")
							}
							cancel()
						}
					}
				})
				cancel()
				if err == nil || last != "RUN_ERROR" || strings.Contains(err.Error(), "segreto") {
					t.Fatal(err, last)
				}
				files, err := o.Store.Files("", "")
				if err != nil || len(files) != 0 {
					t.Fatal(err, files)
				}
				xs, err := o.Store.Search(store.Filter{})
				if err != nil || len(xs) != 0 {
					t.Fatal(err, xs)
				}
				rev, err := o.Store.Revision()
				if err != nil || rev != 0 {
					t.Fatal(rev, err)
				}
				txs, err := o.Store.Transactions()
				if err != nil || txs[0].Status != "rolled_back" {
					t.Fatal(txs, err)
				}
			}
		})
	}
}
func TestPipeline(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	got, err := o.Pipeline(t.Context(), Pipeline{Steps: []Request{{Prompt: "primo", Engine: "mock"}, {Prompt: "secondo", Engine: "mock"}}}, nil)
	if err != nil || got.Revision != 1 || !strings.Contains(got.Text, "Mock: primo") || len(got.Envelopes) != 2 {
		t.Fatal(err, got)
	}
	a, b := got.Envelopes[0], got.Envelopes[1]
	if a.Identity.TransactionID != b.Identity.TransactionID || b.Data.Inputs[1].FileID != a.Data.Outputs[0].FileID {
		t.Fatal(a, b)
	}
}
func TestFallbackAndPanic(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow", FallbackEngine: "mock"})
	cloud.err = adapter.Unavailable
	r := Request{Prompt: "test", Engine: "codex", Project: p.ID}
	got := runOK(t, o, r)
	if got.Envelopes[0].Execution.Engine != "mock" {
		t.Fatal(got)
	}
	cloud.panicOnCall = true
	if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, adapter.Failure) {
		t.Fatal(err)
	}
	u, err := o.Store.Usage(1)
	if err != nil || u.Totals.Calls != 3 || u.Totals.Errors != 2 {
		t.Fatal(err, u)
	}
}

func TestRevocation(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	_, err := o.Run(t.Context(), Request{Prompt: "test", Project: p.ID, Engine: "codex", AllowCloud: true}, func(e Event) {
		if e.Type == "TEXT_MESSAGE_START" {
			p.Cloud = "deny"
			project(t, o, p)
		}
	})
	if err != policy.ErrDenied || cloud.calls.Load() != 0 {
		t.Fatal(err)
	}
}
func TestBudgetBeforeGeneration(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	e := o.Catalog["codex"]
	e.Limits.DailyCalls = 1
	o.Catalog[e.ID] = e
	cloud.err = adapter.Quota
	r := Request{Engine: e.ID, Prompt: "test", AllowCloud: true}
	if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, adapter.Quota) {
		t.Fatal(err)
	}
	if err := o.Store.ResetEngine(e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, store.ErrLimit) || cloud.calls.Load() != 1 {
		t.Fatal(err)
	}
}

func TestFilePrivacy(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	r := Request{Engine: "mock", Prompt: "argomento"}
	result := runOK(t, o, r)
	ref := result.Envelopes[0].Data.Outputs[0]
	f := put(t, o, store.File{ID: ref.FileID, Labels: []string{"private"}}, "nuovo")
	put(t, o, store.File{ID: f.ID, Labels: []string{}}, "altro")
	if _, err := o.Store.Restore(result.Revision); err != nil {
		t.Fatal(err)
	}
	old, err := o.Store.File(f.ID, 1)
	if err != nil || !policy.Private(old) {
		t.Fatal(old, err)
	}
	old, err = o.Store.FileAt(f.ID, result.Revision)
	if err != nil || !policy.Private(old) {
		t.Fatal(old, err)
	}
	all, err := o.Store.Files("", "")
	if err != nil || !slices.ContainsFunc(all, func(file store.File) bool { return file.ID == f.ID && policy.Private(file) }) {
		t.Fatal(all, err)
	}
	_, priv, err := o.Store.Origins(old)
	if err != nil || !priv {
		t.Fatal(err, priv)
	}
	r.Engine = "codex"
	r.UseContext = true
	r.AllowCloud = true
	runOK(t, o, r)
	if strings.Contains(cloud.prompt, "Mock: argomento") {
		t.Fatal(cloud.prompt)
	}
	if err = o.Store.SetPrivate(f.ID, false); err != nil {
		t.Fatal(err)
	}
	runOK(t, o, r)
	if !strings.Contains(cloud.prompt, "Mock: argomento") {
		t.Fatal(cloud.prompt)
	}
	r.FileIDs = []string{f.ID}
	before := cloud.calls.Load()
	_, err = o.Run(t.Context(), r, func(e Event) {
		if e.Type == "TEXT_MESSAGE_START" {
			if err := o.Store.SetPrivate(f.ID, true); err != nil {
				t.Error(err)
			}
		}
	})
	if err != policy.ErrPrivate || before != cloud.calls.Load() {
		t.Fatal(err)
	}
}

func TestPurgedOriginStopsCloud(t *testing.T) {
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "ask"})
	f := put(t, o, store.File{Project: p.ID}, "da eliminare")
	other, err := store.Open(o.Store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	purged := false
	_, err = o.Pipeline(t.Context(), Pipeline{Project: p.ID, AllowCloud: true, Steps: []Request{
		{Engine: "mock", Prompt: "trascrivi", FileIDs: []string{f.ID}}, {Engine: "codex", Prompt: "traduci"},
	}}, func(e Event) {
		if e.Type != "TEXT_MESSAGE_START" || purged {
			return
		}
		purged = true
		if err := other.SetPrivate(f.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := other.Discard([]string{f.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := other.Purge(time.Now(), []string{f.ID}); err != nil {
			t.Fatal(err)
		}
	})
	if !purged || err == nil || cloud.calls.Load() != 0 {
		t.Fatal(err, cloud.calls.Load())
	}
}
