package semantic

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	chunkSize    = 1200 // caratteri
	chunkOverlap = 150
)

// Chunk è un brano: Start ed End sono byte del testo originale.
type Chunk struct {
	Start, End int
	Text       string
}

// Chunks divide il testo in brani sovrapposti, tagliati sugli spazi se ce ne sono.
func Chunks(text string) []Chunk {
	var out []Chunk
	limit := len(strings.TrimRightFunc(text, unicode.IsSpace))
	for start := 0; start < limit; {
		start += strings.IndexFunc(text[start:limit], notSpace)
		half := forward(text[:limit], start, chunkSize/2)
		end := forward(text[:limit], half, chunkSize-chunkSize/2)
		if end < limit {
			if next, _ := utf8.DecodeRuneInString(text[end:]); !unicode.IsSpace(next) {
				if i := strings.LastIndexFunc(text[half:end], unicode.IsSpace); i >= 0 {
					end = half + i
				}
			}
			end = start + len(strings.TrimRightFunc(text[start:end], unicode.IsSpace))
		}
		out = append(out, Chunk{start, end, text[start:end]})
		if end == limit {
			break
		}
		// Un brano fatto quasi solo di spazi può essere più corto della sovrapposizione.
		next := max(backward(text, end, chunkOverlap), start)
		if i := strings.IndexFunc(text[next:end], unicode.IsSpace); i >= 0 {
			next += i
		}
		if next <= start {
			next = end
		}
		start = next
	}
	return out
}

func notSpace(r rune) bool { return !unicode.IsSpace(r) }

func forward(text string, pos, runes int) int {
	for ; runes > 0 && pos < len(text); runes-- {
		_, n := utf8.DecodeRuneInString(text[pos:])
		pos += n
	}
	return pos
}

func backward(text string, pos, runes int) int {
	for ; runes > 0 && pos > 0; runes-- {
		_, n := utf8.DecodeLastRuneInString(text[:pos])
		pos -= n
	}
	return pos
}

// halve divide il testo circa a metà; la seconda parte è vuota se non si può.
func halve(text string) (string, string) {
	text = strings.TrimSpace(text)
	mid := forward(text, 0, utf8.RuneCountInString(text)/2)
	if i := strings.LastIndexFunc(text[:mid], unicode.IsSpace); i > mid/2 {
		mid = i
	}
	return strings.TrimSpace(text[:mid]), strings.TrimSpace(text[mid:])
}
