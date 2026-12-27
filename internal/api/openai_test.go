package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestOpenAI(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	models := f.call(200, "GET", "/v1/models", nil)
	if data := models["data"].([]any); len(data) != 6 || data[0].(map[string]any)["id"] != "auto" {
		t.Fatal(models)
	}
	body := map[string]any{"model": "auto", "temperature": 0.2, "ignoto": true, "messages": []any{map[string]any{"role": "user", "content": "ciao"}}}
	m := f.call(200, "POST", "/v1/chat/completions", body)
	choice := m["choices"].([]any)[0].(map[string]any)
	if m["object"] != "chat.completion" || at(choice, "message", "content") != "eco: ciao" || choice["finish_reason"] != "stop" || at(m, "usage", "total_tokens").(float64) <= 0 {
		t.Fatal(m)
	}
	// La corsa è registrata come le altre.
	if got := list(f.call(200, "GET", "/api/v1/exchanges", nil)); len(got) != 1 || at(got[0], "envelope", "context", "project") != store.DefaultProject {
		t.Fatal(got)
	}

	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	w := f.as(testToken, "POST", "/v1/chat/completions", body)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatal(w.Code, w.Body)
	}
	var text string
	blocks := strings.Split(strings.TrimSpace(w.Body.String()), "\n\n")
	if blocks[len(blocks)-1] != "data: [DONE]" || !strings.Contains(blocks[len(blocks)-2], `"total_tokens"`) || !strings.Contains(blocks[len(blocks)-3], `"finish_reason":"stop"`) {
		t.Fatal(w.Body)
	}
	for _, b := range blocks[:len(blocks)-2] {
		var c struct {
			Choices []struct{ Delta struct{ Content string } }
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(b, "data: ")), &c); err != nil {
			t.Fatal(err, b)
		}
		text += c.Choices[0].Delta.Content
	}
	if text != "eco: ciao" {
		t.Fatal(text)
	}
}

func TestOpenAIRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for body, want := range map[string]int{
		`{"model":"auto","messages":[]}`:                                                                         400,
		`{"model":"auto","messages":[{"role":"tool","content":"x"}]}`:                                            400,
		`{"model":"auto","messages":[{"role":"user","content":null}]}`:                                           400,
		`{"model":"auto","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`: 400,
		`{"model":"auto","messages":[{"role":"user","content":"x"},{"role":"assistant","content":"y"}]}`:         400,
		`{"model":"gpt-x","messages":[{"role":"user","content":"x"}]}`:                                           404,
		`{`: 400,
	} {
		m := f.call(want, "POST", "/v1/chat/completions", body)
		if at(m, "error", "type") != "invalid_request_error" || at(m, "error", "message") == "" {
			t.Errorf("%s: %v", body, m)
		}
	}
	// Il consenso viene da un token con ambito cloud o dall'intestazione.
	cloud := `{"model":"claude","messages":[{"role":"user","content":"x"}]}`
	if m := f.read(403, f.as(f.token("run"), "POST", "/v1/chat/completions", cloud)); at(m, "error", "code") != "cloud_consent_required" {
		t.Fatal(m)
	}
	f.read(200, f.as(f.token("run,cloud"), "POST", "/v1/chat/completions", cloud))
	header := func(token, value string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(cloud))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Harness-Allow-Cloud", value)
		return f.serve(r)
	}
	for _, value := range []string{"", "false", "1"} {
		m := f.read(403, header(testToken, value))
		if message, _ := at(m, "error", "message").(string); at(m, "error", "code") != "cloud_consent_required" || at(m, "error", "type") != "permission_error" || !strings.Contains(message, "X-Harness-Allow-Cloud") || !strings.Contains(message, "Claude Code") {
			t.Fatal(value, m)
		}
	}
	f.read(200, header(testToken, "true"))
	// L'intestazione non dà a un token un ambito che non ha.
	f.read(403, header(f.token("run"), "true"))

	p := f.project("Dedicato", "ask")
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"mock","messages":[{"role":"user","content":"x"}]}`))
	r.Header.Set("Authorization", "Bearer "+f.token("run", store.DefaultProject))
	r.Header.Set("X-Harness-Project", p)
	f.read(404, f.serve(r))
	f.read(200, f.as(f.token("run", p), "POST", "/v1/chat/completions", `{"model":"mock","messages":[{"role":"user","content":"x"}]}`))
	if got := list(f.call(200, "GET", "/api/v1/exchanges?project="+p, nil)); len(got) != 1 {
		t.Fatal(got)
	}

	// Un errore prima del primo testo conserva il codice, dopo arriva nel flusso.
	stream := `{"model":"qwen","stream":true,"messages":[{"role":"user","content":"x"}]}`
	f.engine("qwen", func(context.Context, adapter.Request, func(adapter.Delta)) (adapter.Result, error) {
		return adapter.Result{}, adapter.Quota
	})
	if m := f.call(429, "POST", "/v1/chat/completions", stream); at(m, "error", "type") != "rate_limit_error" {
		t.Fatal(m)
	}
	if err := f.s.Store.ResetEngine("qwen"); err != nil {
		t.Fatal(err)
	}
	f.engine("qwen", func(_ context.Context, _ adapter.Request, emit func(adapter.Delta)) (adapter.Result, error) {
		emit(adapter.Delta{Text: "inizio"})
		return adapter.Result{}, adapter.Failure
	})
	w := f.as(testToken, "POST", "/v1/chat/completions", stream)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":"engine_error"`) || strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestChatPrompt(t *testing.T) {
	t.Parallel()
	msg := func(role, text string) chatMessage {
		raw, _ := json.Marshal(text)
		return chatMessage{role, raw}
	}
	for _, c := range []struct {
		in   []chatMessage
		want string
	}{
		{[]chatMessage{msg("user", " ciao\n")}, " ciao\n"},
		{[]chatMessage{{"user", json.RawMessage(`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`)}}, "a\nb"},
		{[]chatMessage{msg("system", "breve"), msg("user", "ciao")}, "Istruzioni:\nbreve\n\nciao"},
		{[]chatMessage{msg("user", "a"), msg("assistant", "b"), msg("user", "c")}, "Conversazione:\nUtente:\na\n\nAssistente:\nb\n\nUtente:\nc\n\nScrivi solo la prossima risposta dell'assistente."},
	} {
		if got, err := chatPrompt(c.in); err != nil || got != c.want {
			t.Errorf("%q, atteso %q (%v)", got, c.want, err)
		}
	}
}
