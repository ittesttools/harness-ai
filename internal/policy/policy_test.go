package policy

import (
	"testing"

	"harness/internal/registry"
	"harness/internal/store"
)

func TestFallback(t *testing.T) {
	t.Parallel()
	cloud := registry.Entry{ID: "claude"}
	local := registry.Entry{ID: "qwen", Local: true}
	for _, mode := range []string{"allow", "deny", "ask"} {
		p := store.Project{Cloud: mode, FallbackEngine: cloud.ID}
		if Fallback(p, local, cloud, true, false) != ErrFallback {
			t.Fatal(mode)
		}
		if Fallback(p, cloud, cloud, true, true) != ErrPrivate {
			t.Fatal(mode)
		}
		if Check(p, local, false, true) != nil {
			t.Fatal(mode)
		}
		p.Archived = true
		if Check(p, local, true, false) != ErrArchived {
			t.Fatal(mode)
		}
	}
	if !Private(store.File{Labels: []string{"dati", " PRIVATE "}}) {
		t.Fatal("etichetta ignorata")
	}
}
