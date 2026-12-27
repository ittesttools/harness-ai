package adapter

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"os"
	"slices"
	"unicode/utf8"

	"harness/internal/envelope"
)

// Tipi in ingresso che un motore può dichiarare.
const (
	TextInput  = "text"
	ImageInput = "image"
)

const (
	MaxImage  = 10 << 20 // byte per immagine
	MaxImages = 8        // per richiesta
	// imageTokens è la stima per eccesso di un'immagine, per i tetti di utilizzo.
	imageTokens = 1600
)

// Attachment è un allegato non testuale: Path è una copia in Request.Dir.
type Attachment struct {
	Type string // per esempio image/png, ricavato dal contenuto
	Path string
}

// IsText vale per i contenuti che possono entrare nel testo della richiesta.
func IsText(data []byte) bool { return utf8.Valid(data) && bytes.IndexByte(data, 0) < 0 }

// ImageType riconosce dai primi byte le immagini ammesse, vuoto per il resto.
func ImageType(data []byte) string {
	media := http.DetectContentType(data)
	if IsText(data) || !slices.Contains([]string{"image/png", "image/jpeg", "image/webp", "image/gif"}, media) {
		return ""
	}
	return media
}

// InputTypes sono i tipi accettati da un tipo di motore: quelli dichiarati se la
// configurazione tace e quelli che può dichiarare.
func InputTypes(kind string) (standard, possible []string) {
	text, both := []string{TextInput}, []string{TextInput, ImageInput}
	switch kind {
	case Codex, Claude:
		return both, both
	case OpenAI:
		return text, both // dipende dal modello
	}
	return text, text
}

// Tokens stima la richiesta, allegati compresi.
func (r Request) Tokens() int64 {
	return Estimate(r.Prompt) + int64(len(r.Attachments))*imageTokens
}

// Estimated è il consumo stimato quando il motore non lo riporta.
func (r Request) Estimated(text string) envelope.Usage {
	return envelope.Usage{InputTokens: r.Tokens(), OutputTokens: Estimate(text), Estimated: true}
}

// parts compone il contenuto a blocchi: il testo, poi le immagini in base64.
func (r Request) parts(image func(media, data string) any) ([]any, error) {
	list := []any{map[string]string{"type": "text", "text": r.Prompt}}
	for _, a := range r.Attachments {
		data, err := os.ReadFile(a.Path)
		if err != nil {
			return nil, unreadable
		}
		list = append(list, image(a.Type, base64.StdEncoding.EncodeToString(data)))
	}
	return list, nil
}

var unreadable = &engineMessage{code: Failure, detail: "allegato non leggibile"}
