package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"harness/internal/envelope"
)

type scanner interface{ Scan(...any) error }

const fileColumns = `SELECT f.id,f.version,n.project,f.name,f.media_type,s.level,f.labels,f.sha256,f.size,base.private,coalesce(p.folder,'')
 FROM file_versions f JOIN files base ON base.id=f.id JOIN nodes n ON n.id=f.id AND n.version=f.version JOIN states s ON s.id=f.id
 LEFT JOIN file_paths p ON p.id=f.id AND p.version=f.version `

// scanFile legge le colonne di un file; more riceve quelle che seguono.
func scanFile(row scanner, more ...any) (File, error) {
	var f File
	var labels string
	var private bool
	if err := row.Scan(append([]any{&f.ID, &f.Version, &f.Project, &f.Name, &f.MediaType, &f.Level, &labels, &f.SHA256, &f.Size, &private, &f.Folder}, more...)...); err != nil {
		return f, err
	}
	err := json.Unmarshal([]byte(labels), &f.Labels)
	if private {
		f.Labels = append(f.Labels, "private")
	}
	return f, err
}

// FileAt restituisce la testa visibile alla revisione indicata.
func (s *Store) FileAt(id string, rev int64) (File, error) {
	return scanFile(s.db.QueryRow(fileColumns+"WHERE f.id=? AND f.version=s.version AND s.since<=? AND (s.until IS NULL OR s.until>?)", id, rev, rev))
}

// File usa la versione corrente se version è zero.
func (s *Store) File(id string, version int64) (File, error) {
	return scanFile(s.db.QueryRow(fileColumns+"WHERE f.id=? AND s.until IS NULL AND f.version=coalesce(nullif(?,0),s.version)", id, version))
}
func (s *Store) ReadFile(id string, version int64) ([]byte, error) {
	f, err := s.File(id, version)
	if err != nil {
		return nil, err
	}
	return s.readBlob(f.SHA256)
}

// Files elenca tutti i file correnti, comprese richieste e risposte.
func (s *Store) Files(project, name string) ([]File, error) {
	found, err := s.ListFiles(context.Background(), FileFilter{Project: project, Name: name, All: true})
	list := []File{}
	for _, i := range found.Items {
		list = append(list, i.File)
	}
	return list, err
}

type Filter struct {
	Mode                                  string
	Project, Query, Engine, Level, Cursor string
	Category                              string   // nome
	Projects                              []string // progetti ammessi, vuoto = tutti
	// Frequencies: Projects non dipende da che cosa può vedere chi chiede, quindi
	// la classifica può usare le frequenze di tutto l'archivio.
	Frequencies bool
	Limit       int
}
type Exchange struct {
	MatchRole       string            `json:"match_role,omitempty"`
	MatchStart      int               `json:"match_start,omitempty"`
	Envelope        envelope.Envelope `json:"envelope"`
	Level           string            `json:"level"`
	ExcerptPrompt   string            `json:"excerpt_prompt"`
	ExcerptResponse string            `json:"excerpt_response"`
	Category        string            `json:"category,omitempty"`
	CategoryChosen  bool              `json:"category_chosen,omitempty"` // scelta dall'utente
	Kind            string            `json:"kind,omitempty"`
}

// Le etichette di uno scambio, da unire a exchanges e.
const (
	labelColumns = `,coalesce(g.name,''),coalesce(k.chosen,0),coalesce(k.kind,'') `
	labelTables  = ` LEFT JOIN classification k ON k.id=e.id LEFT JOIN categories g ON g.id=k.category `
)

const exchangeColumns = `SELECT e.envelope,s.level,substr(prompt,1,240),substr(response,1,240)` + labelColumns + `
 FROM exchanges e JOIN exchange_fts ON exchange_fts.rowid=e.fts_rowid
 JOIN states s ON s.id=e.id JOIN nodes n ON n.id=e.id AND n.version=0` + labelTables + `WHERE s.until IS NULL `

func scanExchange(row scanner) (Exchange, error) {
	var x Exchange
	var raw []byte
	if err := row.Scan(&raw, &x.Level, &x.ExcerptPrompt, &x.ExcerptResponse, &x.Category, &x.CategoryChosen, &x.Kind); err != nil {
		return x, err
	}
	var err error
	x.Envelope, err = envelope.Decode(raw)
	return x, err
}
func (s *Store) Exchange(id string) (Exchange, error) {
	return scanExchange(s.db.QueryRow(exchangeColumns+"AND e.id=?", id))
}

func (s *Store) Search(f Filter) ([]Exchange, error) {
	result, err := s.SearchContext(context.Background(), f)
	return result.Items, err
}

type Node struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Kind    string `json:"kind"`
	Project string `json:"project"`
	Name    string `json:"name,omitempty"`
	Model   string `json:"model,omitempty"`
}
type Edge struct {
	From        string `json:"from"`
	FromVersion int64  `json:"from_version"`
	To          string `json:"to"`
	ToVersion   int64  `json:"to_version"`
	Kind        string `json:"kind"`
}
type Graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

// Provenance segue gli archi dal prodotto alle sue origini.
func (s *Store) Provenance(id string) (Graph, error) {
	return s.ProvenanceAt(id, 0)
}

// ProvenanceAt parte da una versione precisa di un file ancora consultabile.
func (s *Store) ProvenanceAt(id string, version int64) (Graph, error) {
	g := Graph{Nodes: []Node{}, Edges: []Edge{}}
	rows, err := s.db.Query(`WITH RECURSIVE tree(id,v) AS (
 SELECT id,coalesce(nullif(?2,0),version) FROM states WHERE id=?1 AND until IS NULL UNION
 SELECT dst,dv FROM tree JOIN edges ON src=id AND sv=v)
 SELECT t.id,t.v,n.project,coalesce(f.name,''),coalesce(json_extract(e.envelope,'$.execution.model'),''),
 coalesce(dst,''),coalesce(dv,0),coalesce(kind,'')
 FROM tree t JOIN nodes n ON n.id=t.id AND n.version=t.v LEFT JOIN file_versions f ON f.id=t.id AND f.version=t.v
 LEFT JOIN exchanges e ON e.id=t.id LEFT JOIN edges ON src=t.id AND sv=t.v
 ORDER BY t.id,t.v,dst,dv,kind`, id, version)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	for rows.Next() {
		var n Node
		var edge Edge
		if err = rows.Scan(&n.ID, &n.Version, &n.Project, &n.Name, &n.Model, &edge.To, &edge.ToVersion, &edge.Kind); err != nil {
			return g, err
		}
		n.Kind = "file"
		if n.Version == 0 {
			n.Kind = "exchange"
		}
		if len(g.Nodes) == 0 || g.Nodes[len(g.Nodes)-1] != n {
			g.Nodes = append(g.Nodes, n)
		}
		if edge.To != "" {
			edge.From, edge.FromVersion = n.ID, n.Version
			g.Edges = append(g.Edges, edge)
		}
	}
	if err = rows.Err(); err != nil {
		return g, err
	}
	if len(g.Nodes) == 0 {
		return g, sql.ErrNoRows
	}
	return g, nil
}
