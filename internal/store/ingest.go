package store

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"harness/internal/envelope"
)

// OpenIngestView evita migrazioni, recupero e creazione di directory.
// Prima del primo avvio si consulta un archivio vuoto in memoria.
func OpenIngestView(dir string) (*Store, error) {
	var err error
	if dir == "" {
		dir, err = DefaultDir()
		if err != nil {
			return nil, err
		}
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "harness.db")
	dsn := ":memory:"
	if _, err = os.Stat(path); err == nil {
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(10000)"}
		// Senza WAL SQLite altrimenti creerebbe i file ausiliari anche in lettura.
		if _, err = os.Stat(path + "-wal"); errors.Is(err, os.ErrNotExist) {
			u.RawQuery += "&immutable=1"
		} else if err != nil {
			return nil, err
		}
		dsn = u.String()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Store{db: db, dir: dir, view: true}, nil
}

// Writable è falso per la sola consultazione di OpenIngestView.
func (s *Store) Writable() bool { return !s.view }

func (s *Store) hasTable(name string) (bool, error) {
	var ok bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", name).Scan(&ok)
	return ok, err
}

type IngestCursor struct {
	Size, Modified int64
	Scope, Cursor  string
	RetryAt        int64
	Error          string
}

func (s *Store) IngestCursors(source string) (map[string]IngestCursor, error) {
	if ok, err := s.hasTable("ingest_cursors"); !ok || err != nil {
		return nil, err
	}
	rows, err := s.db.Query("SELECT path,size,modified,scope,cursor,retry,error FROM ingest_cursors WHERE source=?", source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]IngestCursor{}
	for rows.Next() {
		var path string
		var c IngestCursor
		if err = rows.Scan(&path, &c.Size, &c.Modified, &c.Scope, &c.Cursor, &c.RetryAt, &c.Error); err != nil {
			return nil, err
		}
		out[path] = c
	}
	return out, rows.Err()
}

func (s *Store) SaveIngestCursor(source, path string, c IngestCursor) error {
	_, err := s.db.Exec(`INSERT INTO ingest_cursors VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(source,path) DO UPDATE SET
 size=excluded.size,modified=excluded.modified,scope=excluded.scope,cursor=excluded.cursor,retry=excluded.retry,error=excluded.error`, source, path, c.Size, c.Modified, c.Scope, c.Cursor, c.RetryAt, c.Error)
	return err
}

// Il prefisso di call_id distingue le chiamate delle CLI da quelle locali.
const cliCallPrefix = "cli:"

type Import struct {
	Source, Session, Turn, Digest, Files string
	Folder, Project                      string
	Previous                             string // scambio corrente da sostituire
	Touched                              []Touched
	known                                string // ultimo scambio registrato per la chiave
}

var errArchived = errors.New("progetto archiviato")

var uniqueTurn = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// importable conferma un progetto. Uno archiviato è un errore, non uno scarto:
// il turno resta da importare quando il progetto si riapre.
func (s *Store) importable(project string) (bool, error) {
	p, err := s.Project(project)
	if err == nil && p.Archived {
		err = errArchived
	}
	return err == nil, err
}

// copied riconosce i turni che una sessione biforcata ha ripreso da un'altra.
// Vale solo per gli UUID: gli identificativi brevi si ripetono fra sessioni.
func (s *Store) copied(i *Import) (bool, error) {
	if !uniqueTurn.MatchString(i.Turn) {
		return false, nil
	}
	var ok bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM ingested WHERE source=? AND turn_id=? AND session_id<>?)", i.Source, i.Turn, i.Session).Scan(&ok)
	return ok, err
}

// lineage sono le versioni importate dello stesso turno, dall'ultima.
const lineage = `WITH RECURSIVE line(id) AS (SELECT ?1 UNION
 SELECT dst FROM line JOIN edges ON src=id AND sv=0 AND dv=0 AND kind='derived_from') `

// replaced sceglie lo scambio da sostituire. Dopo un ripristino può essere una
// versione precedente, o nessuna; dopo uno scarto il turno non rientra.
func (s *Store) replaced(i *Import) (bool, error) {
	err := s.db.QueryRow(lineage+"SELECT id,project FROM line JOIN states USING(id) JOIN nodes USING(id,version) WHERE until IS NULL", i.known).Scan(&i.Previous, &i.Project)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return err == nil, err
	}
	var kind string
	err = s.db.QueryRow(lineage+`SELECT kind,project FROM line JOIN states USING(id) JOIN nodes USING(id,version)
 JOIN revisions ON revisions.revision=until ORDER BY until DESC LIMIT 1`, i.known).Scan(&kind, &i.Project)
	if errors.Is(err, sql.ErrNoRows) { // eliminato definitivamente
		return false, nil
	}
	return err == nil && kind == "restore", err
}

// PlanImport evita di aprire transazioni per turni invariati o scartati.
// La chiave viene ricontrollata nella transazione di scrittura.
func (s *Store) PlanImport(i *Import) (bool, error) {
	if ok, err := s.hasTable("ingested"); err != nil || !ok {
		if err != nil {
			return false, err
		}
		if i.Project == "" {
			return true, nil
		}
		if ok, err = s.hasTable("projects"); err != nil || !ok {
			return i.Project == DefaultProject, err
		}
		return s.importable(i.Project)
	}
	var digest string
	err := s.db.QueryRow("SELECT exchange_id,digest FROM ingested WHERE source=? AND session_id=? AND turn_id=?", i.Source, i.Session, i.Turn).Scan(&i.known, &digest)
	if err == nil {
		if digest == i.Digest {
			return false, nil
		}
		if ok, err := s.replaced(i); !ok || err != nil {
			return false, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	} else if copied, err := s.copied(i); copied || err != nil {
		return false, err
	}
	if i.Project != "" {
		return s.importable(i.Project)
	}
	err = s.db.QueryRow("SELECT project FROM ingest_projects WHERE folder=?", i.Folder).Scan(&i.Project)
	if errors.Is(err, sql.ErrNoRows) {
		i.Project = envelope.NewID("pr")
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return s.importable(i.Project)
}

func (i Import) claim(tx *sql.Tx, es []envelope.Envelope) error {
	if len(es) != 1 || es[0].Identity.ParentExchangeID != i.Previous || es[0].Context.Project != i.Project || !persistent(es[0].Context.MemoryLevel) {
		return errors.New("importazione non valida")
	}
	var prev string
	err := tx.QueryRow("SELECT exchange_id FROM ingested WHERE source=? AND session_id=? AND turn_id=?", i.Source, i.Session, i.Turn).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if prev != i.known {
		return ErrConflict
	}
	var exists bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)", i.Project).Scan(&exists); err != nil || exists {
		return err
	}
	if _, err = tx.Exec("INSERT INTO projects(id,name,cloud) VALUES(?,?,'ask')", i.Project, filepath.Base(i.Folder)); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO ingest_projects VALUES(?,?)", i.Folder, i.Project)
	return err
}

// inherit porta sullo scambio nuovo ciò che l'utente ha deciso su quello sostituito:
// conservazione a lungo termine, categoria scelta, tipo e riservatezza dei file.
func inherit(tx *sql.Tx, previous string, e envelope.Envelope) error {
	if _, err := tx.Exec(`UPDATE states SET level='longterm' WHERE id=? AND until IS NULL
 AND EXISTS(SELECT 1 FROM states WHERE id=? AND until IS NULL AND level='longterm')`, e.Identity.ExchangeID, previous); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO classification(id,category,chosen,kind) SELECT ?,CASE WHEN chosen=1 THEN category END,chosen,kind
 FROM classification WHERE id=? AND (chosen=1 OR kind<>'')`, e.Identity.ExchangeID, previous); err != nil {
		return err
	}
	for path, refs := range map[string][]envelope.FileRef{"$.data.inputs": e.Data.Inputs, "$.data.outputs": e.Data.Outputs} {
		for _, r := range refs {
			if _, err := tx.Exec(`UPDATE files SET private=1 WHERE id=? AND EXISTS(SELECT 1 FROM exchanges x,json_each(x.envelope,?) j
 JOIN files f ON f.id=json_extract(j.value,'$.file_id') WHERE x.id=? AND f.private=1)`, r.FileID, path, previous); err != nil {
				return err
			}
		}
	}
	return nil
}

// replace mette lo scambio nuovo al posto del precedente. Chiude le teste senza
// cancellare nodi, busta o provenienza. Restano aperti i file a lungo termine,
// quelli usati da altri dati correnti e ciò da cui derivano, gli allegati e il
// contesto: allo scambio appartengono solo la richiesta e ciò che ha prodotto.
func replace(tx *sql.Tx, rev int64, previous string, e envelope.Envelope) error {
	if err := inherit(tx, previous, e); err != nil {
		return err
	}
	_, err := tx.Exec(`WITH RECURSIVE old(id) AS (
 SELECT json_extract(value,'$.file_id') FROM exchanges,json_each(envelope,'$.data.inputs') WHERE exchanges.id=?1 AND json_extract(value,'$.role')='prompt'
 UNION SELECT json_extract(value,'$.file_id') FROM exchanges,json_each(envelope,'$.data.outputs') WHERE exchanges.id=?1),
 keep(id) AS (
 SELECT old.id FROM old JOIN states USING(id) WHERE until IS NULL AND level='longterm' UNION
 SELECT old.id FROM old JOIN edges ON dst=old.id JOIN states ON states.id=src AND until IS NULL
 WHERE src<>?1 AND src NOT IN (SELECT id FROM old) UNION
 SELECT dst FROM keep JOIN edges ON src=keep.id AND kind='derived_from' WHERE dst IN (SELECT id FROM old))
 UPDATE states SET until=?2 WHERE until IS NULL AND (id=?1 OR
 version=1 AND id IN (SELECT id FROM old) AND id NOT IN (SELECT id FROM keep))`, previous, rev)
	return err
}

func (i Import) publish(tx *sql.Tx, rev int64, e envelope.Envelope) error {
	if i.Previous != "" {
		if err := replace(tx, rev, i.Previous, e); err != nil {
			return err
		}
	}
	for _, t := range i.Touched {
		if err := t.link(tx, i.Project, e.Identity.ExchangeID); err != nil {
			return err
		}
	}
	if i.known != "" {
		if _, err := tx.Exec("DELETE FROM engine_usage WHERE exchange_id=? AND call_id=?", i.known, cliCallPrefix+i.known); err != nil {
			return err
		}
	}
	o := e.Outcome
	end := o.EndedAt.UTC().Format(time.RFC3339Nano)
	_, err := tx.Exec(`INSERT INTO ingested VALUES(?,?,?,?,?,?,?) ON CONFLICT(source,session_id,turn_id) DO UPDATE SET
 exchange_id=excluded.exchange_id,digest=excluded.digest,files=excluded.files,ended_at=excluded.ended_at`, i.Source, i.Session, i.Turn, e.Identity.ExchangeID, i.Digest, i.Files, end)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO engine_usage(transaction_id,exchange_id,engine,model,started_at,ended_at,status,input_tokens,output_tokens,estimated,amount,currency,basis,error,call_id)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,'',?)`, e.Identity.TransactionID, e.Identity.ExchangeID, e.Execution.Engine, e.Execution.Model, o.StartedAt.UTC().Format(time.RFC3339Nano), end, o.Status, o.Usage.InputTokens, o.Usage.OutputTokens, o.Usage.Estimated, o.Cost.Amount, o.Cost.Currency, o.Cost.Basis, cliCallPrefix+e.Identity.ExchangeID)
	return err
}

type IngestStatus struct {
	Source  string `json:"source"`
	Session string `json:"session"`
	Turn    string `json:"turn"`
	Ended   string `json:"ended_at"`
	Errors  string `json:"errors"`
	// File indicati dai turni e non presi: quanti per motivo e quali.
	Skipped      map[string]int `json:"skipped,omitempty"`
	SkippedFiles []SkippedFile  `json:"skipped_files,omitempty"`
}

type SkippedFile struct {
	Session string `json:"session"`
	Turn    string `json:"turn"`
	Path    string `json:"path"`
	Reason  string `json:"reason"`
}

// ProjectFolders elenca le cartelle a cui l'importazione ha dato questo progetto.
func (s *Store) ProjectFolders(project string) ([]string, error) {
	if ok, err := s.hasTable("ingest_projects"); err != nil || !ok {
		return nil, err
	}
	rows, err := s.db.Query("SELECT folder FROM ingest_projects WHERE project=?", project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var folder string
		if err = rows.Scan(&folder); err != nil {
			return nil, err
		}
		list = append(list, folder)
	}
	return list, rows.Err()
}

func (s *Store) IngestStatus(source string) (IngestStatus, error) {
	x := IngestStatus{Source: source}
	if ok, err := s.hasTable("ingest_status"); !ok || err != nil {
		return x, err
	}
	err := s.db.QueryRow(`SELECT coalesce(session_id,''),coalesce(turn_id,''),coalesce(ended_at,''),coalesce((SELECT errors FROM ingest_status WHERE source=?1),'')
 FROM (SELECT 1) LEFT JOIN ingested ON source=?1 ORDER BY ended_at DESC LIMIT 1`, source).Scan(&x.Session, &x.Turn, &x.Ended, &x.Errors)
	if err != nil {
		return x, err
	}
	rows, err := s.db.Query(`SELECT session_id,turn_id,json_extract(value,'$.Path'),json_extract(value,'$.Skipped') FROM ingested,json_each(files)
 WHERE source=? AND json_extract(value,'$.Skipped')<>'' ORDER BY ingested.ended_at DESC,json_each.key`, source)
	if err != nil {
		return x, err
	}
	defer rows.Close()
	for rows.Next() {
		var f SkippedFile
		if err = rows.Scan(&f.Session, &f.Turn, &f.Path, &f.Reason); err != nil {
			return x, err
		}
		if x.Skipped == nil {
			x.Skipped = map[string]int{}
		}
		x.Skipped[f.Reason]++
		x.SkippedFiles = append(x.SkippedFiles, f)
	}
	return x, rows.Err()
}
func (s *Store) IngestErrors(source, msg string) error {
	_, err := s.db.Exec("INSERT INTO ingest_status VALUES(?,?) ON CONFLICT(source) DO UPDATE SET errors=excluded.errors WHERE errors<>excluded.errors", source, msg)
	return err
}
