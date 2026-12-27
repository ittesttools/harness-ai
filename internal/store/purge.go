package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"
)

// Purge descrive cosa viene eliminato definitivamente dall'archivio.
type Purge struct {
	IDs       []string `json:"ids"`
	Files     int      `json:"files"`
	Exchanges int      `json:"exchanges"`
	Bytes     int64    `json:"bytes"`
}

// ErrChanged viene restituito quando l'elenco calcolato non è più quello atteso.
var ErrChanged = errors.New("l'elenco è cambiato: ripetere l'anteprima")

// queryer è la parte minima di *sql.DB e *sql.Tx usata dal calcolo.
type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// Purgeable calcola in sola lettura quali dati si possono eliminare definitivamente.
func (s *Store) Purgeable(before time.Time) (Purge, error) {
	return purgeable(s.db, before)
}

func purgeable(q queryer, before time.Time) (Purge, error) {
	at, err := revisionTimes(q)
	if err != nil {
		return Purge{}, err
	}
	known, open, closed := map[string]bool{}, map[string]bool{}, map[string][]int64{}
	// Un nodo senza stati è tenuto: non si sa a che cosa serva.
	rows, err := q.Query("SELECT nodes.id,states.id IS NULL,until FROM nodes LEFT JOIN states ON states.id=nodes.id")
	if err != nil {
		return Purge{}, err
	}
	for rows.Next() {
		var id string
		var stateless bool
		var until sql.NullInt64
		if err = rows.Scan(&id, &stateless, &until); err != nil {
			rows.Close()
			return Purge{}, err
		}
		known[id] = true
		if until.Valid && !stateless {
			closed[id] = append(closed[id], until.Int64)
		} else {
			open[id] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Purge{}, err
	}
	kept, purge := map[string]bool{}, map[string]bool{}
	for id := range known {
		if open[id] {
			kept[id] = true
			continue
		}
		// Conta l'ultimo stato di chiusura: se è recente il dato è tenuto.
		var last int64
		for _, r := range closed[id] {
			if r > last {
				last = r
			}
		}
		t, ok := at[last]
		if !ok || !t.Before(before) {
			kept[id] = true
			continue
		}
		purge[id] = true
	}
	// Ampiezza dai tenuti: un output conservato tiene la sua busta e viceversa.
	adj := map[string][]string{}
	rows, err = q.Query("SELECT src,dst,kind FROM edges")
	if err != nil {
		return Purge{}, err
	}
	for rows.Next() {
		var src, dst, kind string
		if err = rows.Scan(&src, &dst, &kind); err != nil {
			rows.Close()
			return Purge{}, err
		}
		adj[src] = append(adj[src], dst)
		if kind == "generated" {
			adj[dst] = append(adj[dst], src)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Purge{}, err
	}
	queue := make([]string, 0, len(kept))
	for id := range kept {
		queue = append(queue, id)
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, next := range adj[id] {
			if kept[next] {
				continue
			}
			kept[next] = true
			queue = append(queue, next)
		}
	}
	for id := range purge {
		if kept[id] {
			delete(purge, id)
		}
	}
	type ver struct {
		sha  string
		size int64
	}
	vers := map[string][]ver{}
	rows, err = q.Query("SELECT id,sha256,size FROM file_versions")
	if err != nil {
		return Purge{}, err
	}
	for rows.Next() {
		var id, sha string
		var size int64
		if err = rows.Scan(&id, &sha, &size); err != nil {
			rows.Close()
			return Purge{}, err
		}
		vers[id] = append(vers[id], ver{sha: sha, size: size})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Purge{}, err
	}
	shared := map[string]bool{}
	for id, list := range vers {
		if purge[id] {
			continue
		}
		for _, v := range list {
			shared[v.sha] = true
		}
	}
	counted := map[string]bool{}
	var bytes int64
	for id, list := range vers {
		if !purge[id] {
			continue
		}
		for _, v := range list {
			if shared[v.sha] || counted[v.sha] {
				continue
			}
			counted[v.sha] = true
			bytes += v.size
		}
	}
	ids := make([]string, 0, len(purge))
	for id := range purge {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := Purge{IDs: ids, Bytes: bytes}
	rows, err = q.Query("SELECT id FROM files")
	if err != nil {
		return Purge{}, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return Purge{}, err
		}
		if purge[id] {
			out.Files++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Purge{}, err
	}
	rows, err = q.Query("SELECT id FROM exchanges")
	if err != nil {
		return Purge{}, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return Purge{}, err
		}
		if purge[id] {
			out.Exchanges++
		}
	}
	return out, rows.Err()
}

func revisionTimes(q queryer) (map[int64]time.Time, error) {
	rows, err := q.Query("SELECT revision,created_at FROM revisions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]time.Time{}
	for rows.Next() {
		var rev int64
		var at string
		if err = rows.Scan(&rev, &at); err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			return nil, err
		}
		out[rev] = t
	}
	return out, rows.Err()
}

// Purge elimina definitivamente i dati calcolati, se l'elenco coincide con expected.
func (s *Store) Purge(before time.Time, expected []string) (Purge, error) {
	if len(expected) == 0 {
		return Purge{}, errors.New("elenco di eliminazione vuoto")
	}
	want := slices.Clone(expected)
	slices.Sort(want)
	want = slices.Compact(want)
	raw, err := json.Marshal(want)
	if err != nil {
		return Purge{}, err
	}
	release, err := s.Maintenance()
	if err != nil {
		return Purge{}, err
	}
	defer release()
	// Prima delle cancellazioni: vale anche se il processo muore subito dopo.
	_, statErr := os.Lstat(s.reclaimMark())
	pending := statErr == nil
	if err = os.WriteFile(s.reclaimMark(), nil, 0o600); err != nil {
		return Purge{}, err
	}
	var out Purge
	err = s.write(func(tx *sql.Tx) error {
		p, err := purgeable(tx, before)
		if err != nil {
			return err
		}
		if !slices.Equal(p.IDs, want) {
			return ErrChanged
		}
		out = p
		return purgeRows(tx, string(raw))
	})
	if err != nil {
		// Nulla è stato tolto: non c'è spazio da recuperare.
		if !pending {
			os.Remove(s.reclaimMark())
		}
		return Purge{}, err
	}
	if err = s.reclaim(); err != nil {
		return out, fmt.Errorf("%w (%w)", ErrReclaim, err)
	}
	return out, nil
}

// reclaim toglie dal disco ciò che le cancellazioni hanno solo liberato.
func (s *Store) reclaim() error {
	if err := s.exclusive(s.recoverBackups); err != nil {
		return err
	}
	// Le copie precedenti a un aggiornamento contengono ancora i dati eliminati.
	if err := s.dropOld(); err != nil {
		return err
	}
	if _, err := s.GC(); err != nil {
		return err
	}
	for _, q := range []string{"INSERT INTO exchange_fts(exchange_fts) VALUES('optimize')", "INSERT INTO file_fts(file_fts) VALUES('optimize')", "VACUUM"} {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	var busy, size, done int
	if err := s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &size, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("archivio in uso")
	}
	return os.Remove(s.reclaimMark())
}

// purgeRows cancella nell'ordine giusto per le chiavi esterne. Transazioni,
// eventi e consumi restano, perché non contengono testi.
func purgeRows(tx *sql.Tx, raw string) error {
	if _, err := tx.Exec("UPDATE jobs SET request='{}', title='' WHERE exchange_id IN (SELECT value FROM json_each(?))", raw); err != nil {
		return err
	}
	// Un rilancio non riuscito conserva l'inizio della richiesta di partenza.
	// Quelli in attesa tengono la richiesta, che cita solo l'identificativo.
	if _, err := tx.Exec(`UPDATE jobs SET title='', request=CASE WHEN status IN (?,?) THEN request ELSE '{}' END WHERE json_valid(request)
		AND json_extract(request,'$.parent') IN (SELECT value FROM json_each(?))`, JobQueued, JobRunning, raw); err != nil {
		return err
	}
	stmts := []struct {
		q string
		n int
	}{
		{"UPDATE ingested SET files='[]' WHERE exchange_id IN (SELECT value FROM json_each(?))", 1},
		// Una proposta cita ciò che si elimina: se ne va con le sue fonti.
		{"DELETE FROM proposals WHERE id IN (SELECT proposal FROM proposal_sources WHERE id IN (SELECT value FROM json_each(?)))", 1},
		{"DELETE FROM exchange_fts WHERE rowid IN (SELECT fts_rowid FROM exchanges WHERE id IN (SELECT value FROM json_each(?)))", 1},
		{"DELETE FROM exchanges WHERE id IN (SELECT value FROM json_each(?))", 1},
		{"DELETE FROM edges WHERE src IN (SELECT value FROM json_each(?)) OR dst IN (SELECT value FROM json_each(?))", 2},
		{"DELETE FROM states WHERE id IN (SELECT value FROM json_each(?))", 1},
		{"DELETE FROM file_versions WHERE id IN (SELECT value FROM json_each(?))", 1},
		{"DELETE FROM files WHERE id IN (SELECT value FROM json_each(?))", 1},
		{"DELETE FROM nodes WHERE id IN (SELECT value FROM json_each(?))", 1},
	}
	for _, st := range stmts {
		args := make([]any, st.n)
		for i := range args {
			args[i] = raw
		}
		if _, err := tx.Exec(st.q, args...); err != nil {
			return err
		}
	}
	_, err := newRevision(tx, "purge", nil, nil)
	return err
}
