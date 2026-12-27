package ingest

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
)

type claude struct{ root string }

// NewClaude legge le sessioni sotto root (predefinita ~/.claude/projects).
func NewClaude(root string) Source { return claude{root} }

func (claude) Name() string { return "claude-code" }

// Sessions guarda solo il primo livello: i sotto-agenti stanno più in basso.
func (c claude) Sessions(since time.Time) ([]Session, error) {
	out, err := list(c.root, "*/*.jsonl", since)
	for i := range out {
		out[i].Source = c.Name()
		out[i].ID = strings.TrimSuffix(filepath.Base(out[i].Path), ".jsonl")
	}
	return out, err
}

func (c claude) Read(s Session, from Cursor) ([]Turn, Cursor, error) {
	return read(s.Path, from, &claudeParser{builder: builder{s: s, engine: "claude"}})
}

type claudeOrigin struct{ Kind string }

// human vale anche per le versioni che non scrivono l'origine.
func (o claudeOrigin) human() bool { return o.Kind == "" || o.Kind == "human" }

type claudeRow struct {
	Type, Subtype, UUID, Timestamp, Cwd string
	IsMeta, IsSidechain                 bool
	IsCompactSummary, IsAPIErrorMessage bool
	HostSaysNotTyped                    bool
	Origin                              claudeOrigin
	Message                             struct {
		ID, Model  string
		StopReason string `json:"stop_reason"`
		Content    json.RawMessage
		Usage      claudeUsage
	}
	ToolUseResult json.RawMessage
	Attachment    struct {
		Type, CommandMode string
		IsMeta            bool
		Origin            claudeOrigin
		Prompt            json.RawMessage
	}
}

type claudeUsage struct {
	Input   int64 `json:"input_tokens"`
	Read    int64 `json:"cache_read_input_tokens"`
	Created int64 `json:"cache_creation_input_tokens"`
	Output  int64 `json:"output_tokens"`
}

type claudeParser struct {
	builder
	usage claudeUsage // consumi già contati per il messaggio usageID
	// usageID è il messaggio in corso: le sue righe ripetono gli stessi consumi.
	usageID string
	// respID è il messaggio da cui viene la risposta, prev la risposta di prima.
	respID, prev string
	// held è un comando (/nome, !comando) in attesa: diventa un turno solo se
	// il modello risponde. Quelli gestiti dalla CLI non sono richieste.
	held *heldCommand
}

type heldCommand struct {
	off    int64
	row    claudeRow
	prompt string
}

func (p *claudeParser) line(off int64, raw []byte) {
	var row claudeRow
	if !decode(raw, &row) || row.IsSidechain {
		return
	}
	switch row.Type {
	case "user":
		p.user(off, row)
	case "assistant":
		p.assistant(row)
	case "attachment":
		// Richiesta scritta mentre il modello lavora: integra il turno.
		a := row.Attachment
		if d := p.cur(); d != nil && a.Type == "queued_command" && a.CommandMode == "prompt" && !a.IsMeta && a.Origin.human() {
			if text, ok := claudeText(blocks(a.Prompt)); ok {
				d.ask(text)
				d.seen(stamp(row.Timestamp))
			}
		}
	case "system":
		if row.Subtype == "local_command" {
			p.held = nil
		}
	}
}

func (p *claudeParser) begin(off int64, row claudeRow, prompt string) {
	d := p.open(off, row.UUID, stamp(row.Timestamp))
	d.Dir = row.Cwd
	d.ask(prompt)
	p.held, p.usageID, p.respID, p.prev = nil, "", "", ""
}

func (p *claudeParser) user(off int64, row claudeRow) {
	list := blocks(row.Message.Content)
	for _, b := range list {
		if b.Type == "tool_result" {
			if !b.IsError {
				p.toolResult(row)
			}
			return
		}
	}
	if row.IsMeta || row.IsCompactSummary || row.HostSaysNotTyped || !row.Origin.human() {
		return
	}
	text, ok := claudeText(list)
	if !ok {
		return
	}
	switch {
	case strings.HasPrefix(text, "[Request interrupted by user"):
		if d := p.cur(); d != nil {
			d.Complete = true
			d.seen(stamp(row.Timestamp))
		}
	case strings.HasPrefix(text, "<command-name>"), strings.HasPrefix(text, "<command-message>"):
		name, _ := between(text, "command-name")
		args, _ := between(text, "command-args")
		p.held = &heldCommand{off, row, name + " " + args}
	case strings.HasPrefix(text, "<bash-input>"):
		cmd, _ := between(text, "bash-input")
		p.held = &heldCommand{off, row, "! " + cmd}
	case strings.HasPrefix(text, "<local-command-stdout>"), strings.HasPrefix(text, "<local-command-stderr>"):
		p.held = nil
	case claudeInserted(text):
	default:
		p.begin(off, row, text)
	}
}

// claudeInserted riconosce i messaggi del programma nelle versioni che non
// scrivono l'origine.
func claudeInserted(text string) bool {
	for _, tag := range []string{"<bash-stdout>", "<bash-stderr>", "<local-command-caveat>", "<task-notification>"} {
		if strings.HasPrefix(text, tag) {
			return true
		}
	}
	return false
}

// claudeText unisce i testi scritti dall'utente. È falso se non resta nulla;
// una richiesta di sole immagini è valida, con testo vuoto.
func claudeText(list []block) (string, bool) {
	var parts []string
	ok := false
	for _, b := range list {
		if b.Type != "text" {
			ok = ok || b.Type == "image" || b.Type == "document"
			continue
		}
		if t := stripReminders(b.Text); t != "" {
			parts, ok = append(parts, t), true
		}
	}
	return strings.Join(parts, "\n"), ok
}

// stripReminders toglie i blocchi del programma attaccati all'inizio o alla
// fine. In mezzo al testo può averli citati l'utente: restano.
func stripReminders(s string) string {
	s = strings.TrimSpace(s)
	for _, tag := range []string{"system-reminder", "ide_opened_file", "ide_selection"} {
		first, last := "<"+tag+">", "</"+tag+">"
		for strings.HasPrefix(s, first) {
			i := strings.Index(s, last)
			if i < 0 {
				break
			}
			s = strings.TrimSpace(s[i+len(last):])
		}
		for strings.HasSuffix(s, last) {
			i := strings.LastIndex(s, first)
			if i < 0 {
				break
			}
			s = strings.TrimSpace(s[:i])
		}
	}
	return s
}

// toolResult prende i file dall'esito, non dalla chiamata: una modifica
// rifiutata o fallita non ha structuredPatch.
func (p *claudeParser) toolResult(row claudeRow) {
	d := p.cur()
	if d == nil {
		return
	}
	d.seen(stamp(row.Timestamp))
	var res struct {
		Type, FilePath  string
		StructuredPatch []json.RawMessage
	}
	if json.Unmarshal(row.ToolUseResult, &res) != nil || res.StructuredPatch == nil {
		return
	}
	op := OpEdit
	if res.Type == "create" {
		op = OpCreate
	}
	d.touch(res.FilePath, op)
}

func (p *claudeParser) assistant(row claudeRow) {
	if h := p.held; h != nil && !row.IsAPIErrorMessage {
		p.begin(h.off, h.row, h.prompt)
	}
	d := p.cur()
	if d == nil {
		return
	}
	d.seen(stamp(row.Timestamp))
	m := &row.Message
	// Dopo un avviso del programma il modello può riprendere lo stesso turno.
	d.Complete = m.StopReason != "" && m.StopReason != "tool_use" && m.StopReason != "pause_turn"
	if row.IsAPIErrorMessage || m.Model == "<synthetic>" {
		return // testo della CLI, non del modello
	}
	d.Model = m.Model
	if m.ID == "" || m.ID != p.usageID {
		p.usageID, p.usage = m.ID, claudeUsage{}
	}
	// Vale l'ultimo valore scritto per il messaggio.
	d.InputTokens += m.Usage.Input + m.Usage.Read + m.Usage.Created - p.usage.Input - p.usage.Read - p.usage.Created
	d.OutputTokens += m.Usage.Output - p.usage.Output
	p.usage = m.Usage

	for _, b := range blocks(m.Content) {
		switch {
		case b.Type == "tool_use" && m.ID != "" && m.ID == p.respID:
			// Il testo accompagnava uno strumento: non era la risposta finale.
			d.Response, p.respID = p.prev, ""
		case b.Type == "text" && m.StopReason != "tool_use" && strings.TrimSpace(b.Text) != "":
			if m.ID != "" && m.ID == p.respID {
				d.Response += "\n\n" + strings.TrimSpace(b.Text)
				continue
			}
			p.prev, p.respID = d.Response, m.ID
			d.Response = strings.TrimSpace(b.Text)
		}
	}
}
