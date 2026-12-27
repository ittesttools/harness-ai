package semantic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// finto mostra che l'interfaccia si realizza senza servizio.
type finto struct{}

func (finto) ID() string   { return "finto" }
func (finto) Close() error { return nil }
func (finto) Embed(_ context.Context, _ Kind, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		out[i], _ = normalize([]float64{float64(len(text)), 1})
	}
	return out, nil
}

var _ Embedder = finto{}

func remoto(t *testing.T, c Config, h http.HandlerFunc) Embedder {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c.URL = s.URL + "/v1/"
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func inputs(t *testing.T, r *http.Request) []string {
	var body struct{ Input []string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/v1/embeddings" {
		t.Error(r.URL.Path, err)
	}
	return body.Input
}

func TestValidate(t *testing.T) {
	for _, c := range []Config{
		{}, {URL: "http://127.0.0.1:8080"}, {URL: "http://localhost:1/v1"}, {URL: "http://[::1]:1"},
		{URL: "https://esempio.it", Remote: true}, {Server: "/a", Model: "/b", Pooling: "mean"},
	} {
		if err := c.Validate(); err != nil {
			t.Error(c, err)
		}
	}
	for _, c := range []Config{
		{Model: "/b"}, {URL: "http://127.0.0.1", Server: "/a", Model: "/b"}, {Server: "/a"}, {Server: "a", Model: "/b"},
		{URL: "http://192.168.1.2"}, {URL: "http://127.0.0.1.esempio.it"}, {URL: "http://0.0.0.0"}, {URL: "file:///a"},
		{URL: "http://u:p@127.0.0.1"}, {URL: "http://127.0.0.1", IdleSeconds: -1}, {URL: "http://127.0.0.1", Pooling: "rank"},
		{Server: "/a", Model: "/b", Remote: true},
	} {
		if c.Validate() == nil {
			t.Error("accettata", c)
		}
	}
	if _, err := New(Config{}); err != Disabled {
		t.Fatal(err)
	}
}

func TestEmbed(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	e := remoto(t, Config{QueryPrefix: "Instruct: cerca\nQuery:"}, func(w http.ResponseWriter, r *http.Request) {
		in := inputs(t, r)
		mu.Lock()
		seen = append(seen, in...)
		mu.Unlock()
		var data []string
		for i, text := range in {
			data = append(data, fmt.Sprintf(`{"index":%d,"embedding":[%d,1]}`, i, len(text)))
		}
		slices.Reverse(data)
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(data, ","))
	})
	texts := make([]string, 40)
	for i := range texts {
		texts[i] = strings.Repeat("a", i+1)
	}
	got, err := e.Embed(t.Context(), Document, texts)
	if err != nil || !slices.Equal(seen, texts) {
		t.Fatal(seen, err)
	}
	want, _ := finto{}.Embed(t.Context(), Document, texts)
	for i, v := range got {
		if !slices.Equal(v, want[i]) || math.Abs(math.Hypot(float64(v[0]), float64(v[1]))-1) > 1e-6 {
			t.Fatal(i, v, want[i])
		}
	}
	if _, err = e.Embed(t.Context(), Query, []string{"b"}); err != nil || seen[40] != "Instruct: cerca\nQuery:b" {
		t.Fatal(seen[40], err)
	}
	if _, err = e.Embed(t.Context(), "altro", []string{"b"}); err == nil {
		t.Fatal("tipo accettato")
	}
	if _, err = e.Embed(t.Context(), Query, []string{" "}); err == nil {
		t.Fatal("testo vuoto accettato")
	}
}

func TestBadVectors(t *testing.T) {
	for name, data := range map[string]string{
		"dimensioni":  `{"index":0,"embedding":[1,2]},{"index":1,"embedding":[1]}`,
		"null":        `{"index":0,"embedding":[1,2]},{"index":1,"embedding":[1,null]}`,
		"infinito":    `{"index":0,"embedding":[1,2]},{"index":1,"embedding":[1,1e999]}`,
		"zero":        `{"index":0,"embedding":[1,2]},{"index":1,"embedding":[0,0]}`,
		"vuoti":       `{"index":0,"embedding":[]},{"index":1,"embedding":[]}`,
		"ripetuto":    `{"index":0,"embedding":[1,2]},{"index":0,"embedding":[1,2]}`,
		"fuori":       `{"index":0,"embedding":[1,2]},{"index":2,"embedding":[1,2]}`,
		"senza index": `{"index":0,"embedding":[1,2]},{"embedding":[1,2]}`,
		"mancante":    `{"index":0,"embedding":[1,2]}`,
	} {
		e := remoto(t, Config{}, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"data":[%s]}`, data) })
		if out, err := e.Embed(t.Context(), Document, []string{"a", "b"}); err == nil {
			t.Error(name, out)
		}
	}
}

func TestDimensionChange(t *testing.T) {
	vector := "[1,2]"
	e := remoto(t, Config{}, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"index":0,"embedding":%s}]}`, vector)
	})
	if _, err := e.Embed(t.Context(), Document, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	vector = "[1,2,3]"
	if _, err := e.Embed(t.Context(), Document, []string{"a"}); err == nil {
		t.Fatal("dimensione nuova accettata")
	}
}

func TestTooLong(t *testing.T) {
	var calls [][]string
	e := remoto(t, Config{DocumentPrefix: "d:"}, func(w http.ResponseWriter, r *http.Request) {
		in := inputs(t, r)
		calls = append(calls, in)
		var data []string
		for i, text := range in {
			if len(text) > 12 {
				w.WriteHeader(500)
				fmt.Fprint(w, `{"error":{"message":"input is too large to process"}}`)
				return
			}
			x, y := 1, 0
			if strings.Contains(text, "b") {
				x, y = 0, 1
			}
			data = append(data, fmt.Sprintf(`{"index":%d,"embedding":[%d,%d]}`, i, x, y))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(data, ","))
	})
	got, err := e.Embed(t.Context(), Document, []string{"corto", "aaaaaaaa bbbbbbbb"})
	if err != nil || len(got) != 2 || got[0][0] != 1 || math.Abs(float64(got[1][0]-got[1][1])) > 1e-6 {
		t.Fatal(got, err)
	}
	if last := calls[len(calls)-1]; len(calls) != 4 || !slices.Equal(last, []string{"d:aaaaaaaa", "d:bbbbbbbb"}) {
		t.Fatal(calls)
	}
	calls = nil
	if _, err = e.Embed(t.Context(), Document, []string{strings.Repeat("è", 100)}); !errors.Is(err, tooLong) || len(calls) != 2 {
		t.Fatal(len(calls), err)
	}
}

func TestUnreachable(t *testing.T) {
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{URL: fmt.Sprintf("http://127.0.0.1:%d", port)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Embed(t.Context(), Query, []string{"a"}); !errors.Is(err, Unavailable) {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	e = remoto(t, Config{}, func(http.ResponseWriter, *http.Request) { <-stop })
	defer close(stop)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err = e.Embed(ctx, Query, []string{"a"}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
		t.Fatal(err, time.Since(start))
	}
}

func TestRedirect(t *testing.T) {
	e := remoto(t, Config{}, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://esempio.invalid/", http.StatusTemporaryRedirect)
	})
	if _, err := e.Embed(t.Context(), Query, []string{"a"}); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatal(err)
	}
}

func TestID(t *testing.T) {
	dir := t.TempDir()
	one, copia, two := filepath.Join(dir, "1"), filepath.Join(dir, "copia"), filepath.Join(dir, "2")
	for path, text := range map[string]string{one: "pesi", copia: "pesi", two: "pesj"} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	id := func(c Config) string {
		e, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		return e.ID()
	}
	base := id(Config{Server: "/a", Model: one})
	for _, c := range []Config{{Server: "/b", Model: one, IdleSeconds: 5}, {Server: "/a", Model: copia}, {Server: "/a", Model: one, Pooling: "last"}} {
		if id(c) != base {
			t.Error("ID diverso", c)
		}
	}
	for _, c := range []Config{
		{Server: "/a", Model: two}, {Server: "/a", Model: one, Pooling: "mean"},
		{Server: "/a", Model: one, QueryPrefix: "x"}, {Server: "/a", Model: one, DocumentPrefix: "x"},
	} {
		if id(c) == base {
			t.Error("ID uguale", c)
		}
	}
	if id(Config{URL: "http://127.0.0.1:1"}) != id(Config{URL: "http://127.0.0.1:2"}) ||
		id(Config{URL: "http://127.0.0.1:1", Model: "a"}) == id(Config{URL: "http://127.0.0.1:1", Model: "b"}) {
		t.Error("ID di un servizio già acceso")
	}
	if _, err := New(Config{Server: "/a", Model: filepath.Join(dir, "assente")}); err == nil {
		t.Error("modello assente")
	}
}

func TestChunks(t *testing.T) {
	for name, text := range map[string]string{
		"vuoto": "", "spazi": " \n ", "breve": "  ciao mondo \n",
		"parole":       strings.Repeat("perché città 日本 🙂 ", 700),
		"senza spazi":  strings.Repeat("日🙂è", 1500),
		"tanti spazi":  "a" + strings.Repeat(" ", 3000) + "b" + strings.Repeat(" ", 1100) + strings.Repeat("c", 1300),
		"non è UTF-8":  strings.Repeat("a\xff\xfe b", 900),
		"parola lunga": strings.Repeat("x", 700) + " " + strings.Repeat("y", 3000) + " z",
	} {
		chunks := Chunks(text)
		covered := 0
		for i, c := range chunks {
			if c.Text != text[c.Start:c.End] || c.Text == "" || utf8.RuneCountInString(c.Text) > chunkSize || utf8.ValidString(text) && !utf8.ValidString(c.Text) {
				t.Fatal(name, i, c.Start, c.End)
			}
			if i > 0 && (c.Start <= chunks[i-1].Start || c.End <= chunks[i-1].End) {
				t.Fatal(name, "nessun avanzamento", i)
			}
			if c.Start > covered && strings.TrimSpace(text[covered:c.Start]) != "" {
				t.Fatal(name, "testo perso", i)
			}
			if over := covered - c.Start; i > 0 && over > 0 && utf8.RuneCountInString(text[c.Start:covered]) > chunkOverlap {
				t.Fatal(name, "sovrapposizione", over)
			}
			covered = c.End
		}
		if strings.TrimSpace(text[covered:]) != "" {
			t.Fatal(name, "coda persa")
		}
		if name == "parole" {
			for i, c := range chunks {
				if n := utf8.RuneCountInString(c.Text); i < len(chunks)-1 && n < 1150 || !slices.Contains([]string{"perché", "città", "日本", "🙂"}, strings.Fields(c.Text)[0]) {
					t.Fatal("taglio", i, n)
				}
				if i > 0 && c.Start >= chunks[i-1].End {
					t.Fatal("manca la sovrapposizione", i)
				}
			}
		}
	}
}

func TestRemote(t *testing.T) {
	for _, x := range []struct {
		c    Config
		want bool
	}{
		{Config{URL: "http://localhost:1", Remote: true}, false}, {Config{URL: "http://127.0.0.1:1", Remote: true}, false},
		{Config{URL: "http://127.0.0.1:1"}, false}, {Config{URL: "https://esempio.it", Remote: true}, true}, {Config{URL: "http://10.0.0.2:1", Remote: true}, true},
	} {
		e, err := New(x.c)
		if err != nil {
			t.Fatal(err)
		}
		if got := e.(*client).Remote(); got != x.want {
			t.Error(x.c.URL, got)
		}
	}
}
