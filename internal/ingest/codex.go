package ingest

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
)

type codex struct{ root string }

// NewCodex legge le sessioni sotto root (predefinita ~/.codex/sessions).
func NewCodex(root string) Source { return codex{root} }

func (codex) Name() string { return "codex" }

type codexRow struct {
	Timestamp, Type string
	Payload         struct {
		Type, ID, Cwd, Model, Role, Phase string
		TurnID                            string `json:"turn_id"`
		LastMessage                       string `json:"last_agent_message"`
		Source                            json.RawMessage
		Content                           json.RawMessage
		Meta                              struct {
			TurnID string   `json:"turn_id"`
			Kinds  []string `json:"content_item_kinds"`
		} `json:"internal_chat_message_metadata_passthrough"`
		Info struct {
			Total *struct {
				Input  int64 `json:"input_tokens"` // cache compresa
				Output int64 `json:"output_tokens"`
			} `json:"total_token_usage"`
		}
		Item struct {
			Type, Status string
			Changes      map[string]struct {
				Type     string
				MovePath string `json:"move_path"`
			}
		}
	}
}

// Sessions legge anche la prima riga di ogni file: dà la cartella e fa
// riconoscere i sotto-agenti, che non contengono richieste dell'utente e
// possono ripetere la storia della sessione madre.
func (c codex) Sessions(since time.Time) ([]Session, error) {
	return c.sessions(since, nil)
}

func (c codex) sessions(since time.Time, skip func(Session) bool) ([]Session, error) {
	found, err := list(c.root, "*/*/*/rollout-*.jsonl", since)
	var out []Session
	for _, s := range found {
		s.Source = c.Name()
		if skip != nil && skip(s) {
			continue
		}
		// rollout-<data>-<uuid>.jsonl
		s.ID = strings.TrimSuffix(s.Path[strings.LastIndex(s.Path, "rollout-")+len("rollout-"):], ".jsonl")
		if len(s.ID) > 36 {
			s.ID = s.ID[len(s.ID)-36:]
		}
		meta, readErr := firstRow(s.Path)
		if readErr != nil {
			if !errors.Is(readErr, os.ErrNotExist) {
				err = errors.Join(err, readErr)
			}
			continue
		}
		if meta.Type == "session_meta" {
			var kind map[string]json.RawMessage
			if json.Unmarshal(meta.Payload.Source, &kind) == nil && kind["subagent"] != nil {
				if skip != nil {
					s.Excluded = true
					out = append(out, s)
				}
				continue
			}
			if meta.Payload.ID != "" {
				s.ID = meta.Payload.ID
			}
			s.Dir = meta.Payload.Cwd
		}
		out = append(out, s)
	}
	return out, err
}

var errStop = errors.New("basta così")

// stopReader interrompe eachLine dopo la prima riga.
type stopReader struct {
	f    *os.File
	stop bool
}

func (r *stopReader) Read(p []byte) (int, error) {
	if r.stop {
		return 0, errStop
	}
	return r.f.Read(p)
}

func firstRow(path string) (row codexRow, err error) {
	f, err := os.Open(path)
	if err != nil {
		return row, err
	}
	defer f.Close()
	r := &stopReader{f: f}
	_, err = eachLine(r, 0, func(off int64, raw []byte) {
		if !r.stop {
			r.stop = true
			decode(raw, &row)
		}
	})
	if errors.Is(err, errStop) {
		err = nil
	}
	return row, err
}

func (c codex) Read(s Session, from Cursor) ([]Turn, Cursor, error) {
	return read(s.Path, from, &codexParser{builder{s: s, engine: "codex"}})
}

type codexParser struct{ builder }

func (p *codexParser) line(off int64, raw []byte) {
	var row codexRow
	if !decode(raw, &row) {
		return
	}
	at, pay := stamp(row.Timestamp), &row.Payload
	if row.Type == "event_msg" && pay.Type == "task_started" {
		p.open(off, pay.TurnID, at)
		return
	}
	// I consumi sono il totale della sessione: si aggiornano anche fra i turni.
	if pay.Type == "token_count" && pay.Info.Total != nil {
		p.in, p.out = pay.Info.Total.Input, pay.Info.Total.Output
	}
	d := p.cur()
	if d == nil || d.Complete {
		return
	}
	switch row.Type {
	case "turn_context":
		if pay.Cwd != "" {
			d.Dir = pay.Cwd
		}
		if pay.Model != "" {
			d.Model = pay.Model
		}
	case "response_item":
		if pay.Type == "message" {
			p.message(d, &row)
		}
	case "event_msg":
		switch pay.Type {
		case "token_count":
			d.InputTokens, d.OutputTokens = max(0, p.in-p.baseIn), max(0, p.out-p.baseOut)
		case "item_completed":
			if pay.Item.Type != "FileChange" || pay.Item.Status != "completed" {
				break
			}
			for _, path := range slices.Sorted(maps.Keys(pay.Item.Changes)) {
				switch ch := pay.Item.Changes[path]; {
				case ch.Type == "add":
					d.touch(path, OpCreate)
				case ch.Type == "update" && ch.MovePath != "":
					d.touch(ch.MovePath, OpEdit)
				case ch.Type == "update":
					d.touch(path, OpEdit)
				}
			}
		case "task_complete", "turn_aborted":
			if d.Response == "" {
				d.Response = strings.TrimSpace(pay.LastMessage)
			}
			d.Complete = true
		}
	default:
		return
	}
	d.seen(at)
}

// codexInserted sono gli inizi dei testi messi dal programma nel ruolo user,
// per le righe che non dichiarano la provenienza.
var codexInserted = []string{"<environment_context>", "<user_instructions>", "<turn_aborted>", "<INSTRUCTIONS>", "# AGENTS.md instructions"}

func (p *codexParser) message(d *draft, row *codexRow) {
	pay := &row.Payload
	list := blocks(pay.Content)
	var text []string
	asked := false
	for i, b := range list {
		if pay.Role == "user" {
			if kinds := pay.Meta.Kinds; len(kinds) == len(list) {
				if !strings.HasPrefix(kinds[i], "user.") {
					continue
				}
			} else if slices.ContainsFunc(codexInserted, func(s string) bool {
				return strings.HasPrefix(strings.TrimSpace(b.Text), s)
			}) {
				continue
			}
		}
		asked = true
		if b.Text != "" {
			text = append(text, b.Text)
		}
	}
	switch {
	case !asked:
	case pay.Role == "user":
		d.ask(strings.Join(text, "\n"))
	case pay.Role == "assistant" && pay.Phase != "commentary" && len(text) > 0:
		d.Response = strings.TrimSpace(strings.Join(text, "\n"))
	}
}
