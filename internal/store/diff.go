package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrNotText indica un confronto fra contenuti che non sono testo o troppo grandi.
var ErrNotText error = &Fault{"not_text", "si confrontano solo testi fino a 1 MiB"}

// DiffFile confronta due versioni di un file di testo, vuoto se sono uguali.
func (s *Store) DiffFile(id string, from, to int64) (string, error) {
	var text [2]string
	for i, v := range []int64{from, to} {
		if v < 1 {
			return "", ErrNotFound
		}
		f, err := s.File(id, v)
		if err != nil {
			return "", err
		}
		if f.Size > MaxText {
			return "", ErrNotText
		}
		data, err := s.readBlob(f.SHA256)
		if err != nil {
			return "", err
		}
		if !IsText(data) {
			return "", ErrNotText
		}
		text[i] = string(data)
	}
	if text[0] == text[1] {
		return "", nil
	}
	return fmt.Sprintf("--- versione %d\n+++ versione %d\n", from, to) + unified(text[0], text[1]), nil
}

type diffLine struct {
	op   byte // ' ', '-' oppure '+'
	text string
}

func splitLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// maxEdits limita memoria e tempo: oltre, la parte diversa è un blocco unico.
const maxEdits = 2000

var errEdits = errors.New("troppe differenze")

// compare è l'algoritmo di Myers sulle righe.
func compare(a, b []string) ([]diffLine, error) {
	n, m := len(a), len(b)
	v := make([]int32, 2*maxEdits+3) // riga raggiunta in a per ogni diagonale
	const mid = maxEdits + 1
	var trace [][]int32
	for d := 0; d <= min(n+m, maxEdits); d++ {
		trace = append(trace, slices.Clone(v[mid-d-1:mid+d+2]))
		for k := -d; k <= d; k += 2 {
			x := int(v[mid+k-1]) + 1
			if k == -d || k != d && v[mid+k-1] < v[mid+k+1] {
				x = int(v[mid+k+1])
			}
			for x < n && x-k < m && a[x] == b[x-k] {
				x++
			}
			v[mid+k] = int32(x)
			if x < n || x-k < m {
				continue
			}
			return backtrack(a, b, trace), nil
		}
	}
	return nil, errEdits
}

// backtrack percorre all'indietro le tracce; quella del passo d comincia da -d-1.
func backtrack(a, b []string, trace [][]int32) []diffLine {
	var out []diffLine
	x, y := len(a), len(b)
	for d := len(trace) - 1; d >= 0; d-- {
		at := func(k int) int { return int(trace[d][k+d+1]) }
		k := x - y
		prev := k - 1
		if k == -d || k != d && at(k-1) < at(k+1) {
			prev = k + 1
		}
		px := at(prev)
		py := px - prev
		if d == 0 {
			px, py = 0, 0
		}
		for x > px && y > py {
			x, y = x-1, y-1
			out = append(out, diffLine{' ', a[x]})
		}
		if d == 0 {
			break
		}
		if x > px {
			x--
			out = append(out, diffLine{'-', a[x]})
		} else {
			y--
			out = append(out, diffLine{'+', b[y]})
		}
	}
	slices.Reverse(out)
	return out
}

// unified scrive le differenze con tre righe di contesto.
func unified(from, to string) string {
	a, b := splitLines(from), splitLines(to)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	end := 0
	for end < len(a)-start && end < len(b)-start && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	var lines []diffLine
	add := func(op byte, list []string) {
		for _, l := range list {
			lines = append(lines, diffLine{op, l})
		}
	}
	add(' ', a[:start])
	x, y := a[start:len(a)-end], b[start:len(b)-end]
	if middle, err := compare(x, y); err == nil {
		lines = append(lines, middle...)
	} else {
		add('-', x)
		add('+', y)
	}
	add(' ', a[len(a)-end:])

	const around = 3
	var out strings.Builder
	oldLine, newLine := 1, 1
	for i := 0; i < len(lines); {
		// Il blocco comincia tre righe prima della prossima differenza.
		next := i
		for next < len(lines) && lines[next].op == ' ' {
			next++
		}
		if next == len(lines) {
			break
		}
		first := max(i, next-around)
		oldLine, newLine = oldLine+first-i, newLine+first-i
		last := next // ultima differenza del blocco
		for j := next; j < len(lines) && j-last <= 2*around; j++ {
			if lines[j].op != ' ' {
				last = j
			}
		}
		stop := min(len(lines), last+around+1)
		var body strings.Builder
		olds, news := 0, 0
		for _, l := range lines[first:stop] {
			if l.op != '+' {
				olds++
			}
			if l.op != '-' {
				news++
			}
			body.WriteByte(l.op)
			body.WriteString(l.text)
			if !strings.HasSuffix(l.text, "\n") {
				body.WriteString("\n\\ Manca l'a capo alla fine\n")
			}
		}
		// Un lato vuoto indica la riga precedente, come in diff -u.
		position := func(line, count int) int {
			if count == 0 {
				return line - 1
			}
			return line
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n%s", position(oldLine, olds), olds, position(newLine, news), news, body.String())
		oldLine, newLine = oldLine+olds, newLine+news
		i = stop
	}
	return out.String()
}
