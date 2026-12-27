package orchestrator

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestQuotaRouting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o, cloud := setup(t)
		p := project(t, o, store.Project{Cloud: "ask", DefaultEngine: "codex", FallbackEngine: "mock"})
		r := Request{Project: p.ID, Prompt: "prova", CloudEngine: "codex"}
		cloud.err = adapter.Quota
		for range 2 {
			res := runOK(t, o, r)
			e := res.Envelopes[0].Execution
			if e.Engine != "mock" || !strings.Contains(e.RoutingReason, "quota_exhausted") {
				t.Fatal(e)
			}
		}
		r.Engine = "codex"
		var wait *store.EngineWait
		if _, err := o.Run(t.Context(), r, nil); !errors.As(err, &wait) || time.Until(wait.ResetAt) != 15*time.Minute {
			t.Fatal(err)
		}
		r.Engine = ""
		p.FallbackEngine = "claude"
		project(t, o, p)
		if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, adapter.Quota) || cloud.calls.Load() != 1 {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Minute)
		cloud.err = nil
		if e := runOK(t, o, r).Envelopes[0].Execution; e.Engine != "codex" {
			t.Fatal(e)
		}
		if err := o.Store.Exhaust("", "qwen", time.Now(), time.Time{}); !errors.Is(err, adapter.Quota) {
			t.Fatal(err)
		}
		p.DefaultEngine = "qwen"
		project(t, o, p)
		r.AllowCloud = true
		if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, adapter.Quota) || cloud.calls.Load() != 2 {
			t.Fatal(err)
		}
	})
}
