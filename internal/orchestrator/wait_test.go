package orchestrator

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestFallbackKeepsFirstWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o, _ := setup(t) // qwen è spento
		r := Request{Project: project(t, o, store.Project{Cloud: "allow", DefaultEngine: "codex", FallbackEngine: "qwen"}).ID, Prompt: "x"}
		o.Store.Exhaust("", "codex", time.Now(), time.Now().Add(15*time.Minute))
		var wait *store.EngineWait
		if _, err := o.Run(t.Context(), r, nil); !errors.As(err, &wait) || wait.Engine != "codex" {
			t.Fatal(err)
		}
		// Con entrambi esauriti si aspetta chi torna prima.
		o.Store.Exhaust("", "qwen", time.Now(), time.Now().Add(10*time.Hour))
		if _, err := o.Run(t.Context(), r, nil); !errors.As(err, &wait) || wait.Engine != "codex" {
			t.Fatal(err)
		}
		o.Store.ResetEngine("qwen")
		o.Store.Exhaust("", "qwen", time.Now(), time.Now().Add(time.Minute))
		if _, err := o.Run(t.Context(), r, nil); !errors.As(err, &wait) || wait.Engine != "qwen" {
			t.Fatal(err)
		}
	})
}

// Un successo azzera la serie, ma non un esaurimento scoperto durante la chiamata.
func TestSuccessResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o, cloud := setup(t)
		r := Request{Engine: "codex", Prompt: "x", AllowCloud: true}
		for range 2 {
			cloud.err = adapter.Quota
			o.Run(t.Context(), r, nil)
			e, err := o.Store.EngineState("codex")
			if err != nil || time.Until(e.ResetAt) != 15*time.Minute {
				t.Fatal("serie non azzerata", e, err)
			}
			time.Sleep(15 * time.Minute)
			cloud.err = nil
			runOK(t, o, r)
		}
		use(o, "codex", &hook{run: func(context.Context) error {
			time.Sleep(time.Second)
			o.Store.Exhaust("", "codex", time.Now(), time.Now().Add(time.Hour))
			return nil
		}})
		runOK(t, o, r)
		if e, err := o.Store.EngineState("codex"); err != nil || e.State != "exhausted" {
			t.Fatal(e, err)
		}
	})
}
