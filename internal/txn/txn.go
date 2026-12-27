// Package txn prepara file e scambi senza modificare l'archivio visibile.
// Una Tx appartiene a un'operazione. Tx distinte possono lavorare in parallelo.
package txn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"slices"
	"strings"
	"sync"

	"harness/internal/envelope"
	"harness/internal/store"
)

var ErrConflict = store.ErrConflict

type Tx struct {
	mu     sync.Mutex
	s      *store.Store
	w      *store.Workspace
	batch  store.Batch
	closed bool
}

func Begin(s *store.Store) (*Tx, error) {
	w, err := s.Begin()
	if err != nil {
		return nil, err
	}
	return &Tx{s: s, w: w}, nil
}
func (t *Tx) ID() string      { return t.w.ID() }
func (t *Tx) Snapshot() int64 { return t.w.Snapshot() }
func (t *Tx) Dir() string     { return t.w.Dir() }

// ForJob lega il commit a un lavoro della coda: si chiudono insieme o per niente.
func (t *Tx) ForJob(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.batch.Job = id
}

// Put crea un file con ID vuoto oppure modifica un file dello snapshot.
// I campi omessi di una modifica ereditano i valori della versione precedente.
// La cartella "/" riporta il file nella radice.
// Una lista di etichette vuota ed esplicita rimuove le etichette di versione. La privacy si cambia con SetPrivate.
func (t *Tx) Put(f store.File, data []byte) (store.File, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.File{}, store.ErrClosed
	}
	if f.ID == "" {
		f.ID = envelope.NewID("fl")
		f.Version = 1
	} else {
		prev, staged, err := t.file(f.ID)
		if err != nil {
			return store.File{}, err
		}
		if f.Project != "" && prev.Project != f.Project {
			return store.File{}, errors.New("progetto diverso")
		}
		f.Project = prev.Project
		if f.Folder == "" && !strings.Contains(f.Name, "/") {
			f.Folder = prev.Folder
		}
		if f.Name == "" {
			f.Name = prev.Name
		}
		if f.MediaType == "" {
			f.MediaType = prev.MediaType
		}
		if f.Labels == nil {
			f.Labels = prev.Labels
		}
		if f.Level == "" {
			f.Level = prev.Level
		}
		if staged {
			if (prev.Level == "step" || prev.Level == "operation") && prev.Level != f.Level {
				return store.File{}, store.ErrReferenced
			}
			f.Version = prev.Version + 1
		} else {
			f.Version, err = t.w.NextVersion(f.ID)
			if err != nil {
				return store.File{}, err
			}
		}
	}
	if f.Level == "" {
		f.Level = "project"
	}
	if !envelope.ValidID(f.Project, "pr") || f.MediaType == "" || f.Name == "" || !slices.Contains([]string{"step", "operation", "project", "longterm"}, f.Level) {
		return store.File{}, errors.New("metadati del file non validi")
	}
	var err error
	if f.Folder, f.Name, err = store.CleanPath(f.Folder, f.Name); err != nil {
		return store.File{}, err
	}
	f.Size = int64(len(data))
	f.SHA256 = ""
	if err := os.WriteFile(t.w.StagePath(f), data, 0600); err != nil {
		return store.File{}, err
	}
	f.Labels = slices.Clone(f.Labels)
	t.batch.Files = append(t.batch.Files, f)
	f.Labels = slices.Clone(f.Labels)
	return f, nil
}

func (t *Tx) file(id string) (store.File, bool, error) {
	for i := len(t.batch.Files) - 1; i >= 0; i-- {
		if t.batch.Files[i].ID == id {
			return t.batch.Files[i], true, nil
		}
	}
	f, err := t.s.FileAt(id, t.Snapshot())
	return f, false, err
}

func (t *Tx) Read(id string) ([]byte, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, store.ErrClosed
	}
	f, staged, err := t.file(id)
	if err != nil {
		return nil, err
	}
	if staged {
		return os.ReadFile(t.w.StagePath(f))
	}
	return t.w.Read(id)
}

func (t *Tx) Add(e envelope.Envelope) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return t.AddJSON(raw)
}
func (t *Tx) AddJSON(raw []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	e, err := envelope.Decode(raw)
	if err != nil {
		return err
	}
	if e.Identity.TransactionID != t.ID() {
		return errors.New("ID transazione diverso")
	}
	for _, other := range t.batch.Exchanges {
		if other.Identity.ExchangeID == e.Identity.ExchangeID {
			return fmt.Errorf("scambio duplicato: %s", e.Identity.ExchangeID)
		}
	}
	if err = t.w.Record(store.CallFor(e)); err != nil {
		return err
	}
	t.batch.Exchanges = append(t.batch.Exchanges, e)
	return nil
}

// Start conserva subito la stima di una chiamata che sta per partire.
func (t *Tx) Start(c store.Call) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	return t.w.Start(c)
}

// Record registra una chiamata senza busta, per esempio un errore del motore.
func (t *Tx) Record(c store.Call) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	return t.w.Record(c)
}

// Measure annota tempi e consumi di una chiamata, riuscita o no.
func (t *Tx) Measure(m store.Metric) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	return t.w.Measure(m)
}

// Promote alza esplicitamente il livello di un dato in preparazione.
// Occorre promuovere anche le dipendenze prima di EndStep o Commit.
func (t *Tx) Promote(id, level string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	levels := []string{"step", "operation", "project", "longterm"}
	higher := func(old string) bool { return slices.Index(levels, level) > slices.Index(levels, old) }
	found := false
	for i, f := range t.batch.Files {
		if f.ID == id && higher(f.Level) {
			t.batch.Files[i].Level = level
			found = true
		}
	}
	for i, e := range t.batch.Exchanges {
		if e.Identity.ExchangeID == id && higher(e.Context.MemoryLevel) {
			t.batch.Exchanges[i].Context.MemoryLevel = level
			found = true
		}
	}
	if !found {
		return errors.New("promozione non valida")
	}
	return nil
}

// EndStep elimina solo i dati temporanei dello step terminato.
func (t *Tx) EndStep() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	if err := t.batch.CheckRetention(); err != nil {
		return err
	}
	for _, f := range t.batch.Files {
		if f.Level == "step" {
			if err := os.Remove(t.w.StagePath(f)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	t.batch.Files = slices.DeleteFunc(t.batch.Files, func(f store.File) bool { return f.Level == "step" })
	t.batch.Exchanges = slices.DeleteFunc(t.batch.Exchanges, func(e envelope.Envelope) bool { return e.Context.MemoryLevel == "step" })
	return nil
}

// Observe collega i file preparati a scambi già in archivio.
func (t *Tx) Observe(list []store.Touched) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	t.batch.Observed = slices.Clone(list)
	return nil
}

func (t *Tx) Effect(e store.Effect) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	e.Payload = slices.Clone(e.Payload)
	e.Compensation = slices.Clone(e.Compensation)
	t.batch.Effects = append(t.batch.Effects, e)
	return nil
}

func (t *Tx) Commit() (int64, error) { return t.CommitContext(context.Background()) }

// CommitContext ricontrolla l'annullamento fino alla conferma SQLite.
func (t *Tx) CommitContext(ctx context.Context) (int64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return 0, store.ErrClosed
	}
	checkpoint := t.batch.Checkpoint
	t.batch.Checkpoint = func(point string) error {
		if checkpoint != nil {
			if err := checkpoint(point); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	rev, err := t.w.Commit(t.batch)
	t.closed = true
	return rev, err
}
func (t *Tx) Rollback(cause error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	err := t.w.Rollback(cause)
	if err == nil {
		t.closed = true
	}
	return err
}
func Restore(s *store.Store, revision int64) (int64, error) { return s.Restore(revision) }

// Import prepara uno scambio già avvenuto. Il consumo nasce solo al commit:
// un rollback non deve registrare una chiamata dell'harness.
func (t *Tx) Import(i store.Import, e envelope.Envelope) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return store.ErrClosed
	}
	if len(t.batch.Exchanges) != 0 {
		return errors.New("importazione già preparata")
	}
	t.batch.Import = &i
	t.batch.Exchanges = []envelope.Envelope{e}
	return nil
}
