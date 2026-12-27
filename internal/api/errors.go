package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"harness/internal/adapter"
	"harness/internal/orchestrator"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/store"
)

// problem è un errore già pronto per il cliente.
type problem struct {
	status          int
	code, message   string
	engine, resetAt string
	ids             []string // solo per l'elenco completo di uno scarto
}

func (p *problem) Error() string { return p.message }

// Recorded omette il messaggio, che può citare i dati.
func (p *problem) Recorded() string { return p.code + " — richiesta rifiutata" }

func refuse(status int, code, message string) error {
	return &problem{status: status, code: code, message: message}
}

var (
	errNotFound = refuse(http.StatusNotFound, "not_found", "Dato non trovato.")
	errScope    = refuse(http.StatusForbidden, "forbidden", "Questo token non consente l'operazione.")
)

const consentCode = "cloud_consent_required"

func invalid(message string) error {
	return refuse(http.StatusBadRequest, "invalid_request", message)
}

// describe traduce un errore interno e aggiunge il dettaglio di motore o skill, che
// resta nella risposta: ciò che si conserva passa da Reason.
func describe(err error) *problem {
	p := known(err)
	var wait *store.EngineWait
	if errors.As(err, &wait) {
		p.resetAt = wait.ResetAt.UTC().Format(time.RFC3339Nano)
		p.engine = wait.Engine
		p.message += " Ritorno previsto per " + wait.Engine + " alle " + wait.When() + "."
		return p
	}
	if _, detail, ok := strings.Cut(err.Error(), " — "); ok && (errors.As(err, new(adapter.Error)) || errors.Is(err, orchestrator.ErrSkill) || errors.Is(err, orchestrator.ErrSkillChanged) || errors.Is(err, registry.ErrAttachment)) {
		p.message += " " + strings.TrimRight(detail, ". ") + "."
	}
	return p
}

// known usa solo testi scritti qui. Ciò che non riconosce finisce nel log e il
// cliente riceve un testo generico: potrebbe contenere percorsi o dati.
func known(err error) *problem {
	var p *problem
	if errors.As(err, &p) {
		return p
	}
	var double *store.DuplicateError
	if errors.As(err, &double) {
		return &problem{status: http.StatusConflict, code: "duplicate", ids: []string{double.ID}, message: "Testo già presente: " + double.ID + "."}
	}
	if errors.Is(err, store.ErrMemory) {
		// Il dettaglio è scritto in store e non cita dati.
		return &problem{status: http.StatusBadRequest, code: "invalid_request", message: strings.TrimPrefix(err.Error(), store.ErrMemory.Error()+": ")}
	}
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return &problem{status: http.StatusRequestEntityTooLarge, code: "too_large", message: "Contenuto troppo grande."}
	}
	for _, x := range []struct {
		err     error
		status  int
		code    string
		message string
	}{
		{store.ErrToken, 401, "unauthorized", "Il token del lavoro è scaduto o revocato."},
		{store.ErrNotFound, 404, "not_found", "Dato non trovato."},
		{orchestrator.ErrInput, 400, "invalid_request", "Richiesta non valida o troppo grande."},
		{registry.ErrAttachment, 400, "unsupported_attachment", "Allegato non accettato."},
		{orchestrator.ErrSkill, 400, "invalid_skill", "Skill non utilizzabile."},
		{orchestrator.ErrSkillChanged, 409, "skill_changed", "Una skill dello scambio è cambiata o non c'è più: indicare di nuovo le skill da usare."},
		{orchestrator.ErrFallbackConsent, 409, consentCode, "Il motore scelto non è disponibile e il consenso non vale per il ripiego su un altro motore cloud."},
		{policy.ErrConsent, 409, consentCode, "Serve il consenso per usare il cloud."},
		{policy.ErrDenied, 403, "cloud_denied", "Il progetto non consente l'uso del cloud."},
		{policy.ErrPrivate, 403, "private_data", "Un file privato non può essere inviato al cloud."},
		{policy.ErrDisabled, 409, "engine_disabled", "Il motore è disattivato in config.json."},
		{policy.ErrArchived, 409, "project_archived", "Il progetto è archiviato."},
		{policy.ErrFallback, 403, "fallback_denied", "Il ripiego su un motore cloud è vietato."},
		{store.ErrLimit, 429, "limit_reached", "Tetto di utilizzo del motore raggiunto."},
		{store.ErrOverLimit, 413, "over_limit", "La richiesta supera da sola il tetto del motore: accorciala, oppure alza il tetto o abbassa output_tokens in config.json."},
		{store.ErrCorrupt, 500, "corrupt", "L'archivio è danneggiato: manca un contenuto o non è integro. Vedi docs/PROBLEMI.md."},
		{store.ErrMaintenance, 409, "maintenance", "Un backup o un'eliminazione è già in corso: riprova tra poco."},
		{store.ErrConflict, 409, "conflict", "Il file è stato modificato nel frattempo."},
		{store.ErrPath, 400, "invalid_request", "Cartella o nome del file non validi."},
		{store.ErrNotText, 400, "not_text", "Si confrontano solo testi fino a 1 MiB."},
		{store.ErrCategory, 400, "invalid_request", "Categoria inesistente o di un altro progetto."},
		{store.ErrDecided, 409, "conflict", "La proposta è già stata decisa."},
		{store.ErrSource, 409, "source_missing", "Una fonte della proposta è stata scartata."},
		{store.ErrJobEnded, 409, "conflict", "Il lavoro è già concluso."},
		{store.ErrJobRetry, 409, "conflict", "Si riprovano solo i lavori falliti o annullati."},
		{store.ErrReferenced, 409, "referenced", "Il dato serve a un dato conservato."},
		{adapter.Quota, 429, "quota_exhausted", "Quota del motore esaurita."},
		{adapter.Auth, 502, "auth_required", "Accesso al motore scaduto: accedi di nuovo dalla sua riga di comando."},
		{adapter.Timeout, 504, "timeout", "Il motore non ha risposto in tempo."},
		{adapter.Unavailable, 503, "unavailable", "Il motore non è disponibile."},
		{adapter.Cancelled, 499, "cancelled", "Richiesta annullata."},
		{adapter.Truncated, 502, "output_truncated", "Il motore ha interrotto la risposta prima della fine."},
		{adapter.Failure, 502, "engine_error", "Il motore ha restituito un errore."},
	} {
		if errors.Is(err, x.err) {
			return &problem{status: x.status, code: x.code, message: x.message}
		}
	}
	slog.Error("errore interno", "component", "server", store.Logged(err))
	return &problem{status: http.StatusInternalServerError, code: "internal", message: "Errore interno."}
}

// Retryable dice se un lavoro può riuscire ripetendolo: mai per policy o quota.
func Retryable(err error) bool {
	return errors.Is(err, adapter.Timeout) || errors.Is(err, adapter.Unavailable)
}

// Reason è il motivo leggibile da conservare con un lavoro, senza il dettaglio
// del motore, che può citare la richiesta.
func Reason(err error) string { return known(err).message }

func writeJSON(w http.ResponseWriter, status int, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		slog.Error("risposta non scritta", "component", "server", store.Logged(err))
		status, raw = http.StatusInternalServerError, []byte(`{"error":{"code":"internal","message":"Errore interno."}}`)
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(raw)
}

func (p *problem) body() map[string]any {
	body := map[string]any{"code": p.code, "message": p.message}
	if p.engine != "" {
		body["engine"] = p.engine
	}
	if p.ids != nil {
		body["ids"] = p.ids
	}
	if p.resetAt != "" {
		body["reset_at"] = p.resetAt
	}
	return body
}
func writeError(w http.ResponseWriter, err error) {
	p := describe(err)
	writeJSON(w, p.status, map[string]any{"error": p.body()})
}
