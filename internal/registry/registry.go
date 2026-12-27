// Package registry descrive i motori. La configurazione non può dichiarare
// locale un motore: lo decide il suo tipo e, per openai, l'indirizzo.
package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"harness/internal/adapter"
	"harness/internal/envelope"
	"harness/internal/secrets"
	"harness/internal/store"
)

type Config struct {
	Path           string       `json:"path,omitempty"`
	TimeoutSeconds int          `json:"timeout_seconds"`
	OutputTokens   int64        `json:"output_tokens"`
	Limits         store.Limits `json:"limits"`
	CostPerCall    float64      `json:"cost_per_call"`
	CommercialUse  string       `json:"commercial_use"`
	Note           string       `json:"note"`
	Source         string       `json:"source"`
}
type Entry struct {
	ID           string   `json:"id"`
	Type         string   `json:"type"`
	Name         string   `json:"name"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	ModelInfo    *Model   `json:"model_info,omitempty"`
	URL          string   `json:"url,omitempty"`
	Local        bool     `json:"local"`
	Disabled     bool     `json:"disabled,omitempty"`
	Capabilities []string `json:"capabilities"`
	InputTypes   []string `json:"input_types"`
	Config
	Cost   envelope.Cost  `json:"cost"`
	Engine adapter.Engine `json:"-"`
}

// declared è una voce di engines in config.json.
type declared struct {
	Config
	Type         string   `json:"type"`
	Name         string   `json:"name"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	Capabilities []string `json:"capabilities"`
	InputTypes   []string `json:"input_types"`
	URL          string   `json:"url"`
	Secret       string   `json:"secret"`
	Enabled      bool     `json:"enabled"`
}

func (e Entry) Timeout() time.Duration { return time.Duration(e.TimeoutSeconds) * time.Second }

// Health non contatta un motore disattivato.
func (e Entry) Health(ctx context.Context) adapter.Health {
	if e.Disabled {
		return adapter.Health{State: "unavailable", Detail: "disattivato in config.json"}
	}
	return e.Engine.Health(ctx)
}

type Catalog map[string]Entry

// builtin sono i motori presenti anche senza configurazione, nell'ordine mostrato.
var builtin = []struct{ id, kind, name, provider, url string }{
	{"qwen", adapter.OpenAI, "Qwen", "locale", "http://127.0.0.1:8080"},
	{"codex", adapter.Codex, "Codex", "OpenAI", ""},
	{"claude", adapter.Claude, "Claude Code", "Anthropic", ""},
	{"gemini", adapter.Antigravity, "Gemini", "Google", ""},
	{"mock", adapter.Mock, "Simulatore", "harness", ""},
}

// IDs elenca prima i predefiniti, poi gli altri in ordine alfabetico.
func (c Catalog) IDs() []string {
	var ids []string
	for _, b := range builtin {
		if _, ok := c[b.id]; ok {
			ids = append(ids, b.id)
		}
	}
	first := len(ids)
	for id := range c {
		if !slices.Contains(ids[:first], id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids[first:])
	return ids
}

func Load(dir string) (Catalog, error) {
	cat, _, err := LoadAll(dir)
	return cat, err
}

// LoadAll legge insieme motori e regole di instradamento.
func LoadAll(dir string) (Catalog, []Route, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		raw = []byte("{}")
	} else if err != nil {
		return nil, nil, err
	}
	return load(raw, dir)
}

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

func load(raw []byte, dir string) (Catalog, []Route, error) {
	var cfg struct {
		Engines map[string]json.RawMessage `json:"engines"`
		Routes  []json.RawMessage          `json:"routes"`
		Vault   secrets.Config             `json:"vault"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return nil, nil, errors.New("config.json non valido")
	}
	if err := cfg.Vault.Validate(); err != nil {
		return nil, nil, err
	}
	keys := cfg.Vault.Open(dir)
	for _, b := range builtin {
		if _, ok := cfg.Engines[b.id]; !ok {
			if cfg.Engines == nil {
				cfg.Engines = map[string]json.RawMessage{}
			}
			cfg.Engines[b.id] = json.RawMessage("{}")
		}
	}
	cat := Catalog{}
	for _, id := range slices.Sorted(maps.Keys(cfg.Engines)) {
		e, err := declare(id, cfg.Engines[id], dir, keys)
		if err != nil {
			return nil, nil, fmt.Errorf("motore %s in config.json: %w", id, err)
		}
		cat[id] = e
	}
	routes, err := cat.routes(cfg.Routes)
	if err != nil {
		return nil, nil, err
	}
	return cat, routes, nil
}

func strict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if _, field, ok := strings.Cut(err.Error(), "unknown field "); ok {
			return errors.New("voce sconosciuta " + field)
		}
		return errors.New("valore di tipo sbagliato")
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("valore di tipo sbagliato")
	}
	return nil
}

// declare completa una voce con i valori predefiniti del suo tipo e la controlla.
func declare(id string, raw json.RawMessage, dir string, keys secrets.Vault) (e Entry, err error) {
	d := declared{Name: id, Enabled: true, Capabilities: slices.Clone(Kinds)}
	known := false
	for _, b := range builtin {
		if b.id == id {
			known = true
			d.Type, d.Name, d.Provider, d.URL = b.kind, b.name, b.provider, b.url
		}
	}
	if !known && (!validID.MatchString(id) || id == "auto") {
		return e, errors.New("nome non valido: minuscole, cifre, punto, trattino e trattino basso, massimo 64, diverso da auto")
	}
	// Tipo e indirizzo servono prima del resto, perché ne dipendono i predefiniti.
	head := struct{ Type, URL string }{d.Type, d.URL}
	if json.Unmarshal(raw, &head) != nil {
		return e, errors.New("valore di tipo sbagliato")
	}
	if known && head.Type != d.Type {
		return e, errors.New("il tipo di un motore predefinito è " + d.Type + " e non si cambia: dichiararne uno con un altro nome")
	}
	var possible []string
	d.InputTypes, possible = adapter.InputTypes(head.Type)
	d.InputTypes = slices.Clone(d.InputTypes) // la configurazione ci scrive sopra
	d.TimeoutSeconds, d.OutputTokens, d.CommercialUse, d.Note = 900, 4096, "unknown", "Licenza da verificare"
	cli := false
	switch head.Type {
	case adapter.OpenAI:
		if adapter.Loopback(head.URL) {
			d.TimeoutSeconds, d.OutputTokens = 3600, 32768
		}
	case adapter.Codex, adapter.Claude, adapter.Antigravity:
		d.Path = map[string]string{adapter.Codex: "codex", adapter.Claude: "claude", adapter.Antigravity: "agy"}[head.Type]
		cli = true
	case adapter.Mock:
	case "":
		return e, errors.New("manca type (openai, codex, claude, antigravity o mock)")
	default:
		return e, errors.New("type sconosciuto: usare openai, codex, claude, antigravity o mock")
	}
	if err = strict(raw, &d); err != nil {
		return e, err
	}
	local := d.Type == adapter.Mock
	if d.Type == adapter.OpenAI {
		if d.URL, err = address(d.URL); err != nil {
			return e, err
		}
		if local = adapter.Loopback(d.URL); !local {
			if d.Model == "" {
				return e, errors.New("fuori da questo computer serve model")
			}
			if known && d.Provider == "locale" {
				d.Provider = ""
			}
		}
	} else if d.URL != "" || d.Secret != "" {
		return e, errors.New("url e secret valgono solo per il tipo openai")
	}
	if d.Provider == "" {
		d.Provider = map[string]string{adapter.Codex: "OpenAI", adapter.Claude: "Anthropic", adapter.Antigravity: "Google", adapter.Mock: "harness"}[d.Type]
		if d.Type == adapter.OpenAI {
			d.Provider = "locale"
			if u, err := url.Parse(d.URL); err == nil && !local {
				d.Provider = u.Hostname()
			}
		}
	}
	// Nome e fornitore compaiono nella richiesta di consenso.
	if !local && (strings.EqualFold(d.Provider, "locale") || strings.EqualFold(d.Provider, "local")) {
		return e, errors.New("provider non può dire locale: è un motore cloud")
	}
	for _, text := range []string{d.Name, d.Provider, d.Model} {
		if len(text) > 200 || strings.TrimSpace(text) != text || strings.HasPrefix(text, "-") || strings.ContainsFunc(text, unicode.IsControl) {
			return e, errors.New("name, provider o model non validi")
		}
	}
	if d.Name == "" || len(d.Capabilities) == 0 || slices.ContainsFunc(d.Capabilities, func(k string) bool { return !slices.Contains(Kinds, k) }) {
		return e, errors.New("name è obbligatorio e capabilities ammette solo " + strings.Join(Kinds, ", "))
	}
	if !slices.Contains(d.InputTypes, adapter.TextInput) || slices.ContainsFunc(d.InputTypes, func(k string) bool { return !slices.Contains(possible, k) }) {
		return e, errors.New("input_types deve contenere text e per il tipo " + d.Type + " ammette solo " + strings.Join(possible, ", "))
	}
	c := d.Config
	if c.TimeoutSeconds <= 0 || c.TimeoutSeconds > 86400 || c.OutputTokens < 1 || c.OutputTokens > 1<<30 || c.Limits.DailyCalls < 0 || c.Limits.DailyTokens < 0 || c.Limits.MonthlyAmount < 0 || c.CostPerCall < 0 ||
		!slices.Contains([]string{"yes", "no", "unknown"}, c.CommercialUse) || c.CommercialUse != "unknown" && (c.Source == "" || c.Note == "") || cli && c.Path == "" {
		return e, errors.New("parametri non validi")
	}
	o := adapter.Options{ID: id, Type: d.Type, Path: c.Path, Data: dir, URL: d.URL, Model: d.Model, Timeout: time.Duration(c.TimeoutSeconds) * time.Second}
	if d.Secret != "" {
		if !secrets.ValidName(d.Secret) || strings.EqualFold(d.Secret, secrets.Backup) {
			return e, errors.New("secret deve essere il nome di un segreto salvato con harness secrets set, diverso da quello dei backup")
		}
		o.Secret = func(ctx context.Context) (string, error) { return keys.Get(ctx, d.Secret) }
	}
	basis := "subscription"
	switch {
	case local:
		basis = "local"
	case d.Type == adapter.OpenAI:
		basis = "api"
	default:
		c.CostPerCall = 0
	}
	model := d.Model
	if model == "" {
		model = "unknown"
		if d.Type == adapter.Mock {
			model = "mock-v1"
		}
	}
	return Entry{ID: id, Type: d.Type, Name: d.Name, Provider: d.Provider, Model: model, URL: d.URL, Local: local, Disabled: !d.Enabled, Capabilities: d.Capabilities, InputTypes: d.InputTypes, Config: c,
		Cost: envelope.Cost{Basis: basis, Currency: "USD", Amount: c.CostPerCall}, Engine: adapter.New(o)}, nil
}

// address controlla l'indirizzo di un server openai e toglie il /v1 finale. Gli
// errori non lo ripetono: potrebbe contenere una chiave.
func address(raw string) (string, error) {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("url deve essere un indirizzo http o https completo")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("url non può contenere credenziali, parametri o frammenti: la chiave va in secret")
	}
	if u.Scheme != "https" && !adapter.Loopback(raw) {
		return "", errors.New("fuori da questo computer url deve usare https; per un server locale serve l'indirizzo numerico, per esempio http://127.0.0.1:8080")
	}
	return u.Scheme + "://" + u.Host + strings.TrimSuffix(strings.TrimRight(u.EscapedPath(), "/"), "/v1"), nil
}
