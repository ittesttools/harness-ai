package api

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestSavedChains(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/api/v1/chains/" + url.PathEscape("Bozza / revisione?")
	steps := map[string]any{"steps": []any{map[string]any{"prompt": "a", "engine": "mock"}, map[string]any{"prompt": "b"}}}
	f.call(200, "PUT", path, steps)
	if got := f.call(200, "GET", "/api/v1/chains", nil); !strings.Contains(fmt.Sprint(got), "Bozza / revisione?") || !strings.Contains(fmt.Sprint(got), "prompt:b") {
		t.Fatal(got)
	}
	f.call(400, "PUT", path, map[string]any{"steps": []any{}})
	f.call(400, "PUT", path, map[string]any{"steps": []any{map[string]any{"prompt": "a", "engine": "ignoto"}, map[string]any{"prompt": "b"}}})
	// Un agente non deve poter cambiare la catena che poi lancia l'utente.
	if w := f.as(f.token("read,run"), "PUT", path, steps); w.Code != 403 {
		t.Fatal(w.Code)
	}
	limited := f.token("read,run,admin", f.project("A", "ask"))
	if w := f.as(limited, "GET", "/api/v1/chains", nil); w.Code != 200 || w.Body.String() != "{\"items\":[]}\n" && w.Body.String() != "{\"items\":[]}" {
		t.Fatal(w.Code, w.Body)
	}
	for _, method := range []string{"PUT", "DELETE"} {
		if w := f.as(limited, method, path, steps); w.Code != 403 {
			t.Fatal(method, w.Code)
		}
	}
	if w := f.as(f.s.Token, "DELETE", path, nil); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	f.call(404, "DELETE", path, nil)
}
