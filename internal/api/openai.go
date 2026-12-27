package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"harness/internal/orchestrator"
)

// API compatibile OpenAI: ogni richiesta è una corsa come le altre, con le
// stesse regole. Il consenso al cloud viene da un token con ambito cloud oppure
// da un'intestazione esplicita: il token principale da solo non lo dà.

const allowCloudHeader = "X-Harness-Allow-Cloud"

// chatConsent spiega come autorizzare il cloud a chi non può rispondere a una domanda.
func chatConsent(err error, plan orchestrator.Plan, p principal) error {
	var x *problem
	if !errors.As(err, &x) || x.code != consentCode {
		return err
	}
	how := "Usare un token con ambito cloud (harness tokens add NOME --scope run,cloud) oppure un motore locale."
	if p.can("cloud") {
		how = "Aggiungere l'intestazione " + allowCloudHeader + ": true oppure usare un token con ambito cloud (harness tokens add NOME --scope run,cloud)."
	}
	what := "La richiesta uscirebbe dal Mac e serve un consenso esplicito."
	if plan.Engine.Name != "" {
		what = fmt.Sprintf("Il progetto “%s” chiede il consenso prima di inviare dati a %s (%s).", plan.Project.Name, plan.Engine.Name, plan.Engine.Provider)
	}
	return refuse(http.StatusForbidden, consentCode, what+" "+how)
}

func openAIBody(err error) (int, []byte) {
	p := describe(err)
	kind := "invalid_request_error"
	switch {
	case p.status == http.StatusUnauthorized:
		kind = "authentication_error"
	case p.status == http.StatusForbidden:
		kind = "permission_error"
	case p.status == http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case p.status >= 499:
		kind = "server_error"
	}
	body := p.body()
	body["type"], body["param"] = kind, nil
	raw, _ := json.Marshal(map[string]any{"error": body})
	return p.status, raw
}

func writeOpenAI(w http.ResponseWriter, err error) {
	status, raw := openAIBody(err)
	writeJSON(w, status, json.RawMessage(raw))
}

func (s *Server) models(w http.ResponseWriter, _ *http.Request, _ principal) error {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	list := []model{{"auto", "model", 0, "harness"}}
	for _, id := range s.Catalog.IDs() {
		if e := s.Catalog[id]; !e.Disabled {
			list = append(list, model{id, "model", 0, e.Provider})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": list})
	return nil
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// text accetta una stringa o parti di solo testo.
func (m chatMessage) text(n int) (string, error) {
	var plain *string
	if json.Unmarshal(m.Content, &plain) == nil && plain != nil {
		return *plain, nil
	}
	var parts []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if json.Unmarshal(m.Content, &parts) != nil || len(parts) == 0 {
		return "", invalid(fmt.Sprintf("Messaggio %d: il contenuto deve essere una stringa o un elenco di parti di testo.", n))
	}
	texts := make([]string, len(parts))
	for i, part := range parts {
		if part.Type != "text" || part.Text == nil {
			return "", invalid(fmt.Sprintf("Messaggio %d: sono ammesse solo parti di tipo text.", n))
		}
		texts[i] = *part.Text
	}
	return strings.Join(texts, "\n"), nil
}

// chatPrompt riduce la conversazione a un solo testo, l'unica forma che tutti
// i motori accettano. Un messaggio isolato passa invariato.
func chatPrompt(messages []chatMessage) (string, error) {
	if len(messages) == 0 {
		return "", invalid("Serve almeno un messaggio.")
	}
	var system, turns []string
	for i, m := range messages {
		text, err := m.text(i + 1)
		if err != nil {
			return "", err
		}
		switch m.Role {
		case "system":
			system = append(system, text)
		case "user":
			turns = append(turns, "Utente:\n"+text)
		case "assistant":
			turns = append(turns, "Assistente:\n"+text)
		default:
			return "", invalid(fmt.Sprintf("Messaggio %d: ruolo non ammesso, usare system, user o assistant.", i+1))
		}
		if i == len(messages)-1 && m.Role != "user" {
			return "", invalid("L'ultimo messaggio deve essere dell'utente.")
		}
		if len(messages) == 1 {
			return text, nil
		}
	}
	var out []string
	if len(system) > 0 {
		out = append(out, "Istruzioni:\n"+strings.Join(system, "\n\n"))
	}
	if len(turns) == 1 {
		return strings.Join(append(out, strings.TrimPrefix(turns[0], "Utente:\n")), "\n\n"), nil
	}
	out = append(out, "Conversazione:\n"+strings.Join(turns, "\n\n"), "Scrivi solo la prossima risposta dell'assistente.")
	return strings.Join(out, "\n\n"), nil
}

type chatUsage struct {
	Prompt     int64 `json:"prompt_tokens"`
	Completion int64 `json:"completion_tokens"`
	Total      int64 `json:"total_tokens"`
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, p principal) error {
	var body struct {
		Model         string        `json:"model"`
		Messages      []chatMessage `json:"messages"`
		Stream        bool          `json:"stream"`
		StreamOptions struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	if err := decode(w, r, false, &body); err != nil {
		return err
	}
	prompt, err := chatPrompt(body.Messages)
	if err != nil {
		return err
	}
	req := orchestrator.Request{Project: r.Header.Get("X-Harness-Project"), Prompt: prompt, AllowCloud: !p.main && p.can("cloud") || r.Header.Get(allowCloudHeader) == "true"}
	switch _, ok := s.Catalog[body.Model]; {
	case body.Model == "auto":
	case ok:
		req.Engine = body.Model
	default:
		return refuse(http.StatusNotFound, "model_not_found", "Modello sconosciuto: usare auto o uno di GET /v1/models.")
	}
	plan, err := s.admit(p, "", &req, orchestrator.Carry{})
	if err != nil {
		return chatConsent(err, plan, p)
	}
	// Qui la corsa appartiene alla richiesta: finisce con il cliente o con il server.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)()

	created := time.Now().Unix()
	if !body.Stream {
		result, err := s.runner.Run(ctx, req, nil)
		if err != nil {
			return err
		}
		env := result.Envelopes[0]
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "chatcmpl-" + env.Identity.ExchangeID, "object": "chat.completion", "created": created, "model": env.Execution.Engine,
			"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": result.Text}, "finish_reason": "stop"}},
			"usage":   usageOf(result),
		})
		return nil
	}

	id := randomID("chatcmpl-")
	f := newFeed(w, pingEvery)
	send := func(value any) {
		raw, err := json.Marshal(value)
		if err == nil {
			err = f.send("data: " + string(raw) + "\n\n")
		}
		if err != nil {
			cancel() // il cliente non c'è più
		}
	}
	model := plan.Engine.ID
	chunk := func(delta map[string]string, finish any) map[string]any {
		return map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	started := false
	result, err := s.runner.Run(ctx, req, func(e orchestrator.Event) {
		// Il motore può cambiare per un ripiego, ma mai dopo il primo testo.
		if route, ok := e.Value.(map[string]string); ok && e.Name == "routing" {
			model = route["engine"]
		}
		if e.Type != "TEXT_MESSAGE_CONTENT" || e.Delta == "" {
			return
		}
		if !started {
			started = true
			send(chunk(map[string]string{"role": "assistant", "content": ""}, nil))
		}
		send(chunk(map[string]string{"content": e.Delta}, nil))
	})
	opened := f.close()
	if err != nil {
		if !opened {
			return err
		}
		_, raw := openAIBody(err)
		f.send("data: " + string(raw) + "\n\n")
		return nil
	}
	model = result.Envelopes[0].Execution.Engine
	send(chunk(map[string]string{}, "stop"))
	if body.StreamOptions.IncludeUsage {
		last := chunk(nil, nil)
		last["choices"], last["usage"] = []any{}, usageOf(result)
		send(last)
	}
	f.send("data: [DONE]\n\n")
	return nil
}

func usageOf(result orchestrator.Result) chatUsage {
	u := result.Envelopes[0].Outcome.Usage
	return chatUsage{u.InputTokens, u.OutputTokens, u.InputTokens + u.OutputTokens}
}
