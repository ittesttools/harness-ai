package api

import (
	"errors"
	"net/http"
	"strings"

	"harness/internal/store"
)

// Le catene salvate contengono istruzioni di chi amministra l'archivio: un token
// limitato ad alcuni progetti non le vede, e solo admin le cambia.
func (s *Server) chains(w http.ResponseWriter, _ *http.Request, p principal) error {
	if p.limited() {
		return items(w, []store.Chain{})
	}
	list, err := s.Store.Chains()
	if err != nil {
		return err
	}
	return items(w, list)
}

func (s *Server) saveChain(w http.ResponseWriter, r *http.Request, p principal) error {
	if p.limited() {
		return errScope
	}
	var body struct {
		Steps []store.ChainStep `json:"steps"`
	}
	if err := decode(w, r, true, &body); err != nil {
		return err
	}
	for i := range body.Steps {
		if err := s.known(&body.Steps[i].Engine); err != nil {
			return err
		}
	}
	c, err := s.Store.SaveChain(store.Chain{Name: r.PathValue("name"), Steps: body.Steps})
	var fault *store.Fault
	if errors.As(err, &fault) {
		return invalid(strings.ToUpper(fault.Text[:1]) + fault.Text[1:] + ".")
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, c)
	return nil
}

func (s *Server) deleteChain(w http.ResponseWriter, r *http.Request, p principal) error {
	if p.limited() {
		return errScope
	}
	if err := s.Store.DeleteChain(r.PathValue("name")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
