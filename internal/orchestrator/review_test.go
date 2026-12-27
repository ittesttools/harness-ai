package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/policy"
	"harness/internal/store"
)

// hook è un motore che esegue una funzione del test.
type hook struct {
	spy
	run func(context.Context) error
}

func (h *hook) Generate(ctx context.Context, r adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
	if err := h.run(ctx); err != nil {
		return adapter.Result{}, err
	}
	return h.spy.Generate(ctx, r, emit)
}
func use(o *Runner, id string, e adapter.Engine) {
	entry := o.Catalog[id]
	entry.Engine = e
	o.Catalog[id] = entry
}

// Una copia fatta mentre il motore scrive deve contare la chiamata avviata.
func TestSnapshotCountsRunningCall(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	copied := filepath.Join(t.TempDir(), "harness.db")
	var before int64
	use(o, "codex", &hook{run: func(context.Context) error {
		_, err := o.Store.Snapshot(copied)
		if u, errUsage := o.Store.Usage(1); errUsage != nil || u.Totals.Calls != before {
			t.Error("stima mostrata come consumo", u, errUsage)
		}
		return err
	}})
	entry := o.Catalog["codex"]
	entry.Limits.DailyCalls = 2
	o.Catalog["codex"] = entry
	r := Request{Engine: "codex", Prompt: "test", AllowCloud: true}
	runOK(t, o, r)
	u, err := o.Store.Usage(1)
	if err != nil || u.Totals.Calls != 1 || u.Totals.Errors != 0 {
		t.Fatal("stima non sostituita dal consuntivo", u, err)
	}
	s, err := store.Open(filepath.Dir(copied))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if u, err = s.Usage(1); err != nil || u.Totals.Calls != 1 || u.Totals.Errors != 1 || u.Totals.OutputTokens != 4096 {
		t.Fatal("chiamata persa nella copia", u, err)
	}
	before = 1
	os.Remove(copied)
	runOK(t, o, r)
	if _, err = o.Run(t.Context(), r, nil); !errors.Is(err, store.ErrLimit) {
		t.Fatal(err)
	}
}

func TestCloudEngineConsent(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "ask", FallbackEngine: "claude"})
	r := Request{Project: p.ID, Engine: "codex", Prompt: "test", CloudEngine: "claude"}
	if _, err := o.Run(t.Context(), r, nil); err != policy.ErrConsent {
		t.Fatal("consenso di un altro motore", err)
	}
	if _, err := o.Preflight(t.Context(), "", r, Carry{}); err != policy.ErrConsent {
		t.Fatal(err)
	}
	noCalls(t, cloud)
	r.CloudEngine = "codex"
	if _, err := o.Preflight(t.Context(), "", r, Carry{}); err != nil {
		t.Fatal(err)
	}
	runOK(t, o, r)
	cloud.calls.Store(0)
	cloud.err = adapter.Unavailable
	if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, policy.ErrConsent) || cloud.calls.Load() != 1 {
		t.Fatal("consenso esteso al ripiego", err, cloud.calls.Load())
	}
	// Il permesso generale invece copre anche il ripiego.
	p.Cloud = "allow"
	project(t, o, p)
	origin := project(t, o, store.Project{Cloud: "ask"})
	first := runOK(t, o, Request{Project: origin.ID, Engine: "mock", Prompt: "test"}).Envelopes[0].Identity.ExchangeID
	r.CloudEngine, r.AllowCloud = "", true
	cloud.calls.Store(0)
	if _, err := o.Rerun(t.Context(), first, r, nil); !errors.Is(err, adapter.Unavailable) || cloud.calls.Load() != 2 {
		t.Fatal(err, cloud.calls.Load())
	}
}

// A consentito → B con un vincolo → C consentito: vale anche il vincolo di B.
func TestRerunChain(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		middle store.Project
		err    error
	}{
		"deny":       {store.Project{Cloud: "deny"}, policy.ErrDenied},
		"ask":        {store.Project{Cloud: "ask"}, policy.ErrConsent},
		"archiviato": {store.Project{Cloud: "allow", Archived: true}, policy.ErrArchived},
		"allow":      {store.Project{Cloud: "allow"}, nil},
	} {
		o, cloud := setup(t)
		a, c := project(t, o, store.Project{Cloud: "allow"}), project(t, o, store.Project{Cloud: "allow"})
		archived := test.middle.Archived
		test.middle.Archived = false
		b := project(t, o, test.middle)
		id := across(t, o, a, b, "originale").Envelopes[0].Identity.ExchangeID
		res, err := o.Rerun(t.Context(), id, Request{Project: c.ID, Engine: "mock"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if archived {
			b.Archived = true
			project(t, o, b)
		}
		last, r := res.Envelopes[0].Identity.ExchangeID, Request{Project: c.ID, Engine: "codex"}
		if _, err = o.Preflight(t.Context(), last, r, Carry{}); err != test.err {
			t.Error(name, "preflight", err)
		}
		if _, err = o.Rerun(t.Context(), last, r, nil); err != test.err {
			t.Error(name, "corsa", err)
		}
		if test.err != nil {
			noCalls(t, cloud)
		}
	}
}

// Il motore cita la seconda riga della richiesta e un allegato: nell'errore e
// nel registro restano solo codice e spiegazione.
func TestRegistryWithoutPrompt(t *testing.T) {
	t.Parallel()
	if out, err := exec.Command("/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput(); err != nil {
		t.Skipf("sandbox-exec non utilizzabile qui: %s", out)
	}
	o, _ := setup(t)
	path := filepath.Join(t.TempDir(), "finto")
	body := "#!/bin/sh\ncat >/dev/null\n" + `echo '{"type":"turn.failed","error":{"message":"invalid input: frase riservata, nota allegata"}}'` + "\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	use(o, "codex", adapter.New(adapter.Options{ID: "codex", Type: adapter.Codex, Path: path, Data: o.Store.Dir(), Timeout: 20 * time.Second}))
	f := put(t, o, store.File{Project: store.DefaultProject}, "nota allegata")
	for _, level := range []string{"step", "project"} {
		_, err := o.Run(t.Context(), Request{Engine: "codex", Prompt: "traduci\nfrase riservata", FileIDs: []string{f.ID}, MemoryLevel: level, AllowCloud: true}, nil)
		if !errors.Is(err, adapter.Failure) || strings.Contains(err.Error(), "riservata") || strings.Contains(err.Error(), "allegata") {
			t.Fatal("il testo del motore non deve uscire nemmeno verso chi ha fatto la richiesta", err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(o.Store.Dir(), "harness.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT coalesce(error,'') FROM transactions WHERE status='rolled_back' UNION ALL SELECT error FROM events WHERE kind='rolled_back' UNION ALL SELECT error FROM engine_usage")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for ; rows.Next(); n++ {
		var text string
		if err = rows.Scan(&text); err != nil || text != "engine_error — errore del motore" {
			t.Fatal(text, err)
		}
	}
	if n != 6 {
		t.Fatal(n)
	}
}

func TestPipelineSizeBeforeFirstStep(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	f := put(t, o, store.File{Project: p.ID}, "allegato")
	first := Request{Prompt: "prima", Engine: "codex"}
	for _, second := range []Request{
		{Prompt: "con\x00nul"}, {Prompt: "codifica \xff errata"},
		{Prompt: strings.Repeat("a", MaxInput-4), FileIDs: []string{f.ID}},
	} {
		second.Engine = "mock"
		if _, err := o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: []Request{first, second}}, nil); err != ErrInput {
			t.Fatal(err)
		}
	}
	noCalls(t, cloud)
}

// Corse e ripieghi si contendono lo stesso posto per le generazioni locali.
func TestLocalOneAtATime(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	o.Local = make(chan struct{}, 1)
	cloud.err = adapter.Unavailable
	p := project(t, o, store.Project{Cloud: "allow", FallbackEngine: "qwen"})
	var active, peak atomic.Int32
	use(o, "qwen", &hook{run: func(context.Context) error {
		peak.Store(max(peak.Load(), active.Add(1)))
		time.Sleep(200 * time.Millisecond)
		active.Add(-1)
		return nil
	}})
	errs := make(chan error, 4)
	for _, engine := range []string{"qwen", "codex", "codex", "qwen"} {
		go func() {
			_, err := o.Run(t.Context(), Request{Project: p.ID, Engine: engine, Prompt: "test"}, nil)
			errs <- err
		}()
	}
	for range 4 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if peak.Load() != 1 {
		t.Fatal("generazioni locali insieme", peak.Load())
	}
	// Chi aspetta il posto si può annullare.
	o.Local <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := o.Run(ctx, Request{Engine: "qwen", Prompt: "test"}, nil); !errors.Is(err, adapter.Timeout) {
		t.Fatal(err)
	}
}
