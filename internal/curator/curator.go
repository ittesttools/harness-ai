// Package curator propone cosa scartare dalla memoria, senza mai scartare da solo:
// un dato si può scartare solo con chi lo usa, e solo se nessuno di loro resta.
package curator

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"harness/internal/store"
)

// Rules sono le soglie, in giorni, per ogni livello di memoria.
type Rules struct {
	OperationDays       int
	ProjectArchivedDays int
	LongtermReviewDays  int
}

// Defaults sono le soglie consigliate: 7, 30, 180 giorni.
func Defaults() Rules {
	return Rules{OperationDays: 7, ProjectArchivedDays: 30, LongtermReviewDays: 180}
}

var (
	ErrNotCandidate = errors.New("dato non tra i candidati")
	ErrNotDeletable = errors.New("dato ancora usato da un dato conservato")
)

// Candidates elenca i dati da scartare, con il motivo e la chiusura:
// Deletable è vero solo se chi lo usa è a sua volta da scartare.
func Candidates(s *store.Store, r Rules, now time.Time) ([]store.Candidate, error) {
	all, err := s.Visible()
	if err != nil {
		return nil, err
	}
	archived, err := archivedProjects(s)
	if err != nil {
		return nil, err
	}
	out := make([]store.Candidate, 0, len(all))
	for _, c := range all {
		if reason, ok := reasonFor(c, r, archived, now); ok {
			c.Reason = reason
			out = append(out, c)
		}
	}
	ids := make([]string, len(out))
	for i := range out {
		ids[i] = out[i].ID
	}
	del := deletable(all, ids)
	for i := range out {
		out[i].Deletable = del[out[i].ID]
	}
	slices.SortStableFunc(out, compare)
	return out, nil
}

// Closure restituisce l'elenco ordinato da scartare insieme agli ID scelti:
// aggiunge solo chi li usa, senza il quale lo scarto fallirebbe. Le origini
// rimaste senza utilizzatori le propone Orphans, a parte.
func Closure(all []store.Candidate, ids []string) ([]string, error) {
	cand := map[string]store.Candidate{}
	for _, c := range all {
		cand[c.ID] = c
	}
	set := map[string]bool{}
	queue := slices.Clone(ids)
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if set[id] {
			continue
		}
		c, ok := cand[id]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrNotCandidate, id)
		}
		if !c.Deletable {
			return nil, fmt.Errorf("%w: %s", ErrNotDeletable, id)
		}
		set[id] = true
		queue = append(queue, c.UsedBy...)
	}
	return slices.Sorted(maps.Keys(set)), nil
}

// Orphans elenca i candidati che, scartati gli ID indicati, non servirebbero
// più a nessuno. Sono solo una proposta: l'utente può tenerli.
func Orphans(all []store.Candidate, ids []string) []string {
	gone := map[string]bool{}
	for _, id := range ids {
		gone[id] = true
	}
	out := []string{}
	for changed := true; changed; {
		changed = false
		for _, c := range all {
			if gone[c.ID] || !c.Deletable || len(c.UsedBy) == 0 ||
				slices.ContainsFunc(c.UsedBy, func(u string) bool { return !gone[u] }) {
				continue
			}
			gone[c.ID], changed = true, true
			out = append(out, c.ID)
		}
	}
	slices.Sort(out)
	return out
}

// deletable applica la chiusura: un dato è eliminabile solo se tutti quelli
// che lo usano sono candidati eliminabili; si ripete finché non cambia nulla.
func deletable(all []store.Candidate, ids []string) map[string]bool {
	cand := map[string]store.Candidate{}
	for _, c := range all {
		cand[c.ID] = c
	}
	del := make(map[string]bool, len(ids))
	for _, id := range ids {
		del[id] = true
	}
	for changed := true; changed; {
		changed = false
		for _, id := range ids {
			if !del[id] {
				continue
			}
			for _, u := range cand[id].UsedBy {
				if !del[u] {
					del[id] = false
					changed = true
					break
				}
			}
		}
	}
	return del
}

// reasonFor dice se il dato è candidato e perché.
func reasonFor(c store.Candidate, r Rules, archived map[string]bool, now time.Time) (string, bool) {
	created, err := time.Parse(time.RFC3339Nano, c.CreatedAt)
	if err != nil {
		// Senza una data certa non si propone nulla.
		return "", false
	}
	age := now.Sub(created)
	switch {
	case c.Level == "step":
		return "Dato di uno step concluso", true
	case c.Level == "operation" && age > days(r.OperationDays):
		return fmt.Sprintf("Livello operazione, scaduto da %d giorni", int(age.Hours()/24)), true
	case c.Level == "project" && archived[c.Project] && age > days(r.ProjectArchivedDays):
		return "Progetto archiviato", true
	case c.Level == "longterm" && age > days(r.LongtermReviewDays):
		return fmt.Sprintf("Da rivedere: conservato da %d giorni", int(age.Hours()/24)), true
	}
	return "", false
}

func archivedProjects(s *store.Store) (map[string]bool, error) {
	projects, err := s.Projects()
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(projects))
	for _, p := range projects {
		if p.Archived {
			out[p.ID] = true
		}
	}
	return out, nil
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// compare: prima gli eliminabili, poi per Bytes decrescente, poi per ID.
func compare(a, b store.Candidate) int {
	if a.Deletable != b.Deletable {
		if a.Deletable {
			return -1
		}
		return 1
	}
	if a.Bytes != b.Bytes {
		if a.Bytes > b.Bytes {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}
