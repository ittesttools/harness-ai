package registry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalando/go-keyring"
)

// Anche la chiave di un motore arriva dalla cassaforte configurata.
func TestEngineSecretFromVault(t *testing.T) {
	keyring.MockInit()
	defer keyring.MockRestore()
	seen := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
	}))
	defer server.Close()
	dir := t.TempDir()
	cli := filepath.Join(dir, "finta")
	if err := os.WriteFile(cli, []byte("#!/bin/sh\necho chiave-$1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"engines": map[string]any{"mio": map[string]string{"type": "openai", "url": server.URL, "secret": "api"}},
		"vault":   map[string]any{"type": "command", "get": []string{cli, "{ref}"}, "refs": map[string]string{"api": "ID"}},
	})
	c, _, err := load(raw, dir)
	if err != nil {
		t.Fatal(err)
	}
	h := c["mio"].Health(t.Context())
	// Con la macchina carica l'avvio della CLI può superare i 3 secondi concessi.
	for i := 0; i < 5 && h.State != "ok"; i++ {
		h = c["mio"].Health(t.Context())
	}
	if h.State != "ok" || seen != "Bearer chiave-ID" {
		t.Fatal(h, seen)
	}
}
