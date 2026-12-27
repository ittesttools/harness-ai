package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"harness/internal/adapter"
	"harness/internal/envelope"
)

type EngineState struct {
	State   string    `json:"state"`
	ResetAt time.Time `json:"reset_at,omitzero"`
	Source  string    `json:"state_source,omitempty"`
	streak  int
	updated time.Time
}

type EngineWait struct {
	Engine  string
	ResetAt time.Time
	Cause   error
	Guess   bool // ora stimata da noi: il motore può tornare prima
}

func (w *EngineWait) Error() string {
	return w.Cause.Error() + " — " + w.Engine + " disponibile dalle " + w.When()
}

// When è l'ora di ritorno per l'utente. Il comando serve solo se l'ora non è certa:
// un'ora del fornitore è già giusta e un tetto locale non si azzera.
func (w *EngineWait) When() string {
	s := w.ResetAt.Local().Format("15:04 del 02/01/2006")
	if w.Guess {
		s += " (ora stimata; se è già tornato: harness engines reset " + w.Engine + ")"
	}
	return s
}
func (w *EngineWait) Unwrap() error { return w.Cause }

func (e EngineState) Wait(id string) error {
	if e.State != "exhausted" {
		return nil
	}
	return &EngineWait{id, e.ResetAt, adapter.Quota, e.Source == "estimate"}
}

func readState(tx *sql.Tx, id string) (EngineState, error) {
	var e EngineState
	var stamp, updated string
	err := tx.QueryRow("SELECT state,coalesce(reset_at,''),source,streak,updated_at FROM engine_state WHERE engine=?", id).Scan(&e.State, &stamp, &e.Source, &e.streak, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return EngineState{State: "available"}, nil
	}
	if err == nil && stamp != "" {
		e.ResetAt, err = time.Parse(time.RFC3339Nano, stamp)
	}
	if err == nil {
		e.updated, err = time.Parse(time.RFC3339Nano, updated)
	}
	return e, err
}

func saveState(tx *sql.Tx, transaction, id string, e EngineState) error {
	stamp := now()
	until := ""
	if !e.ResetAt.IsZero() {
		until = e.ResetAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO engine_state VALUES(?,?,nullif(?,''),?,?,?)`, id, e.State, until, e.Source, stamp, e.streak)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO events(transaction_id,created_at,kind,error) VALUES(nullif(?,''),?,'engine_state',?)`, transaction, stamp, fmt.Sprintf("%s %s %s %s", id, e.State, e.Source, until))
	if err != nil {
		return err
	}
	// Aggiorna anche i messaggi già rinviati, senza anticipare i normali tentativi.
	// Un motore tornato sveglia anche i suoi lavori che aspettano il ripiego.
	waiters := `status='queued' AND (wait_engine=?1 OR ?2 AND wait_engine<>'' AND engine=?1)`
	back := e.State == "available"
	if _, err = tx.Exec(`UPDATE goqite SET timeout=?3 WHERE received=0 AND CAST(body AS TEXT) IN (SELECT id FROM jobs WHERE `+waiters+`)`, id, back, e.ResetAt.UTC().Format("2006-01-02T15:04:05.000Z")); err != nil {
		return err
	}
	var wait *EngineWait
	if errors.As(e.Wait(id), &wait) {
		_, err = tx.Exec(`UPDATE jobs SET error=?3,updated_at=?4 WHERE `+waiters, id, back, waiting(wait), stamp)
	} else {
		_, err = tx.Exec(`UPDATE jobs SET error='',updated_at=?3,wait_engine='' WHERE `+waiters, id, back, stamp)
	}
	return err
}
func waiting(w *EngineWait) string { return "in attesa di " + w.Engine + " fino alle " + w.When() }

// clockSlack distingue un orologio corretto all'indietro da due processi che
// scrivono quasi insieme.
const clockSlack = time.Minute

// Alla scadenza si può riprovare, ma solo un successo o un reset interrompe la serie.
// Uno stato scritto nel futuro viene da un orologio poi corretto: non vale più.
func currentState(tx *sql.Tx, id string) (EngineState, error) {
	at := time.Now()
	e, err := readState(tx, id)
	if err == nil && e.State == "exhausted" && (!e.ResetAt.After(at) || e.updated.After(at.Add(clockSlack))) {
		e.State, e.ResetAt = "available", time.Time{}
		err = saveState(tx, "", id, e)
	}
	return e, err
}
func (s *Store) EngineState(id string) (e EngineState, err error) {
	err = s.write(func(tx *sql.Tx) error {
		var read error
		e, read = currentState(tx, id)
		return read
	})
	return
}

// EngineStatus aggiunge allo stato il tetto locale già raggiunto, che non si salva.
func (s *Store) EngineStatus(id string, l Limits, cost envelope.Cost) (e EngineState, err error) {
	err = s.write(func(tx *sql.Tx) (err error) {
		if e, err = currentState(tx, id); err != nil {
			return err
		}
		reset, _, err := limitReset(tx, id, time.Now(), 1, cost, l)
		if reset.After(e.ResetAt) {
			e = EngineState{State: "exhausted", Source: "local_limit", ResetAt: reset}
		}
		return err
	})
	return
}

// ResetEngine rende subito disponibile il motore, a mano.
func (s *Store) ResetEngine(id string) error { return s.Recovered(id, time.Time{}) }

// Recovered registra il successo di una chiamata partita a started: non annulla
// un esaurimento scoperto dopo. Un'ora vuota vale sempre.
func (s *Store) Recovered(id string, started time.Time) error {
	return s.write(func(tx *sql.Tx) error {
		e, err := readState(tx, id)
		if err != nil || e.State == "available" && e.streak == 0 || !started.IsZero() && e.updated.After(started) {
			return err
		}
		e.State, e.ResetAt, e.streak = "available", time.Time{}, 0
		return saveState(tx, "", id, e)
	})
}

// Exhaust registra la quota trovata da una chiamata partita a started e
// restituisce l'errore con la scadenza effettiva.
func (s *Store) Exhaust(transaction, id string, started, reset time.Time) error {
	next := EngineState{State: "exhausted", Source: "provider", ResetAt: reset.UTC()}
	err := s.write(func(tx *sql.Tx) error {
		old, err := currentState(tx, id)
		if err != nil {
			return err
		}
		at := time.Now().UTC()
		next.streak = min(old.streak+1, 3)
		if old.updated.After(started) {
			next.streak = max(old.streak, 1) // stesso esaurimento, visto da due chiamate
		}
		if !reset.After(at) || reset.After(at.Add(8*24*time.Hour)) {
			next.Source = "estimate"
			next.ResetAt = at.Add((15 * time.Minute) << (next.streak - 1))
		}
		if old.ResetAt.After(next.ResetAt) {
			next.ResetAt, next.Source = old.ResetAt, old.Source
		}
		return saveState(tx, transaction, id, next)
	})
	if err != nil {
		return err
	}
	return next.Wait(id)
}
