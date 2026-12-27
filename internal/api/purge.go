package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"harness/internal/store"
)

const (
	purgeDays    = 30 // attesa predefinita dopo lo scarto
	maxPurgeDays = 3650
)

type purgeView struct {
	store.Purge
	Days int `json:"days"`
	// Warning dice che i dati sono eliminati ma lo spazio non è ancora libero.
	Warning string `json:"warning,omitempty"`
}

// L'eliminazione non guarda i confini dei progetti: la fa solo chi li vede tutti.
func purgeSince(p principal, days int) (time.Time, error) {
	if p.limited() {
		return time.Time{}, errScope
	}
	if days < 0 || days > maxPurgeDays {
		return time.Time{}, invalid("I giorni vanno da 0 a 3650.")
	}
	return time.Now().AddDate(0, 0, -days), nil
}

func (s *Server) purgeable(w http.ResponseWriter, r *http.Request, p principal) error {
	days := purgeDays
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return invalid("I giorni vanno da 0 a 3650.")
		}
		days = n
	}
	before, err := purgeSince(p, days)
	if err != nil {
		return err
	}
	found, err := s.Store.Purgeable(before)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, purgeView{Purge: found, Days: days})
	return nil
}

func (s *Server) purge(w http.ResponseWriter, r *http.Request, p principal) error {
	var body struct {
		Days *int
		IDs  []string
	}
	if err := decode(w, r, true, &body); err != nil {
		return err
	}
	if body.Days == nil || len(body.IDs) == 0 {
		return invalid("Servono i giorni e l'elenco mostrato dall'anteprima.")
	}
	before, err := purgeSince(p, *body.Days)
	if err != nil {
		return err
	}
	done, err := s.Store.Purge(before, body.IDs)
	if errors.Is(err, store.ErrChanged) {
		return refuse(http.StatusConflict, "changed", "L'elenco è cambiato: ricaricalo e riprova.")
	}
	view := purgeView{Purge: done, Days: *body.Days}
	if errors.Is(err, store.ErrReclaim) {
		slog.Warn("spazio non recuperato dopo un'eliminazione", "component", "server", store.Logged(err))
		view.Warning, err = "Eliminati. Lo spazio su disco si libera al prossimo avvio del server.", nil
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, view)
	return nil
}
