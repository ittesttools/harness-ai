package store

import "context"

// MemoryGraphNode distingue gli elementi dell'ambito scelto dai loro collegamenti
// di provenienza, che possono includere un altro livello o una versione storica.
type MemoryGraphNode struct {
	Node
	Level    string `json:"level"`
	Selected bool   `json:"selected"`
}

type MemoryGraph struct {
	Nodes []MemoryGraphNode `json:"nodes"`
	Edges []Edge            `json:"edges"`
	Next  int               `json:"next_offset,omitempty"`
}

// MemoryMap legge le teste correnti e i collegamenti diretti nello stesso
// snapshot. Anche le versioni collegate devono rispettare le origini visibili.
func (s *Store) MemoryMap(ctx context.Context, projects []string, project, level string, limit, offset int) (MemoryGraph, error) {
	g := MemoryGraph{Nodes: []MemoryGraphNode{}, Edges: []Edge{}}
	rows, err := s.db.QueryContext(ctx, hiddenNodes+`,
 candidates(id,v,since) AS MATERIALIZED (
 SELECT s.id,s.version,s.since FROM states s JOIN nodes n USING(id,version)
 WHERE s.until IS NULL AND s.level=?2 AND (?3='' OR n.project=?3)
 AND (s.id,s.version) NOT IN (SELECT id,v FROM hidden)
 ORDER BY s.since DESC,s.id LIMIT (?4+1) OFFSET ?5),
 roots(id,v) AS MATERIALIZED (SELECT id,v FROM candidates ORDER BY since DESC,id LIMIT ?4),
 nearby(src,sv,dst,dv,kind) AS (
 SELECT e.src,e.sv,e.dst,e.dv,e.kind FROM roots r JOIN edges e ON e.src=r.id AND e.sv=r.v
 UNION
 SELECT e.src,e.sv,e.dst,e.dv,e.kind FROM roots r JOIN edges e ON e.dst=r.id AND e.dv=r.v AND e.kind='generated'),
 links(src,sv,dst,dv,kind) AS MATERIALIZED (
 SELECT l.* FROM nearby l JOIN states a ON a.id=l.src AND a.until IS NULL
 JOIN states b ON b.id=l.dst AND b.until IS NULL
 WHERE (l.src,l.sv) NOT IN (SELECT id,v FROM hidden) AND (l.dst,l.dv) NOT IN (SELECT id,v FROM hidden)),
 shown(id,v) AS (SELECT id,v FROM roots UNION SELECT src,sv FROM links UNION SELECT dst,dv FROM links)
 SELECT n.id,n.version,n.project,
 coalesce(f.name,substr(fts.prompt,1,100),''),coalesce(json_extract(e.envelope,'$.execution.model'),''),
 s.level,r.id IS NOT NULL,(SELECT count(*)>?4 FROM candidates),
 coalesce(l.dst,''),coalesce(l.dv,0),coalesce(l.kind,'')
 FROM shown t JOIN nodes n ON n.id=t.id AND n.version=t.v
 JOIN states s ON s.id=n.id AND s.until IS NULL
 LEFT JOIN roots r ON r.id=t.id AND r.v=t.v
 LEFT JOIN file_versions f ON f.id=t.id AND f.version=t.v
 LEFT JOIN exchanges e ON e.id=t.id LEFT JOIN exchange_fts fts ON fts.rowid=e.fts_rowid
 LEFT JOIN links l ON l.src=t.id AND l.sv=t.v
 ORDER BY r.id IS NULL,s.since DESC,n.id,n.version,l.dst,l.dv,l.kind`,
		jsonList(projects), level, project, limit, offset)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	for rows.Next() {
		var n MemoryGraphNode
		var e Edge
		var more bool
		if err = rows.Scan(&n.ID, &n.Version, &n.Project, &n.Name, &n.Model, &n.Level, &n.Selected, &more, &e.To, &e.ToVersion, &e.Kind); err != nil {
			return g, err
		}
		if more {
			g.Next = offset + limit
		}
		n.Kind = "file"
		if n.Version == 0 {
			n.Kind = "exchange"
		}
		if len(g.Nodes) == 0 || g.Nodes[len(g.Nodes)-1] != n {
			g.Nodes = append(g.Nodes, n)
		}
		if e.To != "" {
			e.From, e.FromVersion = n.ID, n.Version
			g.Edges = append(g.Edges, e)
		}
	}
	return g, rows.Err()
}
