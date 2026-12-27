package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"harness/internal/envelope"
	"harness/internal/semantic"
)

var ErrSearchCursor = errors.New("cursore ammesso solo nella ricerca a parole")

type SearchResult struct {
	Items    []Exchange `json:"items"`
	Mode     string     `json:"mode"`
	Fallback bool       `json:"fallback"`
	Next     string     `json:"next_cursor"`
}

// queryWait limita l'attesa del vettore della domanda; queryChars ne limita il testo.
var queryWait = 20 * time.Second

const queryChars = 4000

func (s *Store) SearchContext(ctx context.Context, f Filter) (SearchResult, error) {
	return s.search(ctx, f, nil, 0)
}

func quoteTerm(t string) string { return `"` + strings.ReplaceAll(t, `"`, `""`) + `"` }

// conditions aggiunge a args i filtri comuni a tutte le ricerche.
func (f Filter) conditions(args *[]any) string {
	var out string
	for _, p := range []struct{ cond, value string }{{"n.project=?", f.Project}, {"e.engine=?", f.Engine}, {"s.level=?", f.Level}, {"e.id<?", f.Cursor},
		{"e.id IN (SELECT k.id FROM classification k JOIN categories c ON c.id=k.category WHERE c.name=?)", f.Category}} {
		if p.value != "" {
			out += " AND " + p.cond
			*args = append(*args, p.value)
		}
	}
	return out
}

// embed calcola il vettore della domanda, se il modello è quello dell'indice.
func (s *Store) embed(ctx context.Context, project, q string) ([]float32, error) {
	if s.model == nil {
		return nil, semantic.Disabled
	}
	if s.remote() && project != "" {
		// La domanda è un dato del progetto.
		p, err := s.Project(project)
		if err != nil {
			return nil, err
		}
		if p.Cloud != "allow" {
			return nil, semantic.Unavailable
		}
	}
	model, _, err := s.indexModel()
	if err != nil {
		return nil, err
	}
	if model != "" && model != s.model.ID() {
		return nil, semantic.Unavailable
	}
	if runes := []rune(q[:min(len(q), queryChars*4)]); len(runes) >= queryChars {
		q = string(runes[:queryChars])
	}
	wait, cancel := context.WithTimeout(ctx, queryWait)
	defer cancel()
	vv, err := s.model.Embed(wait, semantic.Query, []string{q})
	if err != nil {
		if ctx.Err() == nil && wait.Err() != nil {
			return nil, semantic.Unavailable
		}
		return nil, err
	}
	if len(vv) != 1 || len(vv[0]) == 0 {
		return nil, errors.New("vettore di ricerca non valido")
	}
	return vv[0], nil
}

// browse cerca una frase letterale, o sfoglia. Il cursore è l'ultimo exchange_id ricevuto.
func (s *Store) browse(ctx context.Context, f Filter, q string) ([]Exchange, error) {
	query := hiddenNodes + exchangeColumns + "AND e.id NOT IN (SELECT id FROM hidden) "
	args := []any{jsonList(f.Projects)}
	if q != "" {
		query += "AND exchange_fts MATCH ? "
		args = append(args, quoteTerm(q))
	}
	query += f.conditions(&args)
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY e.id DESC LIMIT ?", append(args, f.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Exchange{}
	for rows.Next() {
		x, err := scanExchange(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, x)
	}
	return list, rows.Err()
}

func (s *Store) search(ctx context.Context, f Filter, terms []string, rev int64) (SearchResult, error) {
	out := SearchResult{Items: []Exchange{}, Mode: f.Mode}
	if strings.ContainsRune(f.Query, 0) {
		return out, errors.New("rimuovere il carattere NUL dalla ricerca")
	}
	q := strings.TrimSpace(f.Query)
	if out.Mode == "" {
		out.Mode = "auto"
		// Un cursore viene sempre da una pagina a parole: si prosegue così.
		if q == "" || s.model == nil || f.Cursor != "" {
			out.Fallback = q != ""
			out.Mode = "words"
		}
	}
	if out.Mode == "meaning" && q == "" {
		return out, errors.New("indicare il testo da cercare")
	}
	if out.Mode != "words" && out.Mode != "auto" && out.Mode != "meaning" {
		return out, errors.New("modalità di ricerca non valida")
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if out.Mode != "words" && f.Cursor != "" {
		return out, ErrSearchCursor
	}
	recall := rev > 0
	var vector []float32
	if out.Mode != "words" {
		err := semantic.Disabled
		if q != "" {
			vector, err = s.embed(ctx, f.Project, q)
		}
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if out.Mode == "meaning" {
				return out, err
			}
			out.Mode = "words"
			out.Fallback = true
		}
	}
	if out.Mode == "words" && !recall {
		var err error
		out.Items, err = s.browse(ctx, f, q)
		return out, err
	}
	f.Limit = min(50, f.Limit)
	if out.Mode == "auto" && !recall {
		terms = Terms(q)
	}
	// La visibilità e i filtri precedono entrambe le classifiche.
	sqlText := `WITH allowed AS (
 SELECT e.id,e.fts_rowid,s.level FROM exchanges e JOIN nodes n ON n.id=e.id AND n.version=0
 JOIN states s ON s.id=e.id WHERE s.until IS NULL AND e.id NOT IN (` + hiddenNodes + ` SELECT id FROM hidden) `
	args := []any{jsonList(f.Projects)}
	if recall {
		sqlText += " AND (n.project=? OR s.level='longterm') AND s.since<=? "
		args = append(args, f.Project, rev)
		f.Project = ""
	}
	sqlText += f.conditions(&args) + "), hits AS ("
	var ranks []string
	if out.Mode != "meaning" && len(terms) > 0 {
		quoted := make([]string, len(terms))
		for i, t := range terms {
			quoted[i] = quoteTerm(t)
		}
		match := "(" + strings.Join(quoted, " OR ") + ")"
		role := "''"
		if recall {
			role = `CASE WHEN a.fts_rowid IN (SELECT rowid FROM exchange_fts WHERE exchange_fts MATCH ?)
 THEN CASE WHEN a.fts_rowid IN (SELECT rowid FROM exchange_fts WHERE exchange_fts MATCH ?)
 THEN 'both' ELSE 'response' END ELSE 'prompt' END`
			args = append(args, "response : "+match, "prompt : "+match)
		}
		order := "rank"
		if len(f.Projects) > 0 && !f.Frequencies {
			// rank pesa le parole su tutto l'archivio: l'ordine direbbe quanto sono
			// frequenti nei progetti nascosti. Qui contano solo le parole trovate.
			found := make([]string, len(quoted))
			for i, t := range quoted {
				found[i] = "(a.fts_rowid IN (SELECT rowid FROM exchange_fts WHERE exchange_fts MATCH ?))"
				args = append(args, t)
			}
			order = "(" + strings.Join(found, "+") + ") DESC"
		}
		args = append(args, match)
		ranks = append(ranks, `SELECT a.id,`+role+` AS role,-1 AS pos,row_number() OVER(ORDER BY `+order+`,a.id DESC) AS r
 FROM allowed a JOIN exchange_fts ON exchange_fts.rowid=a.fts_rowid WHERE exchange_fts MATCH ?`)
	}
	if len(vector) > 0 {
		// SQLite sceglie role e start dalla riga del minimo per ciascuno scambio.
		ranks = append(ranks, `SELECT id,role,start AS pos,row_number() OVER(ORDER BY distance,id DESC) AS r FROM (
 SELECT c.id,c.role,c.start,min(vec_distance_cosine(c.vector,?)) AS distance
 FROM semantic_chunks c JOIN allowed a ON a.id=c.id WHERE c.model=? AND c.dim=? GROUP BY c.id)`)
		args = append(args, blobVector(vector), s.model.ID(), len(vector))
	}
	if len(ranks) == 0 {
		return out, nil
	}
	sqlText += strings.Join(ranks, " UNION ALL ") + `), best AS (
 SELECT id,role,max(pos) AS pos,sum(1.0/(60+r)) AS score FROM hits GROUP BY id
 ORDER BY score DESC,id DESC LIMIT ?)
 SELECT e.envelope,a.level,substr(prompt,1,240),substr(response,1,240),b.role,b.pos` + labelColumns + `
 FROM best b JOIN exchanges e ON e.id=b.id JOIN allowed a ON a.id=b.id
 JOIN exchange_fts ON exchange_fts.rowid=e.fts_rowid` + labelTables + `ORDER BY b.score DESC,b.id DESC`
	rows, err := s.db.QueryContext(ctx, sqlText, append(args, f.Limit)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var x Exchange
		var raw []byte
		if err = rows.Scan(&raw, &x.Level, &x.ExcerptPrompt, &x.ExcerptResponse, &x.MatchRole, &x.MatchStart, &x.Category, &x.CategoryChosen, &x.Kind); err != nil {
			return out, err
		}
		x.Envelope, err = envelope.Decode(raw)
		if err != nil {
			return out, err
		}
		if !recall && x.MatchStart < 0 {
			x.MatchStart = 0
		}
		out.Items = append(out.Items, x)
	}
	return out, rows.Err()
}
