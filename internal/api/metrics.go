package api

import (
	"net/http"
	"time"

	"harness/internal/journal"
	"harness/internal/registry"
)

func (s *Server) metrics(w http.ResponseWriter, r *http.Request, p principal) error {
	days, err := number(r, "days", 30, 366)
	if err != nil {
		return err
	}
	report, err := registry.Metrics(s.Store, s.Catalog, p.projects(), days)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, report)
	return nil
}

// log legge il registro dalla riga più recente. Per la pagina dopo si passa in
// before l'ora dell'ultima riga ricevuta.
func (s *Server) log(w http.ResponseWriter, r *http.Request, p principal) error {
	// Il registro riguarda tutti i progetti.
	if p.limited() {
		return errScope
	}
	limit, err := number(r, "limit", 100, 1000)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	if level := q.Get("level"); level != "" && !oneOf(level, journal.Levels...) {
		return invalid("Parametro level non valido.")
	}
	var before time.Time
	if raw := q.Get("before"); raw != "" {
		if before, err = time.Parse(time.RFC3339Nano, raw); err != nil {
			return invalid("Parametro before non valido.")
		}
	}
	list, err := journal.Read(s.Store.Dir(), q.Get("level"), limit, before)
	if err != nil {
		return err
	}
	return items(w, list)
}
