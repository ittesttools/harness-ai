// Package adapter isola i protocolli dei motori e i loro errori.
package adapter

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"harness/internal/envelope"
)

const MaxOutput = 8 << 20

type Engine interface {
	ID() string
	Health(context.Context) Health
	Generate(context.Context, Request, func(Delta)) (Result, error)
}
type Request struct {
	Prompt    string
	MaxTokens int64
	// Dir è la cartella di lavoro della chiamata, con le copie degli allegati. La
	// crea e la toglie il chiamante; vuota se non ci sono allegati.
	Dir         string
	Attachments []Attachment
}
type Delta struct {
	Text string `json:"text"`
}
type Result struct {
	Text  string
	Model string
	Usage envelope.Usage
	// MaxTokens è il limite inviato al motore, zero se non lo accetta.
	MaxTokens int64
}
type Health struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
}
type Error string

const (
	Quota       Error = "quota_exhausted"
	Auth        Error = "auth_required"
	Timeout     Error = "timeout"
	Unavailable Error = "unavailable"
	Cancelled   Error = "cancelled"
	Failure     Error = "engine_error"
	Truncated   Error = "output_truncated"
)

func (e Error) Error() string { return string(e) }

// Recorded è il testo per il registro: codice e spiegazione scritta qui, mai il
// messaggio del motore, che può citare la richiesta.
func (e Error) Recorded() string {
	text := map[Error]string{
		Quota: "quota del motore esaurita", Auth: "accesso al motore scaduto", Timeout: "il motore non ha risposto in tempo",
		Unavailable: "motore non disponibile", Cancelled: "richiesta annullata", Truncated: "risposta interrotta prima della fine",
	}[e]
	if text == "" {
		return string(Failure) + " — errore del motore"
	}
	return string(e) + " — " + text
}
func Classify(err error) Error {
	if errors.Is(err, context.Canceled) {
		return Cancelled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Timeout
	}
	var e Error
	if errors.As(err, &e) {
		switch e {
		case Quota, Auth, Timeout, Unavailable, Cancelled, Truncated:
			return e
		}
	}
	return Failure
}
func Estimate(text string) int64 { return int64((len(text) + 3) / 4) }

// I tipi di motore decidono protocollo e isolamento. L'id è solo un nome.
const (
	OpenAI      = "openai"
	Codex       = "codex"
	Claude      = "claude"
	Antigravity = "antigravity"
	Mock        = "mock"
)

// Options descrive un motore già controllato dalla configurazione.
type Options struct {
	ID, Type string
	Path     string // eseguibile della CLI
	Data     string // cartella dell'archivio, vietata alle CLI
	URL      string // solo per openai
	Model    string // vuoto = lo sceglie il motore
	Timeout  time.Duration
	// Secret legge la chiave a ogni chiamata, nil se il motore non ne usa.
	Secret func(context.Context) (string, error)
}

type engine struct {
	Options
	cage Isolation // cambia solo nei test
	http *openai
}

func New(o Options) Engine {
	e := &engine{Options: o, cage: newIsolation()}
	if o.Type == OpenAI {
		e.http = &openai{base: o.URL, name: o.Model, secret: o.Secret}
	}
	return e
}
func (e *engine) ID() string { return e.Options.ID }
func (e *engine) Health(ctx context.Context) Health {
	switch e.Type {
	case Mock:
		return Health{"ok", "simulazione"}
	case OpenAI:
		ctx, cancel := context.WithTimeout(ctx, min(3*time.Second, e.Timeout))
		defer cancel()
		model, err := e.http.model(ctx)
		if err != nil {
			return Health{"unavailable", detail(err)}
		}
		return Health{"ok", cmp.Or(e.Model, model)}
	default:
		if _, err := executable(e.Path); err != nil {
			return Health{"unavailable", "eseguibile assente"}
		}
		if err := e.cage.Ready(ctx); err != nil {
			return Health{"unavailable", detail(err)}
		}
		return Health{"ok", "eseguibile presente, accesso non verificato"}
	}
}

// detail è la sola spiegazione, o il codice se non c'è.
func detail(err error) string {
	var m *engineMessage
	if errors.As(err, &m) && m.detail != "" {
		return m.detail
	}
	return Classify(err).Error()
}
func (e *engine) Generate(ctx context.Context, r Request, emit func(Delta)) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, e.Timeout)
	defer cancel()
	if emit == nil {
		emit = func(Delta) {}
	}
	var res Result
	var err error
	if _, possible := InputTypes(e.Type); len(r.Attachments) > 0 && !slices.Contains(possible, ImageInput) {
		return res, &engineMessage{code: Failure, detail: "il motore non accetta immagini"}
	}
	if ctx.Err() == nil {
		switch e.Type {
		case Mock:
			res.Model = cmp.Or(e.Model, "mock-v1")
			res.Text = "Mock: " + r.Prompt
			if len(res.Text) > MaxOutput {
				return Result{}, Failure
			}
			emit(Delta{res.Text})
		case OpenAI:
			res, err = e.http.generate(ctx, r, emit)
		default:
			res, err = e.cli(ctx, r, emit)
		}
	}
	if res.Model == "" {
		res.Model = "unknown"
	}
	if res.Usage == (envelope.Usage{}) || res.Usage.InputTokens < 0 || res.Usage.OutputTokens < 0 {
		res.Usage = r.Estimated(res.Text)
	}
	if ctx.Err() != nil {
		err = Classify(ctx.Err())
	}
	if err != nil {
		return res, PublicError(err)
	}
	return res, nil
}
