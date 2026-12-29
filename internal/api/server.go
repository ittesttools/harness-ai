package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"harness/internal/backup"
	"harness/internal/envelope"
	"harness/internal/orchestrator"
	"harness/internal/registry"
	"harness/internal/store"
	"harness/web"
)

const (
	maxJSON     = 9 << 20
	maxUpload   = 64 << 20
	maxSessions = 50
	maxCodes    = 64
	codeLife    = 60 * time.Second
	sessionIdle = 12 * time.Hour // senza uso
)

// Backups è il servizio di backup visto dalle rotte.
type Backups interface {
	Create(context.Context, *store.Store) (backup.Item, error)
	List(context.Context) ([]backup.Item, error)
	Verify(context.Context, string) error
}

// Queue è la coda in esecuzione. Lo stato dei lavori sta in Store.
type Queue interface {
	Wake()
	Cancel(id string) (store.Job, error)
}

// Options raccoglie ciò che serve al server. Backups e Queue possono mancare:
// le loro rotte rispondono 503.
type Options struct {
	Store   *store.Store
	Catalog registry.Catalog
	Routes  []registry.Route
	Token   string // token principale
	Version string
	Backups Backups
}

type Server struct {
	Options
	ctx    context.Context
	hub    *Hub
	runner *orchestrator.Runner
	queue  Queue
	digest [32]byte
	starts startCache
	backup sync.Mutex // un backup o una prova per volta

	mu       sync.Mutex
	sessions map[[32]byte]session // impronta della sessione → token
	codes    map[[32]byte]ticket  // impronta del codice monouso → token
}

// session è l'accesso di una pagina, solo in memoria. Il browser la invia
// nell'intestazione e non da solo: un altro servizio locale non la riceve e
// un'altra pagina non può usarla.
type session struct {
	token   string
	expires time.Time // si sposta a ogni richiesta
}

// ticket apre una sola sessione, entro la scadenza.
type ticket struct {
	token   string
	expires time.Time
}

// New crea il server; ctx è la sua vita e ferma le corse in atto.
func New(ctx context.Context, o Options) *Server {
	return &Server{Options: o, ctx: ctx, hub: NewHub(ctx), digest: sha256.Sum256([]byte(o.Token)), sessions: map[[32]byte]session{}, codes: map[[32]byte]ticket{},
		runner: &orchestrator.Runner{Store: o.Store, Catalog: o.Catalog, Routes: o.Routes, Local: make(chan struct{}, 1)}}
}

// UseQueue collega la coda, che a sua volta ha bisogno di Exec. Va chiamata
// prima di servire richieste.
func (s *Server) UseQueue(q Queue) { s.queue = q }

// Wait attende la fine delle corse in atto.
func (s *Server) Wait() { s.hub.Wait() }

// principal è chi fa la richiesta.
type principal struct {
	token store.Token
	main  bool   // token principale: tutti gli ambiti e tutti i progetti
	via   string // interfaccia già nota: web per una sessione, cli per il comando
}

func (p principal) can(scope string) bool    { return p.main || p.token.Can(scope) }
func (p principal) sees(project string) bool { return p.main || p.token.Sees(project) }
func (p principal) limited() bool            { return !p.main && len(p.token.Projects) > 0 }
func (p principal) projects() []string       { return p.token.Projects }

// project completa la richiesta senza progetto con il primo ammesso.
func (p principal) project(id string) (string, error) {
	if id == "" {
		id = store.DefaultProject
		if p.limited() {
			id = p.token.Projects[0]
		}
	}
	if !p.sees(id) {
		return "", errNotFound
	}
	return id, nil
}

// seesAll vale per un dato con le sue origini: ne basta una nascosta per negarlo.
func (p principal) seesAll(origins []string) bool {
	return !slices.ContainsFunc(origins, func(id string) bool { return !p.sees(id) })
}

// face è l'interfaccia scritta nella busta: la decide l'accesso, mai il cliente.
func (p principal) face() string {
	switch {
	case p.via != "":
		return p.via
	case p.main:
		return "agent"
	}
	return p.token.Interface
}
func (p principal) actor() string {
	if p.main {
		return "utente"
	}
	return p.token.Name
}

var errToken = refuse(http.StatusUnauthorized, "unauthorized", "Accesso richiesto: token assente o non valido.")

func (s *Server) check(value string) (principal, error) {
	got := sha256.Sum256([]byte(value))
	if s.Token != "" && subtle.ConstantTimeCompare(got[:], s.digest[:]) == 1 {
		return principal{main: true}, nil
	}
	t, err := s.Store.CheckToken(value)
	if errors.Is(err, store.ErrToken) {
		return principal{}, errToken
	}
	return principal{token: t}, err
}

// identify ricontrolla il token a ogni richiesta, anche per le sessioni: una
// revoca vale subito.
func (s *Server) identify(r *http.Request) (principal, error) {
	value := bearer(r)
	if value == "" {
		return principal{}, errToken
	}
	key, now := sha256.Sum256([]byte(value)), time.Now()
	s.mu.Lock()
	x, ok := s.sessions[key]
	if ok && now.Before(x.expires) {
		x.expires = now.Add(sessionIdle)
		s.sessions[key] = x
	} else if ok {
		delete(s.sessions, key)
		x.token = "" // scaduta: nessun token vale
	}
	s.mu.Unlock()
	if !ok {
		return s.check(value)
	}
	p, err := s.check(x.token)
	if err == errToken {
		s.forget(key)
	}
	p.via = "web"
	return p, err
}

func (s *Server) forget(key [32]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, key)
}

// sessionCode dà a chi ha il token un codice monouso da passare al browser: il
// token non compare così in indirizzi, cronologia o argomenti dei processi.
func (s *Server) sessionCode(w http.ResponseWriter, r *http.Request, p principal) error {
	if p.via != "" {
		return errToken // una sessione non ne apre altre
	}
	token := bearer(r)
	value := randomID("hrc_")
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, c := range s.codes {
		if !now.Before(c.expires) {
			delete(s.codes, key)
		}
	}
	if len(s.codes) >= maxCodes {
		return refuse(http.StatusTooManyRequests, "too_many_codes", "Troppi codici in attesa: riprovare tra un minuto.")
	}
	s.codes[sha256.Sum256([]byte(value))] = ticket{token, now.Add(codeLife)}
	writeJSON(w, http.StatusCreated, map[string]any{"code": value, "expires_in": int(codeLife.Seconds())})
	return nil
}

// redeem consuma un codice monouso; ogni altro valore resta com'è.
func (s *Server) redeem(value string) string {
	key := sha256.Sum256([]byte(value))
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.codes[key]
	if !ok {
		return value
	}
	delete(s.codes, key)
	if !time.Now().Before(c.expires) {
		return ""
	}
	return c.token
}

// openSession scambia un token o un codice monouso con una sessione, un valore
// casuale da inviare come Bearer. È l'unica rotta che accetta i codici.
func (s *Server) openSession(w http.ResponseWriter, r *http.Request) {
	value := s.redeem(bearer(r))
	p, err := s.check(value)
	if err != nil {
		writeError(w, err)
		return
	}
	id, now := randomID("hrs_"), time.Now()
	x := session{value, now.Add(sessionIdle)}
	s.mu.Lock()
	maps.DeleteFunc(s.sessions, func(_ [32]byte, x session) bool { return !now.Before(x.expires) })
	// Oltre il massimo esce quella ferma da più tempo.
	for len(s.sessions) >= maxSessions {
		var oldest [32]byte
		var at time.Time
		for key, x := range s.sessions {
			if at.IsZero() || x.expires.Before(at) {
				oldest, at = key, x.expires
			}
		}
		delete(s.sessions, oldest)
	}
	s.sessions[sha256.Sum256([]byte(id))] = x
	s.mu.Unlock()
	// La pagina conserva la bozza solo se rientra lo stesso titolare.
	holder := p.token.ID
	if p.main {
		holder = "principale"
	}
	writeJSON(w, http.StatusOK, map[string]string{"session": id, "holder": holder, "expires_at": x.expires.UTC().Format(time.RFC3339)})
}

// closeSession chiude la sessione che fa la richiesta. Un token si revoca altrove.
func (s *Server) closeSession(w http.ResponseWriter, r *http.Request, p principal) error {
	if p.via == "" {
		return invalid("La richiesta non usa una sessione.")
	}
	s.forget(sha256.Sum256([]byte(bearer(r))))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func randomID(prefix string) string {
	var b [32]byte
	rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

type handler func(w http.ResponseWriter, r *http.Request, p principal) error

// guarded applica autenticazione e ambito prima della rotta.
func (s *Server) guarded(scope string, report func(http.ResponseWriter, error), next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.identify(r)
		if err == nil && scope != "" && !p.can(scope) {
			err = errScope
		}
		if err == nil {
			err = next(w, r, p)
		}
		if err != nil {
			report(w, err)
		}
	}
}

// Handler espone interfaccia, API e API compatibile OpenAI sulla porta indicata.
func (s *Server) Handler(port int) http.Handler {
	mux := http.NewServeMux()
	for _, r := range []struct {
		pattern, scope string
		next           handler
	}{
		{"GET /status", "read", s.status},
		{"GET /engines", "read", s.engines},
		{"POST /engines/{id}/reset", "admin", s.resetEngine},
		{"GET /projects", "read", s.projects},
		{"POST /projects", "admin", s.addProject},
		{"PATCH /projects/{id}", "admin", s.editProject},
		{"POST /runs", "run", s.submit(s.run)},
		{"POST /pipelines", "run", s.submit(s.pipeline)},
		{"GET /runs/{id}/events", "read", s.events},
		{"POST /runs/{id}/cancel", "run", s.cancelRun},
		{"GET /exchanges", "read", s.exchanges},
		{"GET /exchanges/{id}", "read", s.exchange},
		{"POST /exchanges/{id}/rerun", "run", s.submit(s.rerun)},
		{"POST /exchanges/{id}/continue", "run", s.submit(s.continueChat)},
		{"GET /memory/graph", "read", s.memoryGraph},
		{"GET /skills", "read", s.skills},
		{"GET /chains", "read", s.chains},
		{"PUT /chains/{name}", "admin", s.saveChain},
		{"DELETE /chains/{name}", "admin", s.deleteChain},
		{"GET /files", "read", s.files},
		{"POST /files", "run", s.upload},
		{"GET /files/{id}", "read", s.file},
		{"PATCH /files/{id}", "curate", s.editFile},
		{"GET /files/{id}/versions", "read", s.versions},
		{"GET /files/{id}/diff", "read", s.diff},
		{"POST /files/{id}/restore", "curate", s.restoreFile},
		{"GET /files/{id}/content", "read", s.content},
		{"GET /files/{id}/provenance", "read", s.provenance},
		{"GET /categories", "read", s.categories},
		{"POST /categories", "curate", s.saveCategory},
		{"DELETE /categories/{name}", "curate", s.deleteCategory},
		{"POST /exchanges/{id}/classify", "curate", s.classify},
		{"GET /proposals", "read", s.proposals},
		{"POST /proposals", "run", s.propose},
		{"POST /proposals/{id}/accept", "curate", s.acceptProposal},
		{"POST /proposals/{id}/reject", "curate", s.rejectProposal},
		{"POST /promote", "curate", s.promote},
		{"GET /curator/candidates", "read", s.candidates},
		{"POST /curator/discard", "curate", s.discard},
		{"GET /curator/purge", "admin", s.purgeable},
		{"POST /curator/purge", "admin", s.purge},
		{"GET /transactions", "read", s.transactions},
		{"GET /revisions", "read", s.revisions},
		{"POST /revisions/{n}/restore", "curate", s.restore},
		{"GET /jobs", "read", s.jobs},
		{"POST /jobs/{id}/cancel", "run", s.cancelJob},
		{"POST /jobs/{id}/retry", "run", s.retryJob},
		{"GET /usage", "read", s.usage},
		{"GET /metrics", "read", s.metrics},
		{"GET /log", "admin", s.log},
		{"GET /backups", "read", s.backups},
		{"POST /backups", "admin", s.createBackup},
		{"POST /backups/{id}/verify", "admin", s.verifyBackup},
	} {
		method, path, _ := strings.Cut(r.pattern, " ")
		mux.Handle(method+" /api/v1"+path, s.guarded(r.scope, writeError, r.next))
	}
	mux.HandleFunc("POST /api/v1/session", s.openSession)
	mux.Handle("DELETE /api/v1/session", s.guarded("", writeError, s.closeSession))
	mux.Handle("POST /api/v1/session/code", s.guarded("", writeError, s.sessionCode))
	mux.Handle("GET /v1/models", s.guarded("read", writeOpenAI, s.models))
	mux.Handle("POST /v1/chat/completions", s.guarded("run", writeOpenAI, s.chat))
	unknown := func(http.ResponseWriter, *http.Request, principal) error {
		return refuse(http.StatusNotFound, "not_found", "Percorso inesistente.")
	}
	mux.Handle("/api/", s.guarded("", writeError, unknown))
	mux.Handle("/v1/", s.guarded("", writeOpenAI, unknown))
	pages := http.FileServerFS(web.FS)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Le pagine cambiano solo con il binario e non hanno una data.
		w.Header().Set("Cache-Control", "no-cache")
		pages.ServeHTTP(w, r)
	})
	return Guard(port, mux)
}

// decode legge un solo oggetto JSON entro il limite.
func decode(w http.ResponseWriter, r *http.Request, strict bool, value any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON))
	if strict {
		dec.DisallowUnknownFields()
	}
	err := dec.Decode(value)
	if err == nil {
		if err = dec.Decode(new(any)); err == io.EOF {
			return nil
		}
		if err == nil {
			err = errors.New("dati dopo l'oggetto")
		}
	}
	if errors.As(err, new(*http.MaxBytesError)) {
		return err
	}
	return invalid("Corpo JSON non valido: " + strings.TrimPrefix(err.Error(), "json: ") + ".")
}

// number legge un parametro intero tra 1 e top.
func number(r *http.Request, key string, fallback, top int) (int, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > top {
		return 0, invalid("Parametro " + key + " non valido.")
	}
	return n, nil
}

// pathID rifiuta subito gli ID malformati.
func pathID(r *http.Request, prefix string) (string, error) {
	id := r.PathValue("id")
	if !envelope.ValidID(id, prefix) {
		return "", errNotFound
	}
	return id, nil
}

func items(w http.ResponseWriter, list any) error {
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
	return nil
}

// known controlla un motore facoltativo.
func (s *Server) known(id *string) error {
	if id == nil || *id == "" {
		return nil
	}
	if _, ok := s.Catalog[*id]; !ok {
		return invalid("Motore sconosciuto.")
	}
	return nil
}

func oneOf(value string, allowed ...string) bool { return slices.Contains(allowed, value) }
