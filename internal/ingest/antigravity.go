package ingest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type antigravity struct{ root string }

// NewAntigravity legge le sessioni sotto root (predefinita ~/.gemini/antigravity-cli).
func NewAntigravity(root string) Source { return antigravity{root} }

func (antigravity) Name() string { return "antigravity" }

func (a antigravity) Sessions(since time.Time) ([]Session, error) {
	return a.sessions(since, nil)
}
func (a antigravity) sessions(since time.Time, skip func(Session) bool) ([]Session, error) {
	out, err := list(a.root, "brain/*/.system_generated/logs/transcript.jsonl", time.Time{})
	if len(out) == 0 {
		return out, err
	}
	dirs, dirErr := a.workspaces()
	if dirErr != nil {
		return nil, errors.Join(err, dirErr)
	}
	for i := range out {
		s := &out[i]
		logs := filepath.Dir(s.Path)
		s.Source, s.ID = a.Name(), filepath.Base(filepath.Dir(filepath.Dir(logs)))
		// Una nuova cartella in history rende rilevante anche un file immutato,
		// ma solo quello della sua conversazione.
		s.Dir = dirs[s.ID]
		s.Metadata = s.Dir
		// transcript.jsonl taglia i testi a circa 4 KB; la copia intera ha le
		// stesse righe e si preferisce quando c'è.
		full := filepath.Join(logs, "transcript_full.jsonl")
		if info, statErr := os.Stat(full); statErr == nil && info.Mode().IsRegular() {
			s.Path, s.Modified, s.Size = full, info.ModTime(), info.Size()
		} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			err = errors.Join(err, statErr)
			s.Path = ""
		}
	}
	out = slices.DeleteFunc(out, func(s Session) bool { return s.Path == "" || s.Modified.Before(since) || skip != nil && skip(s) })
	sortSessions(out)
	return out, err
}

// workspaces associa le conversazioni alla cartella di lavoro. Quelle non
// interattive non compaiono: la cartella resta vuota.
func (a antigravity) workspaces() (map[string]string, error) {
	dirs := map[string]string{}
	f, err := os.Open(filepath.Join(a.root, "history.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return dirs, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	_, err = eachLine(f, 0, func(_ int64, raw []byte) {
		var row struct{ ConversationID, Workspace string }
		if decode(raw, &row) && row.ConversationID != "" && row.Workspace != "" {
			dirs[row.ConversationID] = row.Workspace
		}
	})
	return dirs, err
}

func (a antigravity) Read(s Session, from Cursor) ([]Turn, Cursor, error) {
	return read(s.Path, from, &antigravityParser{builder: builder{s: s, engine: "gemini"}})
}

type antigravityRow struct {
	Step      *int64 `json:"step_index"`
	Type      string
	Status    string
	CreatedAt string `json:"created_at"`
	Content   string
	Model     string
	Input     int64 `json:"input_tokens"` // senza la cache
	Read      int64 `json:"cache_read_tokens"`
	Output    int64 `json:"output_tokens"`
	Calls     []struct {
		Name string
		Args struct{ Path, Overwrite json.RawMessage }
	} `json:"tool_calls"`
}

type antigravityParser struct {
	builder
	// calls sono le chiamate in attesa di esito: gli esiti arrivano in ordine,
	// una riga GENERIC per chiamata.
	calls []FileTouch
}

func (p *antigravityParser) line(off int64, raw []byte) {
	var row antigravityRow
	if !decode(raw, &row) {
		return
	}
	at := stamp(row.CreatedAt)
	if row.Type == "USER_INPUT" {
		text, ok := between(row.Content, "USER_REQUEST")
		if !ok || row.Step == nil {
			return
		}
		p.calls = nil
		p.open(off, fmt.Sprintf("%s:%d", p.s.ID, *row.Step), at).ask(text)
		return
	}
	d := p.cur()
	if d == nil {
		return // sotto-agente: comincia con un messaggio del programma
	}
	switch row.Type {
	case "PLANNER_RESPONSE":
		d.Model = row.Model
		d.InputTokens += row.Input + row.Read
		d.OutputTokens += row.Output
		p.calls = nil
		for _, c := range row.Calls {
			var f FileTouch
			switch c.Name {
			case "write_file":
				f = FileTouch{argument(c.Args.Path), OpCreate}
				if argument(c.Args.Overwrite) == "true" {
					f.Op = OpEdit
				}
			case "edit_file":
				f = FileTouch{argument(c.Args.Path), OpEdit}
			}
			p.calls = append(p.calls, f)
		}
		d.Complete = len(row.Calls) == 0 && (row.Status == "DONE" || row.Status == "ERROR")
		if text := strings.TrimSpace(row.Content); len(row.Calls) == 0 && row.Status != "ERROR" && text != "" {
			d.Response = text
		}
	case "GENERIC":
		if len(p.calls) > 0 {
			if row.Status == "DONE" {
				d.touch(p.calls[0].Path, p.calls[0].Op)
			}
			p.calls = p.calls[1:]
		}
	default:
		return
	}
	d.seen(at)
}

// argument legge un argomento: valore normale nella copia intera, JSON dentro
// una stringa in quella ridotta.
func argument(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return string(raw)
	}
	var inner string
	if json.Unmarshal([]byte(s), &inner) == nil {
		return inner
	}
	return s
}
