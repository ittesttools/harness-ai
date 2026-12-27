package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"harness/internal/adapter"
	"harness/internal/store"
)

// Purposes e Kinds sono gli scopi e i tipi di risposta ammessi in una richiesta.
var (
	Purposes = []string{"create", "analyze", "edit", "transform", "translate", "search"}
	Kinds    = []string{"text", "code", "data"}
)

// Route è una regola di instradamento. Scopo e tipo vuoti valgono per tutti.
type Route struct {
	Purpose    string   `json:"purpose"`
	OutputType string   `json:"output_type"`
	Engines    []string `json:"engines"`
}

func (r Route) String() string {
	var parts []string
	if r.Purpose != "" {
		parts = append(parts, "purpose "+r.Purpose)
	}
	if r.OutputType != "" {
		parts = append(parts, "output_type "+r.OutputType)
	}
	if parts == nil {
		return "ogni richiesta"
	}
	return strings.Join(parts, ", ")
}

func (c Catalog) routes(raw []json.RawMessage) ([]Route, error) {
	var list []Route
	for i, data := range raw {
		var r Route
		err := strict(data, &r)
		switch {
		case err != nil:
		case r.Purpose != "" && !slices.Contains(Purposes, r.Purpose):
			err = errors.New("purpose ammette solo " + strings.Join(Purposes, ", "))
		case r.OutputType != "" && !slices.Contains(Kinds, r.OutputType):
			err = errors.New("output_type ammette solo " + strings.Join(Kinds, ", "))
		case len(r.Engines) == 0:
			err = errors.New("engines è vuoto")
		}
		for _, id := range r.Engines {
			if _, ok := c[id]; err == nil && !ok {
				err = fmt.Errorf("motore sconosciuto %q", id)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("regola %d di routes in config.json: %w", i+1, err)
		}
		list = append(list, r)
	}
	return list, nil
}

// ErrAttachment è un allegato che nessun motore ammesso può ricevere.
var ErrAttachment error = &store.Fault{Code: "unsupported_attachment", Text: "allegato non accettato"}

// lacks dice quale tipo in ingresso manca al motore, vuoto se li accetta tutti.
func (e Entry) lacks(inputs []string) string {
	for _, t := range inputs {
		if t != adapter.TextInput && !slices.Contains(e.InputTypes, t) {
			return "non accetta " + map[string]string{adapter.ImageInput: "immagini"}[t]
		}
	}
	return ""
}

// Accepts restituisce ErrAttachment se il motore non accetta uno dei tipi.
func (e Entry) Accepts(inputs []string) error {
	if why := e.lacks(inputs); why != "" {
		return fmt.Errorf("%w — %s %s", ErrAttachment, e.ID, why)
	}
	return nil
}

// Choose sceglie il motore. Chi non accetta gli allegati è escluso, tranne se
// richiesto per nome: allora è un errore. Il chiamante verifica i permessi sulla scelta e
// separatamente su qualsiasi ripiego. Solo una regola di routes, o un'esclusione,
// interroga i motori, con obstacle: dice perché uno non può rispondere adesso, vuoto se può.
func (c Catalog) Choose(explicit string, p store.Project, purpose, kind string, inputs []string, routes []Route, obstacle func(Entry) (string, error)) (Entry, string, error) {
	id, reason := explicit, "motore esplicito"
	if id == "" {
		id, reason = p.DefaultEngine, "predefinito del progetto"
	}
	var excluded []string
	if e := c[id]; explicit == "" && id != "" && e.lacks(inputs) != "" {
		excluded, id = []string{id}, ""
	}
	if id == "" {
		for i, r := range routes {
			if (r.Purpose == "" || r.Purpose == purpose) && (r.OutputType == "" || r.OutputType == kind) {
				r.Engines = slices.Concat(excluded, r.Engines)
				return c.follow(r, fmt.Sprintf("regola %d (%s)", i+1, r), kind, inputs, obstacle)
			}
		}
		switch {
		case purpose == "search":
			id, reason = "gemini", "ricerca"
		case kind == "code" && purpose == "analyze":
			id, reason = "claude", "revisione di codice"
		case kind == "code":
			id, reason = "codex", "codice"
		default:
			id, reason = "qwen", "predefinito locale"
		}
		if e := c[id]; excluded != nil || e.lacks(inputs) != "" {
			// Prima la scelta abituale, poi i motori locali, poi gli altri.
			all := c.IDs()
			slices.SortStableFunc(all, func(a, b string) int {
				if c[a].Local == c[b].Local {
					return 0
				} else if c[a].Local {
					return -1
				}
				return 1
			})
			return c.follow(Route{Engines: slices.Concat(excluded, []string{id}, all)}, "primo motore adatto agli allegati", kind, inputs, obstacle)
		}
	}
	e, ok := c[id]
	if !ok {
		return Entry{}, "", adapter.Unavailable
	}
	return e, reason, e.Accepts(inputs)
}

// follow prende il primo motore della regola che può rispondere.
func (c Catalog) follow(r Route, name, kind string, inputs []string, obstacle func(Entry) (string, error)) (Entry, string, error) {
	var skipped, seen []string
	suited := false // almeno un motore accetta gli allegati
	for _, id := range r.Engines {
		if slices.Contains(seen, id) {
			continue
		}
		seen = append(seen, id)
		e := c[id]
		lacks := e.lacks(inputs)
		suited = suited || lacks == ""
		var why string
		switch {
		case e.Disabled:
			why = "disattivato"
		case !slices.Contains(e.Capabilities, kind):
			why = "non produce " + kind
		case lacks != "":
			why = lacks
		default:
			var err error
			if why, err = obstacle(e); err != nil {
				return Entry{}, "", err
			}
		}
		if why != "" {
			skipped = append(skipped, id+" ("+why+")")
			continue
		}
		if skipped != nil {
			name += ", saltati: " + strings.Join(skipped, ", ")
		}
		return e, name, nil
	}
	if !suited {
		return Entry{}, "", fmt.Errorf("%w — %s, nessun motore adatto: %s", ErrAttachment, name, strings.Join(skipped, ", "))
	}
	return Entry{}, "", adapter.NotReady(name + ", nessun motore disponibile: " + strings.Join(skipped, ", "))
}
