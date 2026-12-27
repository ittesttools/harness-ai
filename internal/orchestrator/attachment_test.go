package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/store"
)

const pngHead = "\x89PNG\r\n\x1a\n\x00\x01"

// viewer legge gli allegati come farebbe un motore.
type viewer struct {
	spy
	seen []string
	dir  string
}

func (v *viewer) Generate(ctx context.Context, r adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
	v.seen, v.dir = nil, r.Dir
	for _, a := range r.Attachments {
		data, err := os.ReadFile(a.Path)
		if err != nil || filepath.Dir(a.Path) != r.Dir {
			return adapter.Result{}, errors.New("copia assente")
		}
		v.seen = append(v.seen, a.Type+" "+string(data))
	}
	return v.spy.Generate(ctx, r, emit)
}

func TestImages(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	eye := &viewer{spy: spy{id: "codex"}}
	use(o, "codex", eye)
	p := project(t, o, store.Project{Cloud: "allow", DefaultEngine: "gemini", FallbackEngine: "claude"})
	// put registra text/plain: conta il contenuto, non il tipo dichiarato.
	image, note := put(t, o, store.File{Project: p.ID}, pngHead+"foto"), put(t, o, store.File{Project: p.ID}, "appunto")
	r := Request{Project: p.ID, Prompt: "guarda", OutputType: "code", FileIDs: []string{image.ID, note.ID}}

	first := runOK(t, o, r).Envelopes[0]
	if !slices.Equal(eye.seen, []string{"image/png " + pngHead + "foto"}) || !strings.Contains(eye.prompt, "appunto") || strings.Contains(eye.prompt, "PNG") {
		t.Fatalf("%q %q", eye.seen, eye.prompt)
	}
	if _, err := os.Stat(eye.dir); !os.IsNotExist(err) {
		t.Fatal("copie rimaste", err)
	}
	if x := first.Execution; x.Engine != "codex" || !strings.Contains(x.RoutingReason, "gemini (non accetta immagini)") || !slices.Equal(first.Intent.InputTypes, []string{"text", "image"}) || !slices.Contains(first.Data.Inputs, image.Ref("attachment")) {
		t.Fatal(first)
	}
	if u := first.Outcome.Usage; !u.Estimated || u.InputTokens < 1600 {
		t.Fatal("immagine non contata", u)
	}

	// Rilancio: stesse immagini, e un motore che non le accetta resta escluso.
	eye.seen = nil
	if _, err := o.Rerun(t.Context(), first.Identity.ExchangeID, Request{}, nil); err != nil || len(eye.seen) != 1 {
		t.Fatal(err, eye.seen)
	}
	if _, err := o.Rerun(t.Context(), first.Identity.ExchangeID, Request{Engine: "mock"}, nil); !errors.Is(err, registry.ErrAttachment) {
		t.Fatal(err)
	}

	// Catena: il primo passo non parte se il secondo non può avere l'immagine.
	calls := eye.calls.Load()
	steps := []Request{{Prompt: "prima", Engine: "codex"}, {Prompt: "dopo", Engine: "qwen", FileIDs: []string{image.ID}}}
	if _, err := o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: steps}, nil); !errors.Is(err, registry.ErrAttachment) || eye.calls.Load() != calls {
		t.Fatal(err)
	}
	steps[0].FileIDs, steps[1] = []string{image.ID}, Request{Prompt: "dopo", Engine: "mock"}
	if res, err := o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: steps}, nil); err != nil || !slices.Equal(res.Envelopes[1].Intent.InputTypes, []string{"text"}) {
		t.Fatal(res, err)
	}
}

func TestImagePolicy(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	eye := &viewer{spy: spy{id: "codex"}}
	use(o, "codex", eye)
	ask, open := project(t, o, store.Project{Cloud: "ask"}), project(t, o, store.Project{Cloud: "allow", FallbackEngine: "gemini"})
	image := put(t, o, store.File{Project: ask.ID}, pngHead)
	private := put(t, o, store.File{Project: open.ID, Labels: []string{"private"}}, pngHead)
	shared := put(t, o, store.File{Project: open.ID}, pngHead)
	for _, x := range []struct {
		project store.Project
		file    string
		engine  string
		err     error
	}{
		{ask, image.ID, "", policy.ErrConsent}, {ask, image.ID, "codex", policy.ErrConsent}, {open, private.ID, "codex", policy.ErrPrivate},
		{open, image.ID, "codex", policy.ErrDenied}, {open, shared.ID, "qwen", registry.ErrAttachment},
	} {
		r := Request{Project: x.project.ID, Prompt: "guarda", Engine: x.engine, FileIDs: []string{x.file}}
		if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, x.err) {
			t.Fatal(x, err)
		}
		if _, err := o.Preflight(t.Context(), "", r, Carry{}); !errors.Is(err, x.err) && !(x.err == policy.ErrDenied && errors.Is(err, store.ErrNotFound)) {
			t.Fatal(x, err)
		}
	}
	if eye.calls.Load() != 0 {
		t.Fatal("immagine inviata")
	}
	// Il ripiego non accetta immagini: errore, mai una risposta senza l'allegato.
	eye.err = adapter.Unavailable
	r := Request{Project: open.ID, Prompt: "guarda", Engine: "codex", FileIDs: []string{shared.ID}}
	if _, err := o.Run(t.Context(), r, nil); !errors.Is(err, adapter.Unavailable) || !strings.Contains(err.Error(), "gemini non accetta") {
		t.Fatal(err)
	}
}

func TestImageLimits(t *testing.T) {
	t.Parallel()
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	file := func(text string) string { return put(t, o, store.File{Project: p.ID}, text).ID }
	small := file(pngHead)
	for _, x := range []struct {
		ids  []string
		want string // vuoto = accettato
	}{
		{slices.Repeat([]string{small}, adapter.MaxImages), ""}, {slices.Repeat([]string{small}, adapter.MaxImages+1), "8 immagini"},
		{[]string{file(pngHead + strings.Repeat("\x00", adapter.MaxImage-len(pngHead)))}, ""},
		{[]string{file(pngHead + strings.Repeat("\x00", adapter.MaxImage))}, "10 MiB"},
		{[]string{file("ID3\x03\x00\x00")}, "PNG, JPEG, WebP e GIF"}, {[]string{file("\x00\x00\x00\x18ftypmp42")}, "PNG, JPEG, WebP e GIF"},
	} {
		calls := cloud.calls.Load()
		r := Request{Project: p.ID, Prompt: "guarda", Engine: "codex", FileIDs: x.ids}
		_, pre := o.Preflight(t.Context(), "", r, Carry{})
		_, err := o.Run(t.Context(), r, nil)
		if x.want == "" {
			if pre != nil || err != nil {
				t.Fatal(pre, err)
			}
			continue
		}
		for _, err := range []error{pre, err} {
			if !errors.Is(err, registry.ErrAttachment) || !strings.Contains(err.Error(), x.want) {
				t.Fatal(x.want, err)
			}
		}
		if cloud.calls.Load() != calls {
			t.Fatal("motore chiamato")
		}
	}
}

func TestRouteUsesAttachmentSnapshot(t *testing.T) {
	t.Parallel()
	o, _ := setup(t)
	eye := &viewer{spy: spy{id: "codex"}}
	use(o, "codex", eye)
	p := project(t, o, store.Project{Cloud: "allow", DefaultEngine: "mock"})
	image := put(t, o, store.File{Project: p.ID}, pngHead)
	r := Request{Project: p.ID, Prompt: "guarda", FileIDs: []string{image.ID}, OutputType: "code"}
	res, err := o.Run(t.Context(), r, func(e Event) {
		if e.Type == "RUN_STARTED" {
			put(t, o, image, "una versione di solo testo")
		}
	})
	if err != nil || len(eye.seen) != 1 || res.Envelopes[0].Execution.Engine != "codex" {
		t.Fatal(eye.seen, err)
	}
}
