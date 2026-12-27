package store

import (
	"context"

	"harness/internal/envelope"
)

type ContextHit struct {
	Ref     envelope.FileRef
	Start   int
	Project string
}

// Recall conserva i riferimenti alle versioni indicizzate, mai alle teste successive.
func (s *Store) Recall(ctx context.Context, f Filter, terms []string, rev int64) ([]ContextHit, error) {
	if rev <= 0 {
		return nil, nil
	}
	result, err := s.search(ctx, f, terms, rev)
	if err != nil {
		return nil, err
	}
	var hits []ContextHit
	for _, x := range result.Items {
		add := func(refs []envelope.FileRef, role string) {
			if x.MatchRole != role && x.MatchRole != "both" {
				return
			}
			for _, r := range refs {
				if r.Role == role {
					r.Role = "context"
					hits = append(hits, ContextHit{r, x.MatchStart, x.Envelope.Context.Project})
				}
			}
		}
		add(x.Envelope.Data.Outputs, "response")
		add(x.Envelope.Data.Inputs, "prompt")
	}
	return hits, nil
}

// Origins risale ai dati di origine anche dopo un rilancio tra progetti.
func (s *Store) Origins(f File) ([]string, bool, error) { return s.origins(f.ID, f.Version) }

// ExchangeOrigins fa lo stesso per uno scambio, lungo tutta la catena dei rilanci.
func (s *Store) ExchangeOrigins(id string) ([]string, bool, error) { return s.origins(id, 0) }

func (s *Store) origins(id string, version int64) ([]string, bool, error) {
	rows, err := s.db.Query(`WITH RECURSIVE tree(id,v) AS (
 SELECT ?,? UNION SELECT dst,dv FROM tree JOIN edges ON src=id AND sv=v)
 SELECT DISTINCT n.project,coalesce(f.private,0),tree.v>0 AND fv.id IS NULL
 FROM tree LEFT JOIN nodes n ON n.id=tree.id AND n.version=tree.v
 LEFT JOIN files f ON f.id=tree.id
 LEFT JOIN file_versions fv ON fv.id=tree.id AND fv.version=tree.v`, id, version)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var ids []string
	var private bool
	for rows.Next() {
		var project *string
		var priv, missing bool
		if err = rows.Scan(&project, &priv, &missing); err != nil {
			return nil, false, err
		}
		// Un'origine eliminata fra due passi non equivale a un file pubblico.
		if project == nil || missing {
			return nil, false, ErrNotFound
		}
		ids = append(ids, *project)
		private = private || priv
	}
	return ids, private, rows.Err()
}
