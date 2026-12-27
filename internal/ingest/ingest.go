// Package ingest legge le sessioni che le CLI lasciano su disco e le trasforma
// in turni uniformi. Non scrive nulla: né nei file delle CLI né nell'archivio.
package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Operazioni sui file.
const (
	OpCreate = "create"
	OpEdit   = "edit"
)

// FileTouch è un file modificato dagli strumenti di scrittura della CLI.
type FileTouch struct{ Path, Op string }

// Turn è una richiesta dell'utente con la risposta finale.
//
// TurnID è unico dentro Source. Lo stesso turno può essere restituito più
// volte, ogni volta che cresce: chi salva sostituisce per (Source, TurnID).
type Turn struct {
	Source, SessionID, TurnID string
	Dir, Engine, Model        string
	Prompt, Response          string
	Files                     []FileTouch
	Started, Ended            time.Time
	// InputTokens comprende i token letti e scritti in cache, per tutte le CLI.
	InputTokens, OutputTokens int64
	Complete                  bool // falso se il turno è ancora in corso
	// Last è vero se nel file non è iniziato un altro turno, anche senza richiesta.
	Last bool `json:"-"`
}

// Session è un file di sessione trovato su disco.
type Session struct {
	Metadata         string // versione delle informazioni esterne al file di sessione
	Source, ID, Path string
	Dir              string // vuota se nota solo leggendo i turni, o ignota
	Modified         time.Time
	Size             int64
	Excluded         bool // sotto-agente già riconosciuto
}

// Cursor dice dove riprendere. Si può salvare in JSON; il valore zero legge
// dall'inizio.
type Cursor struct {
	Offset int64 `json:"offset"` // fine dell'ultima riga completa già letta
	Turn   int64 `json:"turn"`   // inizio dell'ultimo turno, che può ancora crescere
	// Consumi della sessione all'inizio di quel turno (solo Codex).
	Input  int64 `json:"input,omitempty"`
	Output int64 `json:"output,omitempty"`
	// Mark è l'impronta di testa e coda della parte letta: riconosce un file sostituito.
	Mark      string `json:"mark"`
	Modified  int64  `json:"modified"`
	Size      int64  `json:"size"`
	StartMark string `json:"start_mark"`
}

// Source è una CLI di cui si sanno leggere le sessioni.
type Source interface {
	Name() string
	Sessions(since time.Time) ([]Session, error)
	Read(s Session, from Cursor) ([]Turn, Cursor, error)
}

// Defaults restituisce le tre CLI con le cartelle predefinite dell'utente.
func Defaults() ([]Source, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return []Source{
		NewCodex(filepath.Join(home, ".codex", "sessions")),
		NewClaude(filepath.Join(home, ".claude", "projects")),
		NewAntigravity(filepath.Join(home, ".gemini", "antigravity-cli")),
	}, nil
}

// Changes filtra prima di aprire il file, anche per la prima riga di Codex.
func Changes(src Source, since time.Time, skip func(Session) bool) ([]Session, error) {
	if a, ok := src.(antigravity); ok {
		return a.sessions(since, skip)
	}
	if c, ok := src.(codex); ok {
		return c.sessions(since, skip)
	}
	out, err := src.Sessions(since)
	return slices.DeleteFunc(out, skip), err
}

// list attraversa solo i livelli del formato richiesto. Glob nasconderebbe
// gli errori di accesso anche quando le altre directory sono leggibili.
func list(root, pattern string, since time.Time) ([]Session, error) {
	var out []Session
	var problem error
	report := func(err error) {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			problem = errors.Join(problem, err)
		}
	}
	var visit func(string, string)
	visit = func(dir, pattern string) {
		part, rest, more := strings.Cut(pattern, "/")
		entries, err := os.ReadDir(dir)
		report(err)
		for _, entry := range entries {
			match, err := filepath.Match(part, entry.Name())
			if err != nil {
				report(err)
				return
			}
			if !match {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if more && entry.IsDir() {
				visit(path, rest)
				continue
			}
			if more && entry.Type()&os.ModeSymlink == 0 {
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				report(err)
				continue
			}
			if more {
				if info.IsDir() {
					visit(path, rest)
				}
			} else if info.Mode().IsRegular() && !info.ModTime().Before(since) {
				out = append(out, Session{Path: path, Modified: info.ModTime(), Size: info.Size()})
			}
		}
	}
	visit(root, pattern)
	sortSessions(out)
	return out, problem
}

func sortSessions(out []Session) {
	slices.SortStableFunc(out, func(a, b Session) int { return a.Modified.Compare(b.Modified) })
}

// BeforeLast permette di riprovare il turno in attesa senza ripercorrere i precedenti.
func (c Cursor) BeforeLast() Cursor {
	c.Offset, c.Mark = c.Turn, c.StartMark
	return c
}

// draft è un turno in costruzione.
type draft struct {
	Turn
	asked bool // c'è una richiesta dell'utente: senza, il turno non si restituisce
}

// touch registra un file una volta sola; chi l'ha creato resta "create".
func (d *draft) touch(path, op string) {
	if path == "" || slices.ContainsFunc(d.Files, func(f FileTouch) bool { return f.Path == path }) {
		return
	}
	d.Files = append(d.Files, FileTouch{path, op})
}

// ask aggiunge testo alla richiesta: durante il lavoro l'utente può integrarla.
func (d *draft) ask(text string) {
	d.asked = true
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	if d.Prompt != "" {
		d.Prompt += "\n\n"
	}
	d.Prompt += text
}

// seen sposta la fine del turno all'ora della riga.
func (d *draft) seen(at time.Time) {
	if at.IsZero() {
		return
	}
	if d.Started.IsZero() {
		d.Started = at
	}
	if at.After(d.Ended) {
		d.Ended = at
	}
}

// builder raccoglie i turni; i lettori dei singoli formati lo incorporano.
type builder struct {
	s      Session
	engine string
	turns  []*draft
	start  int64 // inizio dell'ultimo turno
	// Consumi della sessione: ora e all'inizio dell'ultimo turno.
	in, out, baseIn, baseOut int64
}

func (b *builder) base() *builder { return b }

// cur è il turno aperto, nil se non c'è.
func (b *builder) cur() *draft {
	if len(b.turns) == 0 {
		return nil
	}
	return b.turns[len(b.turns)-1]
}

// open chiude il turno precedente, che non può più essere in corso, e ne apre uno.
func (b *builder) open(off int64, id string, at time.Time) *draft {
	if d := b.cur(); d != nil {
		d.Complete = true
	}
	d := &draft{Turn: Turn{Source: b.s.Source, SessionID: b.s.ID, TurnID: id, Dir: b.s.Dir, Engine: b.engine}}
	d.seen(at)
	b.turns = append(b.turns, d)
	b.start, b.baseIn, b.baseOut = off, b.in, b.out
	return d
}

func (b *builder) result() []Turn {
	var out []Turn
	for i, d := range b.turns {
		if d.asked {
			t := d.Turn
			t.Last = i == len(b.turns)-1
			t.Files = slices.Clone(t.Files)
			out = append(out, t)
		}
	}
	return out
}

// parser interpreta una riga alla volta; off è la posizione della riga nel file.
type parser interface {
	line(off int64, raw []byte)
	base() *builder
}

// read riprende dall'inizio dell'ultimo turno, così il turno che cresce viene
// ricostruito per intero, e restituisce solo i turni nuovi o cambiati.
func read(path string, from Cursor, p parser) ([]Turn, Cursor, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, from, err
	}
	orig := from
	if from.Offset > 0 {
		same := from.Turn >= 0 && from.Turn <= from.Offset && from.Offset <= info.Size()
		// Una riscrittura a parità di lunghezza può cambiare solo il centro.
		if info.Size() <= from.Size && (info.ModTime().UnixNano() != from.Modified || info.Size() != from.Size) {
			same = false
		}
		if same {
			mark, err := fingerprint(f, from.Offset)
			if err != nil {
				return nil, orig, err
			}
			same = mark == from.Mark
		}
		if !same {
			from = Cursor{}
		} else if from.Offset == info.Size() {
			return nil, orig, nil
		}
	} else {
		from = Cursor{}
	}
	if _, err = f.Seek(from.Turn, io.SeekStart); err != nil {
		return nil, orig, err
	}
	b := p.base()
	b.start, b.in, b.out, b.baseIn, b.baseOut = from.Turn, from.Input, from.Output, from.Input, from.Output
	var before []Turn // turni com'erano alla lettura precedente
	taken := false
	end, err := eachLine(f, from.Turn, func(off int64, raw []byte) {
		if !taken && off >= from.Offset {
			before, taken = b.result(), true
		}
		p.line(off, raw)
	})
	if err != nil {
		return nil, orig, err
	}
	if end <= from.Offset { // solo una riga ancora a metà
		if from.Offset == 0 {
			return nil, Cursor{}, nil
		}
		return nil, orig, nil
	}
	next := Cursor{Modified: info.ModTime().UnixNano(), Size: info.Size(), Offset: end, Turn: b.start, Input: b.baseIn, Output: b.baseOut}
	if next.Mark, err = fingerprint(f, end); err != nil {
		return nil, orig, err
	}
	if next.StartMark, err = fingerprint(f, b.start); err != nil {
		return nil, orig, err
	}
	var turns []Turn
	var invalid error
	for i, t := range b.result() {
		if strings.TrimSpace(t.TurnID) == "" {
			invalid = fmt.Errorf("%s: identificativo del turno mancante", path)
			continue
		}
		// Un turno già letto non cambia solo perché ne è iniziato un altro.
		if i < len(before) {
			before[i].Last = t.Last
		}
		if i >= len(before) || !reflect.DeepEqual(t, before[i]) {
			turns = append(turns, t)
		}
	}
	if invalid != nil {
		return turns, orig, invalid
	}
	return turns, next, nil
}

// fingerprint riassume il primo e l'ultimo KiB della parte già letta.
func fingerprint(f io.ReaderAt, end int64) (string, error) {
	n := min(end, 1024)
	buf := make([]byte, 2*n)
	for i, off := range []int64{0, end - n} {
		if _, err := f.ReadAt(buf[int64(i)*n:int64(i+1)*n], off); err != nil && err != io.EOF {
			return "", err
		}
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:12]), nil
}
