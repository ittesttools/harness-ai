package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

type Revision struct {
	Revision      int64  `json:"revision"`
	CreatedAt     string `json:"created_at"`
	Kind          string `json:"kind"`
	TransactionID string `json:"transaction_id,omitempty"`
	RestoredFrom  *int64 `json:"restored_from,omitempty"`
}
type Transaction struct {
	ID        string `json:"id"`
	Snapshot  int64  `json:"snapshot"`
	Status    string `json:"status"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (s *Store) Revisions() ([]Revision, error) {
	rows, err := s.db.Query("SELECT revision,created_at,kind,coalesce(transaction_id,''),restored_from FROM revisions ORDER BY revision DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Revision
	for rows.Next() {
		var r Revision
		if err = rows.Scan(&r.Revision, &r.CreatedAt, &r.Kind, &r.TransactionID, &r.RestoredFrom); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}
func (s *Store) Transactions() ([]Transaction, error) { return s.TransactionsFor(nil, -1) }

// TransactionsFor elenca le più recenti tra quelle visibili ai progetti; un
// limite negativo le comprende tutte. Una transazione senza dati, per esempio
// annullata, non dice di quale progetto fosse: la vede solo chi vede tutto.
func (s *Store) TransactionsFor(projects []string, limit int) ([]Transaction, error) {
	rows, err := s.db.Query(hiddenNodes+`SELECT id,snapshot,status,started_at,coalesce(ended_at,''),coalesce(error,'') FROM transactions
 WHERE json_array_length(?1)=0 OR id IN (SELECT transaction_id FROM revisions WHERE revision IN (`+wholeRevisions+`))
 ORDER BY started_at DESC LIMIT ?2`, jsonList(projects), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Transaction
	for rows.Next() {
		var t Transaction
		if err = rows.Scan(&t.ID, &t.Snapshot, &t.Status, &t.StartedAt, &t.EndedAt, &t.Error); err != nil {
			return nil, err
		}
		list = append(list, t)
	}
	return list, rows.Err()
}

func (s *Store) change(kind string, source any, fn func(*sql.Tx, int64) error) (int64, error) {
	var rev int64
	err := s.write(func(tx *sql.Tx) error {
		var err error
		rev, err = newRevision(tx, kind, nil, source)
		if err != nil {
			return err
		}
		if err = fn(tx, rev); err != nil {
			return err
		}
		return s.indexFiles(tx, rev)
	})
	if err != nil {
		return 0, err
	}
	return rev, nil
}

// Restore cambia solo le teste visibili. Consumi ed effetti non sono annullabili.
func (s *Store) Restore(target int64) (int64, error) {
	// Le revisioni non spariscono mai: basta controllare prima di scrivere. Dopo
	// risponderebbe la chiave esterna, con un errore poco chiaro.
	last, err := s.Revision()
	if err != nil {
		return 0, err
	}
	if target < 0 || target > last {
		return 0, ErrNotFound
	}
	return s.change("restore", target, func(tx *sql.Tx, rev int64) error {
		if _, err := tx.Exec("UPDATE states SET until=? WHERE until IS NULL AND since>?", rev, target); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO states(id,version,level,since)
 SELECT id,version,level,? FROM states WHERE since<=? AND until>?`, rev, target, target)
		return err
	})
}
func (s *Store) Promote(id, level string) (int64, error) {
	if level != "longterm" {
		return 0, errors.New("promozione non valida")
	}
	return s.change("promote", nil, func(tx *sql.Tx, rev int64) error {
		var v int64
		err := tx.QueryRow("UPDATE states SET until=? WHERE id=? AND until IS NULL AND level='project' RETURNING version", rev, id).Scan(&v)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO states(id,version,level,since) VALUES(?,?,?,?)", id, v, level, rev)
		return err
	})
}

// La chiusura transitiva parte dalle teste conservate e segue anche versioni
// storiche. Verifica e scarto usano la stessa transazione di scrittura.
func (s *Store) Discard(ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, errors.New("elenco di scarto vuoto")
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	raw, err := json.Marshal(ids)
	if err != nil {
		return 0, err
	}
	return s.change("discard", nil, func(tx *sql.Tx, rev int64) error {
		res, err := tx.Exec("UPDATE states SET until=? WHERE until IS NULL AND id IN (SELECT value FROM json_each(?))", rev, string(raw))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != int64(len(ids)) {
			return ErrNotFound
		}
		var used bool
		err = tx.QueryRow(`WITH RECURSIVE kept(id,v) AS (
 SELECT id,version FROM states WHERE until IS NULL UNION
 -- Anche un output deve restare accessibile se la busta è conservata.
 SELECT src,sv FROM edges JOIN states ON states.id=dst AND states.version=dv
 WHERE kind='generated' AND until IS NULL UNION
 SELECT dst,dv FROM kept JOIN edges ON src=id AND sv=v)
 SELECT EXISTS(SELECT 1 FROM kept WHERE id IN (SELECT value FROM json_each(?)))`, string(raw)).Scan(&used)
		if err != nil {
			return err
		}
		if used {
			return ErrReferenced
		}
		return nil
	})
}
