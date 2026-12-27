package registry

import (
	_ "embed"
	"encoding/json"
	"strings"

	"harness/internal/adapter"
	"harness/internal/store"
)

// Dati del listino models.dev (MIT), importi in USD per milione di token.
//
//go:embed data/models.json
var listJSON []byte

type Rates struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}
type Tier struct {
	Rates
	Tier struct {
		Size int64  `json:"size"`
		Type string `json:"type"`
	} `json:"tier"`
}
type Model struct {
	Name string `json:"name"`
	Cost *struct {
		Rates
		Tiers []Tier `json:"tiers,omitempty"`
	} `json:"cost"`
	Limit struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Modalities struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
}

var providers = func() map[string]map[string]Model {
	var data struct{ Providers map[string]map[string]Model }
	if err := json.Unmarshal(listJSON, &data); err != nil {
		panic(err)
	}
	return data.Providers
}()

// Lookup cerca il modello nel listino del fornitore dietro a quel tipo di motore.
func Lookup(kind, name string) (Model, bool) {
	provider := map[string]string{adapter.Codex: "openai", adapter.Claude: "anthropic", adapter.Antigravity: "google"}[kind]
	key := strings.ToLower(strings.TrimSpace(name))
	key = strings.TrimPrefix(strings.TrimPrefix(key, "models/"), provider+"/")
	m, ok := providers[provider][key]
	return m, ok
}
func ListPrice(kind, name string, in, out int64) (float64, bool) {
	m, ok := Lookup(kind, name)
	if !ok || m.Cost == nil {
		return 0, false
	}
	rates := m.Cost.Rates
	var threshold int64
	for _, tier := range m.Cost.Tiers {
		if tier.Tier.Type == "context" && in > tier.Tier.Size && tier.Tier.Size > threshold {
			rates = tier.Rates
			threshold = tier.Tier.Size
		}
	}
	return (float64(in)*rates.Input + float64(out)*rates.Output) / 1e6, true
}
func Usage(s *store.Store, c Catalog, projects []string, days int) (store.UsageReport, error) {
	return s.UsageFor(projects, days, func(engine, name string, in, out int64) (float64, bool) {
		return ListPrice(c[engine].Type, name, in, out)
	})
}
