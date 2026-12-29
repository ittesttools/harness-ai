// Package orchestrator esegue richieste e pipeline con un unico commit.
package orchestrator

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"harness/internal/adapter"
	"harness/internal/envelope"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/store"
	"harness/internal/txn"
)

type Request struct {
	Project     string   `json:"project"`
	Prompt      string   `json:"prompt"`
	Purpose     string   `json:"purpose"`
	OutputType  string   `json:"output_type"`
	Engine      string   `json:"engine"`
	FileIDs     []string `json:"file_ids"`
	MemoryLevel string   `json:"memory_level"`
	AllowCloud  bool     `json:"allow_cloud"`
	// CloudEngine è il consenso dato davanti al nome di un motore: vale solo per
	// quello e mai per il ripiego. AllowCloud resta il permesso generale.
	CloudEngine string `json:"cloud_engine,omitempty"`
	UseContext  bool   `json:"use_context"`
	// Skills sono istruzioni di lavoro da anteporre alla richiesta. In un rilancio
	// l'assenza (null) riprende quelle di partenza, un elenco vuoto le toglie.
	Skills []string `json:"skills"`
	// Auto, in un rilancio senza motore, sceglie di nuovo invece di ripetere il motore di partenza.
	Auto         bool `json:"-"`
	AutoSelected bool `json:"-"` // Scelta automatica già fissata dalla coda o dalla catena.
	ContinueChat bool `json:"-"` // Nuovo turno con lo stesso motore e lo storico salvato.
	// Reason sostituisce la spiegazione quando la scelta è stata fatta prima, per esempio per un lavoro in coda.
	Reason    string `json:"-"`
	Interface string `json:"-"`
	Actor     string `json:"-"`
	// Visible sono i progetti che chi chiede può vedere, vuoto = tutti: nessun
	// dato con un'origine altrove entra nella richiesta.
	Visible []string `json:"-"`
	// Job è il lavoro della coda da chiudere nello stesso commit dello scambio.
	Job string `json:"-"`
	// Queued è quanto il lavoro ha aspettato in coda.
	Queued time.Duration `json:"-"`
	parent string
	refs   []envelope.FileRef
	images int // immagini allegate, contate prima di scegliere il motore

	pinned       map[string]string // impronte richieste da un rilancio
	instructions string            // testo delle skill
	skillRefs    []any             // skill da scrivere nella busta
}

// allows dice se la richiesta porta già il consenso per questo motore.
func (r Request) allows(e registry.Entry) bool {
	return r.AllowCloud || r.CloudEngine != "" && r.CloudEngine == e.ID
}

type Pipeline struct {
	Project     string    `json:"project"`
	MemoryLevel string    `json:"memory_level"`
	AllowCloud  bool      `json:"allow_cloud"`
	Steps       []Request `json:"steps"`
}
type Event struct {
	Type      string `json:"type"`
	Step      string `json:"stepName,omitempty"`
	Delta     string `json:"delta,omitempty"`
	Name      string `json:"name,omitempty"`
	Value     any    `json:"value,omitempty"`
	MessageID string `json:"messageId,omitempty"`
}
type Emit func(Event)
type Runner struct {
	Store   *store.Store
	Catalog registry.Catalog
	Routes  []registry.Route
	Confirm func(context.Context, string) bool
	// Local, se presente, limita le generazioni locali contemporanee: un posto
	// per ogni elemento del canale. Vale per corse, lavori e ripieghi.
	Local chan struct{}
}
type Result struct {
	Revision  int64               `json:"revision"`
	Text      string              `json:"text"`
	Envelopes []envelope.Envelope `json:"envelopes"`
}
type operation struct {
	ctx   context.Context
	tx    *txn.Tx
	emit  Emit
	trace string

	run, job, purpose string
	queued            time.Duration // attesa in coda, da attribuire alla prima chiamata
}

type runKey struct{}

// WithRun dà alla corsa il nome con cui compare nel registro.
func WithRun(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, runKey{}, id)
}

type output struct {
	file      store.File
	text      string
	sources   map[string]bool
	persisted []store.File
	private   bool
	env       envelope.Envelope
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
func (o *Runner) Run(ctx context.Context, r Request, emit Emit) (Result, error) {
	return o.Pipeline(ctx, Pipeline{Steps: []Request{r}}, emit)
}
func (o *Runner) Rerun(ctx context.Context, id string, r Request, emit Emit) (Result, error) {
	r.parent = id
	return o.Run(ctx, r, emit)
}
func (o *Runner) original(r *Request) error {
	x, err := o.Store.Exchange(r.parent)
	if err != nil {
		return err
	}
	e := x.Envelope
	if r.ContinueChat {
		return o.previousTurns(r, e)
	}
	if r.Project == "" {
		r.Project = e.Context.Project
	}
	if r.Engine == "" && !r.Auto {
		r.AutoSelected = true
		r.Engine = e.Execution.Engine
	}
	if r.Purpose == "" {
		r.Purpose = e.Intent.Purpose
	}
	if r.OutputType == "" {
		r.OutputType = e.Intent.OutputType
	}
	if r.MemoryLevel == "" {
		r.MemoryLevel = x.Level
	}
	if r.Skills == nil {
		r.inheritSkills(e.Execution.Extensions)
	}
	r.refs = e.Data.Inputs
	for _, ref := range r.refs {
		if ref.Role == "prompt" {
			data, err := o.Store.ReadFile(ref.FileID, ref.Version)
			if err != nil {
				return err
			}
			r.Prompt = string(data)
		}
	}
	return nil
}
func defaults(r *Request, p Pipeline) error {
	if p.Project != "" {
		if r.Project != "" && p.Project != r.Project {
			return ErrInput
		}
		r.Project = p.Project
	}
	if p.MemoryLevel != "" {
		r.MemoryLevel = p.MemoryLevel
	}
	r.AllowCloud = r.AllowCloud || p.AllowCloud
	if r.Interface == "" {
		r.Interface = "cli"
	}
	if r.Actor == "" {
		r.Actor = "utente"
	}
	if r.MemoryLevel == "" {
		r.MemoryLevel = "project"
	}
	if r.Purpose == "" {
		r.Purpose = "create"
	}
	if r.OutputType == "" {
		r.OutputType = "text"
	}
	if len(r.Prompt) > MaxInput || strings.TrimSpace(r.Prompt) == "" ||
		!slices.Contains(registry.Purposes, r.Purpose) ||
		!slices.Contains(registry.Kinds, r.OutputType) ||
		!slices.Contains([]string{"step", "operation", "project", "longterm"}, r.MemoryLevel) ||
		!slices.Contains([]string{"cli", "web", "desktop", "mobile", "voice", "ide", "agent"}, r.Interface) || strings.TrimSpace(r.Actor) == "" {
		return ErrInput
	}
	return nil
}
func terminal(emit Emit, e Event) {
	// Dopo la chiusura del workspace un osservatore non può cambiare l'esito.
	defer func() { recover() }()
	emit(e)
}
func (o *Runner) Pipeline(ctx context.Context, p Pipeline, emit Emit) (result Result, err error) {
	if emit == nil {
		emit = func(Event) {}
	}
	tx, err := txn.Begin(o.Store)
	if err != nil {
		return result, err
	}
	op := &operation{ctx: ctx, tx: tx, emit: emit, trace: randomHex(16), run: tx.ID()}
	if id, ok := ctx.Value(runKey{}).(string); ok {
		op.run = id
	}
	defer func() {
		if recover() != nil {
			err = adapter.Failure
		}
		if err != nil {
			op.log("corsa non riuscita", "", "", err)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				err = adapter.Classify(err)
			}
			if rollback := tx.Rollback(err); rollback != nil && !errors.Is(rollback, store.ErrClosed) {
				err = errors.Join(err, rollback)
			}
			terminal(emit, Event{Type: "RUN_ERROR", Value: err.Error()})
			result = Result{}
		} else {
			terminal(emit, Event{Type: "RUN_FINISHED", Value: result.Revision})
		}
	}()
	if len(p.Steps) == 1 && p.Steps[0].Job != "" {
		tx.ForJob(p.Steps[0].Job)
		op.job, op.queued = p.Steps[0].Job, p.Steps[0].Queued
	}
	emit(Event{Type: "RUN_STARTED", Value: tx.ID()})
	if len(p.Steps) == 0 {
		return result, ErrInput
	}
	// Un solo step ripete gli stessi controlli prima di spendere quota.
	if len(p.Steps) > 1 {
		if err = o.validate(op, p); err != nil {
			return result, err
		}
	}
	var prev *output
	for i, req := range p.Steps {
		if len(p.Steps) > 1 {
			emit(Event{Type: "CUSTOM", Name: "pipeline_step", Value: map[string]int{"index": i + 1, "count": len(p.Steps)}})
		}
		next, err := o.step(op, p, req, prev)
		if err != nil {
			return result, err
		}
		prev = next
		result.Envelopes = append(result.Envelopes, next.env)
		result.Text = next.text
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	result.Revision, err = tx.CommitContext(ctx)
	return result, err
}
func (op *operation) stage(name string, fn func() error) error {
	if err := op.ctx.Err(); err != nil {
		return err
	}
	op.emit(Event{Type: "STEP_STARTED", Step: name})
	if err := op.ctx.Err(); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	op.emit(Event{Type: "STEP_FINISHED", Step: name})
	return op.ctx.Err()
}

// consentable distingue un divieto da un consenso ancora da chiedere.
func (o *Runner) consentable(err error) bool {
	return errors.Is(err, policy.ErrConsent) && o.Confirm != nil
}

// obstacle dice perché un motore non può rispondere adesso.
func (o *Runner) obstacle(ctx context.Context, project store.Project, r Request, private bool) func(registry.Entry) (string, error) {
	return func(e registry.Entry) (string, error) {
		state, err := o.Store.EngineStatus(e.ID, e.Limits, e.Cost)
		if err != nil {
			return "", err
		}
		if state.State == "exhausted" {
			return "esaurito fino alle " + state.ResetAt.Local().Format("15:04 del 02/01/2006"), nil
		}
		// Un controllo openai nel cloud può inviare la chiave. Finché manca
		// il permesso, la scelta può proporre il motore per la conferma.
		if e.Type == adapter.OpenAI && !e.Local && policy.Check(project, e, r.allows(e), private) != nil {
			return "", nil
		}
		if h := e.Health(ctx); h.State != "ok" {
			return "non disponibile: " + h.Detail, ctx.Err()
		}
		return "", nil
	}
}

// admit completa la richiesta e controlla ciò che non dipende dai motori.
func (o *Runner) admit(ctx context.Context, p Pipeline, r *Request, prev *output, snapshot int64) (project store.Project, engine registry.Entry, reason string, err error) {
	if r.parent != "" {
		if err = o.original(r); err != nil {
			return
		}
	}
	if err = defaults(r, p); err != nil {
		return
	}
	if err = o.loadSkills(r); err != nil {
		return
	}
	if project, err = o.Store.Project(r.Project); err != nil {
		return
	}
	if prev != nil && (project.ID != prev.file.Project || r.MemoryLevel != prev.file.Level) {
		err = ErrInput
		return
	}
	if r.images, err = o.pictures(*r, project, snapshot); err != nil {
		return
	}
	asked := inputs{pictures: make([]picture, r.images)}
	if engine, reason, err = o.Catalog.Choose(r.Engine, project, r.Purpose, r.OutputType, asked.types(), o.Routes, o.obstacle(ctx, project, *r, prev != nil && prev.private)); err != nil {
		return
	}
	if r.Reason != "" {
		reason = r.Reason
	}
	err = policy.Check(project, engine, r.allows(engine), prev != nil && prev.private)
	if o.consentable(err) {
		err = nil
	}
	return
}

// validate esamina tutti gli step prima che il primo consumi quota. I controlli
// si ripetono durante l'esecuzione, perché permessi e dati possono cambiare.
func (o *Runner) validate(op *operation, p Pipeline) error {
	var prev *output
	for _, r := range p.Steps {
		project, engine, _, err := o.admit(op.ctx, p, &r, prev, op.tx.Snapshot())
		if err != nil {
			return err
		}
		d := newInputs(r, project)
		if err = d.add(envelope.FileRef{Role: "prompt"}, r.Prompt); err != nil {
			return err
		}
		if err = o.attach(&d, op, r, project); err != nil {
			return err
		}
		if prev != nil {
			d.inherit(prev)
		}
		if err = d.check(o.Store, engine, r.allows(engine)); err != nil && !o.consentable(err) {
			return err
		}
		prev = &output{file: store.File{Project: project.ID, Level: r.MemoryLevel}, sources: d.sources, persisted: d.persisted, private: d.private}
	}
	return op.ctx.Err()
}
func (o *Runner) step(op *operation, p Pipeline, r Request, prev *output) (*output, error) {
	var project store.Project
	var engine registry.Entry
	var reason string
	var d inputs
	var out output
	err := op.stage("Policy", func() error {
		var err error
		project, engine, reason, err = o.admit(op.ctx, p, &r, prev, op.tx.Snapshot())
		return err
	})
	if err != nil {
		return nil, err
	}
	if err = op.stage("Contesto", func() error {
		var err error
		d, err = o.prepare(op, r, project, engine, prev)
		return err
	}); err != nil {
		return nil, err
	}
	// La risposta dell'utente vale solo per il motore nominato nella domanda.
	var consented string
	allowed := func() bool { return r.allows(engine) || consented == engine.ID }
	route := func() error {
		err := d.check(o.Store, engine, allowed())
		if o.consentable(err) && o.Confirm(op.ctx, engine.ID) {
			consented = engine.ID
			err = d.check(o.Store, engine, true)
		}
		if err != nil {
			return err
		}
		op.emit(Event{Type: "CUSTOM", Name: "routing", Value: map[string]string{"engine": engine.ID, "routing_reason": reason}})
		return nil
	}
	if err = op.stage("Scelta del motore", route); err != nil {
		return nil, err
	}
	op.purpose = r.Purpose
	var call *attempt
	defer func() {
		if call != nil && !call.saved {
			code := adapter.Failure
			if op.ctx.Err() != nil {
				code = adapter.Classify(op.ctx.Err())
			}
			if rec := call.record(op.tx, code); rec != nil {
				panic(rec)
			}
		}
	}()
	err = op.stage("Generazione", func() error {
		var first *store.EngineWait // attesa del motore scelto, se il ripiego non riesce
		for i := 0; i < 2; i++ {
			var err error
			call, err = o.generate(op, d, allowed(), engine)
			if err == nil {
				return nil
			}
			if r.ContinueChat {
				return err
			}
			// Un secondo motore non può completare un testo già mostrato.
			var wait *store.EngineWait
			blocked := errors.As(err, &wait)
			if blocked && r.Engine != "" && !r.AutoSelected {
				return err
			}
			if first != nil && (errors.Is(err, adapter.Unavailable) || errors.Is(err, store.ErrOverLimit) || blocked && first.ResetAt.Before(wait.ResetAt)) {
				return first
			}
			if !blocked && !errors.Is(err, adapter.Unavailable) {
				return err
			}
			if i != 0 || call != nil && call.emitted || project.FallbackEngine == "" || project.FallbackEngine == engine.ID {
				return err
			}
			project, err = o.Store.Project(project.ID)
			if err != nil {
				return err
			}
			fallback, ok := o.Catalog[project.FallbackEngine]
			if !ok || engine.ID == fallback.ID {
				if blocked {
					return wait
				}
				return adapter.Unavailable
			}
			if err = policy.Fallback(project, engine, fallback, r.AllowCloud, d.private); err != nil && !o.consentable(err) {
				if blocked {
					return wait
				}
				return err
			}
			if fallback.Accepts(d.types()) != nil {
				if blocked {
					return wait
				}
				return adapter.NotReady(engine.ID + " non risponde e il ripiego " + fallback.ID + " non accetta gli allegati")
			}
			reason = "ripiego autorizzato dopo indisponibilità di " + engine.ID
			if blocked {
				reason = "ripiego autorizzato per " + wait.Cause.Error() + " di " + engine.ID
				first = wait
			}
			engine = fallback
			// Il consenso dato per il motore mostrato non passa a un altro fornitore.
			r.CloudEngine = ""
			if err = route(); err != nil {
				if blocked && policy.Is(err) {
					return wait
				}
				if errors.Is(err, policy.ErrConsent) {
					return ErrFallbackConsent
				}
				return err
			}
		}
		return adapter.Unavailable
	})
	if err != nil {
		return nil, err
	}
	err = op.stage("Registrazione", func() error {
		f := store.File{Project: project.ID, Level: r.MemoryLevel, Name: "risposta.txt", MediaType: "text/plain"}
		if d.private {
			f.Labels = []string{"private"}
		}
		f, err := op.tx.Put(f, []byte(call.result.Text))
		if err != nil {
			return err
		}
		params := map[string]any{}
		if n := call.result.MaxTokens; n > 0 {
			params["max_tokens"] = n
		}
		env := envelope.Envelope{
			SchemaVersion: envelope.Version,
			Identity:      envelope.Identity{ExchangeID: call.id, TransactionID: op.tx.ID(), TraceID: op.trace, SpanID: randomHex(8), ParentExchangeID: r.parent},
			Context:       envelope.Context{Interface: r.Interface, Actor: r.Actor, Project: project.ID, MemoryLevel: r.MemoryLevel},
			Intent:        envelope.Intent{Purpose: r.Purpose, InputTypes: d.types(), OutputType: r.OutputType},
			Execution:     envelope.Execution{Engine: engine.ID, Provider: engine.Provider, Model: call.result.Model, Local: engine.Local, Params: params, Extensions: r.skillRefs, RoutingReason: reason},
			Data:          envelope.Data{Inputs: d.refs, Outputs: []envelope.FileRef{f.Ref("response")}},
			Outcome:       envelope.Outcome{Status: "ok", StartedAt: call.start, EndedAt: call.end, Usage: call.result.Usage, Cost: engine.Cost, ContentCredentials: []any{}},
		}
		if err = op.tx.Add(env); err != nil {
			return err
		}
		call.saved = true
		if err = op.tx.EndStep(); err != nil {
			return err
		}
		out = output{file: f, text: call.result.Text, sources: d.sources, persisted: d.persisted, private: d.private, env: env}
		op.emit(Event{Type: "CUSTOM", Name: "envelope", Value: env})
		return nil
	})
	return &out, err
}

type attempt struct {
	id, engine string
	start, end time.Time
	result     adapter.Result
	cost       envelope.Cost
	saved      bool
	emitted    bool
}

func (a *attempt) record(tx *txn.Tx, code error) error {
	status := "error"
	if errors.Is(code, adapter.Cancelled) {
		status = "cancelled"
	}
	err := tx.Record(store.Call{ID: a.id, Engine: a.engine, Model: a.result.Model, StartedAt: a.start, EndedAt: a.end, Status: status, Usage: a.result.Usage, Cost: a.cost, Error: store.Recorded(code)})
	a.saved = err == nil
	return err
}

// log scrive nel registro ciò che identifica la corsa, mai i suoi testi.
func (op *operation) log(event, exchange, engine string, err error) {
	level := slog.LevelInfo
	if err != nil && !errors.Is(err, adapter.Cancelled) && !errors.Is(err, context.Canceled) {
		level = slog.LevelWarn
	}
	slog.LogAttrs(context.Background(), level, event, slog.String("component", "corse"), slog.String("exchange", exchange),
		slog.String("run", op.run), slog.String("job", op.job), slog.String("engine", engine), store.Logged(err))
}
func (o *Runner) generate(op *operation, d inputs, allow bool, e registry.Entry) (a *attempt, err error) {
	state, err := o.Store.EngineState(e.ID)
	if err != nil {
		return nil, err
	}
	if err = state.Wait(e.ID); err != nil {
		return nil, err
	}
	asked := time.Now()
	if e.Local && o.Local != nil {
		select {
		case o.Local <- struct{}{}:
			defer func() { <-o.Local }()
		case <-op.ctx.Done():
			return nil, op.ctx.Err()
		}
	}
	waited := op.queued + time.Since(asked)
	op.queued = 0
	call := adapter.Request{Prompt: d.render(), MaxTokens: e.OutputTokens}
	id := envelope.NewID("ex")
	op.emit(Event{Type: "TEXT_MESSAGE_START", MessageID: id})
	if err = d.check(o.Store, e, allow); err != nil {
		return nil, err
	}
	if err = op.ctx.Err(); err != nil {
		return nil, err
	}
	if len(d.pictures) > 0 {
		if call.Dir, err = os.MkdirTemp("", "harness-"); err != nil {
			return nil, err
		}
		defer os.RemoveAll(call.Dir)
		for i, x := range d.pictures {
			path := filepath.Join(call.Dir, fmt.Sprintf("%d.%s", i+1, strings.TrimPrefix(x.media, "image/")))
			if err = os.WriteFile(path, x.data, 0600); err != nil {
				return nil, err
			}
			call.Attachments = append(call.Attachments, adapter.Attachment{Type: x.media, Path: path})
		}
	}
	a = &attempt{id: id, engine: e.ID, start: time.Now().UTC(), cost: e.Cost}
	if err = policy.Reserve(o.Store, op.tx.ID(), a.id, e, a.start, call); err != nil {
		return nil, err
	}
	// La prenotazione può aver atteso il lock di un altro processo.
	if err = d.check(o.Store, e, allow); err != nil {
		return nil, err
	}
	// La stima entra subito nell'archivio: la chiamata conta anche se il processo
	// muore o se proprio ora parte un backup. Il consuntivo la sostituisce.
	if err = op.tx.Start(store.Call{ID: a.id, Engine: e.ID, Model: e.Model, StartedAt: a.start, Usage: policy.Estimate(e, call), Cost: a.cost}); err != nil {
		return nil, err
	}
	var began time.Time // il motore è stato chiamato davvero
	var first *time.Duration
	defer func() {
		if recover() != nil {
			err = adapter.Failure
		}
		a.end = time.Now().UTC()
		if a.result.Usage == (envelope.Usage{}) {
			a.result.Usage = call.Estimated(a.result.Text)
		}
		if !began.IsZero() {
			m := store.Metric{ID: a.id, Engine: e.ID, Model: cmp.Or(a.result.Model, e.Model), Purpose: op.purpose, Origins: slices.Sorted(maps.Keys(d.sources)),
				StartedAt: began, Queued: waited, First: first, Duration: a.end.Sub(began), Usage: a.result.Usage}
			event := "chiamata al motore riuscita"
			if err != nil {
				m.Error, event = string(adapter.Classify(err)), "chiamata al motore fallita"
			}
			op.log(event, a.id, e.ID, err)
			// Una misura persa non cambia l'esito della corsa.
			if lost := op.tx.Measure(m); lost != nil {
				op.log("misura non salvata", a.id, e.ID, lost)
			}
		}
		if adjust := o.Store.Adjust(a.id, a.result.Usage, a.cost); adjust != nil {
			err = adjust
		}
		if err == nil {
			err = o.Store.Recovered(e.ID, a.start)
		}
		if err != nil {
			code := adapter.PublicError(err)
			if rec := a.record(op.tx, code); rec != nil {
				err = rec
			} else {
				err = code
				if errors.Is(code, adapter.Quota) {
					err = o.Store.Exhaust(op.tx.ID(), e.ID, a.start, adapter.ResetAt(code))
				}
			}
		}
	}()
	if err = op.ctx.Err(); err != nil {
		return a, err
	}
	began = time.Now()
	a.result, err = e.Engine.Generate(op.ctx, call, func(delta adapter.Delta) {
		if delta.Text != "" && !a.emitted {
			a.emitted = true
			after := time.Since(began)
			first = &after
		}
		op.emit(Event{Type: "TEXT_MESSAGE_CONTENT", MessageID: a.id, Delta: delta.Text})
	})
	if strings.TrimSpace(a.result.Model) == "" {
		a.result.Model = e.Model
	}
	if op.ctx.Err() != nil {
		err = op.ctx.Err()
	}
	op.emit(Event{Type: "TEXT_MESSAGE_END", MessageID: a.id})
	return a, err
}
