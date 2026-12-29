package api

import (
	"net/http"
	"strconv"
	"strings"

	"harness/internal/envelope"
	"harness/internal/store"
	"harness/internal/txn"
)

func (s *Server) memoryGraph(w http.ResponseWriter, r *http.Request, p principal) error {
	q := r.URL.Query()
	project, level := q.Get("project"), q.Get("level")
	switch level {
	case "project":
		var err error
		if project, err = p.project(project); err != nil {
			return err
		}
		if _, err = s.Store.Project(project); err != nil {
			return err
		}
	case "longterm":
		if project != "" {
			return invalid("Il grafo globale comprende i progetti visibili.")
		}
	default:
		return invalid("Livello del grafo non valido.")
	}
	const limit = 18
	offset := 0
	if raw := q.Get("offset"); raw != "" {
		var err error
		if offset, err = strconv.Atoi(raw); err != nil || offset < 0 || offset > 1_000_000 {
			return invalid("Pagina del grafo non valida.")
		}
	}
	g, err := s.Store.MemoryMap(r.Context(), p.projects(), project, level, limit, offset)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, g)
	return nil
}

var errAgent = refuse(http.StatusForbidden, "forbidden", "Un agente può proporre un ricordo, ma la scelta spetta all'utente.")

// chooses vale per ciò che decide l'utente: un token agent non basta, con
// qualunque ambito e anche attraverso una sessione.
func (p principal) chooses() error {
	if !p.main && p.token.Interface == "agent" {
		return errAgent
	}
	return nil
}

func (s *Server) categories(w http.ResponseWriter, _ *http.Request, p principal) error {
	list, err := s.Store.Categories(p.projects())
	if err != nil {
		return err
	}
	return items(w, list)
}

// categoryScope: una categoria per tutti la cambia solo chi vede tutto.
func categoryScope(p principal, project string) error {
	if project == "" && p.limited() {
		return errScope
	}
	if project != "" && !p.sees(project) {
		return errNotFound
	}
	return nil
}

func (s *Server) saveCategory(w http.ResponseWriter, r *http.Request, p principal) error {
	var body struct{ Name, Project, Description string }
	if err := decode(w, r, true, &body); err != nil {
		return err
	}
	if err := categoryScope(p, body.Project); err != nil {
		return err
	}
	c, err := s.Store.SaveCategory(store.Category{Name: body.Name, Project: body.Project, Description: body.Description})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, c)
	return nil
}

func (s *Server) deleteCategory(w http.ResponseWriter, r *http.Request, p principal) error {
	if err := p.chooses(); err != nil {
		return err
	}
	project := r.URL.Query().Get("project")
	if err := categoryScope(p, project); err != nil {
		return err
	}
	if err := s.Store.RemoveCategory(r.PathValue("name"), project); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) classify(w http.ResponseWriter, r *http.Request, p principal) error {
	if err := p.chooses(); err != nil {
		return err
	}
	x, err := s.visibleExchange(r, p)
	if err != nil {
		return err
	}
	var body store.Choice
	if err = decode(w, r, true, &body); err != nil {
		return err
	}
	id := x.Envelope.Identity.ExchangeID
	if err = s.Store.Classify(id, body); err != nil {
		return err
	}
	if x, err = s.Store.Exchange(id); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, current(x))
	return nil
}

func (s *Server) proposals(w http.ResponseWriter, _ *http.Request, p principal) error {
	list, err := s.Store.Proposals(p.projects())
	if err != nil {
		return err
	}
	return items(w, list)
}

func (s *Server) propose(w http.ResponseWriter, r *http.Request, p principal) error {
	var body struct {
		Text, Kind, Project, Level string
		Sources                    []string
	}
	if err := decode(w, r, true, &body); err != nil {
		return err
	}
	id, err := p.project(body.Project)
	if err != nil {
		return err
	}
	if _, err = s.Store.Project(id); err != nil {
		return err
	}
	x := store.Proposal{Project: id, Text: body.Text, Kind: body.Kind, Level: body.Level, Actor: p.actor(), Interface: p.face()}
	seen := map[string]bool{}
	for _, id := range body.Sources {
		if seen[id] {
			continue
		}
		seen[id] = true
		source := store.Source{ID: id}
		switch {
		case envelope.ValidID(id, "ex"):
			_, err = s.exchangeFor(id, p)
		case envelope.ValidID(id, "fl"):
			var f store.File
			f, err = s.visibleFile(id, 0, p)
			source.Version = f.Version
		default:
			return invalid("Le fonti sono ID di scambi o file.")
		}
		if err != nil {
			return err
		}
		x.Sources = append(x.Sources, source)
	}
	if x, err = s.Store.Propose(r.Context(), x, p.projects()); err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, x)
	return nil
}

// decision legge la proposta solo se chi chiede può decidere e la vede.
func (s *Server) decision(r *http.Request, p principal) (store.Proposal, error) {
	if err := p.chooses(); err != nil {
		return store.Proposal{}, err
	}
	id, err := pathID(r, "mp")
	if err != nil {
		return store.Proposal{}, err
	}
	return s.Store.Proposal(id, p.projects())
}

func (s *Server) acceptProposal(w http.ResponseWriter, r *http.Request, p principal) error {
	x, err := s.decision(r, p)
	if err != nil {
		return err
	}
	var body struct{ Replaces, Level string }
	if err = decode(w, r, true, &body); err != nil {
		return err
	}
	if body.Replaces = strings.TrimSpace(body.Replaces); body.Replaces != "" {
		if _, err = s.exchangeFor(body.Replaces, p); err != nil {
			return err
		}
	}
	id, err := txn.Approve(r.Context(), s.Store, store.Approval{Proposal: x, Replaces: body.Replaces, By: p.actor(), Projects: p.projects()}, body.Level)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": x.ID, "status": "accepted", "exchange_id": id})
	return nil
}

func (s *Server) rejectProposal(w http.ResponseWriter, r *http.Request, p principal) error {
	x, err := s.decision(r, p)
	if err != nil {
		return err
	}
	if err = s.Store.RejectProposal(x.ID, p.actor()); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": x.ID, "status": "rejected"})
	return nil
}
