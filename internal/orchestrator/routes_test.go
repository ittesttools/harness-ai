package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/store"
)

type offline struct{ spy }

func (*offline) Health(context.Context) adapter.Health {
	return adapter.Health{State: "unavailable", Detail: "spento"}
}

// Con Qwen spento una richiesta generica passa al motore dopo, ma verso il cloud
// solo con il consenso.
func TestRouteAround(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	use(o, "qwen", &offline{})
	o.Routes = []registry.Route{{Engines: []string{"qwen", "codex"}}}
	ask := project(t, o, store.Project{Cloud: "ask"})
	r := Request{Project: ask.ID, Prompt: "ciao"}
	if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, policy.ErrConsent) || cloud.calls.Load() != 0 {
		t.Fatal(err)
	}
	plan, err := o.Preflight(t.Context(), "", r, Carry{})
	if !errors.Is(err, policy.ErrConsent) || plan.Engine.ID != "codex" {
		t.Fatal(plan.Engine.ID, err)
	}
	deny := project(t, o, store.Project{Cloud: "deny"})
	if _, err = o.Run(t.Context(), Request{Project: deny.ID, Prompt: "ciao", AllowCloud: true}, nil); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	private := put(t, o, store.File{Project: ask.ID, Labels: []string{"private"}}, "RISERVATO")
	if _, err = o.Run(t.Context(), Request{Project: ask.ID, Prompt: "ciao", FileIDs: []string{private.ID}, AllowCloud: true}, nil); !errors.Is(err, policy.ErrPrivate) || cloud.calls.Load() != 0 {
		t.Fatal(err)
	}
	r.CloudEngine = "codex"
	x := runOK(t, o, r).Envelopes[0].Execution
	if x.Engine != "codex" || x.Local || !strings.Contains(x.RoutingReason, "regola 1") || !strings.Contains(x.RoutingReason, "qwen (non disponibile: spento)") {
		t.Fatal(x)
	}
	// Un motore disattivato non parte nemmeno se richiesto per nome.
	e := o.Catalog["mock"]
	e.Disabled = true
	o.Catalog["mock"] = e
	if _, err = o.Run(t.Context(), Request{Project: ask.ID, Prompt: "ciao", Engine: "mock"}, nil); !errors.Is(err, policy.ErrDisabled) {
		t.Fatal(err)
	}
}

type httpProbe struct {
	spy
	probes int
}

func (e *httpProbe) Health(context.Context) adapter.Health {
	e.probes++
	return adapter.Health{State: "ok"}
}

func TestRouteCloudProbeRequiresConsent(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	e := &httpProbe{spy: spy{id: "nube"}}
	o.Catalog["nube"] = registry.Entry{ID: "nube", Type: adapter.OpenAI, Capabilities: registry.Kinds, Engine: e}
	o.Routes = []registry.Route{{Engines: []string{"nube"}}}
	ask := project(t, o, store.Project{Cloud: "ask"})
	r := Request{Project: ask.ID, Prompt: "prova"}
	plan, err := o.Preflight(t.Context(), "", r, Carry{})
	if !errors.Is(err, policy.ErrConsent) || plan.Engine.ID != "nube" || e.probes != 0 {
		t.Fatal(plan.Engine.ID, e.probes, err)
	}
	r.CloudEngine = "nube"
	if _, err = o.Preflight(t.Context(), "", r, Carry{}); err != nil || e.probes != 1 {
		t.Fatal(e.probes, err)
	}
}
