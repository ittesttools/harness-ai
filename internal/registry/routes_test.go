package registry

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestDeclared(t *testing.T) {
	t.Parallel()
	c, _, err := load([]byte(`{"engines":{
	"qwen":{"enabled":false},
	"piccolo":{"type":"openai","url":"http://127.0.0.1:8081/v1/"},
	"grande":{"type":"openai","name":"Grande","url":"http://[::1]:8082","model":"m","capabilities":["text"]},
	"nube":{"type":"openai","url":"https://api.example.com/v1","model":"m","secret":"nube-key","cost_per_call":0.1},
	"codex-due":{"type":"codex","model":"altro"}}}`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got := c.IDs(); !slices.Equal(got, []string{"qwen", "codex", "claude", "gemini", "mock", "codex-due", "grande", "nube", "piccolo"}) {
		t.Fatal(got)
	}
	if e := c["piccolo"]; !e.Local || e.URL != "http://127.0.0.1:8081" || e.Provider != "locale" || e.OutputTokens != 32768 || e.Cost.Basis != "local" {
		t.Fatal(e)
	}
	if e := c["nube"]; e.Local || e.URL != "https://api.example.com" || e.Provider != "api.example.com" || e.Cost.Basis != "api" || e.Cost.Amount != 0.1 {
		t.Fatal(e)
	}
	if e := c["codex-due"]; e.Local || e.Path != "codex" || e.Provider != "OpenAI" || e.Model != "altro" {
		t.Fatal(e)
	}
	if !c["qwen"].Disabled || c["qwen"].Health(t.Context()).State != "unavailable" || !c["grande"].Local || c["codex"].Disabled {
		t.Fatal(c)
	}
	if raw, err := json.Marshal(c["nube"]); err != nil || strings.Contains(string(raw), "nube-key") {
		t.Fatal(string(raw), err)
	}
	for raw, want := range map[string]string{
		`"x":{}`: "manca type", `"x":{"type":"altro"}`: "type sconosciuto", `"X":{"type":"mock"}`: "nome", `"auto":{"type":"mock"}`: "nome",
		`"x":{"type":"mock","colore":1}`: `"colore"`, `"qwen":{"type":"mock"}`: "non si cambia", `"codex":{"url":"https://a.example"}`: "solo per il tipo openai",
		`"x":{"type":"openai"}`: "url", `"x":{"type":"openai","url":"http://localhost:1"}`: "https", `"x":{"type":"openai","url":"http://a.example","model":"m"}`: "https",
		`"x":{"type":"openai","url":"https://a.example"}`: "model", `"x":{"type":"openai","url":"https://u:p@a.example","model":"m"}`: "credenziali",
		`"x":{"type":"openai","url":"https://a.example","model":"m","provider":"Locale"}`:        "motore cloud",
		`"x":{"type":"openai","url":"https://a.example","model":"m","secret":"Backup-password"}`: "secret",
		`"x":{"type":"mock","capabilities":["video"]}`:                                           "capabilities", `"x":{"type":"codex","model":"--full-auto"}`: "model",
	} {
		if _, _, err := load([]byte(`{"engines":{`+raw+`}}`), ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(raw, err)
		}
	}
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	raw := `{"engines":{"due":{"type":"mock","enabled":false},"solo-testo":{"type":"mock","capabilities":["text"]}},
	"routes":[{"output_type":"code","engines":["solo-testo","codex"]},{"purpose":"search","engines":["claude"]},{"engines":["due","qwen","claude"]}]}`
	c, routes, err := load([]byte(raw), "")
	if err != nil {
		t.Fatal(err)
	}
	off := map[string]string{"qwen": "spento"}
	choose := func(explicit, def, purpose, kind string) (string, string, error) {
		e, reason, err := c.Choose(explicit, store.Project{DefaultEngine: def}, purpose, kind, nil, routes, func(e Entry) (string, error) { return off[e.ID], nil })
		return e.ID, reason, err
	}
	for _, x := range [][6]string{
		{"", "", "create", "text", "claude", "regola 3 (ogni richiesta), saltati: due (disattivato), qwen (spento)"},
		{"", "", "search", "code", "codex", "regola 1 (output_type code), saltati: solo-testo (non produce code)"},
		{"", "", "search", "text", "claude", "regola 2 (purpose search)"},
		{"qwen", "", "create", "text", "qwen", "motore esplicito"},
		{"", "gemini", "create", "text", "gemini", "predefinito del progetto"},
	} {
		if id, reason, err := choose(x[0], x[1], x[2], x[3]); err != nil || id != x[4] || reason != x[5] {
			t.Fatal(x, id, reason, err)
		}
	}
	off["claude"] = "esaurito"
	if _, _, err = choose("", "", "search", "text"); !errors.Is(err, adapter.Unavailable) || !strings.Contains(err.Error(), "claude (esaurito)") {
		t.Fatal(err)
	}
	for raw, want := range map[string]string{
		`{"engines":["nessuno"]}`: "nessuno", `{"engines":[]}`: "vuoto", `{"purpose":"boh","engines":["qwen"]}`: "purpose",
		`{"output_type":"boh","engines":["qwen"]}`: "output_type", `{"motori":["qwen"]}`: `"motori"`,
	} {
		if _, err := Parse([]byte(`{"routes":[` + raw + `]}`)); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "regola 1") {
			t.Fatal(raw, err)
		}
	}
	// Il backup riscrive la configurazione: le regole devono restare.
	x, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(x)
	if _, kept, err := load(again, ""); err != nil || len(kept) != 3 {
		t.Fatal(string(again), err)
	}
}
