package ingest

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

// maxLine è il limite per riga: oltre, la riga si salta senza tenerla in memoria.
var maxLine = 32 << 20

// eachLine legge a flusso e passa ogni riga terminata da un a capo. L'ultima
// senza a capo si lascia alla volta dopo. Restituisce la fine dell'ultima riga
// completa; raw vale solo durante la chiamata.
func eachLine(r io.Reader, off int64, fn func(off int64, raw []byte)) (int64, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	size, skip := int64(0), false
	for {
		part, err := br.ReadSlice('\n')
		size += int64(len(part))
		if len(buf)+len(part) > maxLine {
			skip, buf = true, nil
		}
		if !skip {
			buf = append(buf, part...)
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err == io.EOF:
			return off, nil
		case err != nil:
			return off, err
		}
		if !skip {
			fn(off, buf)
		}
		off += size
		buf, size, skip = buf[:0], 0, false
	}
}

// decode accetta le righe con campi di tipo inatteso, che restano vuoti;
// rifiuta solo ciò che non è JSON.
func decode(raw []byte, v any) bool {
	err := json.Unmarshal(raw, v)
	var kind *json.UnmarshalTypeError
	return err == nil || errors.As(err, &kind)
}

// stamp interpreta un'ora; se non è valida resta zero.
func stamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// between restituisce il testo dell'elemento <tag>…</tag>, fino alla fine se
// manca la chiusura.
func between(s, tag string) (string, bool) {
	_, rest, ok := strings.Cut(s, "<"+tag+">")
	if !ok {
		return "", false
	}
	if i := strings.LastIndex(rest, "</"+tag+">"); i >= 0 {
		rest = rest[:i]
	}
	return strings.TrimSpace(rest), true
}

// block è un pezzo di contenuto di un messaggio.
type block struct {
	Type, Text string
	IsError    bool `json:"is_error"`
}

// blocks legge un contenuto che può essere una stringa o un elenco.
func blocks(raw json.RawMessage) []block {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []block{{Type: "text", Text: s}}
	}
	var list []block
	if !decode(raw, &list) {
		return nil
	}
	return list
}
