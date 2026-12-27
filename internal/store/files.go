package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrPath indica una cartella o un nome non ammessi.
var ErrPath error = &Fault{"path", "percorso del file non valido"}

// MaxText è la dimensione massima dei file di testo indicizzati e confrontati.
const MaxText = 1 << 20

// CleanPath normalizza il percorso logico. Un nome con barre porta la sua
// cartella; la radice è la cartella vuota.
func CleanPath(folder, name string) (string, string, error) {
	full := folder + "/" + name
	if len(full) > 4096 || !utf8.ValidString(full) || strings.ContainsFunc(full, unicode.IsControl) {
		return "", "", ErrPath
	}
	if slices.Contains(strings.Split(full, "/"), "..") {
		return "", "", ErrPath
	}
	base := path.Base(name)
	if strings.TrimSpace(name) == "" || strings.HasSuffix(name, "/") || base == "." {
		return "", "", ErrPath
	}
	return strings.TrimPrefix(path.Dir(path.Clean("/"+full)), "/"), base, nil
}

// IsText vale per i contenuti che si possono indicizzare e confrontare.
func IsText(data []byte) bool {
	return len(data) <= MaxText && utf8.Valid(data) && !bytes.ContainsRune(data, 0)
}

// indexFiles riallinea testi e vettori alle teste cambiate nella revisione, tutte
// se rev è negativa. Un contenuto guasto non deve impedire un ripristino o un
// aggiornamento: resta fuori dall'indice e lo segnala Verify.
func (s *Store) indexFiles(tx *sql.Tx, rev int64) error {
	rows, err := tx.Query(`SELECT c.id,coalesce(s.version,0),coalesce(v.sha256,''),coalesce(v.size,0),coalesce(p.service,0) FROM (
 SELECT id FROM states WHERE since=?1 UNION SELECT id FROM states WHERE until=?1 UNION SELECT id FROM files WHERE ?1<0) c
 JOIN files ON files.id=c.id LEFT JOIN states s ON s.id=c.id AND s.until IS NULL
 LEFT JOIN file_versions v ON v.id=s.id AND v.version=s.version
 LEFT JOIN file_paths p ON p.id=s.id AND p.version=s.version`, rev)
	if err != nil {
		return err
	}
	defer rows.Close()
	type head struct {
		id, sha       string
		version, size int64
		service       bool
	}
	var heads []head
	for rows.Next() {
		var h head
		if err = rows.Scan(&h.id, &h.version, &h.sha, &h.size, &h.service); err != nil {
			return err
		}
		heads = append(heads, h)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, h := range heads {
		var indexed int64
		if err = tx.QueryRow("SELECT version FROM file_texts WHERE id=?", h.id).Scan(&indexed); err == nil && indexed == h.version {
			continue // cambia solo il livello
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		for _, q := range []string{"DELETE FROM file_fts WHERE rowid=(SELECT fts_rowid FROM file_texts WHERE id=?)", "DELETE FROM file_texts WHERE id=?",
			"DELETE FROM semantic_chunks WHERE id=?", "DELETE FROM semantic_failures WHERE id=?"} {
			if _, err = tx.Exec(q, h.id); err != nil {
				return err
			}
		}
		if h.version == 0 || h.service || h.size > MaxText {
			continue
		}
		data, err := s.readBlob(h.sha)
		if err != nil || !IsText(data) {
			continue
		}
		r, err := tx.Exec("INSERT INTO file_fts VALUES(?)", string(data))
		if err != nil {
			return err
		}
		row, err := r.LastInsertId()
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO file_texts VALUES(?,?,?)", h.id, h.version, row); err != nil {
			return err
		}
	}
	return nil
}

// Chi ha prodotto una versione. ProducerUnknown: la CLI ha toccato il file, ma
// all'importazione il contenuto poteva essere già cambiato.
const (
	ProducerUser    = "user"
	ProducerEngine  = "engine"
	ProducerUnknown = "unknown"
)

// FileInfo è una versione con la sua origine.
type FileInfo struct {
	File
	UpdatedAt string `json:"updated_at"` // quando è nata la versione
	Producer  string `json:"producer"`
	Engine    string `json:"engine,omitempty"`
	Link      string `json:"link,omitempty"` // generated oppure observed
	Exchange  string `json:"exchange_id,omitempty"`
	Request   string `json:"request,omitempty"` // inizio della richiesta
}

// Uno scambio importato di nuovo ha un successore: si mostra quello corrente.
const infoColumns = `SELECT f.id,f.version,n.project,f.name,f.media_type,coalesce(s.level,''),f.labels,f.sha256,f.size,base.private,coalesce(p.folder,''),
 r.created_at,coalesce(e.engine,''),coalesce(g.kind,''),coalesce(x.id,''),coalesce(substr(q.prompt,1,240),''),r.kind
 FROM file_versions f JOIN files base ON base.id=f.id JOIN nodes n ON n.id=f.id AND n.version=f.version
 JOIN revisions r ON r.revision=n.revision JOIN states s ON s.id=f.id AND s.until IS NULL
 LEFT JOIN file_paths p ON p.id=f.id AND p.version=f.version
 LEFT JOIN edges g ON g.rowid=(SELECT rowid FROM edges WHERE src=f.id AND sv=f.version AND kind IN ('generated','observed') ORDER BY kind,rowid DESC LIMIT 1)
 LEFT JOIN exchanges e ON e.id=g.dst
 LEFT JOIN exchanges x ON x.id=coalesce((SELECT id FROM states WHERE id=g.dst AND until IS NULL),
 (WITH RECURSIVE line(id) AS (SELECT g.dst UNION SELECT src FROM line JOIN edges ON dst=line.id AND dv=0 AND sv=0 AND kind='derived_from')
 SELECT line.id FROM line JOIN ingested ON exchange_id=line.id JOIN states t ON t.id=line.id AND t.until IS NULL
 WHERE (line.id,0) NOT IN (SELECT id,v FROM hidden) LIMIT 1))
 LEFT JOIN exchange_fts q ON q.rowid=x.fts_rowid `

func scanInfos(rows *sql.Rows, err error) ([]FileInfo, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []FileInfo{}
	for rows.Next() {
		var i FileInfo
		var kind string
		i.File, err = scanFile(rows, &i.UpdatedAt, &i.Engine, &i.Link, &i.Exchange, &i.Request, &kind)
		if err != nil {
			return nil, err
		}
		switch i.Link {
		case "generated":
			i.Producer = ProducerEngine
		case "observed":
			i.Producer = ProducerUnknown
		default:
			i.Producer = ProducerUser
			if kind == revisionObserved {
				i.Producer = ProducerUnknown
			}
		}
		list = append(list, i)
	}
	return list, rows.Err()
}

// Versions elenca le versioni di un file corrente, dall'ultima, comprese quelle
// lasciate da un ripristino. Con dei progetti toglie quelle nate da dati nascosti.
func (s *Store) Versions(id string, projects []string) ([]FileInfo, error) {
	list, err := scanInfos(s.db.Query(hiddenNodes+infoColumns+`WHERE f.id=?2 AND (f.id,f.version) NOT IN (SELECT id,v FROM hidden)
 ORDER BY f.version DESC`, jsonList(projects), id))
	if err == nil && len(list) == 0 {
		err = ErrNotFound
	}
	return list, err
}

// Info descrive una versione, la corrente se version è zero.
func (s *Store) Info(id string, version int64) (FileInfo, error) {
	return s.InfoFor(id, version, nil)
}

// InfoFor applica la visibilità anche ai metadati dello scambio successore.
func (s *Store) InfoFor(id string, version int64, projects []string) (FileInfo, error) {
	list, err := scanInfos(s.db.Query(hiddenNodes+infoColumns+`WHERE f.id=?2 AND f.version=coalesce(nullif(?3,0),s.version)
 AND (f.id,f.version) NOT IN (SELECT id,v FROM hidden)`, jsonList(projects), id, version))
	if err != nil {
		return FileInfo{}, err
	}
	if len(list) == 0 {
		return FileInfo{}, ErrNotFound
	}
	return list[0], nil
}

// FileFilter sceglie i file correnti. I campi vuoti non filtrano.
type FileFilter struct {
	Projects []string // progetti ammessi, vuoto = tutti
	Project  string
	Name     string // testo contenuto nel nome
	Folder   string // comprese le sottocartelle
	Label    string
	Type     string // text/markdown, oppure solo text
	All      bool   // anche richieste e risposte
	Text     string // testo da cercare nel contenuto
	Mode     string // come per gli scambi: auto, words, meaning
	Limit    int    // solo con Text
}

type FileResult struct {
	Items    []FileInfo `json:"items"`
	Mode     string     `json:"mode,omitempty"`
	Fallback bool       `json:"fallback,omitempty"`
}

// ListFiles elenca i file dal più recente o, con un testo, dal più pertinente.
func (s *Store) ListFiles(ctx context.Context, f FileFilter) (FileResult, error) {
	where := ` WHERE f.version=s.version AND (f.id,f.version) NOT IN (SELECT id,v FROM hidden)`
	args := []any{jsonList(f.Projects)}
	add := func(cond string, values ...any) {
		where += " AND " + cond
		args = append(args, values...)
	}
	if !f.All {
		add("coalesce(p.service,0)=0")
	}
	if f.Project != "" {
		add("n.project=?", f.Project)
	}
	if f.Name != "" {
		add("instr(lower(f.name),lower(?))>0", f.Name)
	}
	if f.Folder != "" {
		folder, _, err := CleanPath(f.Folder, "x")
		if err != nil {
			return FileResult{}, err
		}
		if folder != "" {
			add("substr(p.folder||'/',1,length(?)+1)=?||'/'", folder, folder)
		}
	}
	if privateLabel(f.Label) {
		add("base.private=1")
	} else if f.Label != "" {
		add("EXISTS(SELECT 1 FROM json_each(f.labels) WHERE value=?)", f.Label)
	}
	if strings.Contains(f.Type, "/") {
		// Il tipo può avere parametri, per esempio charset.
		add("trim(substr(f.media_type,1,instr(f.media_type||';',';')-1))=lower(?)", f.Type)
	} else if f.Type != "" {
		add("substr(f.media_type,1,length(?)+1)=lower(?)||'/'", f.Type, f.Type)
	}
	if strings.TrimSpace(f.Text) != "" {
		return s.searchFiles(ctx, f, where, args)
	}
	list, err := scanInfos(s.db.QueryContext(ctx, hiddenNodes+infoColumns+where+" ORDER BY f.id DESC", args...))
	return FileResult{Items: list}, err
}

// searchFiles segue le regole della ricerca negli scambi: frase esatta in words,
// parole utili in auto, visibilità prima delle classifiche.
func (s *Store) searchFiles(ctx context.Context, f FileFilter, where string, args []any) (FileResult, error) {
	q := strings.TrimSpace(f.Text)
	out := FileResult{Items: []FileInfo{}, Mode: f.Mode}
	if strings.ContainsRune(q, 0) {
		return out, errors.New("rimuovere il carattere NUL dalla ricerca")
	}
	if out.Mode == "" {
		if out.Mode = "auto"; s.model == nil {
			out.Mode, out.Fallback = "words", true
		}
	}
	if !slices.Contains([]string{"words", "auto", "meaning"}, out.Mode) {
		return out, errors.New("modalità di ricerca non valida")
	}
	var vector []float32
	if out.Mode != "words" {
		var err error
		if vector, err = s.embed(ctx, f.Project, q); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if out.Mode == "meaning" {
				return out, err
			}
			out.Mode, out.Fallback = "words", true
		}
	}
	terms := []string{q}
	if out.Mode == "auto" {
		terms = Terms(q)
	}
	sqlText := hiddenNodes + `, allowed AS (SELECT f.id,t.version,t.fts_rowid FROM file_texts t JOIN file_versions f ON f.id=t.id AND f.version=t.version
 JOIN files base ON base.id=f.id JOIN nodes n ON n.id=f.id AND n.version=f.version JOIN states s ON s.id=f.id AND s.until IS NULL
 LEFT JOIN file_paths p ON p.id=f.id AND p.version=f.version` + where + "), hits AS ("
	var ranks []string
	if out.Mode != "meaning" && len(terms) > 0 {
		quoted, found := make([]string, len(terms)), make([]string, len(terms))
		for i, t := range terms {
			quoted[i] = quoteTerm(t)
			found[i] = "(a.fts_rowid IN (SELECT rowid FROM file_fts WHERE file_fts MATCH ?))"
		}
		order := "rank"
		if len(f.Projects) > 0 {
			// rank direbbe quanto sono frequenti le parole nei progetti nascosti.
			order = "(" + strings.Join(found, "+") + ") DESC"
			for _, t := range quoted {
				args = append(args, t)
			}
		}
		ranks = append(ranks, `SELECT a.id,row_number() OVER(ORDER BY `+order+`,a.id DESC) AS r
 FROM allowed a JOIN file_fts ON file_fts.rowid=a.fts_rowid WHERE file_fts MATCH ?`)
		args = append(args, strings.Join(quoted, " OR "))
	}
	if len(vector) > 0 {
		ranks = append(ranks, `SELECT id,row_number() OVER(ORDER BY distance,id DESC) AS r FROM (
 SELECT c.id,min(vec_distance_cosine(c.vector,?)) AS distance FROM semantic_chunks c
 JOIN allowed a ON a.id=c.id AND a.version=c.version WHERE c.model=? AND c.dim=? GROUP BY c.id)`)
		args = append(args, blobVector(vector), s.model.ID(), len(vector))
	}
	if len(ranks) == 0 {
		return out, nil
	}
	if f.Limit <= 0 || f.Limit > 50 {
		f.Limit = 50
	}
	sqlText += strings.Join(ranks, " UNION ALL ") + `), best AS (
 SELECT id,sum(1.0/(60+r)) AS score FROM hits GROUP BY id ORDER BY score DESC,id DESC LIMIT ?) ` +
		infoColumns + "JOIN best ON best.id=f.id WHERE f.version=s.version ORDER BY best.score DESC,f.id DESC"
	var err error
	out.Items, err = scanInfos(s.db.QueryContext(ctx, sqlText, append(args, f.Limit)...))
	return out, err
}

// Touched è un file indicato da un turno importato, già in archivio o in arrivo
// con lo stesso commit.
type Touched struct {
	ID, Folder, Path  string // cartella ammessa e percorso relativo
	Kind              string // generated oppure observed
	Version           int64
	New               bool   // versione nata con questo commit
	Project, Exchange string // solo per quelli osservati; scambio vuoto = autore incerto
}

// TouchedFile trova il file corrente di un percorso già importato.
func (s *Store) TouchedFile(project, folder, path string) (File, error) {
	if ok, err := s.hasTable("touched_files"); err != nil || !ok {
		if err == nil {
			err = ErrNotFound
		}
		return File{}, err
	}
	var id string
	err := s.db.QueryRow(`SELECT id FROM touched_files JOIN states USING(id) WHERE project=? AND folder=? AND path=? AND until IS NULL ORDER BY id DESC LIMIT 1`, project, folder, path).Scan(&id)
	if err != nil {
		return File{}, err
	}
	return s.File(id, 0)
}

// revisionObserved distingue le versioni trovate visitando le cartelle: senza uno
// scambio non sono dell'utente, l'autore non si conosce.
const revisionObserved = "observed"

func (t Touched) observe(tx *sql.Tx) error {
	if _, err := tx.Exec("INSERT OR IGNORE INTO touched_files VALUES(?,?,?,?)", t.Project, t.Folder, t.Path, t.ID); err != nil || t.Exchange == "" {
		return err
	}
	return edge(tx, t.ID, t.Version, t.Exchange, 0, "observed")
}

// link collega la versione allo scambio. Una versione già presente resta di chi
// l'ha fatta; se però era solo osservata, il turno che l'ha scritta la completa.
func (t Touched) link(tx *sql.Tx, project, exchange string) error {
	if _, err := tx.Exec("INSERT OR IGNORE INTO touched_files VALUES(?,?,?,?)", project, t.Folder, t.Path, t.ID); err != nil || t.New {
		if err != nil {
			return err
		}
		return edge(tx, t.ID, t.Version, exchange, 0, t.Kind)
	}
	if t.Kind != "generated" {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO edges SELECT ?1,?2,?3,0,'generated' WHERE EXISTS(SELECT 1 FROM edges WHERE src=?1 AND sv=?2 AND kind='observed')
 AND NOT EXISTS(SELECT 1 FROM edges WHERE src=?1 AND sv=?2 AND kind='generated')`, t.ID, t.Version, exchange)
	return err
}
