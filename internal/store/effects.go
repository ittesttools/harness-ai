package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

type Effect struct {
	ID            int64           `json:"id"`
	TransactionID string          `json:"transaction_id"`
	Type          string          `json:"type"`
	Payload       json.RawMessage `json:"payload"`
	Compensation  json.RawMessage `json:"compensation"`
	Status        string          `json:"status"`
	Error         string          `json:"error"`
}

func insertEffect(tx *sql.Tx, id string, e Effect) error {
	if e.Type == "" || !json.Valid(e.Payload) {
		return errors.New("effetto non valido")
	}
	if len(e.Compensation) == 0 {
		e.Compensation = json.RawMessage("null")
	}
	_, err := tx.Exec("INSERT INTO effects(transaction_id,type,payload,compensation) VALUES(?,?,?,?)", id, e.Type, string(e.Payload), string(e.Compensation))
	return err
}
func (s *Store) Effects(transactionID string) ([]Effect, error) {
	rows, err := s.db.Query("SELECT id,transaction_id,type,payload,compensation,status,error FROM effects WHERE ?='' OR transaction_id=? ORDER BY id", transactionID, transactionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Effect
	for rows.Next() {
		var e Effect
		var p, c string
		if err = rows.Scan(&e.ID, &e.TransactionID, &e.Type, &p, &c, &e.Status, &e.Error); err != nil {
			return nil, err
		}
		e.Payload = json.RawMessage(p)
		e.Compensation = json.RawMessage(c)
		list = append(list, e)
	}
	return list, rows.Err()
}

// RunEffects consegna i pending già confermati. Usare ID come chiave
// d'idempotenza: un arresto dopo la chiamata può causarne la ripetizione.
func (s *Store) RunEffects(transactionID string, run func(Effect) error) error {
	return s.RunEffectsContext(context.Background(), transactionID, run)
}
func (s *Store) effectLock(ctx context.Context) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := lock(filepath.Join(s.dir, "effects.lock"), syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return f, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}
func (s *Store) RunEffectsContext(ctx context.Context, transactionID string, run func(Effect) error) error {
	lease, err := s.effectLock(ctx)
	if err != nil {
		return err
	}
	defer lease.Close()
	list, err := s.Effects(transactionID)
	if err != nil {
		return err
	}
	var result error
	for _, e := range list {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		if e.Status != "pending" {
			continue
		}
		status, msg := "done", ""
		if err = run(e); err != nil {
			status, msg = "failed", err.Error()
			result = errors.Join(result, err)
		}
		if _, err = s.db.Exec("UPDATE effects SET status=?,error=? WHERE id=?", status, msg, e.ID); err != nil {
			return errors.Join(result, err)
		}
	}
	return result
}
func (s *Store) Compensate(id int64, run func(Effect) error) error {
	return s.CompensateContext(context.Background(), id, run)
}
func (s *Store) CompensateContext(ctx context.Context, id int64, run func(Effect) error) error {
	lease, err := s.effectLock(ctx)
	if err != nil {
		return err
	}
	defer lease.Close()
	list, err := s.Effects("")
	if err != nil {
		return err
	}
	for _, e := range list {
		if e.ID == id && (e.Status == "done" || e.Status == "failed") {
			if err = run(e); err != nil {
				return err
			}
			_, err = s.db.Exec("UPDATE effects SET status='compensated' WHERE id=?", id)
			return err
		}
	}
	return ErrNotFound
}
