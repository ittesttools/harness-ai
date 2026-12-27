package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/policy"
	"harness/internal/store"
)

// across crea uno scambio in from e lo rilancia in to, sempre in locale.
func across(t *testing.T, o *Runner, from, to store.Project, prompt string) Result {
	t.Helper()
	first := runOK(t, o, Request{Project: from.ID, Engine: "mock", Prompt: prompt})
	res, err := o.Rerun(t.Context(), first.Envelopes[0].Identity.ExchangeID, Request{Project: to.ID, Engine: "mock"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
func noCalls(t *testing.T, cloud *spy) {
	t.Helper()
	if n := cloud.calls.Load(); n != 0 {
		t.Fatal("chiamate al cloud", n)
	}
}

func TestLocalToCloudFallback(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow", FallbackEngine: "codex"})
	if _, err := o.Run(t.Context(), Request{Project: p.ID, Prompt: "test", Engine: "qwen", AllowCloud: true}, nil); err != policy.ErrFallback {
		t.Fatal(err)
	}
	noCalls(t, cloud)
}

// L'origine vietata arriva dal contesto, quindi si conosce solo dopo il primo step.
func TestPreviousOrigins(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	from, to := project(t, o, store.Project{Cloud: "deny"}), project(t, o, store.Project{Cloud: "allow"})
	across(t, o, from, to, "argomento")
	p := Pipeline{Project: to.ID, Steps: []Request{{Prompt: "argomento", Engine: "mock", UseContext: true}, {Prompt: "dopo", Engine: "codex"}}}
	if _, err := o.Pipeline(t.Context(), p, nil); err != policy.ErrDenied {
		t.Fatal(err)
	}
	noCalls(t, cloud)
}
func TestForeignAttachment(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	a, b := project(t, o, store.Project{Cloud: "allow"}), project(t, o, store.Project{Cloud: "allow"})
	f := put(t, o, store.File{Project: a.ID}, "altrui")
	if _, err := o.Run(t.Context(), Request{Project: b.ID, Engine: "mock", Prompt: "test", FileIDs: []string{f.ID}}, nil); err != policy.ErrDenied {
		t.Fatal(err)
	}
}
func TestForeignPrompt(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	from, to := project(t, o, store.Project{Cloud: "allow"}), project(t, o, store.Project{Cloud: "allow"})
	across(t, o, from, to, "argomento")
	refs := runOK(t, o, Request{Project: to.ID, Engine: "codex", Prompt: "argomento", UseContext: true}).Envelopes[0].Data.Inputs
	if len(refs) < 2 {
		t.Fatal("contesto assente")
	}
	for _, r := range refs {
		f, err := o.Store.File(r.FileID, r.Version)
		if err != nil || f.Project != to.ID {
			t.Fatal(f, err)
		}
	}
}
func TestMixedPipeline(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	a, b := project(t, o, store.Project{Cloud: "allow"}), project(t, o, store.Project{Cloud: "allow"})
	first := Request{Project: a.ID, Engine: "codex", Prompt: "prima"}
	for _, second := range []Request{{Project: b.ID}, {Project: a.ID, MemoryLevel: "longterm"}} {
		second.Engine, second.Prompt = "codex", "dopo"
		if _, err := o.Pipeline(t.Context(), Pipeline{Steps: []Request{first, second}}, nil); err != ErrInput {
			t.Fatal(err)
		}
	}
	noCalls(t, cloud)
}

// Un altro processo tiene il lock mentre la prenotazione aspetta e intanto vieta il cloud.
func TestRevocationDuringReservation(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	db, err := sql.Open("sqlite", filepath.Join(o.Store.Dir(), "harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(query string, args ...any) {
		if _, err := conn.ExecContext(context.Background(), query, args...); err != nil {
			t.Error(err)
		}
	}
	done := make(chan struct{})
	_, err = o.Run(t.Context(), Request{Prompt: "test", Project: p.ID, Engine: "codex"}, func(e Event) {
		if e.Type == "TEXT_MESSAGE_START" {
			exec("BEGIN IMMEDIATE")
			exec("UPDATE projects SET cloud='deny' WHERE id=?", p.ID)
			go func() {
				defer close(done)
				time.Sleep(500 * time.Millisecond)
				exec("COMMIT")
			}()
		}
	})
	<-done
	if err != policy.ErrDenied {
		t.Fatal(err)
	}
	noCalls(t, cloud)
}
func TestPrivateResponse(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	f := put(t, o, store.File{Project: p.ID, Labels: []string{"private"}}, "RISERVATO")
	for _, ids := range [][]string{{f.ID}, nil} {
		out := runOK(t, o, Request{Project: p.ID, Engine: "mock", Prompt: "test", FileIDs: ids}).Envelopes[0].Data.Outputs[0]
		saved, err := o.Store.File(out.FileID, out.Version)
		if err != nil || policy.Private(saved) != (ids != nil) {
			t.Fatal(saved, err)
		}
	}
}

func TestConsentPerEngine(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	cloud.err = adapter.Unavailable
	p := project(t, o, store.Project{Cloud: "ask", FallbackEngine: "claude"})
	var asked []string
	var accept string
	o.Confirm = func(_ context.Context, id string) bool {
		asked = append(asked, id)
		return strings.Contains(accept, id)
	}
	for _, test := range []struct {
		accept string
		allow  bool
		err    error
		asked  []string
		calls  int32
	}{
		{"codex", false, policy.ErrConsent, []string{"codex", "claude"}, 1},
		{"codex claude", false, adapter.Unavailable, []string{"codex", "claude"}, 2},
		{"", false, policy.ErrConsent, []string{"codex"}, 0},
		{"", true, adapter.Unavailable, nil, 2},
	} {
		asked, accept = nil, test.accept
		cloud.calls.Store(0)
		_, err := o.Run(t.Context(), Request{Project: p.ID, Engine: "codex", Prompt: "test", AllowCloud: test.allow}, nil)
		if !errors.Is(err, test.err) || !slices.Equal(asked, test.asked) || cloud.calls.Load() != test.calls {
			t.Fatal(test, err, asked, cloud.calls.Load())
		}
	}
}

func TestPipelineValidation(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p, other := project(t, o, store.Project{Cloud: "allow"}), project(t, o, store.Project{Cloud: "allow"})
	private := put(t, o, store.File{Project: p.ID, Labels: []string{"private"}}, "RISERVATO")
	foreign := put(t, o, store.File{Project: other.ID}, "altrui")
	first := Request{Prompt: "prima", Engine: "codex"}
	for _, test := range []struct {
		steps []Request
		err   error
	}{
		{[]Request{first, {Prompt: "dopo", Engine: "inesistente"}}, adapter.Unavailable},
		{[]Request{first, {Prompt: "dopo", Purpose: "errato"}}, ErrInput},
		{[]Request{first, {Prompt: " "}}, ErrInput},
		{[]Request{first, {Prompt: "dopo", Engine: "codex", FileIDs: []string{private.ID}}}, policy.ErrPrivate},
		{[]Request{first, {Prompt: "dopo", Engine: "mock", FileIDs: []string{foreign.ID}}}, policy.ErrDenied},
		{[]Request{first, {Prompt: "in mezzo", Engine: "mock", FileIDs: []string{private.ID}}, first}, policy.ErrPrivate},
	} {
		if _, err := o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: test.steps}, nil); !errors.Is(err, test.err) {
			t.Fatal(test, err)
		}
	}
	noCalls(t, cloud)
	if u, err := o.Store.Usage(1); err != nil || u.Totals.Calls != 0 {
		t.Fatal(u, err)
	}
}

func TestContextSkipsForbidden(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		cloud           string
		allow, included bool
		explicit        error
	}{{"deny", true, false, policy.ErrDenied}, {"ask", false, false, policy.ErrConsent}, {"ask", true, true, nil}, {"allow", false, true, nil}} {
		o, cloud := setup(t)
		from, to := project(t, o, store.Project{Cloud: test.cloud}), project(t, o, store.Project{Cloud: "allow"})
		out := across(t, o, from, to, "argomento").Envelopes[0].Data.Outputs[0]
		r := Request{Project: to.ID, Engine: "codex", Prompt: "argomento", UseContext: true, AllowCloud: test.allow}
		runOK(t, o, r)
		if strings.Contains(cloud.prompt, "Mock: argomento") != test.included {
			t.Fatal(test, cloud.prompt)
		}
		r.FileIDs, r.UseContext = []string{out.FileID}, false
		if _, err := o.Run(t.Context(), r, nil); err != test.explicit {
			t.Fatal(test, err)
		}
	}
}

func TestNoFallbackAfterText(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow", FallbackEngine: "mock"})
	cloud.err, cloud.partial = adapter.Unavailable, "PARZIALE"
	var text string
	_, err := o.Run(t.Context(), Request{Project: p.ID, Prompt: "test", Engine: "codex"}, func(e Event) { text += e.Delta })
	if !errors.Is(err, adapter.Unavailable) || text != "PARZIALE" {
		t.Fatal(err, text)
	}
}

func TestLimitInEnvelope(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	for _, limit := range []int64{0, 77} {
		cloud.limit = limit
		params := runOK(t, o, Request{Prompt: "test", Engine: "codex", AllowCloud: true}).Envelopes[0].Execution.Params
		if got, ok := params["max_tokens"]; ok != (limit > 0) || ok && got != limit {
			t.Fatal(params)
		}
	}
}
