package envelope

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func valid() Envelope {
	ts := time.Now().UTC()
	return Envelope{
		SchemaVersion: Version,
		Identity:      Identity{ExchangeID: NewID("ex"), TransactionID: NewID("tx"), TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16)},
		Context:       Context{Interface: "cli", Actor: "utente", Project: NewID("pr"), MemoryLevel: "project"},
		Intent:        Intent{Purpose: "create", InputTypes: []string{"text"}, OutputType: "text"},
		Execution:     Execution{Engine: "mock", Provider: "locale", Model: "prova", Local: true, Params: map[string]any{}, Extensions: []any{}, RoutingReason: "scelta esplicita"},
		Data:          Data{Inputs: []FileRef{{NewID("fl"), 1, "prompt", "text/plain"}}, Outputs: []FileRef{{NewID("fl"), 1, "response", "text/plain"}}},
		Outcome:       Outcome{Status: "ok", StartedAt: ts, EndedAt: ts, Cost: Cost{Currency: "EUR", Basis: "local"}, ContentCredentials: []any{}},
	}
}
func TestSchema(t *testing.T) {
	t.Parallel()
	v := valid()
	if err := v.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Envelope){
		"error_senza_causa": func(e *Envelope) { e.Outcome.Status = "error" },
		"ok_con_errore":     func(e *Envelope) { e.Outcome.Error = &Error{Code: "errore", Message: "guasto"} },
		"version":           func(e *Envelope) { e.SchemaVersion = "1.1" },
		"identity":          func(e *Envelope) { e.Identity.TraceID = "xyz" },
		"uuid":              func(e *Envelope) { e.Identity.ExchangeID = NewID("tx") },
		"context":           func(e *Envelope) { e.Context.MemoryLevel = "forever" },
		"intent":            func(e *Envelope) { e.Intent.InputTypes[0] = "pdf" },
		"execution":         func(e *Envelope) { e.Execution.Params = nil },
		"data":              func(e *Envelope) { e.Data.Inputs[0].Version = 0 },
		"prompt":            func(e *Envelope) { e.Data.Inputs[0].Role = "altro" },
		"response":          func(e *Envelope) { e.Data.Outputs = nil },
		"outcome":           func(e *Envelope) { e.Outcome.Usage.InputTokens = -1 },
		"time":              func(e *Envelope) { e.Outcome.EndedAt = e.Outcome.StartedAt.Add(-time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := valid()
			change(&e)
			if e.Validate() == nil {
				t.Fatal("accettata busta non valida")
			}
		})
	}
	raw, _ := json.Marshal(v)
	for _, bad := range []string{
		strings.Replace(string(raw), `"local":true,`, "", 1),
		strings.Replace(string(raw), `"usage":{`, `"usage":{"x":1,`, 1),
		strings.Replace(string(raw), `"started_at":"`, `"started_at":"err`, 1),
		strings.Replace(string(raw), `"local":true`, `"local":false,"local":true`, 1),
		string(raw) + "{}", string(raw) + "x",
	} {
		if Validate([]byte(bad)) == nil {
			t.Fatalf("accettato: %s", bad)
		}
	}
}
func TestIDs(t *testing.T) {
	t.Parallel()
	var old string
	for range 5000 {
		id := NewID("jb")
		if id <= old || !ValidID(id, "jb") {
			t.Fatalf("ID non ordinati: %q, %q", old, id)
		}
		old = id
	}
}
