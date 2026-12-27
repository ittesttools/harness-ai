package txn

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/store"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func open(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir)
	check(t, err)
	t.Cleanup(func() { check(t, s.Close()) })
	return s
}
func begin(t *testing.T, s *store.Store) *Tx {
	t.Helper()
	tx, err := Begin(s)
	check(t, err)
	t.Cleanup(func() {
		if !tx.closed {
			check(t, tx.Rollback(nil))
		}
	})
	return tx
}
func commit(t *testing.T, tx *Tx) int64 {
	t.Helper()
	r, err := tx.Commit()
	check(t, err)
	return r
}
func put(t *testing.T, tx *Tx, f store.File, content string) store.File {
	t.Helper()
	f, err := tx.Put(f, []byte(content))
	check(t, err)
	return f
}
func exchange(t *testing.T, tx *Tx, project, q, a string) (store.File, store.File, envelope.Envelope) {
	t.Helper()
	f := store.File{Project: project, Name: "testo", MediaType: "text/plain", Labels: []string{"private"}}
	p := put(t, tx, f, q)
	r := put(t, tx, f, a)
	ts := time.Now().UTC()
	e := envelope.Envelope{
		SchemaVersion: "1.0",
		Identity:      envelope.Identity{ExchangeID: envelope.NewID("ex"), TransactionID: tx.ID(), TraceID: strings.Repeat("1", 32), SpanID: strings.Repeat("a", 16)},
		Context:       envelope.Context{Interface: "cli", Actor: "io", Project: project, MemoryLevel: "project"},
		Intent:        envelope.Intent{Purpose: "analyze", InputTypes: []string{"text"}, OutputType: "text"},
		Execution:     envelope.Execution{Engine: "mock", Provider: "locale", Model: "prova", Local: true, Params: map[string]any{}, Extensions: []any{}, RoutingReason: "test"},
		Data:          envelope.Data{Inputs: []envelope.FileRef{p.Ref("prompt")}, Outputs: []envelope.FileRef{r.Ref("response")}},
		Outcome:       envelope.Outcome{Status: "ok", StartedAt: ts, EndedAt: ts, Usage: envelope.Usage{InputTokens: 17, OutputTokens: 19}, Cost: envelope.Cost{Basis: "local", Currency: "EUR"}, ContentCredentials: []any{}},
	}
	check(t, tx.Add(e))
	return p, r, e
}

func dbReader(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "harness.db")+"?mode=ro")
	check(t, err)
	t.Cleanup(func() { check(t, db.Close()) })
	return db
}

// Confronto di tutte le righe logiche, incluse versioni e archi non più visibili.
func snapshot(t *testing.T, db *sql.DB) map[string][][]any {
	t.Helper()
	snap := map[string][][]any{}
	for _, name := range []string{"files", "file_versions", "exchanges", "nodes", "edges", "states", "revisions", "effects", "exchange_fts"} {
		rows, err := db.Query("SELECT * FROM " + name + " ORDER BY rowid")
		check(t, err)
		columns, err := rows.Columns()
		check(t, err)
		for rows.Next() {
			data := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range data {
				dest[i] = &data[i]
			}
			check(t, rows.Scan(dest...))
			snap[name] = append(snap[name], data)
		}
		check(t, rows.Err())
		check(t, rows.Close())
	}
	return snap
}
func assertRollback(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	var status, msg string
	var input, output, n int
	check(t, db.QueryRow(`SELECT t.status,e.error,u.input_tokens,u.output_tokens,count(*)
 FROM transactions t JOIN events e ON e.transaction_id=t.id JOIN engine_usage u ON u.transaction_id=t.id
 WHERE t.id=? AND e.kind='rolled_back'`, id).Scan(&status, &msg, &input, &output, &n))
	if n != 1 || status != "rolled_back" || msg == "" || input != 17 || output != 19 {
		t.Fatal(status, msg, input, output, n)
	}
}

func TestFaults(t *testing.T) {
	t.Parallel()
	for _, point := range []string{store.AfterBlobs, store.MidDatabase, store.BeforeCommit} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			s := open(t, dir)
			db := dbReader(t, dir)
			pr := envelope.NewID("pr")
			first := begin(t, s)
			_, r, _ := exchange(t, first, pr, "prima", "stabile")
			commit(t, first)
			before := snapshot(t, db)
			tx := begin(t, s)
			put(t, tx, store.File{ID: r.ID}, "cambiato")
			exchange(t, tx, pr, "prima", "scartato")
			check(t, tx.Effect(store.Effect{Type: "test", Payload: json.RawMessage("{}")}))
			if !reflect.DeepEqual(before, snapshot(t, db)) {
				t.Fatal("scritture visibili prima del commit")
			}
			fault := errors.New("guasto simulato")
			tx.batch.Checkpoint = func(p string) error {
				if p == point {
					return fault
				}
				return nil
			}
			if _, err := tx.Commit(); !errors.Is(err, fault) {
				t.Fatalf("guasto non raggiunto: %v", err)
			}
			if !reflect.DeepEqual(before, snapshot(t, db)) {
				t.Fatal("snapshot modificato")
			}
			assertRollback(t, db, tx.ID())
			if _, err := os.Stat(tx.Dir()); !os.IsNotExist(err) {
				t.Fatal("workspace rimasto")
			}
			n, err := s.GC()
			check(t, err)
			if n != 0 {
				t.Fatal("orfani", n)
			}
			check(t, s.Verify())
		})
	}
}

func TestRecovery(t *testing.T) {
	if dir := os.Getenv("HARNESS_M1_CHILD_DIR"); dir != "" {
		s := open(t, dir)
		tx := begin(t, s)
		exchange(t, tx, envelope.NewID("pr"), "incompleto", "orfano")
		tx.batch.Checkpoint = func(p string) error {
			if p == store.BeforeCommit {
				check(t, os.WriteFile(filepath.Join(dir, "ready"), []byte(tx.ID()), 0600))
				select {}
			}
			return nil
		}
		commit(t, tx)
		t.Fatal("commit del figlio completato")
	}
	t.Parallel()
	dir := t.TempDir()
	s := open(t, dir)
	live := begin(t, s)
	first := begin(t, s)
	exchange(t, first, envelope.NewID("pr"), "confermato", "salvo")
	commit(t, first)
	db := dbReader(t, dir)
	before := snapshot(t, db)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRecovery$")
	cmd.Env = append(os.Environ(), "HARNESS_M1_CHILD_DIR="+dir)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	check(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	var raw []byte
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(filepath.Join(dir, "ready"))
		if err == nil && envelope.ValidID(string(data), "tx") {
			raw = data
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if raw == nil {
		t.Fatal("il figlio non ha raggiunto il commit")
	}
	check(t, cmd.Process.Kill())
	if err := cmd.Wait(); err == nil {
		t.Fatal("figlio non ucciso")
	}
	reopened := open(t, dir)
	if !reflect.DeepEqual(before, snapshot(t, db)) {
		t.Fatal("snapshot cambiato dopo SIGKILL")
	}
	assertRollback(t, db, string(raw))
	if _, err := os.Stat(filepath.Join(dir, "work", string(raw))); !os.IsNotExist(err) {
		t.Fatal("workspace superstite")
	}
	commit(t, live)
	n, err := reopened.GC()
	check(t, err)
	if n != 2 {
		t.Fatal(n)
	}
	check(t, reopened.Verify())
}
