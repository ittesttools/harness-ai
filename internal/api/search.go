package api

import (
	"errors"
	"net/http"
	"strings"

	"harness/internal/semantic"
	"harness/internal/store"
)

var errSemantic = refuse(http.StatusServiceUnavailable, "semantic_unavailable", "Ricerca per significato non disponibile.")

func (s *Server) searchArchive(r *http.Request, f store.Filter, limit int) (store.SearchResult, error) {
	f.Mode = r.URL.Query().Get("mode")
	switch f.Mode {
	case "", "words":
	case "meaning", "auto":
		if f.Cursor != "" {
			return store.SearchResult{}, invalid("Il cursore vale solo per la ricerca a parole.")
		}
		if f.Mode == "meaning" && strings.TrimSpace(f.Query) == "" {
			return store.SearchResult{}, invalid("Indicare il testo da cercare.")
		}
		f.Limit = min(50, limit)
	default:
		return store.SearchResult{}, invalid("Modalità di ricerca non valida.")
	}
	result, err := s.Store.SearchContext(r.Context(), f)
	if errors.Is(err, store.ErrSearchCursor) {
		return result, invalid("Il cursore vale solo per la ricerca a parole.")
	}
	if errors.Is(err, semantic.Disabled) || errors.Is(err, semantic.Unavailable) {
		return result, errSemantic
	}
	if err != nil {
		return result, err
	}
	if len(result.Items) > limit {
		result.Items = result.Items[:limit]
		if result.Mode == "words" {
			result.Next = result.Items[limit-1].Envelope.Identity.ExchangeID
		}
	}
	for i := range result.Items {
		result.Items[i] = current(result.Items[i])
	}
	return result, nil
}
