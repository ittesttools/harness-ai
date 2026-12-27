package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/backup"
	"harness/internal/queue"
	"harness/internal/registry"
	"harness/internal/store"
)

const testToken = "principale-0123456789-0123456789-0123456789"

// fake sostituisce i motori veri: nessun processo, nessuna rete.
type fake struct {
	id  string
	run func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error)
}

func (f fake) ID() string { return f.id }
func (f fake) Health(context.Context) adapter.Health {
	return adapter.Health{State: "ok", Detail: "finto"}
}
func (f fake) Generate(ctx context.Context, r adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
	if f.run != nil {
		return f.run(ctx, r, emit)
	}
	emit(adapter.Delta{Text: "eco: "})
	emit(adapter.Delta{Text: r.Prompt})
	return adapter.Result{Text: "eco: " + r.Prompt, Model: f.id + "-finto"}, nil
}

type fakeBackups struct{ err error }

func (f fakeBackups) Create(context.Context, *store.Store) (backup.Item, error) {
	return backup.Item{ID: "abcdef01", Bytes: 3}, f.err
}
func (f fakeBackups) List(context.Context) ([]backup.Item, error) {
	return []backup.Item{{ID: "abcdef01"}}, f.err
}
func (f fakeBackups) Verify(context.Context, string) error { return f.err }

type fixture struct {
	t *testing.T
	s *Server
	h http.Handler
}

func newFixture(t *testing.T) *fixture { return fixtureAt(t, t.Context(), t.TempDir()) }
func fixtureAt(t *testing.T, ctx context.Context, dir string) *fixture {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cat, err := registry.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	for id, e := range cat {
		if id != "mock" {
			e.Engine = fake{id: id}
			cat[id] = e
		}
	}
	s := New(ctx, Options{Store: st, Catalog: cat, Token: testToken, Version: "prova", Backups: fakeBackups{}})
	t.Cleanup(s.Wait)
	return &fixture{t, s, s.Handler(7788)}
}

func (f *fixture) engine(id string, run func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error)) {
	e := f.s.Catalog[id]
	e.Engine = fake{id, run}
	f.s.Catalog[id] = e
}

// withQueue avvia la coda vera e la ferma prima di chiudere l'archivio.
func (f *fixture) withQueue(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	q := queue.New(f.s.Store, f.s.Exec, queue.Options{Poll: 5 * time.Millisecond, Backoff: func(int) time.Duration { return time.Millisecond }, Retryable: Retryable, Reason: Reason})
	f.s.UseQueue(q)
	done := make(chan struct{})
	go func() { defer close(done); q.Run(ctx) }()
	stop = func() { cancel(); <-done }
	f.t.Cleanup(stop)
	return stop
}

func (f *fixture) token(scopes string, projects ...string) string {
	f.t.Helper()
	_, value, err := f.s.Store.AddToken("prova", strings.Split(scopes, ","), projects, "ide", time.Time{})
	if err != nil {
		f.t.Fatal(err)
	}
	return value
}
func (f *fixture) project(name, cloud string) string {
	f.t.Helper()
	p, err := f.s.Store.SaveProject(store.Project{Name: name, Cloud: cloud})
	if err != nil {
		f.t.Fatal(err)
	}
	return p.ID
}

func (f *fixture) serve(r *http.Request) *httptest.ResponseRecorder {
	r.Host = "127.0.0.1:7788"
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}
func (f *fixture) as(token, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var in io.Reader
	if text, ok := body.(string); ok {
		in = strings.NewReader(text)
	} else if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		in = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, in)
	r.Header.Set("Authorization", "Bearer "+token)
	return f.serve(r)
}

// call usa il token principale e legge la risposta attesa.
func (f *fixture) call(want int, method, path string, body any) map[string]any {
	f.t.Helper()
	return f.read(want, f.as(testToken, method, path, body))
}
func (f *fixture) read(want int, w *httptest.ResponseRecorder) map[string]any {
	f.t.Helper()
	if w.Code != want {
		f.t.Fatalf("stato %d, atteso %d: %s", w.Code, want, w.Body)
	}
	out := map[string]any{}
	if w.Body.Len() > 0 && json.Unmarshal(w.Body.Bytes(), &out) != nil {
		f.t.Fatalf("risposta non leggibile: %s", w.Body)
	}
	return out
}
func code(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}
func list(m map[string]any) []map[string]any {
	var out []map[string]any
	for _, x := range m["items"].([]any) {
		out = append(out, x.(map[string]any))
	}
	return out
}

type sse struct {
	id, kind string
	data     map[string]any
}

func (f *fixture) follow(token, run, last string) []sse {
	f.t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/runs/"+run+"/events", nil).WithContext(deadline(f.t))
	r.Header.Set("Authorization", "Bearer "+token)
	if last != "" {
		r.Header.Set("Last-Event-ID", last)
	}
	w := f.serve(r)
	if w.Code == http.StatusNoContent {
		return nil
	}
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		f.t.Fatal(w.Code, w.Body)
	}
	var out []sse
	for block := range strings.SplitSeq(w.Body.String(), "\n\n") {
		var e sse
		for line := range strings.SplitSeq(block, "\n") {
			key, value, _ := strings.Cut(line, ": ")
			switch key {
			case "id":
				e.id = value
			case "event":
				e.kind = value
			case "data":
				if err := json.Unmarshal([]byte(value), &e.data); err != nil {
					f.t.Fatal(err)
				}
			}
		}
		if e.kind != "" {
			out = append(out, e)
		}
	}
	return out
}

// ask esegue una corsa e restituisce la busta finale.
func (f *fixture) ask(body map[string]any) map[string]any {
	f.t.Helper()
	run := f.call(202, "POST", "/api/v1/runs", body)["run_id"].(string)
	for _, e := range f.follow(testToken, run, "") {
		if e.kind == "RUN_ERROR" {
			f.t.Fatal(e.data)
		}
		if e.kind == "CUSTOM" && e.data["name"] == "envelope" {
			return e.data["value"].(map[string]any)
		}
	}
	f.t.Fatal("busta mancante")
	return nil
}
func at(m map[string]any, path ...string) any {
	var v any = m
	for _, key := range path {
		v = v.(map[string]any)[key]
	}
	return v
}

func (f *fixture) uploadAs(token string, fields map[string]string, name, content string) *httptest.ResponseRecorder {
	f.t.Helper()
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	for k, v := range fields {
		form.WriteField(k, v)
	}
	part, err := form.CreateFormFile("file", name)
	if err != nil {
		f.t.Fatal(err)
	}
	io.WriteString(part, content)
	form.Close()
	r := httptest.NewRequest("POST", "/api/v1/files", &b)
	r.Header.Set("Content-Type", form.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+token)
	return f.serve(r)
}

// Ogni rotta rifiuta chi non ha un token, prima di guardare la richiesta.
func TestUnauthorized(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, route := range []string{
		"GET /api/v1/status", "GET /api/v1/engines", "GET /api/v1/projects", "POST /api/v1/projects", "PATCH /api/v1/projects/x",
		"POST /api/v1/runs", "GET /api/v1/runs/x/events", "POST /api/v1/runs/x/cancel", "GET /api/v1/exchanges", "GET /api/v1/exchanges/x",
		"POST /api/v1/exchanges/x/rerun", "GET /api/v1/files", "POST /api/v1/files", "GET /api/v1/files/x", "GET /api/v1/files/x/content",
		"GET /api/v1/files/x/provenance", "GET /api/v1/files/x/versions", "GET /api/v1/files/x/diff", "PATCH /api/v1/files/x", "POST /api/v1/files/x/restore", "POST /api/v1/promote", "GET /api/v1/curator/candidates", "POST /api/v1/curator/discard",
		"GET /api/v1/transactions", "GET /api/v1/revisions", "POST /api/v1/revisions/0/restore", "GET /api/v1/jobs", "POST /api/v1/jobs/x/cancel",
		"POST /api/v1/jobs/x/retry", "GET /api/v1/usage", "GET /api/v1/backups", "POST /api/v1/backups", "POST /api/v1/backups/x/verify",
		"POST /api/v1/session", "DELETE /api/v1/session", "POST /api/v1/session/code", "GET /api/v1/inesistente", "GET /v1/models", "POST /v1/chat/completions", "GET /v1/altro",
	} {
		method, path, _ := strings.Cut(route, " ")
		if m := f.read(401, f.serve(httptest.NewRequest(method, path, nil))); code(m) != "unauthorized" {
			t.Errorf("%s: %v", route, m)
		}
		if w := f.as("sbagliato", method, path, nil); w.Code != 401 {
			t.Errorf("%s con token errato: %d", route, w.Code)
		}
	}
	if m := f.call(404, "GET", "/api/v1/inesistente", nil); code(m) != "not_found" {
		t.Fatal(m)
	}
	// L'interfaccia è pubblica, ma solo per i file incorporati.
	for path, want := range map[string]int{"/": 200, "/app.js": 200, "/embed.go": 404} {
		if w := f.serve(httptest.NewRequest("GET", path, nil)); w.Code != want {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestForeignRequests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := httptest.NewRequest("GET", "/api/v1/status", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	r.Host = "evil.example:7788"
	w := httptest.NewRecorder()
	if f.h.ServeHTTP(w, r); w.Code != 403 {
		t.Fatal("host estraneo", w.Code)
	}
	r.Header.Set("Origin", "http://evil.example")
	if w := f.serve(r); w.Code != 403 {
		t.Fatal("origine estranea", w.Code)
	}
}

// open scambia un token o un codice con una sessione.
func (f *fixture) open(value string) string {
	f.t.Helper()
	w := f.as(value, "POST", "/api/v1/session", nil)
	m := f.read(200, w)
	id, _ := m["session"].(string)
	end, err := time.Parse(time.RFC3339, fmt.Sprint(m["expires_at"]))
	if left := time.Until(end); err != nil || left < 11*time.Hour || left > 12*time.Hour || len(id) < 40 || strings.Contains(id, value) || len(w.Result().Cookies()) != 0 || w.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatal(m, w.Header(), err)
	}
	return id
}

func TestSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	one := f.open(testToken)
	f.read(200, f.as(one, "GET", "/api/v1/status", nil))
	f.read(201, f.as(one, "POST", "/api/v1/projects", `{"name":"P"}`))
	f.read(401, f.as(one, "POST", "/api/v1/session", nil)) // non ne apre altre

	// Il browser non deve poterla inviare da solo: come cookie non vale nulla.
	r := httptest.NewRequest("GET", "/api/v1/status", nil)
	r.AddCookie(&http.Cookie{Name: "harness_session", Value: one})
	f.read(401, f.serve(r))
	// Host e Origin restano controllati anche con una sessione valida.
	r = httptest.NewRequest("GET", "/api/v1/status", nil)
	r.Header.Set("Authorization", "Bearer "+one)
	r.Header.Set("Origin", "http://127.0.0.1:9999")
	f.read(403, f.serve(r))

	// Le corse e i loro eventi sono dell'interfaccia web, qualunque sia il token.
	limited := f.open(f.token("read,run", store.DefaultProject))
	for _, s := range []string{one, limited} {
		run := f.read(202, f.as(s, "POST", "/api/v1/runs", `{"prompt":"x","engine":"mock"}`))["run_id"].(string)
		face := ""
		for _, e := range f.follow(s, run, "") {
			if e.data["name"] == "envelope" {
				face = at(e.data, "value", "context", "interface").(string)
			}
		}
		if face != "web" {
			t.Fatal(face)
		}
	}

	f.read(400, f.as(testToken, "DELETE", "/api/v1/session", nil))
	f.read(204, f.as(one, "DELETE", "/api/v1/session", nil))
	f.read(401, f.as(one, "GET", "/api/v1/status", nil))
	f.read(200, f.as(limited, "GET", "/api/v1/status", nil))

	// La revoca del token chiude le sue sessioni.
	tk, value, err := f.s.Store.AddToken("breve", []string{"read"}, nil, "desktop", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s := f.open(value)
	f.read(200, f.as(s, "GET", "/api/v1/status", nil))
	before := len(f.s.sessions)
	if err = f.s.Store.RevokeToken(tk.ID); err != nil {
		t.Fatal(err)
	}
	f.read(401, f.as(s, "GET", "/api/v1/status", nil))
	if len(f.s.sessions) != before-1 {
		t.Fatal("sessione revocata ancora in memoria")
	}
}

// Dodici ore senza uso, al massimo cinquanta, e l'uso le tiene vive.
func TestSessionLimits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	left := func(id string, d time.Duration) {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		key := sha256.Sum256([]byte(id))
		x, ok := f.s.sessions[key]
		if !ok {
			t.Fatal("sessione assente")
		}
		x.expires = time.Now().Add(d)
		f.s.sessions[key] = x
	}
	idle, used := f.open(testToken), f.open(testToken)
	left(idle, 0)
	f.read(401, f.as(idle, "GET", "/api/v1/status", nil))
	left(used, time.Minute)
	f.read(200, f.as(used, "GET", "/api/v1/status", nil))
	f.s.mu.Lock()
	end := f.s.sessions[sha256.Sum256([]byte(used))].expires
	f.s.mu.Unlock()
	if time.Until(end) < 11*time.Hour {
		t.Fatal("l'uso non rinnova la sessione", end)
	}
	still := f.open(testToken)
	left(still, time.Hour) // la più ferma
	for range maxSessions - 1 {
		f.open(testToken)
	}
	if n := len(f.s.sessions); n != 50 {
		t.Fatal(n)
	}
	f.read(401, f.as(still, "GET", "/api/v1/status", nil))
	f.read(200, f.as(used, "GET", "/api/v1/status", nil))
}

// Il codice apre una sola sessione, entro un minuto, e non vale come token.
func TestSessionCode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	get := func(token string) string {
		m := f.read(201, f.as(token, "POST", "/api/v1/session/code", nil))
		c := m["code"].(string)
		if len(c) < 40 || strings.Contains(c, token) || m["expires_in"] != 60.0 {
			t.Fatal(m)
		}
		return c
	}
	status := func(session, method, path string) int { return f.as(session, method, path, nil).Code }
	one := get(testToken)
	if w := f.as(one, "GET", "/api/v1/status", nil); w.Code != 401 {
		t.Fatal("codice accettato come token", w.Code)
	}
	session := f.open(one)
	if got := status(session, "GET", "/api/v1/status"); got != 200 {
		t.Fatal(got)
	}
	if got := status(session, "POST", "/api/v1/session/code"); got != 401 {
		t.Fatal("una sessione ha ottenuto un codice", got)
	}
	f.read(401, f.as(one, "POST", "/api/v1/session", nil)) // già usato

	late := get(testToken)
	f.s.mu.Lock()
	for key, c := range f.s.codes {
		c.expires = time.Now()
		f.s.codes[key] = c
	}
	f.s.mu.Unlock()
	f.read(401, f.as(late, "POST", "/api/v1/session", nil))

	// Il codice eredita i limiti del suo token e ne segue la revoca.
	tk, value, err := f.s.Store.AddToken("breve", []string{"read"}, nil, "desktop", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	limited := f.open(get(value))
	if got := status(limited, "POST", "/api/v1/projects"); got != 403 {
		t.Fatal(got)
	}
	pending := get(value)
	if err = f.s.Store.RevokeToken(tk.ID); err != nil {
		t.Fatal(err)
	}
	f.read(401, f.as(pending, "POST", "/api/v1/session", nil))
	for range maxCodes {
		get(testToken)
	}
	f.call(429, "POST", "/api/v1/session/code", nil)
}

// Percorre l'uso normale dell'interfaccia, con i campi che legge app.js.
func TestArchive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.call(201, "POST", "/api/v1/projects", map[string]any{"name": "Uno", "cloud": "deny", "default_engine": "mock"})["id"].(string)
	if m := f.call(200, "PATCH", "/api/v1/projects/"+p, map[string]any{"name": "Due", "default_engine": ""}); m["name"] != "Due" || m["cloud"] != "deny" || m["default_engine"] != nil {
		t.Fatal(m)
	}
	f.call(400, "POST", "/api/v1/projects", map[string]any{"cloud": "ask"})
	f.call(400, "PATCH", "/api/v1/projects/"+p, map[string]any{"default_engine": "ignoto"})
	f.call(404, "PATCH", "/api/v1/projects/"+strings.Replace(p, p[len(p)-4:], "0000", 1), map[string]any{"name": "X"})

	up := f.read(201, f.uploadAs(testToken, map[string]string{"project": p}, "../nota.txt", "testo allegato"))
	file := up["id"].(string)
	if up["name"] != "nota.txt" || up["bytes"] != 14.0 || up["updated_at"] == "" || up["level"] != "project" {
		t.Fatal(up)
	}
	env := f.ask(map[string]any{"project": p, "prompt": "domanda rara", "purpose": "create", "output_type": "text", "engine": "mock", "file_ids": []string{file}, "memory_level": "project", "use_context": false, "allow_cloud": false, "background": false})
	id := at(env, "identity", "exchange_id").(string)
	if at(env, "context", "interface") != "agent" || at(env, "context", "actor") != "utente" {
		t.Fatal(env)
	}
	f.ask(map[string]any{"project": p, "prompt": "seconda rara", "engine": "mock"})

	first := f.call(200, "GET", "/api/v1/exchanges?limit=1&q=rara&project="+p, nil)
	if len(list(first)) != 1 || list(first)[0]["excerpt_prompt"] != "seconda rara" {
		t.Fatal(first)
	}
	second := f.call(200, "GET", "/api/v1/exchanges?limit=1&q=rara&cursor="+first["next_cursor"].(string), nil)
	if len(list(second)) != 1 || at(list(second)[0], "envelope", "identity", "exchange_id") != id || second["next_cursor"] != "" {
		t.Fatal(second)
	}
	for _, bad := range []string{"limit=0", "limit=9999", "cursor=x", "q=%00"} {
		f.call(400, "GET", "/api/v1/exchanges?"+bad, nil)
	}

	answer := env["data"].(map[string]any)["outputs"].([]any)[0].(map[string]any)["file_id"].(string)
	w := f.as(testToken, "GET", "/api/v1/files/"+answer+"/content?version=1", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "testo allegato") || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline") {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	f.call(404, "GET", "/api/v1/files/"+answer+"/content?version=2", nil)
	graph := f.call(200, "GET", "/api/v1/files/"+answer+"/provenance", nil)
	if raw := fmt.Sprint(graph); !strings.Contains(raw, "label:nota.txt") || !strings.Contains(raw, "rel:generated") {
		t.Fatal(raw)
	}
	if files := list(f.call(200, "GET", "/api/v1/files?q=nota", nil)); len(files) != 1 || files[0]["id"] != file {
		t.Fatal(files)
	}

	f.call(400, "POST", "/api/v1/promote", map[string]any{"kind": "file", "id": id, "level": "longterm"})
	f.call(200, "POST", "/api/v1/promote", map[string]any{"kind": "exchange", "id": id, "level": "longterm"})
	f.call(409, "POST", "/api/v1/promote", map[string]any{"kind": "exchange", "id": id, "level": "longterm"})
	if x := f.call(200, "GET", "/api/v1/exchanges/"+id, nil); at(x, "envelope", "context", "memory_level") != "longterm" {
		t.Fatal(x)
	}

	tx := list(f.call(200, "GET", "/api/v1/transactions", nil))
	if len(tx) != 3 || tx[0]["summary"] != "seconda rara" || tx[2]["summary"] != "nota.txt" {
		t.Fatal(tx)
	}
	st := f.call(200, "GET", "/api/v1/status", nil)
	if at(st, "counts", "exchanges") != 2.0 || at(st, "counts", "projects") != 2.0 || st["disk_bytes"].(float64) <= 0 || st["version"] != "prova" {
		t.Fatal(st)
	}
	f.call(200, "POST", "/api/v1/revisions/0/restore", nil)
	f.call(404, "POST", "/api/v1/revisions/999/restore", nil)
	f.call(404, "GET", "/api/v1/exchanges/"+id, nil)
	if revs := list(f.call(200, "GET", "/api/v1/revisions", nil)); revs[0]["restored_from"] != 0.0 {
		t.Fatal(revs)
	}
	usage := f.call(200, "GET", "/api/v1/usage?days=30", nil)
	if at(usage, "totals", "calls") != 2.0 {
		t.Fatal(usage)
	}
	f.call(400, "GET", "/api/v1/usage?days=0", nil)

	var engines []map[string]any
	w = f.as(testToken, "GET", "/api/v1/engines", nil)
	if json.Unmarshal(w.Body.Bytes(), &engines) != nil || len(engines) != 5 || engines[0]["id"] != "qwen" || at(engines[0], "health", "state") != "ok" || engines[4]["commercial_use"] == nil || at(engines[4], "usage_today", "calls") != 2.0 {
		t.Fatal(w.Body)
	}
	var projects []map[string]any
	if w = f.as(testToken, "GET", "/api/v1/projects", nil); json.Unmarshal(w.Body.Bytes(), &projects) != nil || len(projects) != 2 {
		t.Fatal(w.Body)
	}
}

func TestDownloadIsInert(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for name, inline := range map[string]bool{"a.png": true, "a.svg": false, "a.html": false, "a.bin": false} {
		content := "\x00\xff"
		id := f.read(201, f.uploadAs(testToken, nil, name, content))["id"].(string)
		h := f.as(testToken, "GET", "/api/v1/files/"+id+"/content", nil).Header()
		if strings.HasPrefix(h.Get("Content-Disposition"), "inline") != inline || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %v", name, h)
		}
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if m := f.call(413, "POST", "/api/v1/runs", `{"prompt":"`+strings.Repeat("a", maxJSON)+`"}`); code(m) != "too_large" {
		t.Fatal(m)
	}
	for _, body := range []string{"", "{", `{"prompt":"x","ignoto":1}`, `{"prompt":"x"} {}`, `[]`, `{"prompt":" "}`, `{"prompt":"x","purpose":"boh"}`} {
		if m := f.call(400, "POST", "/api/v1/runs", body); code(m) != "invalid_request" {
			t.Errorf("%q: %v", body, m)
		}
	}
	if w := f.uploadAs(testToken, nil, "x", strings.Repeat("a", maxUpload+1)); w.Code != 413 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/api/v1/files/..%2f..%2ftoken/content", "/api/v1/files/%2e%2e/content", "/..%2f..%2ftoken", "/api/v1/exchanges/..%2fx"} {
		if w := f.as(testToken, "GET", path, nil); w.Code != 404 && w.Code != 400 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := f.as(testToken, "GET", "/api/v1/../../token", nil); w.Code == 200 {
		t.Error(w.Body)
	}
	if n := len(list(f.call(200, "GET", "/api/v1/transactions", nil))); n != 0 {
		t.Fatal("una richiesta rifiutata ha aperto transazioni", n)
	}
}

func TestScopesAndProjects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.project("A", "allow"), f.project("B", "allow")
	secret := f.read(201, f.uploadAs(testToken, map[string]string{"project": b}, "segreto.txt", "x"))["id"].(string)
	hidden := at(f.ask(map[string]any{"project": b, "prompt": "nascosta", "engine": "mock"}), "identity", "exchange_id").(string)
	run := f.call(202, "POST", "/api/v1/runs", map[string]any{"project": b, "prompt": "altra", "engine": "mock"})["run_id"].(string)
	f.follow(testToken, run, "")

	reader := f.token("read")
	for _, route := range []string{"POST /runs", "POST /files", "POST /promote", "POST /curator/discard", "POST /revisions/0/restore", "POST /projects", "POST /backups", "POST /jobs/x/cancel"} {
		method, path, _ := strings.Cut(route, " ")
		if m := f.read(403, f.as(reader, method, "/api/v1"+path, "{}")); code(m) != "forbidden" {
			t.Errorf("%s: %v", route, m)
		}
	}
	if w := f.as(f.token("run"), "GET", "/api/v1/status", nil); w.Code != 403 {
		t.Error("run non comprende read", w.Code)
	}

	only := f.token("admin", a)
	for _, route := range []string{"GET /exchanges/" + hidden, "GET /files/" + secret, "GET /files/" + secret + "/content", "GET /files/" + secret + "/provenance",
		"GET /exchanges?project=" + b, "GET /files?project=" + b, "GET /runs/" + run + "/events", "POST /runs/" + run + "/cancel", "PATCH /projects/" + b, "POST /exchanges/" + hidden + "/rerun"} {
		method, path, _ := strings.Cut(route, " ")
		if m := f.read(404, f.as(only, method, "/api/v1"+path, "{}")); code(m) != "not_found" {
			t.Errorf("%s: %v", route, m)
		}
	}
	for _, body := range []string{`{"kind":"exchange","id":"` + hidden + `","level":"longterm"}`, `{"kind":"file","id":"` + secret + `","level":"longterm"}`} {
		f.read(404, f.as(only, "POST", "/api/v1/promote", body))
	}
	f.read(404, f.as(only, "POST", "/api/v1/runs", `{"prompt":"x","engine":"mock","project":"`+b+`"}`))
	f.read(404, f.as(only, "POST", "/api/v1/runs", `{"prompt":"x","engine":"mock","file_ids":["`+secret+`"]}`))
	f.read(404, f.uploadAs(only, map[string]string{"project": b}, "x", "x"))
	for _, route := range []string{"POST /revisions/0/restore", "POST /projects", "POST /backups", "GET /backups"} {
		method, path, _ := strings.Cut(route, " ")
		f.read(403, f.as(only, method, "/api/v1"+path, "{}"))
	}
	for _, path := range []string{"/exchanges", "/exchanges?q=nascosta", "/files", "/transactions", "/revisions", "/curator/candidates"} {
		if got := list(f.read(200, f.as(only, "GET", "/api/v1"+path, nil))); len(got) != 0 {
			t.Errorf("%s: %v", path, got)
		}
	}
	if m := f.read(200, f.as(only, "GET", "/api/v1/status", nil)); at(m, "counts", "exchanges") != 0.0 || at(m, "counts", "projects") != 1.0 {
		t.Fatal(m)
	}
	// Senza progetto vale il primo ammesso; interfaccia e autore vengono dal token.
	started := f.read(202, f.as(only, "POST", "/api/v1/runs", `{"prompt":"mia","engine":"mock"}`))["run_id"].(string)
	f.follow(only, started, "")
	mine := list(f.read(200, f.as(only, "GET", "/api/v1/exchanges", nil)))
	if len(mine) != 1 || at(mine[0], "envelope", "context", "project") != a || at(mine[0], "envelope", "context", "interface") != "ide" || at(mine[0], "envelope", "context", "actor") != "prova" {
		t.Fatal(mine)
	}
	if got := list(f.read(200, f.as(only, "GET", "/api/v1/transactions", nil))); len(got) != 1 {
		t.Fatal(got)
	}
}

// Il consenso si chiede prima di avviare: nessuna transazione, nessuna chiamata.
func TestConsent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.project("Riservato", "ask")
	calls := 0
	f.engine("claude", func(_ context.Context, r adapter.Request, _ func(adapter.Delta)) (adapter.Result, error) {
		calls++
		return adapter.Result{Text: "ok", Model: "m"}, nil
	})
	body := map[string]any{"project": p, "prompt": "x", "engine": "claude"}
	m := f.call(409, "POST", "/api/v1/runs", body)
	if code(m) != "cloud_consent_required" || !strings.Contains(at(m, "error", "message").(string), "Claude Code") {
		t.Fatal(m)
	}
	body["background"] = true
	f.call(409, "POST", "/api/v1/runs", body)
	delete(body, "background")
	if m = f.read(403, f.as(f.token("run,read"), "POST", "/api/v1/runs", map[string]any{"project": p, "prompt": "x", "engine": "claude", "allow_cloud": true})); code(m) != "cloud_consent_required" {
		t.Fatal(m)
	}
	private := f.read(201, f.uploadAs(testToken, map[string]string{"project": p, "private": "true"}, "p.txt", "x"))["id"].(string)
	before := len(list(f.call(200, "GET", "/api/v1/transactions", nil)))
	if m = f.call(403, "POST", "/api/v1/runs", map[string]any{"project": p, "prompt": "x", "engine": "claude", "allow_cloud": true, "file_ids": []string{private}}); code(m) != "private_data" {
		t.Fatal(m)
	}
	if m = f.call(403, "POST", "/api/v1/runs", map[string]any{"project": f.project("Chiuso", "deny"), "prompt": "x", "engine": "claude", "allow_cloud": true}); code(m) != "cloud_denied" {
		t.Fatal(m)
	}
	if after := len(list(f.call(200, "GET", "/api/v1/transactions", nil))); calls != 0 || after != before {
		t.Fatal("corsa avviata senza consenso", calls, after-before)
	}
	body["allow_cloud"] = true
	id := at(f.ask(body), "identity", "exchange_id").(string)
	if calls != 1 {
		t.Fatal(calls)
	}
	// Anche il rilancio chiede il consenso; senza motore torna alla scelta automatica.
	if m = f.call(409, "POST", "/api/v1/exchanges/"+id+"/rerun", map[string]any{"engine": "claude"}); code(m) != "cloud_consent_required" {
		t.Fatal(m)
	}
	run := f.call(202, "POST", "/api/v1/exchanges/"+id+"/rerun", map[string]any{"purpose": "analyze"})["run_id"].(string)
	events := f.follow(testToken, run, "")
	i := slices.IndexFunc(events, func(e sse) bool { return e.data["name"] == "routing" })
	if i < 0 || at(events[i].data, "value", "engine") != "qwen" || at(events[i].data, "value", "reason") != "predefinito locale" {
		t.Fatal(events)
	}
}

func TestEventsResume(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	run := f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": "x"})["run_id"].(string)
	all := f.follow(testToken, run, "")
	if all[0].kind != "RUN_STARTED" || all[len(all)-1].kind != "RUN_FINISHED" || all[1].data["stepName"] == "" {
		t.Fatal(all)
	}
	for i, e := range all {
		if e.id != fmt.Sprint(i+1) || e.data["type"] != e.kind {
			t.Fatal(i, e)
		}
	}
	rest := f.follow(testToken, run, "3")
	if len(rest) != len(all)-3 || rest[0].id != "4" {
		t.Fatal("ripresa", rest)
	}
	if again := f.follow(testToken, run, all[len(all)-1].id); again != nil {
		t.Fatal("doppioni", again)
	}
	f.call(404, "GET", "/api/v1/runs/run_ignota/events", nil)

	// Un errore del motore arriva con codice e testo leggibili.
	f.engine("qwen", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		return adapter.Result{}, adapter.Unavailable
	})
	run = f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": "x"})["run_id"].(string)
	all = f.follow(testToken, run, "")
	if last := all[len(all)-1]; last.kind != "RUN_ERROR" || last.data["code"] != "unavailable" || last.data["message"] != "Il motore non è disponibile." {
		t.Fatal(last)
	}
}

func TestCancelRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	started := make(chan struct{})
	f.engine("qwen", func(ctx context.Context, _ adapter.Request, _ func(adapter.Delta)) (adapter.Result, error) {
		close(started)
		<-ctx.Done()
		return adapter.Result{}, ctx.Err()
	})
	run := f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": "x"})["run_id"].(string)
	<-started
	f.call(204, "POST", "/api/v1/runs/"+run+"/cancel", nil)
	all := f.follow(testToken, run, "")
	if last := all[len(all)-1]; last.kind != "RUN_ERROR" || last.data["code"] != "cancelled" {
		t.Fatal(last)
	}
}

// old archivia un progetto e invecchia tutto l'archivio.
func (f *fixture) old(project string) {
	f.t.Helper()
	f.call(200, "PATCH", "/api/v1/projects/"+project, map[string]any{"archived": true})
	db, err := sql.Open("sqlite", filepath.Join(f.s.Store.Dir(), "harness.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("UPDATE revisions SET created_at='2020-01-01T00:00:00Z'"); err != nil {
		f.t.Fatal(err)
	}
}

// Lo scarto accetta solo l'elenco completo, che un rifiuto restituisce.
func TestDiscard(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.project("Vecchio", "deny")
	env := f.ask(map[string]any{"project": p, "prompt": "da scartare", "engine": "mock"})
	id := at(env, "identity", "exchange_id").(string)
	f.call(400, "POST", "/api/v1/curator/discard", map[string]any{"ids": []string{}})
	if m := f.call(409, "POST", "/api/v1/curator/discard", map[string]any{"ids": []string{id}}); code(m) != "not_deletable" {
		t.Fatal(m)
	}
	// Un progetto archiviato da tempo rende scartabili i suoi dati.
	f.old(p)
	all := list(f.call(200, "GET", "/api/v1/curator/candidates", nil))
	if len(all) != 3 || all[0]["deletable"] != true || all[0]["reason"] == "" {
		t.Fatal(all)
	}
	m := f.call(409, "POST", "/api/v1/curator/discard", map[string]any{"ids": []string{id}})
	full, _ := at(m, "error", "ids").([]any)
	if code(m) != "incomplete_selection" || len(full) != 2 {
		t.Fatal(m)
	}
	other := f.token("read,curate", f.project("Altro", "deny"))
	f.read(404, f.as(other, "POST", "/api/v1/curator/discard", map[string]any{"ids": full}))
	if got := list(f.read(200, f.as(other, "GET", "/api/v1/curator/candidates", nil))); len(got) != 0 {
		t.Fatal(got)
	}
	// Anche la richiesta, rimasta senza utilizzatori, può uscire: è una scelta in più.
	f.call(200, "POST", "/api/v1/curator/discard", map[string]any{"ids": []any{all[0]["id"], all[1]["id"], all[2]["id"]}})
	f.call(404, "GET", "/api/v1/exchanges/"+id, nil)
	for _, x := range list(f.call(200, "GET", "/api/v1/transactions", nil)) {
		if x["summary"] != nil {
			t.Fatal("titolo di un dato scartato", x)
		}
	}
}

func TestBackupRoutes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if got := list(f.call(200, "GET", "/api/v1/backups", nil)); len(got) != 1 {
		t.Fatal(got)
	}
	f.call(201, "POST", "/api/v1/backups", nil)
	f.call(200, "POST", "/api/v1/backups/abcdef01/verify", nil)
	f.s.Backups = fakeBackups{errors.New("copia danneggiata")}
	if m := f.call(500, "POST", "/api/v1/backups/abcdef01/verify", nil); code(m) != "backup_failed" {
		t.Fatal(m)
	}
	f.s.backup.Lock()
	f.call(409, "POST", "/api/v1/backups", nil)
	f.s.backup.Unlock()
	f.s.Backups = nil
	f.call(503, "POST", "/api/v1/backups", nil)
	if got := list(f.call(200, "GET", "/api/v1/backups", nil)); len(got) != 0 {
		t.Fatal(got)
	}
}

func (f *fixture) job(id string, states ...string) store.Job {
	f.t.Helper()
	ctx := deadline(f.t)
	for {
		j, err := f.s.Store.Job(id)
		if err != nil {
			f.t.Fatal(err)
		}
		if slices.Contains(states, j.Status) || slices.Contains(states, "waiting") && j.Status == "queued" && strings.HasPrefix(j.Error, "in attesa di ") {
			return j
		}
		select {
		case <-ctx.Done():
			f.t.Fatalf("lavoro fermo in %s", j.Status)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestJobs(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.call(503, "POST", "/api/v1/runs", map[string]any{"prompt": "x", "background": true})
	f.withQueue(t.Context())
	add := func(body map[string]any) string {
		body["background"] = true
		return f.call(202, "POST", "/api/v1/runs", body)["job_id"].(string)
	}
	id := add(map[string]any{"prompt": strings.Repeat("è", 100)})
	j := f.job(id, "done", "failed")
	if j.Status != "done" || j.Lane != "local" || j.Engine != "qwen" || j.Title != strings.Repeat("è", 80) {
		t.Fatal(j)
	}
	x := f.call(200, "GET", "/api/v1/exchanges/"+j.ExchangeID, nil)
	if at(x, "envelope", "execution", "routing_reason") != "predefinito locale" || at(x, "envelope", "context", "interface") != "agent" {
		t.Fatal(x)
	}
	f.call(409, "POST", "/api/v1/jobs/"+id+"/cancel", nil)
	f.call(409, "POST", "/api/v1/jobs/"+id+"/retry", nil)
	again := f.call(202, "POST", "/api/v1/exchanges/"+j.ExchangeID+"/rerun", map[string]any{"background": true})["job_id"].(string)
	if j = f.job(again, "done", "failed"); j.Status != "done" {
		t.Fatal(j)
	}

	// Solo l'indisponibilità consuma tentativi, la quota sospende il lavoro.
	calls := 0
	f.engine("qwen", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		if calls++; calls < 3 {
			return adapter.Result{}, adapter.Unavailable
		}
		return adapter.Result{}, adapter.Quota
	})
	id = add(map[string]any{"prompt": "x"})
	j = f.job(id, "waiting")
	if j.Attempts != 2 || !strings.HasPrefix(j.Error, "in attesa di qwen") {
		t.Fatal(j)
	}

	started := make(chan struct{}, 1)
	f.engine("qwen", func(ctx context.Context, _ adapter.Request, _ func(adapter.Delta)) (adapter.Result, error) {
		started <- struct{}{}
		<-ctx.Done()
		return adapter.Result{}, ctx.Err()
	})
	if err := f.s.Store.ResetEngine("qwen"); err != nil {
		t.Fatal(err)
	}
	<-started
	f.call(200, "POST", "/api/v1/jobs/"+id+"/cancel", nil)
	f.job(id, "cancelled")

	got := list(f.call(200, "GET", "/api/v1/jobs", nil))
	if len(got) != 3 || got[0]["request"] != nil {
		t.Fatal(got)
	}
	other := f.token("run,read", f.project("Altro", "ask"))
	if got = list(f.read(200, f.as(other, "GET", "/api/v1/jobs", nil))); len(got) != 0 {
		t.Fatal(got)
	}
	f.read(404, f.as(other, "POST", "/api/v1/jobs/"+id+"/retry", nil))
}

// Un arresto a metà lavoro non lo perde: il nuovo server lo riprende.
func TestRestartWithJob(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, stop := context.WithCancel(t.Context())
	f := fixtureAt(t, ctx, dir)
	started := make(chan struct{})
	f.engine("qwen", func(ctx context.Context, _ adapter.Request, _ func(adapter.Delta)) (adapter.Result, error) {
		close(started)
		<-ctx.Done()
		return adapter.Result{}, ctx.Err()
	})
	wait := f.withQueue(ctx)
	id := f.call(202, "POST", "/api/v1/runs", map[string]any{"prompt": "x", "background": true})["job_id"].(string)
	<-started
	stop()
	wait()
	f.s.Wait()
	f.s.Store.Close()

	f = fixtureAt(t, t.Context(), dir)
	f.withQueue(t.Context())
	if j := f.job(id, "done", "failed"); j.Status != "done" || j.Interruptions != 1 {
		t.Fatal(j)
	}
}

func TestRevokedJob(t *testing.T) {
	f := newFixture(t)
	f.s.UseQueue(queue.New(f.s.Store, f.s.Exec, queue.Options{}))
	token := f.token("read,run,cloud")
	body := map[string]any{"engine": "codex", "prompt": "zafferano", "background": true, "cloud_engine": "codex", "use_context": true}
	id := f.read(202, f.as(token, "POST", "/api/v1/runs", body))["job_id"].(string)
	tok, err := f.s.Store.CheckToken(token)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.Store.RevokeToken(tok.ID); err != nil {
		t.Fatal(err)
	}
	f.ask(map[string]any{"engine": "mock", "prompt": "zafferano segreto"})
	f.engine("codex", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		t.Error("invio dopo la revoca")
		return adapter.Result{}, adapter.Failure
	})
	f.withQueue(t.Context())
	j := f.job(id, "failed", "done")
	if j.Status != "failed" || j.Attempts != 1 || !strings.Contains(j.Error, "revocato") {
		t.Fatal(j)
	}
	f.call(409, "POST", "/api/v1/jobs/"+id+"/retry", nil)
}

func TestIdempotentStart(t *testing.T) {
	f := newFixture(t)
	const body = `{"steps":[{"prompt":"uno","engine":"mock"},{"prompt":"due","engine":"mock"}]}`
	post := func(token, raw string, want int) any {
		r := httptest.NewRequest("POST", "/api/v1/pipelines", strings.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", "prova")
		return f.read(want, f.serve(r))["run_id"]
	}
	id := post(testToken, body, 202)
	if id == nil || post(testToken, body, 202) != id {
		t.Fatal("corsa duplicata")
	}
	post(testToken, strings.Replace(body, "uno", "altro", 1), 409)
	f.s.Wait()
	if post(testToken, body, 202) != id {
		t.Fatal("corsa finita duplicata")
	}
	if n := at(f.call(200, "GET", "/api/v1/status", nil), "counts", "exchanges"); n != 2.0 {
		t.Fatal(n)
	}
	if post(f.token("read,run"), body, 202) == id {
		t.Fatal("corsa condivisa fra token")
	}
	f.s.Wait()
	f.s.hub.keep = 0
	if post(testToken, body, 202) == id {
		t.Fatal("corsa scaduta")
	}
}

func TestJobPermissions(t *testing.T) {
	f := newFixture(t)
	f.s.UseQueue(queue.New(f.s.Store, f.s.Exec, queue.Options{}))
	token := f.token("read,run,cloud")
	id := f.read(202, f.as(token, "POST", "/api/v1/runs", `{"engine":"codex","prompt":"test","background":true,"cloud_engine":"codex","use_context":true}`))["job_id"].(string)
	job, err := f.s.Store.Job(id)
	if err != nil || bytes.Contains(job.Request, []byte(token)) {
		t.Fatal("richiesta in coda non valida", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(f.s.Store.Dir(), "harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, update := range []string{`scopes='["read","run"]'`, `scopes='["cloud","read"]'`, `scopes='["run","cloud"]', projects='["altro"]'`, `projects='[]', expires_at='2000-01-01T00:00:00Z'`} {
		if _, err = db.Exec("UPDATE tokens SET " + update); err != nil {
			t.Fatal(err)
		}
		if _, err = f.s.Exec(t.Context(), job); !errors.Is(err, store.ErrToken) && !errors.Is(err, errScope) {
			t.Fatal(update, err)
		}
	}
	if tx, err := f.s.Store.Transactions(); err != nil || len(tx) != 0 {
		t.Fatal("esecuzione iniziata senza permessi", err)
	}
}

// Dal titolare la pagina decide se conservare la bozza: stabile tra due accessi,
// diverso tra due token.
func TestSessionHolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	seen := map[string]bool{}
	for _, value := range []string{testToken, f.token("read"), f.token("read")} {
		first := f.read(200, f.as(value, "POST", "/api/v1/session", nil))["holder"]
		again := f.read(200, f.as(value, "POST", "/api/v1/session", nil))["holder"]
		id, _ := first.(string)
		if id == "" || again != first || seen[id] {
			t.Fatal(first, again, seen)
		}
		seen[id] = true
	}
}
