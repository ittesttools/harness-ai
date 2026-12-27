package store

// Candidate è un dato visibile proposto per lo scarto dalla memoria.
type Candidate struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Preview   string   `json:"preview"`
	Level     string   `json:"level"`
	Project   string   `json:"project"`
	Reason    string   `json:"reason,omitempty"`
	CreatedAt string   `json:"created_at"`
	Bytes     int64    `json:"bytes"`
	UsedBy    []string `json:"used_by,omitempty"`
	Deletable bool     `json:"deletable"`
}

// Visible elenca tutti i dati visibili (states con until IS NULL) con tipo,
// anteprima, spazio occupato e gli ID visibili che le usano direttamente.
func (s *Store) Visible() ([]Candidate, error) {
	rows, err := s.db.Query(`
SELECT st.id,
       CASE WHEN e.id IS NULL THEN 'file' ELSE 'exchange' END,
       coalesce(fv.name,substr(x.prompt,1,121),''),
       st.level,n.project,r.created_at,coalesce(fv.size,0)
FROM states st
JOIN nodes n ON n.id=st.id AND n.version=st.version
JOIN revisions r ON r.revision=st.since
LEFT JOIN file_versions fv ON fv.id=st.id AND fv.version=st.version
LEFT JOIN exchanges e ON e.id=st.id AND e.version=st.version
LEFT JOIN exchange_fts x ON x.rowid=e.fts_rowid
WHERE st.until IS NULL
ORDER BY st.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Candidate{}
	for rows.Next() {
		var c Candidate
		if err = rows.Scan(&c.ID, &c.Kind, &c.Preview, &c.Level, &c.Project, &c.CreatedAt, &c.Bytes); err != nil {
			return nil, err
		}
		c.Preview = excerpt(c.Preview)
		list = append(list, c)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	used, err := s.usedBy()
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].UsedBy = used[list[i].ID]
	}
	return list, nil
}

// usedBy raccoglie, per ogni dato, gli ID visibili che lo usano direttamente:
// chi lo ha tra le proprie origini e, per un output, lo scambio che lo ha generato.
func (s *Store) usedBy() (map[string][]string, error) {
	rows, err := s.db.Query(`
SELECT x.t,x.u FROM (
  SELECT dst AS t,src AS u FROM edges WHERE src<>dst
  UNION ALL
  SELECT src,dst FROM edges WHERE kind='generated'
) x
JOIN states t ON t.id=x.t AND t.until IS NULL
JOIN states u ON u.id=x.u AND u.until IS NULL
ORDER BY x.t,x.u`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	seen := map[string]map[string]bool{}
	for rows.Next() {
		var t, u string
		if err := rows.Scan(&t, &u); err != nil {
			return nil, err
		}
		if seen[t] == nil {
			seen[t] = map[string]bool{}
		}
		if seen[t][u] {
			continue
		}
		seen[t][u] = true
		out[t] = append(out[t], u)
	}
	return out, rows.Err()
}

// excerpt tiene solo i primi 120 caratteri, per l'anteprima.
func excerpt(s string) string {
	r := []rune(s)
	if len(r) <= 120 {
		return s
	}
	return string(r[:119]) + "…"
}
