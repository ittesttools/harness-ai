package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"harness/internal/envelope"
)

type Workspace struct {
	s        *Store
	id       string
	snapshot int64
	owner    *os.File
	mu       sync.Mutex
}

func (w *Workspace) ID() string      { return w.id }
func (w *Workspace) Snapshot() int64 { return w.snapshot }
func (w *Workspace) root() string    { return filepath.Join(w.s.dir, "work", w.id) }

// Dir espone agli step solo lo spazio destinato ai loro file.
func (w *Workspace) Dir() string             { return filepath.Join(w.root(), "step") }
func (w *Workspace) StagePath(f File) string { return filepath.Join(w.root(), f.StageName()) }

func (s *Store) Begin() (*Workspace, error) {
	w := &Workspace{s: s, id: envelope.NewID("tx")}
	err := s.exclusive(func() error {
		if err := os.Mkdir(w.root(), 0700); err != nil {
			return err
		}
		if err := os.Mkdir(w.Dir(), 0700); err != nil {
			w.cleanup()
			return err
		}
		var err error
		w.owner, err = lock(filepath.Join(w.root(), "owner"), syscall.LOCK_NB)
		if err == nil {
			w.snapshot, err = s.Revision()
		}
		if err == nil {
			_, err = s.db.Exec("INSERT INTO transactions(id,snapshot,status,started_at) VALUES(?,?,'open',?)", w.id, w.snapshot, now())
		}
		if err != nil {
			w.cleanup()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}
func (w *Workspace) cleanup() {
	if w.owner != nil {
		w.owner.Close()
		w.owner = nil
	}
	// Se il sistema non consente la rimozione, il prossimo avvio riprova.
	os.RemoveAll(w.root())
}

// I consumi restano nel workspace fino alla chiusura, anche se il processo muore.
// Con un ID la registrazione sostituisce la precedente e la stima di Start.
type Call struct {
	ID                 string
	ExchangeID         string
	Engine, Model      string
	StartedAt, EndedAt time.Time
	Status             string
	Usage              envelope.Usage
	Cost               envelope.Cost
	Error              string
}

func CallFor(e envelope.Envelope) Call {
	o := e.Outcome
	c := Call{ID: e.Identity.ExchangeID, ExchangeID: e.Identity.ExchangeID, Engine: e.Execution.Engine, Model: e.Execution.Model, StartedAt: o.StartedAt, EndedAt: o.EndedAt, Status: o.Status, Usage: o.Usage, Cost: o.Cost}
	if o.Error != nil {
		// Il messaggio è libero e può citare i dati: resta nella busta.
		c.Error = "engine_error — errore riportato dalla busta"
	}
	return c
}

var errInterrupted = &Fault{"interrupted", "processo interrotto durante la generazione"}

// Start scrive nell'archivio la stima di una chiamata prima di avviare il motore.
// Il consuntivo la sostituisce alla chiusura; se manca, la stima diventa definitiva.
func (w *Workspace) Start(c Call) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owner == nil {
		return ErrClosed
	}
	if !envelope.ValidID(c.ID, "ex") {
		return errors.New("ID della chiamata non valido")
	}
	c.EndedAt, c.Status, c.Error = c.StartedAt, "error", errInterrupted.Recorded()
	return w.s.write(func(tx *sql.Tx) error { return insertCall(tx, w.id, c, true) })
}

func insertCall(tx *sql.Tx, id string, c Call, provisional bool) error {
	_, err := tx.Exec(`INSERT INTO engine_usage(transaction_id,exchange_id,engine,started_at,ended_at,status,input_tokens,output_tokens,estimated,amount,currency,basis,error,model,call_id,provisional)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, c.ExchangeID, c.Engine, c.StartedAt.UTC().Format(time.RFC3339Nano), c.EndedAt.UTC().Format(time.RFC3339Nano), c.Status, c.Usage.InputTokens, c.Usage.OutputTokens, c.Usage.Estimated, c.Cost.Amount, c.Cost.Currency, c.Cost.Basis, c.Error, c.Model, c.ID, provisional)
	return err
}

func (w *Workspace) Record(c Call) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owner == nil {
		return ErrClosed
	}
	if c.ID != "" && !envelope.ValidID(c.ID, "ex") {
		return errors.New("ID della chiamata non valido")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(w.root(), "call-")
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	name := f.Name()
	if c.ID != "" {
		name = filepath.Join(w.root(), "call-"+c.ID)
	}
	return os.Rename(f.Name(), name+".json")
}

func (w *Workspace) finish(tx *sql.Tx, status, msg string) error {
	t := now()
	res, err := tx.Exec("UPDATE transactions SET status=?,ended_at=?,error=? WHERE id=? AND status='open'", status, t, msg, w.id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrClosed
	}
	if _, err = tx.Exec("INSERT INTO events(transaction_id,created_at,kind,error) VALUES(?,?,?,?)", w.id, t, status, msg); err != nil {
		return err
	}
	entries, err := os.ReadDir(w.root())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if ok, _ := filepath.Match("call-*.json", entry.Name()); !ok {
			continue
		}
		c, readErr := w.readCall(entry)
		if readErr != nil {
			if status != "rolled_back" {
				return readErr
			}
			if _, err = tx.Exec("INSERT INTO events(transaction_id,created_at,kind,error) VALUES(?,?,'invalid_call','consumo illeggibile ignorato')", w.id, t); err != nil {
				return err
			}
			continue
		}
		if _, err = tx.Exec("DELETE FROM engine_usage WHERE transaction_id=? AND call_id=? AND provisional=1", w.id, c.ID); err != nil {
			return err
		}
		if err = insertCall(tx, w.id, c, false); err != nil {
			return err
		}
	}
	// Le stime rimaste sono di chiamate avviate senza consuntivo.
	if _, err = tx.Exec("UPDATE engine_usage SET provisional=0 WHERE transaction_id=? AND provisional=1", w.id); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM reservations WHERE transaction_id=?", w.id); err != nil {
		return err
	}
	return nil
}

func (w *Workspace) abort(msg string) error {
	err := w.s.write(func(tx *sql.Tx) error { return w.finish(tx, "rolled_back", msg) })
	if err == nil {
		w.saveMetrics()
		w.cleanup()
	}
	return err
}

func (w *Workspace) Rollback(cause error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owner == nil {
		return ErrClosed
	}
	msg := "annullamento"
	if cause != nil {
		msg = Recorded(cause)
	}
	return w.s.exclusive(func() error { return w.abort(msg) })
}

// Il lock del proprietario, rilasciato dal kernel alla morte del processo,
// distingue le transazioni interrotte da quelle di altre istanze ancora vive.
func (s *Store) recover() error {
	// Un temporaneo che resta non impedisce di lavorare: si riprova al prossimo avvio.
	if err := s.recoverBackups(); err != nil {
		slog.Warn("copia temporanea non rimossa", "component", "archivio", Logged(err))
	}

	root := filepath.Join(s.dir, "work")
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	open := map[string]bool{}
	rows, err := s.db.Query("SELECT id FROM transactions WHERE status='open'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		open[id] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !envelope.ValidID(id, "tx") {
			continue
		}
		w := &Workspace{s: s, id: id}
		w.owner, err = lock(filepath.Join(w.root(), "owner"), syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			delete(open, id)
			continue
		}
		if err != nil {
			return err
		}
		if open[id] {
			if err = w.abort("processo interrotto"); err != nil {
				w.owner.Close()
				return err
			}
			delete(open, id)
		} else {
			w.saveMetrics()
			w.cleanup()
		}
	}
	for id := range open {
		if !envelope.ValidID(id, "tx") {
			return fmt.Errorf("%w: ID transazione", ErrCorrupt)
		}
		w := &Workspace{s: s, id: id}
		if err := w.abort("workspace mancante"); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workspace) Read(id string) ([]byte, error) {
	f, err := w.s.FileAt(id, w.snapshot)
	if err != nil {
		return nil, err
	}
	return w.s.readBlob(f.SHA256)
}

func (w *Workspace) readCall(entry os.DirEntry) (Call, error) {
	var c Call
	info, err := entry.Info()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return c, ErrCorrupt
	}
	raw, err := os.ReadFile(filepath.Join(w.root(), entry.Name()))
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Engine == "" || c.StartedAt.IsZero() || c.EndedAt.Before(c.StartedAt) || (c.Status != "ok" && c.Status != "error" && c.Status != "cancelled") || c.Usage.InputTokens < 0 || c.Usage.OutputTokens < 0 || c.Cost.Amount < 0 {
		return c, fmt.Errorf("%w: consumo illeggibile", ErrCorrupt)
	}
	return c, nil
}

// BackupWork pubblica la cartella e il lock insieme rispetto al recupero.
// Il proprietario tiene il lock fino alla rimozione, anche durante restic.
func BackupWork(dir, kind string) (path string, cleanup func(), err error) {
	if kind != "backup" && kind != "verify" {
		return "", nil, errors.New("tipo di copia non valido")
	}
	root := filepath.Join(dir, "work")
	if err = os.MkdirAll(root, 0700); err != nil {
		return "", nil, err
	}
	err = (&Store{dir: dir}).exclusive(func() error {
		p, err := os.MkdirTemp(root, kind+"-*")
		if err != nil {
			return err
		}
		owner, err := lock(filepath.Join(p, "owner"), syscall.LOCK_NB)
		if err != nil {
			os.RemoveAll(p)
			return err
		}
		path = p
		cleanup = func() { os.RemoveAll(p); owner.Close() }
		return nil
	})
	return
}

// Come per le transazioni, il chiamante tiene il lock dell'archivio.
func (s *Store) recoverBackups() error {
	root := filepath.Join(s.dir, "work")
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var failed error
	for _, e := range entries {
		if !e.IsDir() || !(strings.HasPrefix(e.Name(), "backup-") || strings.HasPrefix(e.Name(), "verify-")) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		f, err := lock(filepath.Join(dir, "owner"), syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = os.RemoveAll(dir)
			f.Close()
		}
		failed = errors.Join(failed, err)
	}
	return failed
}
