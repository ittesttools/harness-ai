package store

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Viste di sola lettura per il server. Un elenco di progetti vuoto = tutti.

// hiddenNodes prepara la tabella hidden(id,v): i dati di progetti diversi da
// quelli in ?1 e tutto ciò che ne deriva, lungo input e rilanci. Chi non vede
// un progetto non deve ricavarne nulla nemmeno da un dato nato altrove.
const hiddenNodes = `WITH RECURSIVE hidden(id,v) AS (
 SELECT id,version FROM nodes WHERE json_array_length(?1)>0 AND project NOT IN (SELECT value FROM json_each(?1))
 UNION SELECT src,sv FROM hidden CROSS JOIN edges ON dst=id AND dv=v) `

func jsonList(list []string) string {
	if list == nil {
		list = []string{}
	}
	raw, _ := json.Marshal(list)
	return string(raw)
}

type Counts struct {
	Projects  int64 `json:"projects"`
	Exchanges int64 `json:"exchanges"`
	Files     int64 `json:"files"`
	Jobs      int64 `json:"jobs"`
}

func (s *Store) Counts(projects []string) (Counts, error) {
	var c Counts
	err := s.db.QueryRow(hiddenNodes+`, heads(version) AS (
 SELECT version FROM states WHERE until IS NULL AND (id,version) NOT IN (SELECT id,v FROM hidden))
 SELECT (SELECT count(*) FROM projects WHERE json_array_length(?1)=0 OR id IN (SELECT value FROM json_each(?1))),
 (SELECT count(*) FROM heads WHERE version=0),(SELECT count(*) FROM heads WHERE version>0),
 (SELECT count(*) FROM jobs WHERE `+jobVisible+`)`, jsonList(projects)).
		Scan(&c.Projects, &c.Exchanges, &c.Files, &c.Jobs)
	return c, err
}

// DiskBytes somma database e contenuti. I contenuti si contano dal registro,
// senza percorrere la cartella a ogni richiesta.
func (s *Store) DiskBytes() (int64, error) {
	var total int64
	if err := s.db.QueryRow("SELECT coalesce(sum(size),0) FROM (SELECT DISTINCT sha256,size FROM file_versions)").Scan(&total); err != nil {
		return 0, err
	}
	for _, name := range []string{"harness.db", "harness.db-wal"} {
		info, err := os.Stat(filepath.Join(s.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		total += info.Size()
	}
	return total, nil
}

// TransactionTitles descrive le transazioni con la richiesta o, se manca, con
// il nome di un file. Ciò che è stato scartato non compare.
func (s *Store) TransactionTitles() (map[string]string, error) {
	return s.pairs(`SELECT r.transaction_id,coalesce(substr(x.prompt,1,120),v.name,'')
 FROM revisions r JOIN nodes n ON n.revision=r.revision JOIN states s ON s.id=n.id AND s.version=n.version AND s.until IS NULL
 LEFT JOIN exchanges e ON e.id=n.id LEFT JOIN exchange_fts x ON x.rowid=e.fts_rowid
 LEFT JOIN file_versions v ON v.id=n.id AND v.version=n.version
 WHERE r.transaction_id IS NOT NULL ORDER BY n.version DESC,n.id DESC`)
}

// wholeRevisions sono le revisioni che hanno aggiunto dati, tutti visibili.
const wholeRevisions = `SELECT revision FROM nodes EXCEPT SELECT revision FROM nodes JOIN hidden ON nodes.id=hidden.id AND version=v`

// ProjectRevisions dice quali revisioni può vedere chi è limitato ai progetti.
func (s *Store) ProjectRevisions(projects []string) (map[int64]bool, error) {
	rows, err := s.db.Query(hiddenNodes+wholeRevisions, jsonList(projects))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var rev int64
		if err = rows.Scan(&rev); err != nil {
			return nil, err
		}
		out[rev] = true
	}
	return out, rows.Err()
}

// VisibleIDs elenca i dati correnti che i progetti possono vedere.
func (s *Store) VisibleIDs(projects []string) (map[string]bool, error) {
	rows, err := s.db.Query(hiddenNodes+`SELECT id FROM states WHERE until IS NULL AND (id,version) NOT IN (SELECT id,v FROM hidden)`, jsonList(projects))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// pairs raccoglie coppie chiave-valore; una chiave ripetuta tiene l'ultima.
func (s *Store) pairs(query string) (map[string]string, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err = rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// HasExchanges distingue l'eliminazione definitiva dal semplice scarto.
func (s *Store) HasExchanges(ids []string) (bool, error) {
	var ok bool
	err := s.db.QueryRow("SELECT count(*)=? FROM exchanges WHERE id IN (SELECT value FROM json_each(?))", len(ids), jsonList(ids)).Scan(&ok)
	return ok, err
}
