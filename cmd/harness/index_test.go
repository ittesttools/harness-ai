package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/internal/registry"
	"harness/internal/store"
)

func TestN3Config(t *testing.T) {
	cfg, err := registry.Parse([]byte(`{"semantic":{"url":"http://localhost:9000","model":"finto"}}`))
	if err != nil || cfg.Semantic.Model != "finto" {
		t.Fatal(cfg, err)
	}
	if _, err = registry.ParseSettings([]byte(`{"semantic":{"url":"errato"}}`)); err == nil {
		t.Fatal("configurazione accettata")
	}
	t.Setenv("HARNESS_DATA", t.TempDir())
	var out bytes.Buffer
	c := cli{in: strings.NewReader(""), out: &out, diag: io.Discard}
	if err = c.dispatch(t.Context(), "index", []string{"status"}); err != nil || !strings.Contains(out.String(), "mancanti 0") {
		t.Fatal(out.String(), err)
	}
	if o, err := parse("index", []string{"--rebuild"}); err != nil || !o.flag("rebuild") {
		t.Fatal(o, err)
	}
}

// Il server si ferma subito anche se il servizio dei vettori non risponde.
func TestR15ArrestoConServizioFermo(t *testing.T) {
	asked := make(chan struct{}, 8)
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
		<-r.Context().Done()
	}))
	defer hang.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"notifications":false,"semantic":{"url":"`+hang.URL+`","model":"finto"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cat, err := registry.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := serverLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip("rete locale non disponibile:", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	c := cli{in: strings.NewReader(""), out: io.Discard, diag: io.Discard, store: s, catalog: cat}
	go func() { done <- c.serveOn(ctx, ln, lock) }()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("servizio mai interrogato")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server ancora acceso")
	}
}
