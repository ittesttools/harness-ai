package registry

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestInputTypes(t *testing.T) {
	t.Parallel()
	const vista = `"vista":{"type":"openai","url":"http://127.0.0.1:9","input_types":["text","image"]}`
	image := []string{adapter.TextInput, adapter.ImageInput}
	c, _, err := load([]byte(`{"engines":{`+vista+`,"claude":{"input_types":["text"]}}}`), "")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"qwen": false, "codex": true, "claude": false, "gemini": false, "mock": false, "vista": true} {
		if got := c[id].Accepts(image) == nil; got != want || !slices.Contains(c[id].InputTypes, "text") {
			t.Fatal(id, c[id].InputTypes)
		}
	}
	for _, raw := range []string{`"gemini":{"input_types":["text","image"]}`, `"mock":{"input_types":["text","image"]}`, `"codex":{"input_types":["image"]}`, `"codex":{"input_types":["text","audio"]}`, `"codex":{"input_types":null}`} {
		if _, _, err := load([]byte(`{"engines":{`+raw+`}}`), ""); err == nil || !strings.Contains(err.Error(), "input_types") {
			t.Fatal(raw, err)
		}
	}
	off := map[string]string{}
	for _, x := range []struct {
		raw, explicit, def, kind, want, reason string
	}{
		{`"engines":{` + vista + `}`, "", "", "text", "vista", "primo motore adatto agli allegati, saltati: qwen (non accetta immagini), mock (non accetta immagini)"},
		{``, "", "gemini", "code", "codex", "primo motore adatto agli allegati, saltati: gemini (non accetta immagini)"},
		{``, "", "claude", "text", "claude", "predefinito del progetto"},
		{`"routes":[{"engines":["qwen","claude"]}]`, "", "gemini", "text", "claude", "regola 1 (ogni richiesta), saltati: gemini (non accetta immagini), qwen (non accetta immagini)"},
		{`"routes":[{"engines":["qwen"]}]`, "", "", "text", "", "nessun motore adatto: qwen (non accetta immagini)"},
		{``, "qwen", "", "text", "", "qwen non accetta immagini"},
	} {
		c, routes, err := load([]byte("{"+x.raw+"}"), "")
		if err != nil {
			t.Fatal(err)
		}
		e, reason, err := c.Choose(x.explicit, store.Project{DefaultEngine: x.def}, "create", x.kind, image, routes, func(e Entry) (string, error) { return off[e.ID], nil })
		if x.want == "" {
			if !errors.Is(err, ErrAttachment) || !strings.Contains(err.Error(), x.reason) {
				t.Fatal(x, err)
			}
		} else if err != nil || e.ID != x.want || reason != x.reason {
			t.Fatal(x, e.ID, reason, err)
		}
	}
	// Adatti ma spenti: si può riprovare, non è colpa dell'allegato.
	off["codex"], off["claude"] = "spento", "spento"
	c, _, _ = load([]byte("{}"), "")
	if _, _, err = c.Choose("", store.Project{}, "create", "text", image, nil, func(e Entry) (string, error) { return off[e.ID], nil }); !errors.Is(err, adapter.Unavailable) {
		t.Fatal(err)
	}
}
