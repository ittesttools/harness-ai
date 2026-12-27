package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/registry"
	"harness/internal/store"
	"harness/internal/txn"
)

// banco è un'importazione con dati inventati: una radice Claude, una Codex e
// una Antigravity, più una cartella di lavoro ammessa.
type banco struct {
	t                     *testing.T
	s                     *store.Store
	base, lavoro, cli     string
	codex, claude, google string
	cfg                   registry.IngestSettings
	now                   time.Time
}

func nuovoBanco(t *testing.T) *banco {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &banco{t: t, base: base, lavoro: filepath.Join(base, "Lavoro"), now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	b.claude, b.codex, b.google = filepath.Join(base, "claude"), filepath.Join(base, "codex"), filepath.Join(base, "google")
	b.cli = filepath.Join(b.claude, "p", "s.jsonl")
	for _, dir := range []string{b.lavoro, filepath.Dir(b.cli), filepath.Join(b.codex, "a", "b", "c"), b.google} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", base)
	t.Setenv("HARNESS_DATA", filepath.Join(base, "dati"))
	if b.s, err = store.Open(filepath.Join(base, "dati")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.s.Close() })
	b.cfg = registry.IngestSettings{Folders: map[string]string{b.lavoro: store.DefaultProject},
		Roots: map[string]string{"claude-code": b.claude, "codex": b.codex, "antigravity": b.google}}
	return b
}

func (b *banco) write(path, rows string) {
	b.t.Helper()
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		b.t.Fatal(err)
	}
}

func (b *banco) try(full bool) (importReport, error) {
	return importSessions(context.Background(), b.s, b.cfg, "", time.Time{}, b.now, false, full)
}

func (b *banco) run(want int) importReport {
	b.t.Helper()
	r, err := b.try(false)
	if err != nil || r.Imported != want {
		b.t.Fatalf("importati %+v, attesi %d, errore %v", r, want, err)
	}
	return r
}

func (b *banco) current() []envelope.Envelope {
	b.t.Helper()
	list, err := b.s.Search(store.Filter{})
	if err != nil {
		b.t.Fatal(err)
	}
	var out []envelope.Envelope
	for _, x := range list {
		out = append(out, x.Envelope)
	}
	return out
}

func turno(id, dir, prompt, reply string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"cwd":%q,"timestamp":"2026-01-01T10:00:00Z","message":{"content":%q}}
{"type":"assistant","timestamp":"2026-01-01T10:00:01Z","message":{"id":%q,"stop_reason":"end_turn","content":%q,"usage":{"input_tokens":3}}}
`, id, dir, prompt, id+reply, reply)
}

func seguito(reply string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-01-01T10:00:02Z","message":{"id":%q,"stop_reason":"end_turn","content":%q,"usage":{"input_tokens":4}}}`+"\n", reply, reply)
}

// Un turno di servizio di Codex, senza richiesta, segue un turno appena finito.
func TestIngestTurnoSenzaRichiesta(t *testing.T) {
	b := nuovoBanco(t)
	at := b.now.Add(-10 * time.Second).Format(time.RFC3339)
	b.write(filepath.Join(b.codex, "a", "b", "c", "rollout-1.jsonl"), fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q}}
{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"t1"}}
{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":"ciao"}}
{"type":"event_msg","timestamp":%q,"payload":{"type":"task_complete","last_agent_message":"ok"}}
{"type":"event_msg","timestamp":%q,"payload":{"type":"task_started","turn_id":"t2"}}
`, b.lavoro, at, at, at, at))
	for range 3 {
		if _, err := b.try(false); err != nil {
			t.Fatal(err)
		}
		b.now = b.now.Add(3 * time.Minute)
	}
	if n := len(b.current()); n != 1 {
		t.Fatal("turni in memoria:", n)
	}
}

// rilancia aggiunge uno scambio che usa lo stesso prompt del genitore.
func rilancia(b *banco, parent envelope.Envelope) envelope.Envelope {
	b.t.Helper()
	tx, err := txn.Begin(b.s)
	if err != nil {
		b.t.Fatal(err)
	}
	out, err := tx.Put(store.File{Project: store.DefaultProject, Name: "response", MediaType: "text/plain"}, []byte("rilancio"))
	if err != nil {
		b.t.Fatal(err)
	}
	e := parent
	e.Identity.ExchangeID, e.Identity.TransactionID, e.Identity.ParentExchangeID = envelope.NewID("ex"), tx.ID(), parent.Identity.ExchangeID
	e.Data.Outputs = []envelope.FileRef{out.Ref("response")}
	if err = tx.Add(e); err != nil {
		b.t.Fatal(err)
	}
	if _, err = tx.Commit(); err != nil {
		b.t.Fatal(err)
	}
	return e
}

func TestIngestSostituzioneConservaDatiInUso(t *testing.T) {
	b := nuovoBanco(t)
	rows := turno("u", b.lavoro, "domanda", "prima")
	b.write(b.cli, rows)
	b.run(1)
	old := b.current()[0]
	prompt, response := old.Data.Inputs[0].FileID, old.Data.Outputs[0].FileID
	child := rilancia(b, old)
	if _, err := b.s.Promote(old.Identity.ExchangeID, "longterm"); err != nil {
		t.Fatal(err)
	}
	if err := b.s.SetPrivate(response, true); err != nil {
		t.Fatal(err)
	}
	b.write(b.cli, rows+seguito("dopo"))
	b.run(1)
	if _, err := b.s.File(prompt, 0); err != nil {
		t.Fatal("chiuso il prompt usato dal rilancio:", err)
	}
	if _, err := b.s.File(response, 0); err == nil {
		t.Fatal("la risposta sostituita è ancora corrente")
	}
	rilancia(b, child)
	var next envelope.Envelope
	for _, e := range b.current() {
		if e.Identity.ExchangeID == old.Identity.ExchangeID {
			t.Fatal("il turno sostituito è ancora corrente")
		}
		if e.Context.Interface == "cli" && e.Execution.RoutingReason == old.Execution.RoutingReason && e.Identity.ParentExchangeID == old.Identity.ExchangeID && e.Identity.ExchangeID != child.Identity.ExchangeID {
			next = e
		}
	}
	if next.Identity.ExchangeID == "" {
		t.Fatal("manca il turno nuovo")
	}
	if _, err := b.s.Promote(next.Identity.ExchangeID, "longterm"); err == nil {
		t.Fatal("persa la promozione a lungo termine")
	}
	if !private(b, next.Data.Outputs[0].FileID) || private(b, next.Data.Inputs[0].FileID) {
		t.Fatal("la riservatezza non segue il file sostituito")
	}

	// Una risposta promossa da sola resta corrente con il suo prompt.
	b = nuovoBanco(t)
	b.write(b.cli, rows0(b, "prima"))
	b.run(1)
	old = b.current()[0]
	if _, err := b.s.Promote(old.Data.Outputs[0].FileID, "longterm"); err != nil {
		t.Fatal(err)
	}
	b.write(b.cli, rows0(b, "prima")+seguito("dopo"))
	b.run(1)
	for _, id := range []string{old.Data.Outputs[0].FileID, old.Data.Inputs[0].FileID} {
		if _, err := b.s.File(id, 0); err != nil {
			t.Fatal("chiuso un dato a lungo termine:", err)
		}
	}
}

func rows0(b *banco, reply string) string { return turno("u", b.lavoro, "domanda", reply) }

func private(b *banco, id string) bool {
	b.t.Helper()
	f, err := b.s.File(id, 0)
	if err != nil {
		b.t.Fatal(err)
	}
	raw, _ := json.Marshal(f.Labels)
	return strings.Contains(string(raw), "private")
}

func TestIngestDopoRipristino(t *testing.T) {
	for _, prima := range []bool{true, false} {
		b := nuovoBanco(t)
		zero, err := b.s.Revision()
		if err != nil {
			t.Fatal(err)
		}
		rows := rows0(b, "uno")
		b.write(b.cli, rows)
		b.run(1)
		target := zero
		if prima {
			if target, err = b.s.Revision(); err != nil {
				t.Fatal(err)
			}
		}
		rows += seguito("due")
		b.write(b.cli, rows)
		b.run(1)
		if _, err = b.s.Restore(target); err != nil {
			t.Fatal(err)
		}
		// Il ripristino vale finché la sessione non cambia.
		if r, err := b.try(true); err != nil || r.Imported != 0 {
			t.Fatal(r, err)
		}
		rows += seguito("tre")
		b.write(b.cli, rows)
		b.run(1)
		if xs := b.current(); len(xs) != 1 {
			t.Fatal("scambi correnti:", len(xs))
		}
		if u, err := b.s.Usage(3650); err != nil || u.Totals.Calls != 1 || u.Totals.InputTokens != 11 {
			t.Fatal(u.Totals, err)
		}
		// Lo scarto invece è definitivo, anche se poi si ripristina altro.
		e := b.current()[0]
		if _, err = b.s.Discard([]string{e.Identity.ExchangeID, e.Data.Outputs[0].FileID, e.Data.Inputs[0].FileID}); err != nil {
			t.Fatal(err)
		}
		b.write(b.cli, rows+seguito("quattro"))
		b.run(0)
	}
}

// Una sessione biforcata copia in un altro file i turni già fatti.
func TestIngestSessioneBiforcata(t *testing.T) {
	b := nuovoBanco(t)
	id := "00000000-0000-4000-8000-000000000001"
	rows := turno(id, b.lavoro, "domanda", "risposta")
	b.write(b.cli, rows)
	b.run(1)
	b.write(filepath.Join(filepath.Dir(b.cli), "copia.jsonl"), rows+turno("00000000-0000-4000-8000-000000000002", b.lavoro, "altra", "nuova"))
	b.run(1)
	// Gli identificativi brevi valgono solo dentro la loro sessione.
	for _, name := range []string{"x.jsonl", "y.jsonl"} {
		b.write(filepath.Join(filepath.Dir(b.cli), name), turno("1", b.lavoro, "breve", "sì"))
	}
	b.run(2)
}

func TestIngestCartellaAssente(t *testing.T) {
	b := nuovoBanco(t)
	b.cfg.Folders[filepath.Join(b.base, "disco staccato")] = ""
	b.write(b.cli, rows0(b, "ok"))
	b.run(1)
}

func TestIngestCartellaEliminata(t *testing.T) {
	b := nuovoBanco(t)
	fuori := filepath.Join(b.base, "Lavoro-altro", "x")
	b.write(b.cli, turno("a", filepath.Join(b.lavoro, "ramo", "eliminato"), "domanda", "ok")+turno("b", fuori, "no", "no")+
		turno("c", filepath.Join(b.base, "dati", "via"), "no", "no"))
	if r := b.run(1); r.Skipped != 2 {
		t.Fatal(r)
	}
	// Un collegamento interrotto non dice dove porta: non si importa.
	link := filepath.Join(b.lavoro, "rotto")
	if err := os.Symlink(fuori, link); err != nil {
		t.Fatal(err)
	}
	b.write(b.cli, turno("d", filepath.Join(link, "y"), "no", "no"))
	if r, err := b.try(false); err == nil || r.Imported != 0 {
		t.Fatal(r, err)
	}
}

func TestIngestMaiuscole(t *testing.T) {
	b := nuovoBanco(t)
	other := filepath.Join(b.base, "lavoro")
	if _, err := os.Stat(other); err != nil {
		t.Skip("il disco distingue le maiuscole")
	}
	b.cfg.Folders = map[string]string{other: store.DefaultProject, b.base: ""}
	b.write(b.cli, rows0(b, "ok")+turno("dati", filepath.Join(b.base, "DATI"), "no", "no"))
	if r := b.run(1); r.Skipped != 1 {
		t.Fatal(r)
	}
	if p := b.current()[0].Context.Project; p != store.DefaultProject {
		t.Fatal("progetto sbagliato", p)
	}
}

func TestIngestProgettoArchiviato(t *testing.T) {
	b := nuovoBanco(t)
	p := store.Project{ID: envelope.NewID("pr"), Name: "chiuso", Cloud: "ask", Archived: true}
	if _, err := b.s.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	b.cfg.Folders[b.lavoro] = p.ID
	b.write(b.cli, rows0(b, "ok"))
	b.try(false)
	p.Archived = false
	if _, err := b.s.SaveProject(p); err != nil {
		t.Fatal(err)
	}
	b.now = b.now.Add(time.Hour)
	b.run(1)
}

// Un turno che non si potrà mai salvare non si riprova ogni 30 secondi.
func TestIngestErrorePermanente(t *testing.T) {
	b := nuovoBanco(t)
	b.write(b.cli, strings.Replace(rows0(b, "ok"), `"input_tokens":3`, `"input_tokens":-3`, 1))
	for range 20 {
		if _, err := b.try(false); err == nil {
			t.Fatal("errore perso")
		}
		if x, err := b.s.IngestStatus("claude-code"); err != nil || x.Errors == "" {
			t.Fatal("lo stato non riporta l'errore", err)
		}
		b.now = b.now.Add(30 * time.Second)
	}
	list, err := b.s.Transactions()
	if err != nil || len(list) != 1 {
		t.Fatal("transazioni annullate:", len(list), err)
	}
	b.write(b.cli, rows0(b, "corretta"))
	b.run(1)
	if x, err := b.s.IngestStatus("claude-code"); err != nil || x.Errors != "" {
		t.Fatal(x, err)
	}
}
