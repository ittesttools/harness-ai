package store_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func fileNamed(name string) store.File {
	return store.File{Project: store.DefaultProject, Name: name, MediaType: "text/plain", Labels: []string{"private"}}
}

// stageCommit pubblica i file, ciascuno con il proprio contenuto.
func stageCommit(t *testing.T, s *store.Store, files []store.File, contents []string) {
	t.Helper()
	w, err := s.Begin()
	must(t, err)
	for i := range files {
		files[i].ID, files[i].Version, files[i].Level = envelope.NewID("fl"), 1, "project"
		must(t, os.WriteFile(w.StagePath(files[i]), []byte(contents[i]), 0o600))
	}
	_, err = w.Commit(store.Batch{Files: files})
	must(t, err)
}

func envelopeFor(txID string, inputs, outputs []envelope.FileRef) envelope.Envelope {
	ts := time.Now().UTC()
	return envelope.Envelope{
		SchemaVersion: "1.0",
		Identity:      envelope.Identity{ExchangeID: envelope.NewID("ex"), TransactionID: txID, TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("a", 16)},
		Context:       envelope.Context{Interface: "cli", Actor: "io", Project: store.DefaultProject, MemoryLevel: "project"},
		Intent:        envelope.Intent{Purpose: "analyze", InputTypes: []string{"text"}, OutputType: "text"},
		Execution:     envelope.Execution{Engine: "mock", Provider: "locale", Model: "prova", Local: true, Params: map[string]any{}, Extensions: []any{}, RoutingReason: "test"},
		Data:          envelope.Data{Inputs: inputs, Outputs: outputs},
		Outcome:       envelope.Outcome{Status: "ok", StartedAt: ts, EndedAt: ts, Usage: envelope.Usage{InputTokens: 17, OutputTokens: 19}, Cost: envelope.Cost{Basis: "local", Currency: "EUR"}, ContentCredentials: []any{}},
	}
}

// commitExchange pubblica in un solo commit richiesta, risposta e busta.
func commitExchange(t *testing.T, s *store.Store, prompt, response string) (store.File, store.File, envelope.Envelope) {
	t.Helper()
	w, err := s.Begin()
	must(t, err)
	files := []store.File{fileNamed("richiesta"), fileNamed("risposta")}
	for i, text := range []string{prompt, response} {
		files[i].ID, files[i].Version, files[i].Level = envelope.NewID("fl"), 1, "project"
		must(t, os.WriteFile(w.StagePath(files[i]), []byte(text), 0o600))
	}
	e := envelopeFor(w.ID(), []envelope.FileRef{files[0].Ref("prompt")}, []envelope.FileRef{files[1].Ref("response")})
	_, err = w.Commit(store.Batch{Files: files, Exchanges: []envelope.Envelope{e}})
	must(t, err)
	return files[0], files[1], e
}

func fileOf(t *testing.T, s *store.Store, name string) store.File {
	t.Helper()
	list, err := s.Files(store.DefaultProject, "")
	must(t, err)
	for _, f := range list {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("file %q non trovato", name)
	return store.File{}
}

func blobCount(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(dir, "blobs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			n++
		}
		return nil
	})
	must(t, err)
	return n
}

// dbText legge tutti i file del database (harness.db e -wal) sul disco.
func dbText(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.Contains(d.Name(), ".db") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		all.Write(b)
		return nil
	})
	must(t, err)
	return all.String()
}

func sortedIDs(ids ...string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}

// 1. Scambio con richiesta e risposta scartati insieme: eliminati definitivamente.
func TestPurgeEliminaDefinitivamente(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openStore(t, dir)
	p, r, e := commitExchange(t, s, "alpha-segreto-da-eliminare", "beta-risposta-da-eliminare")
	_, err := s.Discard([]string{p.ID, r.ID, e.Identity.ExchangeID})
	must(t, err)
	ids := sortedIDs(p.ID, r.ID, e.Identity.ExchangeID)
	before := time.Now().UTC().Add(time.Hour)
	pur, err := s.Purgeable(before)
	must(t, err)
	if !slices.Equal(pur.IDs, ids) {
		t.Fatalf("anteprima %v, attesa %v", pur.IDs, ids)
	}
	got, err := s.Purge(before, pur.IDs)
	must(t, err)
	if !slices.Equal(got.IDs, ids) {
		t.Fatalf("eliminazione %v, attesa %v", got.IDs, ids)
	}
	if got.Exchanges != 1 {
		t.Fatalf("scambi eliminati: %d", got.Exchanges)
	}
	if got.Files != len(ids)-1 {
		t.Fatalf("file eliminati: %d", got.Files)
	}
	if n := blobCount(t, dir); n != 0 {
		t.Fatalf("blob residui su disco: %d", n)
	}
	if text := dbText(t, dir); strings.Contains(text, "alpha-segreto-da-eliminare") || strings.Contains(text, "beta-risposta-da-eliminare") {
		t.Fatal("il testo compare ancora nei byte del database")
	}
	// 6. Un ripristino a una revisione precedente non riporta i dati.
	if _, err = s.Restore(0); err != nil {
		t.Fatalf("ripristino: %v", err)
	}
	if _, err = s.Exchange(e.Identity.ExchangeID); err == nil {
		t.Fatal("lo scambio è tornato dopo il ripristino")
	}
	if _, err = s.File(p.ID, p.Version); err == nil {
		t.Fatal("il file è tornato dopo il ripristino")
	}
	must(t, s.Verify())
}

// 3. Scarto recente: non eliminabile.
func TestPurgeNonEliminaScartoRecente(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openStore(t, dir)
	p, r, e := commitExchange(t, s, "testo-recente", "risposta-recente")
	_, err := s.Discard([]string{p.ID, r.ID, e.Identity.ExchangeID})
	must(t, err)
	pur, err := s.Purgeable(time.Now().UTC().Add(-time.Hour))
	must(t, err)
	if pur.IDs == nil {
		t.Fatal("elenco nil")
	}
	if len(pur.IDs) != 0 {
		t.Fatalf("atteso elenco vuoto, ottenuto %v", pur.IDs)
	}
	if pur.Files != 0 || pur.Exchanges != 0 || pur.Bytes != 0 {
		t.Fatalf("contatori: %+v", pur)
	}
}

// 4. Elenco atteso diverso: errore e nulla cambia.
func TestPurgeConElencoCambiato(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openStore(t, dir)
	p, r, e := commitExchange(t, s, "testo-quarto", "risposta-quarto")
	_, err := s.Discard([]string{p.ID, r.ID, e.Identity.ExchangeID})
	must(t, err)
	before := time.Now().UTC().Add(time.Hour)
	pur, err := s.Purgeable(before)
	must(t, err)
	if _, err = s.Purge(before, []string{"id-sbagliato"}); !errors.Is(err, store.ErrChanged) {
		t.Fatalf("atteso ErrChanged, ottenuto %v", err)
	}
	if _, err = s.Purge(before, nil); err == nil {
		t.Fatal("atteso errore con elenco vuoto")
	}
	after, err := s.Purgeable(before)
	must(t, err)
	if !slices.Equal(after.IDs, pur.IDs) {
		t.Fatalf("l'elenco è cambiato da solo: %v", after.IDs)
	}
	if n := blobCount(t, dir); n == 0 {
		t.Fatal("i blob sono stati eliminati")
	}
	if !strings.Contains(dbText(t, dir), "testo-quarto") {
		t.Fatal("il testo è stato eliminato")
	}
}

// 5. Due file con lo stesso contenuto, uno conservato: il blob resta e non è contato.
func TestPurgeContaSoloBlobEsclusivi(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := openStore(t, dir)
	content := "contenuto-ripetuto"
	stageCommit(t, s, []store.File{fileNamed("duplicato"), fileNamed("conservato")}, []string{content, content})
	dup := fileOf(t, s, "duplicato")
	kept := fileOf(t, s, "conservato")
	_, err := s.Discard([]string{dup.ID})
	must(t, err)
	before := time.Now().UTC().Add(time.Hour)
	pur, err := s.Purgeable(before)
	must(t, err)
	if !slices.Equal(pur.IDs, []string{dup.ID}) {
		t.Fatalf("atteso %v, ottenuto %v", []string{dup.ID}, pur.IDs)
	}
	if pur.Bytes != 0 {
		t.Fatalf("byte contati: %d", pur.Bytes)
	}
	got, err := s.Purge(before, pur.IDs)
	must(t, err)
	if got.Bytes != 0 {
		t.Fatalf("byte eliminati: %d", got.Bytes)
	}
	if _, err = s.ReadFile(kept.ID, kept.Version); err != nil {
		t.Fatalf("file conservato illeggibile: %v", err)
	}
	if n := blobCount(t, dir); n == 0 {
		t.Fatal("il blob condiviso è stato eliminato")
	}
}
