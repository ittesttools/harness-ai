package adapter

import (
	"encoding/json"
	"io"
	"strings"

	"harness/internal/envelope"
)

type geminiModel struct {
	Model string `json:"model"`
	ID    string `json:"model_id"`
	Name  string `json:"model_name"`
}
type geminiEvent struct {
	geminiModel
	Event string
	Step  struct {
		geminiModel
		Type  string `json:"step_type"`
		Delta string `json:"text_delta"`
	} `json:"step_update"`
	Delta  string `json:"text_delta"`
	Error  json.RawMessage
	Result *struct {
		geminiModel
		Status, Response string
		Error            json.RawMessage
		Usage            *usage
	}
}

func decodeGemini(reader io.Reader, emit func(Delta)) (res Result, err error) {
	var hints quotaHints
	defer func() { err = hints.apply(err) }()
	dec := json.NewDecoder(reader)
	var out strings.Builder
	defer func() { res.Text = out.String() }()
	done := false
	// Come per le altre CLI, l'evento finale chiude la lettura.
	for !done {
		var ev geminiEvent
		if err := hints.decode(dec, &ev); err == io.EOF {
			break
		} else if err != nil {
			return res, Failure
		}
		setModel := func(m geminiModel) {
			for _, s := range []string{m.Name, m.Model, m.ID} {
				if s != "" {
					res.Model = s
				}
			}
		}
		setModel(ev.geminiModel)
		switch ev.Event {
		case "step_update":
			setModel(ev.Step.geminiModel)
			if ev.Step.Type != "agent_response" {
				continue
			}
			delta := ev.Step.Delta
			if delta == "" {
				delta = ev.Delta
			}
			if delta != "" {
				out.WriteString(delta)
				emit(Delta{delta})
			}
		case "error":
			return res, structuredError(ev.Error, "", "")
		case "result":
			r := ev.Result
			if r == nil {
				return res, Failure
			}
			setModel(r.geminiModel)
			if u := r.Usage; u != nil {
				res.Usage = envelope.Usage{InputTokens: u.Input, OutputTokens: u.Output + u.Thinking}
			}
			if r.Status != "SUCCESS" {
				return res, structuredError(r.Error, r.Status, r.Response)
			}
			if r.Response != "" && strings.HasPrefix(r.Response, out.String()) {
				if tail := r.Response[out.Len():]; tail != "" {
					out.WriteString(tail)
					emit(Delta{tail})
				}
			}
			done = true
		}
	}
	if !done || out.Len() == 0 {
		return res, Failure
	}
	return res, nil
}
