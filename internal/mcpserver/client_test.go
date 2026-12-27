package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testRunID = "ru_01234567-89ab-cdef-0123-456789abcdef"
	testToken = "token-segreto"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, testToken)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func sse(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e)
		b.WriteString("\n\n")
	}
	return b.String()
}

func TestRunCorsaCompleta(t *testing.T) {
	var mu sync.Mutex
	var cloud []bool
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			cloud = append(cloud, body["allow_cloud"].(bool))
			mu.Unlock()
			fmt.Fprintf(w, `{"run_id":%q}`, testRunID)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/"+testRunID+"/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, sse(
				"event: TEXT_MESSAGE_START\ndata: {}",
				`event: TEXT_MESSAGE_CONTENT`+"\n"+`data: {"delta":"ciao"}`,
				`event: TEXT_MESSAGE_CONTENT`+"\n"+`data: {"delta":" mondo"}`,
				`event: CUSTOM`+"\n"+`data: {"name":"envelope","value":{"execution":{"engine":"ollama"},"identity":{"exchange_id":"ex_1","transaction_id":"tx_1"}}}`,
				"event: RUN_FINISHED\ndata: {}",
			))
		default:
			http.NotFound(w, r)
		}
	})
	res, err := newTestClient(t, h).run(context.Background(), "/runs", map[string]any{"prompt": "ciao"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Text != "ciao mondo" || res.Engine != "ollama" || res.ExchangeID != "ex_1" || res.TransactionID != "tx_1" {
		t.Fatalf("esito inatteso: %+v", res)
	}
	if len(cloud) != 1 || !cloud[0] {
		t.Fatalf("allow_cloud inatteso: %v", cloud)
	}
}

func TestRunErrore(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			fmt.Fprintf(w, `{"run_id":%q}`, testRunID)
			return
		}
		fmt.Fprint(w, sse(`event: RUN_ERROR`+"\n"+`data: {"message":"motore non disponibile"}`))
	})
	_, err := newTestClient(t, h).run(context.Background(), "/runs", nil)
	if err == nil || err.Error() != "motore non disponibile" {
		t.Fatalf("errore inatteso: %v", err)
	}
}

func TestRunRipetizioneSenzaConsenso(t *testing.T) {
	var mu sync.Mutex
	var cloud []bool
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fmt.Fprint(w, sse("event: RUN_FINISHED\ndata: {}"))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		allow, _ := body["allow_cloud"].(bool)
		cloud = append(cloud, allow)
		mu.Unlock()
		if allow {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":"cloud_consent_required","message":"consenso al cloud necessario"}}`)
			return
		}
		fmt.Fprintf(w, `{"run_id":%q}`, testRunID)
	})
	if _, err := newTestClient(t, h).run(context.Background(), "/runs", nil); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(cloud) != 2 || cloud[0] != true || cloud[1] != false {
		t.Fatalf("ripetizione inattesa: %v", cloud)
	}
}

func TestStreamRipresaConLastEventID(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			fmt.Fprintf(w, `{"run_id":%q}`, testRunID)
			return
		}
		last := r.Header.Get("Last-Event-ID")
		mu.Lock()
		seen = append(seen, last)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if last == "" {
			fmt.Fprint(w, sse("id: e1\nevent: TEXT_MESSAGE_CONTENT\ndata: {\"delta\":\"ciao\"}"))
			return
		}
		fmt.Fprint(w, sse(
			"id: e2\nevent: TEXT_MESSAGE_CONTENT\ndata: {\"delta\":\" mondo\"}",
			"event: RUN_FINISHED\ndata: {}",
		))
	})
	res, err := newTestClient(t, h).run(context.Background(), "/runs", nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.Text != "ciao mondo" {
		t.Fatalf("testo inatteso: %q", res.Text)
	}
	if len(seen) != 2 || seen[0] != "" || seen[1] != "e1" {
		t.Fatalf("ripresa inattesa: %v", seen)
	}
}

func TestRunAnnullamentoChiamaCancel(t *testing.T) {
	var mu sync.Mutex
	canceled := false
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs":
			fmt.Fprintf(w, `{"run_id":%q}`, testRunID)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs/"+testRunID+"/cancel":
			mu.Lock()
			canceled = true
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		default:
			<-r.Context().Done()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	defer cancel()
	_, err := newTestClient(t, h).run(ctx, "/runs", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("errore inatteso: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !canceled {
		t.Fatal("cancel non chiamato")
	}
}

func TestServerSpento(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	base := srv.URL
	srv.Close()
	c, err := New(base, testToken)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.raw(context.Background(), "/health", 0)
	if err == nil || !strings.Contains(err.Error(), "Il server di harness non è attivo") {
		t.Fatalf("errore inatteso: %v", err)
	}
}

func TestBaseEsternaRifiutata(t *testing.T) {
	for _, base := range []string{
		"http://example.com:7788",
		"https://127.0.0.1:7788",
		"http://127.0.0.1:7788/api",
		"http://user@127.0.0.1:7788",
		"http://127.0.0.1:7788?x=1",
	} {
		if _, err := New(base, testToken); err == nil {
			t.Fatalf("base accettata: %s", base)
		}
	}
	c, err := New("", testToken)
	if err != nil || c.Base != DefaultBase {
		t.Fatalf("base predefinita: %v %v", c, err)
	}
}

func TestTokenMaiNegliErrori(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "" || strings.Contains(r.URL.RawQuery, testToken) {
			t.Fatal("token nell'URL")
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"code":"bad","message":"richiesta rifiutata"}}`)
	})
	c := newTestClient(t, h)
	err := c.call(context.Background(), http.MethodGet, "/health", nil, nil)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("errore inatteso: %v", err)
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.Code != "bad" || ae.Status != http.StatusBadRequest {
		t.Fatalf("apiError inatteso: %v", err)
	}
}

func TestCheckID(t *testing.T) {
	if err := checkID(testRunID); err != nil {
		t.Fatalf("checkID: %v", err)
	}
	for _, id := range []string{"", "run_short", "RUN_01234567-89ab-cdef-0123-456789abcdef", "ru_01234567-89ab-cdef-0123-456789abcde"} {
		if err := checkID(id); err == nil {
			t.Fatalf("id accettato: %q", id)
		}
	}
}

// Se il flusso si perde del tutto la corsa va fermata e l'esito dichiarato ignoto.
func TestRunFlussoPerso(t *testing.T) {
	canceled := make(chan struct{}, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs":
			fmt.Fprintf(w, `{"run_id":%q}`, testRunID)
		case r.Method == http.MethodPost:
			canceled <- struct{}{}
			w.WriteHeader(http.StatusAccepted)
		default:
			fmt.Fprint(w, "id: 1\nevent: TEXT_MESSAGE_CONTENT\ndata: {\"delta\":\"a\"}\n\n")
		}
	})
	_, err := newTestClient(t, h).run(context.Background(), "/runs", nil)
	if err == nil || !strings.Contains(err.Error(), "esito ignoto") {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	default:
		t.Fatal("corsa non annullata")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// Il rifiuto al primo tentativo è certo; al secondo il primo può essere partito.
func TestRefusedStart(t *testing.T) {
	for _, first := range []bool{true, false} {
		c, err := New("", testToken)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		c.HTTP.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			if n++; n == 1 && !first {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, errors.New("dial tcp: connection refused")
		})
		want, calls := errRefused, 1
		if !first {
			want, calls = errUnknown, 2
		}
		if _, err = c.run(t.Context(), "/runs", nil); !errors.Is(err, want) || n != calls {
			t.Fatal(first, n, err)
		}
	}
}

func TestLostStart(t *testing.T) {
	for _, lost := range []bool{false, true} {
		c, err := New("", testToken)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		c.HTTP.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := sse("event: RUN_FINISHED\ndata: {}")
			if r.Method == "POST" {
				keys = append(keys, r.Header.Get("Idempotency-Key"))
				body = `{"run_id":"abc"}`
				if lost || len(keys) == 1 {
					body = body[:6]
				}
			}
			return &http.Response{StatusCode: 202, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		_, err = c.run(t.Context(), "/runs", nil)
		if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] || !lost && err != nil || lost && (err == nil || !strings.Contains(err.Error(), "esito ignoto")) {
			t.Fatal(keys, err)
		}
	}
}
