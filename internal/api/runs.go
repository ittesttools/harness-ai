package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"harness/internal/envelope"
	"harness/internal/orchestrator"
	"harness/internal/policy"
	"harness/internal/store"
)

// jobRequest è ciò che la coda conserva: basta a ripetere la corsa dopo un riavvio.
type jobRequest struct {
	Automatic bool                 `json:"automatic,omitempty"`
	TokenID   string               `json:"token_id,omitempty"`
	Parent    string               `json:"parent,omitempty"`
	Request   orchestrator.Request `json:"request"`
	Reason    string               `json:"reason"`
	Interface string               `json:"interface"`
	Actor     string               `json:"actor"`
	Visible   []string             `json:"visible,omitempty"` // progetti di chi ha chiesto, vuoto = tutti
}

func (s *Server) run(w http.ResponseWriter, r *http.Request, p principal) (startReply, error) {
	var body struct {
		orchestrator.Request
		Background bool `json:"background"`
	}
	if err := decode(w, r, true, &body); err != nil {
		return nil, err
	}
	return s.start(p, "", body.Request, body.Background)
}

func (s *Server) continueChat(w http.ResponseWriter, r *http.Request, p principal) (startReply, error) {
	x, err := s.visibleExchange(r, p)
	if err != nil {
		return nil, err
	}
	var body struct {
		Prompt      string   `json:"prompt"`
		FileIDs     []string `json:"file_ids"`
		AllowCloud  bool     `json:"allow_cloud"`
		CloudEngine string   `json:"cloud_engine"`
	}
	if err = decode(w, r, true, &body); err != nil {
		return nil, err
	}
	req := orchestrator.Request{
		Project: x.Envelope.Context.Project, Prompt: body.Prompt, FileIDs: body.FileIDs,
		AllowCloud: body.AllowCloud, CloudEngine: body.CloudEngine, ContinueChat: true,
	}
	return s.start(p, x.Envelope.Identity.ExchangeID, req, false)
}

func (s *Server) rerun(w http.ResponseWriter, r *http.Request, p principal) (startReply, error) {
	x, err := s.visibleExchange(r, p)
	if err != nil {
		return nil, err
	}
	var body struct {
		Project    string `json:"project"`
		Engine     string `json:"engine"`
		Purpose    string `json:"purpose"`
		OutputType string `json:"output_type"`
		AllowCloud bool   `json:"allow_cloud"`
		// CloudEngine ripete la richiesta dopo la conferma per quel motore.
		CloudEngine string `json:"cloud_engine"`
		Background  bool   `json:"background"`
		// Skills assente riprende quelle dello scambio.
		Skills []string `json:"skills"`
	}
	if err = decode(w, r, true, &body); err != nil {
		return nil, err
	}
	if body.Project == "" {
		body.Project = x.Envelope.Context.Project
	}
	// Per l'interfaccia l'assenza del motore significa scelta automatica.
	req := orchestrator.Request{Project: body.Project, Engine: body.Engine, Purpose: body.Purpose, OutputType: body.OutputType, AllowCloud: body.AllowCloud, CloudEngine: body.CloudEngine, Skills: body.Skills, Auto: true}
	return s.start(p, x.Envelope.Identity.ExchangeID, req, body.Background)
}

// admit controlla permessi e consenso prima di avviare o accodare qualcosa.
func (s *Server) admit(p principal, parent string, req *orchestrator.Request, after orchestrator.Carry) (orchestrator.Plan, error) {
	noCloud := &problem{status: http.StatusForbidden, code: consentCode, message: "Questo token non può autorizzare l'uso del cloud."}
	if (req.AllowCloud || req.CloudEngine != "") && !p.can("cloud") {
		return orchestrator.Plan{}, noCloud
	}
	if err := s.known(&req.CloudEngine); err != nil {
		return orchestrator.Plan{}, err
	}
	project, err := p.project(req.Project)
	if err != nil {
		return orchestrator.Plan{}, err
	}
	// La corsa ricontrolla origini di allegati, rilanci e memoria con Visible.
	req.Project, req.Interface, req.Actor, req.Visible = project, p.face(), p.actor(), p.projects()
	plan, err := s.runner.Preflight(s.ctx, parent, *req, after)
	if errors.Is(err, policy.ErrConsent) {
		if !p.can("cloud") {
			noCloud.engine = plan.Engine.ID
			return plan, noCloud
		}
		return plan, &problem{status: http.StatusConflict, code: consentCode, engine: plan.Engine.ID, message: fmt.Sprintf("Il progetto “%s” chiede conferma prima di usare il cloud: la richiesta e i dati collegati usciranno dal Mac verso %s (%s).", plan.Project.Name, plan.Engine.Name, plan.Engine.Provider)}
	}
	return plan, err
}

// keeps rifiuta la coda per una risposta che non resterebbe da nessuna parte.
func keeps(req orchestrator.Request) error {
	if oneOf(req.MemoryLevel, "step", "operation") {
		return invalid("Un lavoro in coda deve conservare la risposta: usare il livello project o longterm.")
	}
	return nil
}

// queued prepara ciò che la coda conserva. Il motore si fissa ora: consenso e
// corsia valgono per quello mostrato.
func queued(tokenID, parent string, req orchestrator.Request, plan orchestrator.Plan, reason string) (json.RawMessage, error) {
	automatic := req.Engine == "" || req.AutoSelected
	req.Engine = plan.Engine.ID
	return json.Marshal(jobRequest{Automatic: automatic, TokenID: tokenID, Parent: parent, Request: req, Reason: reason, Interface: req.Interface, Actor: req.Actor, Visible: req.Visible})
}

func (s *Server) start(p principal, parent string, req orchestrator.Request, background bool) (startReply, error) {
	if background {
		if err := keeps(req); err != nil {
			return nil, err
		}
	}
	plan, err := s.admit(p, parent, &req, orchestrator.Carry{})
	if err != nil {
		return nil, err
	}
	if !background {
		id := s.launch(p, func(ctx context.Context, emit orchestrator.Emit) error {
			_, err := s.execute(ctx, parent, req, emit)
			return err
		})
		return startReply{"run_id": id}, nil
	}
	if s.queue == nil {
		return nil, errQueue
	}
	raw, err := queued(p.token.ID, parent, req, plan, plan.Reason)
	if err != nil {
		return nil, err
	}
	lane := "cloud"
	if plan.Engine.Local {
		lane = "local"
	}
	title := []rune(strings.Join(strings.Fields(plan.Request.Prompt), " "))
	job, err := s.Store.AddJob(store.Job{Project: plan.Project.ID, Request: raw, Lane: lane, Title: string(title[:min(len(title), 80)]), Engine: plan.Engine.ID})
	if err != nil {
		return nil, err
	}
	s.queue.Wake()
	return startReply{"job_id": job.ID}, nil
}

// launch avvia una corsa in primo piano e risponde con il suo identificativo.
func (s *Server) launch(p principal, run func(context.Context, orchestrator.Emit) error) string {
	id := randomID("run_")
	s.hub.StartFor(id, p.token.ID, func(ctx context.Context, emit func(string, any)) {
		var exchanges []string
		if err := run(orchestrator.WithRun(ctx, id), func(e orchestrator.Event) {
			if env, ok := e.Value.(envelope.Envelope); ok && oneOf(env.Context.MemoryLevel, "project", "longterm") {
				exchanges = append(exchanges, env.Identity.ExchangeID)
			}
			if e.Type == "RUN_FINISHED" {
				s.hub.committed(id, exchanges)
			}
			translate(id, e, emit)
		}); err != nil {
			d := describe(err)
			body := d.body()
			body["type"] = "RUN_ERROR"
			emit("RUN_ERROR", body)
		}
	})
	return id
}

var errQueue = refuse(http.StatusServiceUnavailable, "unavailable", "La coda dei lavori non è attiva.")

func (s *Server) execute(ctx context.Context, parent string, req orchestrator.Request, emit orchestrator.Emit) (orchestrator.Result, error) {
	if parent != "" {
		return s.runner.Rerun(ctx, parent, req, emit)
	}
	return s.runner.Run(ctx, req, emit)
}

// Exec esegue un lavoro della coda e restituisce lo scambio conservato.
func (s *Server) Exec(ctx context.Context, job store.Job) (string, error) {
	var j jobRequest
	if err := json.Unmarshal(job.Request, &j); err != nil {
		return "", orchestrator.ErrInput
	}
	req := j.Request
	req.AutoSelected = j.Automatic
	req.Interface, req.Actor, req.Reason, req.Auto, req.Job, req.Queued, req.Visible = j.Interface, j.Actor, j.Reason, true, job.ID, job.Waited, j.Visible
	// I lavori del proprietario e quelli precedenti non hanno un ID.
	if j.TokenID != "" {
		token, err := s.Store.CheckTokenID(j.TokenID)
		if err != nil {
			return "", err
		}
		consent := req.AllowCloud || req.CloudEngine != ""
		if !token.Can("run") || !token.Sees(job.Project) || !token.Sees(req.Project) || consent && !token.Can("cloud") {
			return "", errScope
		}
		// Un allargamento successivo non deve aggiungere nuove origini.
		if len(req.Visible) == 0 {
			req.Visible = token.Projects
		} else if !(principal{token: token}).seesAll(req.Visible) {
			return "", errScope
		}
	}
	result, err := s.execute(ctx, j.Parent, req, nil)
	if err != nil {
		return "", err
	}
	last := result.Envelopes[len(result.Envelopes)-1]
	if level := last.Context.MemoryLevel; level == "step" || level == "operation" {
		return "", nil // non resta in memoria: non c'è nulla da aprire
	}
	return last.Identity.ExchangeID, nil
}

// translate porta gli eventi dell'orchestratore nella forma AG-UI. L'errore
// finale lo scrive chi avvia la corsa, che conosce il tipo e non solo il testo.
func translate(run string, e orchestrator.Event, emit func(string, any)) {
	v := map[string]any{"type": e.Type}
	switch e.Type {
	case "RUN_STARTED":
		v["runId"], v["threadId"], v["transactionId"] = run, run, e.Value
	case "RUN_FINISHED":
		v["runId"], v["threadId"], v["revision"] = run, run, e.Value
	case "STEP_STARTED", "STEP_FINISHED":
		v["stepName"] = e.Step
	case "TEXT_MESSAGE_START":
		v["messageId"], v["role"] = e.MessageID, "assistant"
	case "TEXT_MESSAGE_CONTENT":
		if e.Delta == "" {
			return
		}
		v["messageId"], v["delta"] = e.MessageID, e.Delta
	case "TEXT_MESSAGE_END":
		v["messageId"] = e.MessageID
	case "CUSTOM":
		v["name"], v["value"] = e.Name, e.Value
		if route, ok := e.Value.(map[string]string); ok && e.Name == "routing" {
			v["value"] = map[string]string{"engine": route["engine"], "reason": route["routing_reason"]}
		}
	default:
		return
	}
	emit(e.Type, v)
}

const pingEvery = 15 * time.Second

// feed scrive un flusso SSE. Le intestazioni partono con il primo dato, così
// un errore precedente può ancora avere il suo codice di stato.
type feed struct {
	mu   sync.Mutex
	w    http.ResponseWriter
	open bool
	stop chan struct{}
	done sync.WaitGroup
}

// newFeed avvia i ping; first è l'attesa prima di aprire comunque il flusso.
func newFeed(w http.ResponseWriter, first time.Duration) *feed {
	f := &feed{w: w, stop: make(chan struct{})}
	f.done.Go(func() {
		t := time.NewTimer(first)
		defer t.Stop()
		for {
			select {
			case <-f.stop:
				return
			case <-t.C:
				f.send(": ping\n\n")
				t.Reset(pingEvery)
			}
		}
	})
	return f
}
func (f *feed) send(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		f.open = true
		h := f.w.Header()
		h.Set("Content-Type", "text/event-stream; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		f.w.WriteHeader(http.StatusOK)
	}
	if _, err := f.w.Write([]byte(text)); err != nil {
		return err
	}
	return http.NewResponseController(f.w).Flush()
}

// close ferma i ping e dice se il flusso è stato aperto.
func (f *feed) close() bool {
	close(f.stop)
	f.done.Wait()
	return f.open
}

// visibleRun mostra a un token limitato solo le sue corse: quelle di altri
// possono usare dati di progetti che non vede.
func (s *Server) visibleRun(r *http.Request, p principal) (string, error) {
	id := r.PathValue("id")
	owner, ok := s.hub.Owner(id)
	if !ok || p.limited() && owner != p.token.ID {
		return "", refuse(http.StatusNotFound, "not_found", "Corsa non trovata o già scaduta.")
	}
	return id, nil
}

func (s *Server) events(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := s.visibleRun(r, p)
	if err != nil {
		return err
	}
	if ok, err := s.hub.retained(id, s.Store.HasExchanges); err != nil {
		return err
	} else if !ok {
		return errNotFound
	}
	if r.Method == http.MethodHead {
		return nil
	}
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	f := newFeed(w, 250*time.Millisecond)
	err = s.hub.Follow(r.Context(), id, after, func(e Record) error {
		return f.send(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", e.ID, e.Type, e.Data))
	})
	opened := f.close()
	if errors.Is(err, ErrRun) {
		return errNotFound // tolta dall'Hub proprio adesso
	}
	if !opened && err == nil {
		// La corsa è finita e il cliente ha già tutto: 204 ferma EventSource.
		w.WriteHeader(http.StatusNoContent)
	}
	return nil
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := s.visibleRun(r, p)
	if err != nil {
		return err
	}
	if err = s.hub.Cancel(id); err != nil {
		return errNotFound
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) jobs(w http.ResponseWriter, r *http.Request, p principal) error {
	limit, err := number(r, "limit", 100, 500)
	if err != nil {
		return err
	}
	list, err := s.Store.JobsFor(p.projects(), limit)
	if err != nil {
		return err
	}
	return items(w, list)
}

// visibleJob controlla anche che lo stato permetta l'azione.
func (s *Server) visibleJob(r *http.Request, p principal, refusal string, states ...string) (string, error) {
	id, err := pathID(r, "jb")
	if err != nil {
		return "", err
	}
	j, err := s.Store.JobFor(p.projects(), id)
	if err != nil {
		return "", err
	}
	if s.queue == nil {
		return "", errQueue
	}
	if !oneOf(j.Status, states...) {
		return "", refuse(http.StatusConflict, "conflict", refusal)
	}
	return id, nil
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := s.visibleJob(r, p, "Il lavoro è già concluso.", "queued", "running")
	if err != nil {
		return err
	}
	j, err := s.queue.Cancel(id)
	if err != nil {
		return err
	}
	return showJob(w, j)
}

func (s *Server) retryJob(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := s.visibleJob(r, p, "Si riprovano solo i lavori falliti o annullati.", "failed", "cancelled")
	if err != nil {
		return err
	}
	var body struct {
		CloudEngine string `json:"cloud_engine"`
	}
	if r.ContentLength != 0 {
		if err = decode(w, r, true, &body); err != nil {
			return err
		}
	}
	j, err := s.retry(p, id, body.CloudEngine)
	if err != nil {
		return err
	}
	s.queue.Wake()
	return showJob(w, j)
}

// retry vale come una richiesta nuova di chi preme: stessi controlli su
// genitore, dati e progetto, nessun consenso ereditato e la sua identità.
func (s *Server) retry(p principal, id, cloudEngine string) (store.Job, error) {
	old, err := s.Store.JobFor(p.projects(), id)
	if err != nil {
		return store.Job{}, err
	}
	if !oneOf(old.Status, store.JobFailed, store.JobCancelled) {
		return store.Job{}, store.ErrJobRetry
	}
	var j jobRequest
	if err = json.Unmarshal(old.Request, &j); err != nil {
		return store.Job{}, orchestrator.ErrInput
	}
	req := j.Request
	req.AutoSelected = j.Automatic
	req.AllowCloud, req.CloudEngine, req.Auto = false, cloudEngine, true
	if err = keeps(req); err != nil {
		return store.Job{}, err
	}
	plan, err := s.admit(p, j.Parent, &req, orchestrator.Carry{})
	if err != nil {
		return store.Job{}, err
	}
	raw, err := queued(p.token.ID, j.Parent, req, plan, j.Reason)
	if err != nil {
		return store.Job{}, err
	}
	return s.Store.RetryJobWith(id, raw)
}

// Retry fa lo stesso dalla riga di comando, con i permessi del proprietario.
// confirm riceve il motore cloud da autorizzare.
func Retry(o Options, id string, confirm func(engine string) bool) (store.Job, error) {
	s, p := New(context.Background(), o), principal{main: true, via: "cli"}
	j, err := s.retry(p, id, "")
	var x *problem
	if !errors.As(err, &x) || x.code != consentCode || x.engine == "" {
		return j, err
	}
	if !confirm(x.engine) {
		return j, policy.ErrConsent
	}
	return s.retry(p, id, x.engine)
}

func showJob(w http.ResponseWriter, j store.Job) error {
	j.Request = nil
	writeJSON(w, http.StatusOK, j)
	return nil
}
