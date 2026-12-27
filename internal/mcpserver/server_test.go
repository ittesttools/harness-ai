package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"harness/internal/store"
)

// idBody ha 36 caratteri ammessi dagli identificativi harness.
const idBody = "01234567-8901-2345-6789-012345678901"

func testID(prefix string) string { return prefix + "_" + idBody }

// connect avvia una finta API e collega un client MCP al server in memoria.
func connect(t *testing.T, h http.Handler) *mcp.ClientSession {
	t.Helper()
	api := httptest.NewServer(h)
	t.Cleanup(api.Close)
	c, err := New(api.URL, "token-di-prova")
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	st, ct := mcp.NewInMemoryTransports()
	srv := Server(c, "v0.0.0-test")
	sctx, scancel := context.WithCancel(context.Background())
	if _, err := srv.Connect(sctx, st, nil); err != nil {
		t.Fatalf("connessione del server: %v", err)
	}
	cl := mcp.NewClient(&mcp.Implementation{Name: "client-di-prova", Version: "v0"}, nil)
	cs, err := cl.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatalf("connessione del client: %v", err)
	}
	t.Cleanup(func() {
		cs.Close()
		scancel()
	})
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
	}
	return res
}

func resultMap(t *testing.T, res *mcp.CallToolResult) map[string]any {
	t.Helper()
	if m, ok := res.StructuredContent.(map[string]any); ok {
		return m
	}
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			var m map[string]any
			if json.Unmarshal([]byte(tc.Text), &m) == nil {
				return m
			}
		}
	}
	t.Fatalf("risposta senza contenuto strutturato")
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func TestToolNames(t *testing.T) {
	cs := connect(t, http.NotFoundHandler())
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	want := []string{"get_exchange", "get_file", "list_engines", "list_projects", "list_skills", "pipeline", "propose_memory", "rerun", "run", "search_memory"}
	sort.Strings(want)
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("strumenti %v, attesi %v", names, want)
	}
}

func TestRun(t *testing.T) {
	runID, exID := "run_"+strings.Repeat("ab", 32), testID("ex")
	var gotBody map[string]any
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs":
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			writeJSON(w, map[string]any{"run_id": runID})
		case r.URL.Path == "/api/v1/runs/"+runID+"/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: TEXT_MESSAGE_START\ndata: {}\n\n")
			fmt.Fprint(w, "event: TEXT_MESSAGE_CONTENT\ndata: {\"delta\":\"Ciao\"}\n\n")
			fmt.Fprint(w, "event: TEXT_MESSAGE_CONTENT\ndata: {\"delta\":\" mondo\"}\n\n")
			fmt.Fprintf(w, "event: CUSTOM\ndata: {\"name\":\"envelope\",\"value\":{\"execution\":{\"engine\":\"locale\"},\"identity\":{\"exchange_id\":%q,\"transaction_id\":\"tx-1\"}}}\n\n", exID)
			fmt.Fprint(w, "event: RUN_FINISHED\ndata: {}\n\n")
		default:
			http.NotFound(w, r)
		}
	})
	cs := connect(t, h)
	res := call(t, cs, "run", map[string]any{"project": store.DefaultProject, "prompt": "saluta", "skills": []string{"breve"}})
	if res.IsError {
		t.Fatalf("run in errore: %v", res.Content)
	}
	if gotBody["allow_cloud"] != true {
		t.Errorf("allow_cloud non inviato: %v", gotBody)
	}
	if got := fmt.Sprint(gotBody["skills"]); got != "[breve]" {
		t.Errorf("skill non inviate: %v", gotBody)
	}
	if gotBody["project"] != store.DefaultProject {
		t.Errorf("progetto %v, atteso %v", gotBody["project"], store.DefaultProject)
	}
	out := resultMap(t, res)
	if out["text"] != "Ciao mondo" {
		t.Errorf("testo %q", out["text"])
	}
	if out["engine"] != "locale" || out["exchange_id"] != exID || out["transaction_id"] != "tx-1" {
		t.Errorf("esito inatteso: %v", out)
	}
}

func TestRunAPIError(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs" {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": map[string]any{"code": "invalid_prompt", "message": "prompt troppo corto"}})
			return
		}
		http.NotFound(w, r)
	})
	cs := connect(t, h)
	res := call(t, cs, "run", map[string]any{"prompt": "a"})
	if !res.IsError {
		t.Fatalf("atteso un errore dello strumento")
	}
	var text string
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	if !strings.Contains(text, "prompt troppo corto") {
		t.Fatalf("messaggio %q", text)
	}
}

func TestMalformedID(t *testing.T) {
	cs := connect(t, http.NotFoundHandler())
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"rerun", map[string]any{"exchange_id": "sbagliato"}},
		{"get_exchange", map[string]any{"exchange_id": "PR_" + idBody}},
		{"get_file", map[string]any{"file_id": "file-uno"}},
	} {
		res := call(t, cs, tc.tool, tc.args)
		if !res.IsError {
			t.Errorf("%s: atteso un errore con identificativo non valido", tc.tool)
		}
	}
}

func TestSearchMemory(t *testing.T) {
	var q url.Values
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/exchanges" {
			q = r.URL.Query()
			writeJSON(w, map[string]any{"items": []map[string]any{{
				"envelope": map[string]any{
					"identity":  map[string]any{"exchange_id": testID("ex")},
					"execution": map[string]any{"engine": "locale"},
					"outcome":   map[string]any{"started_at": "2024-01-01T10:00:00Z"},
				},
				"excerpt_prompt": "saluta", "excerpt_response": "Ciao",
			}}})
			return
		}
		http.NotFound(w, r)
	})
	cs := connect(t, h)
	res := call(t, cs, "search_memory", map[string]any{"query": "saluta", "project": store.DefaultProject})
	if res.IsError {
		t.Fatalf("search_memory in errore: %v", res.Content)
	}
	if q.Get("q") != "saluta" || q.Get("limit") != "10" || q.Get("project") != store.DefaultProject {
		t.Errorf("parametri %v", q)
	}
	out := resultMap(t, res)
	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("elementi %v", out["items"])
	}
	item := items[0].(map[string]any)
	if item["exchange_id"] != testID("ex") || item["response"] != "Ciao" || item["engine"] != "locale" || item["prompt"] != "saluta" {
		t.Errorf("estratto inatteso: %v", item)
	}
	q = nil
	if res := call(t, cs, "search_memory", map[string]any{"query": "saluta", "limit": 100}); res.IsError {
		t.Fatalf("search_memory in errore: %v", res.Content)
	} else if q.Get("limit") != "50" {
		t.Errorf("limite %q, atteso 50", q.Get("limit"))
	}
}

func TestGetFileText(t *testing.T) {
	fileID := testID("fi")
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/files/" + fileID:
			writeJSON(w, map[string]any{"id": fileID, "name": "nota.txt", "media_type": "text/plain", "size": 10})
		case "/api/v1/files/" + fileID + "/content":
			fmt.Fprint(w, "ciao mondo")
		default:
			http.NotFound(w, r)
		}
	})
	cs := connect(t, h)
	res := call(t, cs, "get_file", map[string]any{"file_id": fileID})
	if res.IsError {
		t.Fatalf("get_file in errore: %v", res.Content)
	}
	out := resultMap(t, res)
	if out["content"] != "ciao mondo" {
		t.Errorf("contenuto %q", out["content"])
	}
	meta, _ := out["metadata"].(map[string]any)
	if meta["name"] != "nota.txt" {
		t.Errorf("metadati %v", out["metadata"])
	}
}

func TestGetFileImage(t *testing.T) {
	fileID := testID("fi")
	contentCalled := false
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/files/"+fileID+"/content" {
			contentCalled = true
		}
		switch r.URL.Path {
		case "/api/v1/files/" + fileID:
			writeJSON(w, map[string]any{"id": fileID, "name": "foto.png", "media_type": "image/png", "size": 2048})
		default:
			http.NotFound(w, r)
		}
	})
	cs := connect(t, h)
	res := call(t, cs, "get_file", map[string]any{"file_id": fileID})
	if res.IsError {
		t.Fatalf("get_file in errore: %v", res.Content)
	}
	out := resultMap(t, res)
	if _, ok := out["content"]; ok {
		t.Errorf("atteso solo metadati, ottenuto %v", out)
	}
	if contentCalled {
		t.Errorf("il contenuto non andrebbe richiesto per un'immagine")
	}
}

// L'API vera risponde con un elenco semplice.
func TestLists(t *testing.T) {
	cs := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []map[string]any{{"id": r.URL.Path}})
	}))
	for tool, path := range map[string]string{"list_engines": "/api/v1/engines", "list_projects": "/api/v1/projects"} {
		res := call(t, cs, tool, nil)
		if res.IsError {
			t.Fatalf("%s: %v", tool, res.Content)
		}
		items, _ := resultMap(t, res)["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["id"] != path {
			t.Fatalf("%s: %v", tool, items)
		}
	}
}

// L'elenco delle skill arriva già dentro un oggetto.
func TestListSkills(t *testing.T) {
	cs := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"items": []map[string]any{{"name": r.URL.Path}}})
	}))
	res := call(t, cs, "list_skills", nil)
	items, _ := resultMap(t, res)["items"].([]any)
	if res.IsError || len(items) != 1 || items[0].(map[string]any)["name"] != "/api/v1/skills" {
		t.Fatal(res.Content, items)
	}
}

func TestProposeMemory(t *testing.T) {
	var got map[string]any
	cs := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/proposals" {
			t.Errorf("richiesta %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSON(w, map[string]any{"id": testID("mp"), "status": "pending", "text": "x", "neighbors": []any{map[string]any{"id": testID("ex"), "words": 0.7, "meaning": 0}}})
	}))
	if res := call(t, cs, "propose_memory", map[string]any{"text": "x", "sources": []string{}}); !res.IsError {
		t.Fatal("accettata senza fonti")
	}
	res := call(t, cs, "propose_memory", map[string]any{"text": "x", "kind": "fact", "sources": []string{testID("ex")}})
	if res.IsError {
		t.Fatal(res.Content)
	}
	out := resultMap(t, res)
	if out["status"] != "pending" || len(out["neighbors"].([]any)) != 1 || got["kind"] != "fact" || len(got["sources"].([]any)) != 1 {
		t.Fatal(out, got)
	}
}
