package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"mime"
	"strings"
	"unicode/utf8"

	"harness/internal/envelope"
)

type File struct {
	ID           string   `json:"id"`
	Version      int64    `json:"version"`
	Project      string   `json:"project"`
	Folder       string   `json:"folder"` // percorso logico senza barre ai lati, vuoto = radice
	Name         string   `json:"name"`
	MediaType    string   `json:"media_type"`
	Level        string   `json:"level"`
	Labels       []string `json:"labels"`
	SHA256       string   `json:"sha256"`
	Size         int64    `json:"size"`
	RestoredFrom int64    `json:"-"` // versione da cui sono copiati i dati
}

func (f File) Ref(role string) envelope.FileRef {
	return envelope.FileRef{FileID: f.ID, Version: f.Version, Role: role, MediaType: f.MediaType}
}
func (f File) StageName() string { return fmt.Sprintf("%s.%d", f.ID, f.Version) }

type Batch struct {
	Import     *Import
	Approval   *Approval
	Observed   []Touched // trovati visitando le cartelle, con scambi già in archivio
	Files      []File
	Exchanges  []envelope.Envelope
	Effects    []Effect
	Job        string // lavoro della coda da chiudere con questo commit
	Checkpoint func(string) error
}

const (
	AfterBlobs   = "after_blobs"
	MidDatabase  = "mid_database"
	BeforeCommit = "before_commit"
)

func (b Batch) check(point string) error {
	if b.Checkpoint != nil {
		return b.Checkpoint(point)
	}
	return nil
}
func persistent(level string) bool { return level == "project" || level == "longterm" }

// NextVersion non riutilizza i numeri dei rami abbandonati da Restore.
func (w *Workspace) NextVersion(id string) (int64, error) {
	var v int64
	err := w.s.db.QueryRow("SELECT coalesce(max(version),0)+1 FROM nodes WHERE id=? AND revision<=?", id, w.snapshot).Scan(&v)
	return v, err
}

func (w *Workspace) Commit(b Batch) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owner == nil {
		return 0, ErrClosed
	}
	// Se anche la registrazione del rollback fallisce, lascia il workspace
	// recuperabile all'avvio senza mantenere un lock su un'operazione conclusa.
	defer func() {
		if w.owner != nil {
			w.owner.Close()
			w.owner = nil
		}
	}()
	var rev int64
	err := w.s.exclusive(func() error {
		abort := func(err error) error {
			return errors.Join(err, w.abort(Recorded(err)), w.s.removeUnused(b.Files))
		}
		if err := w.prepare(b); err != nil {
			return abort(err)
		}
		err := w.s.write(func(tx *sql.Tx) error {
			var err error
			kind := "commit"
			if len(b.Observed) > 0 {
				kind = revisionObserved
			}
			rev, err = newRevision(tx, kind, w.id, nil)
			if err != nil {
				return err
			}
			if b.Import != nil {
				if err = b.Import.claim(tx, b.Exchanges); err != nil {
					return err
				}
			}
			if b.Approval != nil {
				if err = b.Approval.claim(tx, b.Exchanges); err != nil {
					return err
				}
			}
			if err = w.files(tx, rev, b.Files); err != nil {
				return err
			}
			for _, t := range b.Observed {
				if err = t.observe(tx); err != nil {
					return err
				}
			}
			if err = b.check(MidDatabase); err != nil {
				return err
			}
			for _, e := range b.Exchanges {
				if persistent(e.Context.MemoryLevel) {
					if err = w.exchange(tx, rev, e); err != nil {
						return err
					}
				}
			}
			if b.Import != nil {
				if err = b.Import.publish(tx, rev, b.Exchanges[0]); err != nil {
					return err
				}
			}
			if b.Approval != nil {
				if err = b.Approval.publish(tx, rev, b.Exchanges[0]); err != nil {
					return err
				}
			}
			for _, effect := range b.Effects {
				if err = insertEffect(tx, w.id, effect); err != nil {
					return err
				}
			}
			if b.Job != "" {
				if err = finishJob(tx, b.Job, w.id, b.lastExchange()); err != nil {
					return err
				}
			}
			if err = w.s.indexFiles(tx, rev); err != nil {
				return err
			}
			if err = w.finish(tx, "committed", ""); err != nil {
				return err
			}
			return b.check(BeforeCommit)
		})
		if err != nil {
			return abort(err)
		}
		w.saveMetrics()
		w.cleanup()
		return nil
	})
	if err != nil {
		return 0, err
	}
	return rev, nil
}

// lastExchange è lo scambio da aprire alla fine, vuoto se non resta in memoria.
func (b Batch) lastExchange() string {
	id := ""
	for _, e := range b.Exchanges {
		if persistent(e.Context.MemoryLevel) {
			id = e.Identity.ExchangeID
		}
	}
	return id
}

// CheckRetention impedisce di eliminare un generatore o un input prima
// dei suoi prodotti. I nodi già salvati sono verificati anche in SQLite.
func (b Batch) CheckRetention() error {
	type key struct {
		id      string
		version int64
	}
	lifetime := func(level string) int {
		switch level {
		case "step":
			return 1
		case "operation":
			return 2
		default:
			return 3
		}
	}
	levels := map[key]int{}
	for _, f := range b.Files {
		levels[key{f.ID, f.Version}] = lifetime(f.Level)
	}
	for _, e := range b.Exchanges {
		levels[key{e.Identity.ExchangeID, 0}] = lifetime(e.Context.MemoryLevel)
	}
	for _, e := range b.Exchanges {
		keep := lifetime(e.Context.MemoryLevel)
		if parent, ok := levels[key{e.Identity.ParentExchangeID, 0}]; ok && parent < keep {
			return ErrReferenced
		}
		for _, r := range e.Data.Inputs {
			if input, ok := levels[key{r.FileID, r.Version}]; ok && input < keep {
				return ErrReferenced
			}
		}
		for _, r := range e.Data.Outputs {
			if levels[key{r.FileID, r.Version}] != keep {
				return ErrReferenced
			}
		}
	}
	return nil
}

func (w *Workspace) prepare(b Batch) error {
	if err := b.CheckRetention(); err != nil {
		return err
	}
	for _, e := range b.Exchanges {
		if err := e.Validate(); err != nil {
			return err
		}
		if e.Identity.TransactionID != w.id {
			return errors.New("scambio di un'altra transazione")
		}
	}
	for i := range b.Files {
		f := &b.Files[i]
		if !envelope.ValidID(f.ID, "fl") || f.Version <= 0 || !envelope.ValidID(f.Project, "pr") || strings.TrimSpace(f.Name) == "" || strings.TrimSpace(f.MediaType) == "" {
			return errors.New("metadati del file non validi")
		}
		var err error
		if f.Folder, f.Name, err = CleanPath(f.Folder, f.Name); err != nil {
			return err
		}
		if f.Level == "step" || f.Level == "operation" {
			continue
		}
		if !persistent(f.Level) {
			return errors.New("livello non valido")
		}
		if err := w.s.install(w.StagePath(*f), f); err != nil {
			return err
		}
	}
	return b.check(AfterBlobs)
}

func node(tx *sql.Tx, id string, v int64, project, level string, rev int64) error {
	if _, err := tx.Exec("INSERT INTO nodes VALUES(?,?,?,?)", id, v, project, rev); err != nil {
		return err
	}
	_, err := tx.Exec("INSERT INTO states(id,version,level,since) VALUES(?,?,?,?)", id, v, level, rev)
	return err
}
func edge(tx *sql.Tx, src string, sv int64, dst string, dv int64, kind string) error {
	_, err := tx.Exec("INSERT INTO edges VALUES(?,?,?,?,?) ON CONFLICT(src,sv,dst,dv,kind) DO NOTHING", src, sv, dst, dv, kind)
	return err
}

func (w *Workspace) files(tx *sql.Tx, rev int64, files []File) error {
	for _, f := range files {
		if !persistent(f.Level) {
			continue
		}
		var prev, since, maxV int64
		var project string
		err := tx.QueryRow(`SELECT version,since,project FROM states JOIN files USING(id) WHERE id=? AND until IS NULL`, f.ID).Scan(&prev, &since, &project)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err = tx.QueryRow("SELECT coalesce(max(version),0) FROM file_versions WHERE id=?", f.ID).Scan(&maxV); err != nil {
			return err
		}
		if (since > w.snapshot && since != rev) || f.Version != maxV+1 || (prev == 0 && maxV != 0) {
			return ErrConflict
		}
		switch {
		case prev == 0:
			_, err = tx.Exec("INSERT INTO files(id,project) VALUES(?,?)", f.ID, f.Project)
		case project != f.Project:
			return errors.New("progetto del file diverso")
		case since == rev:
			// Più scritture nello stesso commit: solo l'ultima è in testa.
			_, err = tx.Exec("DELETE FROM states WHERE id=? AND since=?", f.ID, rev)
		default:
			_, err = tx.Exec("UPDATE states SET until=? WHERE id=? AND until IS NULL", rev, f.ID)
		}
		if err != nil {
			return err
		}
		if err = node(tx, f.ID, f.Version, f.Project, f.Level, rev); err != nil {
			return err
		}
		versionLabels, private := labelsForVersion(f.Labels)
		if private {
			if _, err = tx.Exec("UPDATE files SET private=1 WHERE id=?", f.ID); err != nil {
				return err
			}
		}
		labels, err := json.Marshal(versionLabels)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO file_versions VALUES(?,?,?,?,?,?,?)", f.ID, f.Version, f.Name, f.MediaType, string(labels), f.SHA256, f.Size); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO file_paths(id,version,folder,service)
 SELECT ?1,?2,?3,coalesce(max(service),0) FROM file_paths WHERE id=?1`, f.ID, f.Version, f.Folder); err != nil {
			return err
		}
		if prev > 0 {
			if err = edge(tx, f.ID, f.Version, f.ID, prev, "derived_from"); err != nil {
				return err
			}
		}
		if f.RestoredFrom != 0 && f.RestoredFrom != prev {
			var sha string
			if err = tx.QueryRow("SELECT sha256 FROM file_versions WHERE id=? AND version<? AND version=?", f.ID, f.Version, f.RestoredFrom).Scan(&sha); err != nil {
				return err
			}
			if sha != f.SHA256 {
				return ErrConflict
			}
			if err = edge(tx, f.ID, f.Version, f.ID, f.RestoredFrom, "derived_from"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Un rilancio tra progetti può riusare solo gli input esatti del genitore.
func inputsJSON(e envelope.Envelope) string {
	raw, _ := json.Marshal(e.Data.Inputs)
	return string(raw)
}

func (w *Workspace) exchange(tx *sql.Tx, rev int64, e envelope.Envelope) error {
	id, project := e.Identity.ExchangeID, e.Context.Project
	if err := node(tx, id, 0, project, e.Context.MemoryLevel, rev); err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO exchanges(id,engine,envelope) VALUES(?,?,?)", id, e.Execution.Engine, string(raw)); err != nil {
		return err
	}
	parent := e.Identity.ParentExchangeID
	if parent != "" {
		var ok bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM states JOIN nodes USING(id,version)
 WHERE id=? AND until IS NULL AND (revision<=? OR revision=?) AND
 (project=? OR json_extract((SELECT envelope FROM exchanges WHERE id=?),'$.data.inputs')=json(?)))`, parent, w.snapshot, rev, project, parent, inputsJSON(e)).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok || parent == id {
			return ErrReferenced
		}
		if err = edge(tx, id, 0, parent, 0, "derived_from"); err != nil {
			return err
		}
	}
	var prompt, response string
	for side, refs := range [][]envelope.FileRef{e.Data.Inputs, e.Data.Outputs} {
		for _, r := range refs {
			var hash string
			var created int64
			err = tx.QueryRow(`SELECT sha256,revision FROM file_versions JOIN nodes USING(id,version)
 WHERE id=? AND version=? AND (project=? OR (?=0 AND EXISTS(
 SELECT 1 FROM edges WHERE src=? AND sv=0 AND dst=? AND dv=? AND kind='used'))
 -- Il contesto può venire da uno scambio a lungo termine di un altro progetto.
 OR (?='context' AND EXISTS(SELECT 1 FROM edges JOIN states x ON x.until IS NULL AND x.level='longterm' AND x.version=0
 AND (kind='used' AND src=x.id AND sv=0 AND dst=file_versions.id AND dv=file_versions.version
 OR kind='generated' AND src=file_versions.id AND sv=file_versions.version AND dst=x.id AND dv=0))))
 AND media_type=? AND EXISTS(SELECT 1 FROM states WHERE id=? AND until IS NULL)`, r.FileID, r.Version, project, side, parent, r.FileID, r.Version, contextRole(side, r), r.MediaType, r.FileID).Scan(&hash, &created)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: %s v%d", ErrReferenced, r.FileID, r.Version)
			}
			if err != nil {
				return err
			}
			if side == 0 {
				if created > w.snapshot && created != rev {
					return ErrConflict
				}
				err = edge(tx, id, 0, r.FileID, r.Version, "used")
			} else {
				if created != rev {
					return errors.New("output esterno alla transazione")
				}
				if err = edge(tx, r.FileID, r.Version, id, 0, "generated"); err != nil {
					return err
				}
				for _, in := range e.Data.Inputs {
					if err = edge(tx, r.FileID, r.Version, in.FileID, in.Version, "derived_from"); err != nil {
						return err
					}
				}
			}
			if err != nil {
				return err
			}
			if side == 0 && r.Role == "prompt" || side == 1 && r.Role == "response" {
				if _, err = tx.Exec("UPDATE file_paths SET service=1 WHERE id=? AND version=?", r.FileID, r.Version); err != nil {
					return err
				}
			}
			if (side == 0 && r.Role == "prompt" || side == 1 && r.Role == "response") && TextMedia(r.MediaType) {
				data, err := w.s.readBlob(hash)
				if err != nil {
					return err
				}
				if side == 0 {
					if utf8.Valid(data) {
						prompt = string(data)
					}
				} else {
					if utf8.Valid(data) {
						response = string(data)
					}
				}
			}
		}
	}
	var cycle bool
	err = tx.QueryRow(`WITH RECURSIVE ancestors(id,v) AS (
 SELECT dst,dv FROM edges WHERE src=? AND sv=0 UNION
 SELECT dst,dv FROM edges JOIN ancestors ON src=id AND sv=v)
 SELECT EXISTS(SELECT 1 FROM ancestors WHERE id=?)`, id, id).Scan(&cycle)
	if err != nil {
		return err
	}
	if cycle {
		return errors.New("ciclo nella provenienza")
	}
	insert, err := tx.Exec("INSERT INTO exchange_fts VALUES(?,?,?)", id, prompt, response)
	if err != nil {
		return err
	}
	rowid, err := insert.LastInsertId()
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE exchanges SET fts_rowid=? WHERE id=?", rowid, id)
	return err
}

func contextRole(side int, r envelope.FileRef) string {
	if side == 0 {
		return r.Role
	}
	return ""
}

// TextMedia riconosce i tipi che contengono testo.
func TextMedia(value string) bool {
	media, _, err := mime.ParseMediaType(value)
	return err == nil && (strings.HasPrefix(media, "text/") || media == "application/json" || media == "application/xml" || media == "application/javascript" || strings.HasSuffix(media, "+json") || strings.HasSuffix(media, "+xml"))
}
