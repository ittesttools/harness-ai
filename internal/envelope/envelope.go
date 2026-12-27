// Package envelope definisce il formato di scambio comune ai motori.
package envelope

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const Version = "1.0"

//go:embed schema/envelope-1.0.json
var schemaJSON string

func Schema() string { return schemaJSON }

var schema = func() *jsonschema.Schema {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	var doc any
	if err := json.Unmarshal([]byte(schemaJSON), &doc); err != nil {
		panic(err)
	}
	const uri = "urn:harness:envelope:1.0"
	if err := c.AddResource(uri, doc); err != nil {
		panic(err)
	}
	return c.MustCompile(uri)
}()

var last atomic.Int64
var idPattern = regexp.MustCompile("^(ex|tx|fl|jb|pr|mp)_[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")

func ValidID(id, prefix string) bool { return idPattern.MatchString(id) && id[:2] == prefix }

// NewID usa i 12 bit rand_a per ordinare gli ID anche nello stesso millisecondo.
func NewID(prefix string) string {
	var ticks int64
	for {
		old := last.Load()
		ticks = max(time.Now().UnixMilli()<<12, old+1)
		if last.CompareAndSwap(old, ticks) {
			break
		}
	}
	var b [8]byte
	rand.Read(b[:])
	b[0] = b[0]&63 | 128
	return fmt.Sprintf("%s_%08x-%04x-7%03x-%x-%x", prefix, ticks>>28, (ticks>>12)&65535, ticks&4095, b[:2], b[2:])
}

type Envelope struct {
	SchemaVersion string    `json:"schema_version"`
	Identity      Identity  `json:"identity"`
	Context       Context   `json:"context"`
	Intent        Intent    `json:"intent"`
	Execution     Execution `json:"execution"`
	Data          Data      `json:"data"`
	Outcome       Outcome   `json:"outcome"`
}
type Identity struct {
	ExchangeID       string `json:"exchange_id"`
	TransactionID    string `json:"transaction_id"`
	TraceID          string `json:"trace_id"`
	SpanID           string `json:"span_id"`
	ParentExchangeID string `json:"parent_exchange_id,omitempty"`
}
type Context struct {
	Interface   string `json:"interface"`
	Actor       string `json:"actor"`
	Project     string `json:"project"`
	MemoryLevel string `json:"memory_level"`
}
type Intent struct {
	Purpose    string   `json:"purpose"`
	InputTypes []string `json:"input_types"`
	OutputType string   `json:"output_type"`
}
type Execution struct {
	Engine        string         `json:"engine"`
	Provider      string         `json:"provider"`
	Model         string         `json:"model"`
	Local         bool           `json:"local"`
	Params        map[string]any `json:"params"`
	Seed          *int64         `json:"seed,omitempty"`
	Extensions    []any          `json:"extensions"`
	RoutingReason string         `json:"routing_reason"`
}
type FileRef struct {
	FileID    string `json:"file_id"`
	Version   int64  `json:"version"`
	Role      string `json:"role"`
	MediaType string `json:"media_type"`
}
type Data struct {
	Inputs  []FileRef `json:"inputs"`
	Outputs []FileRef `json:"outputs"`
}
type Outcome struct {
	Status             string    `json:"status"`
	StartedAt          time.Time `json:"started_at"`
	EndedAt            time.Time `json:"ended_at"`
	Usage              Usage     `json:"usage"`
	Cost               Cost      `json:"cost"`
	Error              *Error    `json:"error,omitempty"`
	ContentCredentials []any     `json:"content_credentials"`
}
type Usage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	Estimated    bool  `json:"estimated"`
}
type Cost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Basis    string  `json:"basis"`
}
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Decode valida prima della conversione per non perdere campi ignoti o mancanti.
func Decode(raw []byte) (Envelope, error) {
	var e Envelope
	if !utf8.Valid(raw) {
		return e, fmt.Errorf("busta non UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := value(d)
	if err != nil {
		return e, fmt.Errorf("busta non leggibile: %w", err)
	}
	if d.Decode(new(any)) != io.EOF {
		return e, fmt.Errorf("dati dopo la busta")
	}
	if err := schema.Validate(v); err != nil {
		return e, fmt.Errorf("busta non valida: %w", err)
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&e); err != nil {
		return Envelope{}, fmt.Errorf("busta non leggibile: %w", err)
	}
	if e.Outcome.EndedAt.Before(e.Outcome.StartedAt) {
		return Envelope{}, fmt.Errorf("fine precedente all'inizio")
	}
	return e, nil
}
func Validate(raw []byte) error { _, err := Decode(raw); return err }
func (e Envelope) Validate() error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return Validate(raw)
}

// value evita che due occorrenze della stessa chiave vengano interpretate
// diversamente dallo schema e dalla conversione nella struttura Go.
func value(d *json.Decoder) (any, error) {
	token, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		obj := map[string]any{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("nome di campo non valido")
			}
			if _, found := obj[name]; found {
				return nil, fmt.Errorf("campo duplicato %q", name)
			}
			obj[name], err = value(d)
			if err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return obj, err
	case json.Delim('['):
		items := []any{}
		for d.More() {
			item, err := value(d)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err = d.Token()
		return items, err
	default:
		return token, nil
	}
}
