package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MinSteps = 2
	MaxSteps = 6

	maxChainName = 60
	maxChains    = 200
	maxChainText = 256 << 10
	// ChainText è il segnaposto sostituito dal testo dato al momento di eseguire.
	ChainText = "{testo}"
)

// ChainStep è un passo di una catena salvata. Allegati e progetto si scelgono
// ogni volta.
type ChainStep struct {
	Prompt     string   `json:"prompt"`
	Purpose    string   `json:"purpose,omitempty"`
	OutputType string   `json:"output_type,omitempty"`
	Engine     string   `json:"engine,omitempty"`
	UseContext bool     `json:"use_context,omitempty"`
	Skills     []string `json:"skills,omitempty"`
}

type Chain struct {
	Name      string      `json:"name"`
	Steps     []ChainStep `json:"steps"`
	UpdatedAt string      `json:"updated_at"`
}

func (c Chain) check() error {
	bad := func(text string) error { return &Fault{"invalid_chain", text} }
	if c.Name == "" || c.Name != strings.TrimSpace(c.Name) || utf8.RuneCountInString(c.Name) > maxChainName || !utf8.ValidString(c.Name) || strings.ContainsFunc(c.Name, unicode.IsControl) {
		return bad("il nome di una catena ha da 1 a 60 caratteri")
	}
	if len(c.Steps) < MinSteps || len(c.Steps) > MaxSteps {
		return bad("una catena ha da 2 a 6 passi")
	}
	if strings.HasSuffix(strings.ToLower(c.Name), ".json") {
		return bad("il nome di una catena non può finire in .json")
	}
	for i, x := range c.Steps {
		if x.Purpose != "" && !slices.Contains([]string{"create", "analyze", "edit", "transform", "translate", "search"}, x.Purpose) ||
			x.OutputType != "" && !slices.Contains([]string{"text", "code", "data"}, x.OutputType) {
			return bad("scopo o tipo di dati sconosciuto in un passo")
		}
		// Il primo può restare vuoto: lo riempie il testo dato all'esecuzione.
		if i > 0 && strings.TrimSpace(x.Prompt) == "" {
			return bad("manca la richiesta di un passo")
		}
	}
	return nil
}

// Fill mette il testo al posto del segnaposto, o in coda al primo passo se non c'è.
func Fill(prompts []string, text string) ([]string, error) {
	out, found := slices.Clone(prompts), false
	for i := range out {
		if strings.Contains(out[i], ChainText) {
			found = true
			out[i] = strings.ReplaceAll(out[i], ChainText, text)
		}
	}
	if found && strings.TrimSpace(text) == "" {
		return nil, &Fault{"invalid_chain", "la catena contiene " + ChainText + ": aggiungere il testo da usare"}
	}
	if !found && text != "" && len(out) > 0 {
		out[0] = strings.TrimSpace(out[0] + "\n\n" + text)
	}
	return out, nil
}

func (s *Store) SaveChain(c Chain) (Chain, error) {
	if err := c.check(); err != nil {
		return Chain{}, err
	}
	raw, err := json.Marshal(c.Steps)
	if err != nil {
		return Chain{}, err
	}
	if len(raw) > maxChainText {
		return Chain{}, &Fault{"invalid_chain", "catena troppo lunga"}
	}
	c.UpdatedAt = now()
	return c, s.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO chains(name,steps,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET name=excluded.name,steps=excluded.steps,updated_at=excluded.updated_at", c.Name, string(raw), c.UpdatedAt); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow("SELECT count(*) FROM chains").Scan(&n); err != nil {
			return err
		}
		if n > maxChains {
			return &Fault{"invalid_chain", "troppe catene salvate: eliminarne una"}
		}
		return nil
	})
}

func (s *Store) Chains() ([]Chain, error) {
	rows, err := s.db.Query("SELECT name,steps,updated_at FROM chains ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Chain{}
	for rows.Next() {
		c, err := scanChain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Chain(name string) (Chain, error) {
	return scanChain(s.db.QueryRow("SELECT name,steps,updated_at FROM chains WHERE name=?", name))
}

func scanChain(row interface{ Scan(...any) error }) (c Chain, err error) {
	var raw string
	if err = row.Scan(&c.Name, &raw, &c.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return c, err
	}
	return c, json.Unmarshal([]byte(raw), &c.Steps)
}

func (s *Store) DeleteChain(name string) error {
	return s.write(func(tx *sql.Tx) error {
		r, err := tx.Exec("DELETE FROM chains WHERE name=?", name)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err == nil && n == 0 {
			err = ErrNotFound
		}
		return err
	})
}
