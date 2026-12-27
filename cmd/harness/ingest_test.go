package main

import (
	"bytes"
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

func TestImportSessions(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	t.Setenv("HARNESS_DATA", data)
	t.Setenv("HOME", base)
	root := filepath.Join(base, "cli")
	dir := filepath.Join(base, "lavoro")
	for _, p := range []string{dir, filepath.Join(root, "p"), data} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	cfg := registry.IngestSettings{Folders: map[string]string{base: store.DefaultProject, dir: ""}, Roots: map[string]string{"claude-code": root}}
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Format(time.RFC3339)
	user := func(id, path string) string {
		return fmt.Sprintf(`{"type":"user","uuid":%q,"cwd":%q,"timestamp":%q,"message":{"content":"domanda"}}`+"\n", id, path, at)
	}
	reply := func(id, text string, n int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":"mod","stop_reason":"end_turn","content":%q,"usage":{"input_tokens":%d}}}`+"\n", at, id, text, n)
	}
	write := func(rows string) {
		if err := os.WriteFile(filepath.Join(root, "p", "s.jsonl"), []byte(rows), 0600); err != nil {
			t.Fatal(err)
		}
	}
	rows := user("a", data) + reply("1", "interna", 9) + user("b", t.TempDir()) + reply("2", "esterna", 9) + user("c", link) + reply("3", "vecchia", 2)
	write(rows)
	run := func(dry bool) importReport {
		r, err := importSessions(context.Background(), s, cfg, "", time.Time{}, now, dry, false)
		if err != nil {
			t.Error(err)
		}
		return r
	}
	if r := run(false); r.Skipped != 2 || r.Pending != 1 || r.Imported != 0 {
		t.Fatal(r)
	}
	now = now.Add(2 * time.Minute)
	if r := run(true); r.Imported != 1 {
		t.Fatal(r)
	}
	if p, err := s.Projects(); err != nil || len(p) != 1 {
		t.Fatal(p, err)
	}
	ch := make(chan importReport, 2)
	for range 2 {
		go func() { ch <- run(false) }()
	}
	if a, b := <-ch, <-ch; a.Imported+b.Imported != 1 {
		t.Fatal(a, b)
	}
	current := func() envelope.Envelope {
		list, err := s.Search(store.Filter{})
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		return list[0].Envelope
	}
	old := current()
	p, err := s.Project(old.Context.Project)
	if err != nil || p.Cloud != "ask" || p.Name != "lavoro" || old.Context.Interface != "cli" || old.Execution.Model != "mod" {
		t.Fatal(p, old, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	if r := run(false); r.Imported != 0 {
		t.Fatal(r)
	}
	rows += reply("4", "nuova", 5)
	write(rows)
	if r := run(false); r.Imported != 1 {
		t.Fatal(r)
	}
	e := current()
	if e.Identity.ParentExchangeID != old.Identity.ExchangeID {
		t.Fatal(e)
	}
	if xs, err := s.Search(store.Filter{Query: "vecchia"}); err != nil || len(xs) != 0 {
		t.Fatal(xs, err)
	}
	if n, err := s.Counts(nil); err != nil || n.Exchanges != 1 || n.Files != 2 {
		t.Fatal(n, err)
	}
	if u, err := s.Usage(2); err != nil || u.Totals.InputTokens != 7 || u.Totals.Calls != 1 {
		t.Fatal(u, err)
	}
	if m, err := s.Metrics(nil, 36500); err != nil || len(m) != 0 {
		t.Fatal("importazione misurata", m, err)
	}
	if x, err := s.IngestStatus("claude-code"); err != nil || x.Turn != "c" || x.Errors != "" {
		t.Fatal(x, err)
	}
	tx, err := txn.Begin(s)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Reserve(tx.ID(), "prova", "claude", now.Add(-2*time.Minute), time.Minute, 1, envelope.Cost{}, store.Limits{DailyCalls: 1}); err != nil {
		t.Error(err)
	}
	tx.Rollback(nil)
	if _, err = s.Discard([]string{e.Identity.ExchangeID, e.Data.Outputs[0].FileID}); err != nil {
		t.Fatal(err)
	}
	write(rows + reply("5", "ultima", 1))
	if r := run(false); r.Imported != 0 {
		t.Fatal(r)
	}
	write(user("", dir) + reply("6", "errore", 2))
	if _, err = importSessions(context.Background(), s, cfg, "claude-code", time.Time{}, now, false, false); err == nil {
		t.Fatal("manca errore")
	}
	if x, err := s.IngestStatus("claude-code"); err != nil || !strings.Contains(x.Errors, "identificativo") {
		t.Fatal(x, err)
	}
}

func TestImportAutomatico(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	data := filepath.Join(base, "data")
	t.Setenv("HARNESS_DATA", data)
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := filepath.Join(base, "cli")
	if err = os.MkdirAll(filepath.Join(root, "p"), 0700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	rows := fmt.Sprintf(`{"type":"user","uuid":"a","cwd":%q,"timestamp":"2026-01-01T12:00:00Z","message":{"content":"prima"}}
{"type":"user","message":{"content":[{"type":"tool_result"}]},"toolUseResult":{"filePath":"f","structuredPatch":[]}}
{"type":"assistant","message":{"id":"m","stop_reason":"end_turn","content":"risposta"}}
{"type":"user","uuid":"b","cwd":%q,"timestamp":"2026-01-01T12:00:01Z","message":{"content":"seconda"}}
`, base, base)
	if err = os.WriteFile(filepath.Join(root, "p", "s.jsonl"), []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	c := cli{store: s}
	for _, enabled := range []bool{false, true} {
		raw := fmt.Sprintf(`{"ingest":{"enabled":%t,"folders":{%q:%q},"roots":{"claude-code":%q}}}`, enabled, base, store.DefaultProject, root)
		if err = os.WriteFile(filepath.Join(data, "config.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		ticks := make(chan time.Time, 1)
		ticks <- at.Add(time.Second)
		close(ticks)
		c.watchSessions(context.Background(), ticks)
		xs, err := s.Search(store.Filter{Project: store.DefaultProject})
		if err != nil || enabled && len(xs) != 1 || !enabled && len(xs) != 0 {
			t.Fatal(enabled, xs, err)
		}
	}
}

func TestIngestComando(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base)
	data := filepath.Join(base, "data")
	t.Setenv("HARNESS_DATA", data)
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "codex")
	dir := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"ingest":{"folders":{%q:""},"roots":{"codex":%q}}}`, base, root)
	if err := os.WriteFile(filepath.Join(data, "config.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	for i, cwd := range []string{data, base} {
		rows := fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q}}
{"type":"event_msg","timestamp":"2020-01-01T10:00:00Z","payload":{"type":"task_started","turn_id":"t1"}}
{"type":"turn_context","payload":{"cwd":%q}}
{"type":"response_item","payload":{"type":"message","role":"user","content":"ciao"}}
{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"ok"}}
`, cwd, base)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("rollout-%d.jsonl", i)), []byte(rows), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args string) []byte {
		var out, diag bytes.Buffer
		c := cli{out: &out, diag: &diag}
		if code := c.execute(context.Background(), strings.Fields("ingest --json "+args)); code != 0 {
			t.Fatal(args, code, diag.String())
		}
		return out.Bytes()
	}
	for _, tc := range []struct {
		args string
		want int
	}{
		{"--source claude-code", 0}, {"--since 7d", 0}, {"--source codex --dry-run", 1}, {"--source codex", 1}, {"", 0},
	} {
		var x importReport
		if err := json.Unmarshal(run(tc.args), &x); err != nil || x.Imported != tc.want {
			t.Fatal(tc, x, err)
		}
	}
	var status []store.IngestStatus
	if err := json.Unmarshal(run("status"), &status); err != nil || status[0].Turn != "t1" {
		t.Fatal(status, err)
	}
}

func TestIngestSolaLettura(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "dati")
	t.Setenv("HOME", base)
	t.Setenv("HARNESS_DATA", data)
	run := func() {
		for _, args := range [][]string{{"ingest", "status", "--json"}, {"ingest", "--dry-run", "--full"}} {
			var out, diag bytes.Buffer
			c := cli{out: &out, diag: &diag}
			if code := c.execute(context.Background(), args); code != 0 || !json.Valid(out.Bytes()) {
				t.Fatal(code, diag.String(), out.String())
			}
		}
	}
	run()
	if _, err := os.Stat(data); !os.IsNotExist(err) {
		t.Fatal("creata cartella dati", err)
	}
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		entries, err := os.ReadDir(data)
		if err != nil {
			t.Fatal(err)
		}
		var result strings.Builder
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&result, entry.Name(), info.ModTime(), info.Size())
		}
		return result.String()
	}
	before := snapshot()
	run()
	if after := snapshot(); before != after {
		t.Fatal(before, after)
	}
}

func TestIngestCursore(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "dati")
	t.Setenv("HOME", base)
	t.Setenv("HARNESS_DATA", data)
	root := filepath.Join(base, "cli")
	dir := filepath.Join(root, "p")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.jsonl")
	cfg := registry.IngestSettings{Folders: map[string]string{base: ""}, Roots: map[string]string{"claude-code": root}}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := fmt.Sprintf(`{"type":"user","uuid":"a","timestamp":"2025-01-01T00:00:00Z","cwd":%q,"message":{"content":"prima"}}
{"type":"assistant","message":{"id":"a","stop_reason":"end_turn","content":"risposta"}}
`, base)
	write := func() {
		if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now, now); err != nil {
			t.Fatal(err)
		}
	}
	write()
	s, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := func(full bool, want int) store.IngestCursor {
		r, err := importSessions(context.Background(), s, cfg, "claude-code", time.Time{}, now, false, full)
		if err != nil || r.Imported != want {
			t.Fatal(r, err)
		}
		cursors, err := s.IngestCursors("claude-code")
		if err != nil || cursors[path].Size != int64(len(rows)) {
			t.Fatal(cursors, err)
		}
		return cursors[path]
	}
	first := run(false, 1)
	rows = strings.Replace(rows, "prima", "altra", 1)
	write()
	if run(false, 0) != first {
		t.Fatal("cursore cambiato senza novità")
	}
	run(true, 1)
	offset := len(rows)
	rows += fmt.Sprintf(`{"type":"user","uuid":"b","timestamp":"2026-01-01T00:00:00Z","cwd":%q,"message":{"content":"poi"}}
{"type":"assistant","message":{"id":"b","stop_reason":"end_turn","content":"ok"}}
`, base)
	write()
	pending := run(false, 0)
	var cursor struct{ Offset int64 }
	if err = json.Unmarshal([]byte(pending.Cursor), &cursor); err != nil || cursor.Offset != int64(offset) {
		t.Fatal(cursor, err)
	}
	now = now.Add(2 * time.Minute)
	last := run(false, 1)
	if last.RetryAt != 0 {
		t.Fatal(last)
	}
	rows += fmt.Sprintf(`{"type":"user","uuid":"c","timestamp":"2025-01-01T00:00:00Z","cwd":%q,"message":{"content":"terza"}}
{"type":"assistant","message":{"id":"c","stop_reason":"end_turn","content":"ok","usage":{"input_tokens":-1}}}
`, base)
	write()
	if _, err = importSessions(context.Background(), s, cfg, "claude-code", time.Time{}, now, false, false); err == nil {
		t.Fatal("atteso errore di validazione")
	}
	cursors, err := s.IngestCursors("claude-code")
	if err != nil || cursors[path].Cursor != last.Cursor || cursors[path].Error == "" {
		t.Fatal(cursors, err)
	}
	rows = strings.Replace(rows, "-1}", "11}", 1)
	now = now.Add(retryAfter)
	write()
	run(false, 1)
}

func TestIngestTabella(t *testing.T) {
	for _, tc := range []struct {
		value any
		label string
	}{
		{importReport{Dry: true, Imported: 1}, "DA IMPORTARE"},
		{importReport{Imported: 2}, "IMPORTATI"},
		{[]store.IngestStatus{{Source: "codex", Turn: "turno", Errors: "problema"}}, "ULTIMO TURNO"},
	} {
		var out bytes.Buffer
		if err := renderTable(&out, "ingest", tc.value); err != nil || !strings.Contains(out.String(), tc.label) {
			t.Fatal(out.String(), err)
		}
	}
}
