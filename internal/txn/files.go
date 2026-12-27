package txn

import (
	"context"

	"harness/internal/store"
)

// Save aggiunge un file o una sua versione in una transazione propria.
func Save(ctx context.Context, s *store.Store, f store.File, data []byte) (store.FileInfo, error) {
	tx, err := Begin(s)
	if err != nil {
		return store.FileInfo{}, err
	}
	defer tx.Rollback(nil)
	if f, err = tx.Put(f, data); err != nil {
		return store.FileInfo{}, err
	}
	if _, err = tx.CommitContext(ctx); err != nil {
		return store.FileInfo{}, err
	}
	return s.Info(f.ID, f.Version)
}

// Edit crea una versione con lo stesso contenuto e il percorso o le etichette
// nuovi. Valgono le regole di Put per i campi omessi.
func Edit(ctx context.Context, s *store.Store, f store.File) (store.FileInfo, error) {
	data, err := s.ReadFile(f.ID, 0)
	if err != nil {
		return store.FileInfo{}, err
	}
	return Save(ctx, s, f, data)
}

// RestoreFile crea una versione uguale a una precedente, percorso ed etichette
// compresi. Il livello di conservazione e la riservatezza restano quelli di oggi.
func RestoreFile(ctx context.Context, s *store.Store, id string, version int64) (store.FileInfo, error) {
	old, err := s.File(id, version)
	if err != nil {
		return store.FileInfo{}, err
	}
	data, err := s.ReadFile(id, old.Version)
	if err != nil {
		return store.FileInfo{}, err
	}
	f := store.File{ID: id, Name: old.Name, Folder: "/" + old.Folder, MediaType: old.MediaType, Labels: old.Labels, RestoredFrom: old.Version}
	if f.Labels == nil {
		f.Labels = []string{}
	}
	return Save(ctx, s, f, data)
}
