package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"fmt"
	"log/slog"
	"os"

	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"harness/internal/envelope"
	"harness/internal/ingest"
	"harness/internal/registry"
	"harness/internal/store"
	"harness/internal/txn"
)

type importReport struct {
	Imported int    `json:"imported"`
	Skipped  int    `json:"skipped"`
	Pending  int    `json:"pending"`
	Files    int    `json:"files"` // entrati in B, o che entrerebbero
	Dry      bool   `json:"dry_run"`
	Note     string `json:"note,omitempty"` // ciò che la visita delle cartelle non ha potuto fare
}

func (c *cli) ingest(ctx context.Context, o options) error {
	if len(o.args) > 0 {
		if len(o.args) != 1 || o.args[0] != "status" || o.has("source") || o.has("since") || o.has("dry-run") || o.has("full") {
			return errUsage
		}
		sources, err := ingest.Defaults()
		if err != nil {
			return err
		}
		var list []store.IngestStatus
		for _, src := range sources {
			x, err := c.store.IngestStatus(src.Name())
			if err != nil {
				return err
			}
			list = append(list, x)
		}
		if x, err := c.store.IngestStatus(visitSource); err != nil {
			return err
		} else if x.Errors != "" {
			list = append(list, x)
		}
		return c.print(list, nil)
	}
	now := time.Now()
	var since time.Time
	if age := o.get("since"); o.has("since") {
		n, err := strconv.Atoi(strings.TrimSuffix(age, "d"))
		if err != nil || n < 1 || n > 36500 || !strings.HasSuffix(age, "d") {
			return errUsage
		}
		since = now.AddDate(0, 0, -n)
	}
	cfg, err := loadSettings(c.store.Dir())
	if err != nil {
		return err
	}
	return c.print(importSessions(ctx, c.store, cfg.Ingest, o.get("source"), since, now, o.flag("dry-run"), o.flag("full")))
}

func (c *cli) watchSessions(ctx context.Context, ticks <-chan time.Time) {
	for {
		select {
		case <-ctx.Done():
			return
		case now, ok := <-ticks:
			if !ok {
				return
			}
			cfg, err := loadSettings(c.store.Dir())
			if err == nil && cfg.Ingest.Enabled {
				var r importReport
				if r, err = importSessions(ctx, c.store, cfg.Ingest, "", time.Time{}, now, false, false); r.Note != "" {
					// Il dettaglio cita percorsi: sta in harness ingest status.
					slog.Warn("visita delle cartelle incompleta, vedere harness ingest status", "component", "importazione")
				}
			}
			if ctx.Err() == nil {
				c.importing.report("importazione", err)
			}
		}
	}
}

func realDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("serve un percorso assoluto")
	}
	real, err := filepath.EvalSymlinks(path)
	if !missing(err) {
		return real, err
	}
	// Una cartella eliminata o un disco staccato valgono per la parte che c'è
	// ancora. Un collegamento interrotto invece non dice dove portava.
	if _, e := os.Lstat(path); !missing(e) {
		return "", errors.Join(err, e)
	}
	up, base := filepath.Split(filepath.Clean(path))
	if base == "" {
		return "", err
	}
	if up, err = realDir(filepath.Clean(up)); err != nil {
		return "", err
	}
	return filepath.Join(up, base), nil
}

func missing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// sameDir confronta le cartelle, non il testo: sui dischi che ignorano le
// maiuscole lo stesso percorso si può scrivere in più modi.
func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// enclosing risale da path e restituisce la prima radice, cioè la più specifica.
func enclosing(path string, roots ...string) string {
	for {
		for _, root := range roots {
			if sameDir(root, path) {
				return root
			}
		}
		up := filepath.Dir(path)
		if up == path {
			return ""
		}
		path = up
	}
}
func inside(root, path string) bool { return enclosing(path, root) != "" }

// allowedFolder restituisce la cartella ammessa che contiene dir, vuota se manca.
func allowedFolder(dir, data string, roots []string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", nil
	}
	path, err := realDir(dir)
	if err != nil || inside(data, path) {
		return "", err
	}
	return enclosing(path, roots...), nil
}

// retryAfter è l'attesa prima di riprovare un file invariato che ha dato errore.
const retryAfter = 10 * time.Minute

func importSessions(ctx context.Context, s *store.Store, cfg registry.IngestSettings, only string, since, now time.Time, dry, full bool) (importReport, error) {
	r := importReport{Dry: dry}
	data, err := filepath.EvalSymlinks(s.Dir())
	if dry && errors.Is(err, os.ErrNotExist) {
		data = s.Dir()
	} else if err != nil {
		return r, err
	}
	if !dry {
		// Anche la lettura è serializzata per non pubblicare una versione superata.
		lock, err := os.Open(data)
		if err != nil {
			return r, err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			return r, err
		}
	}
	folders := map[string]string{}
	var roots []string
	for path, project := range cfg.Folders {
		root, err := realDir(path)
		if err != nil {
			return r, fmt.Errorf("cartella %q: %w", path, err)
		}
		if i := slices.IndexFunc(roots, func(x string) bool { return sameDir(x, root) }); i >= 0 {
			if folders[roots[i]] != project {
				return r, fmt.Errorf("progetti diversi per %s", root)
			}
			continue
		}
		folders[root] = project
		roots = append(roots, root)
	}
	sources, err := ingest.Defaults()
	if err != nil {
		return r, err
	}
	constructors := map[string]func(string) ingest.Source{"codex": ingest.NewCodex, "claude-code": ingest.NewClaude, "antigravity": ingest.NewAntigravity}
	if only != "" && constructors[only] == nil {
		return r, fmt.Errorf("fonte sconosciuta: %s", only)
	}
	for name, path := range cfg.Roots {
		if constructors[name] == nil || !filepath.IsAbs(path) {
			return r, fmt.Errorf("radice non valida per %s", name)
		}
	}
	// Un cambio delle cartelle ammesse rende rilevanti anche sessioni già viste.
	raw, _ := json.Marshal(folders)
	scope := fmt.Sprintf("%x", sha256.Sum256(raw))
	// Le cartelle si ripetono in quasi tutti i turni.
	type place struct {
		root string
		err  error
	}
	places := map[string]place{}
	folderOf := func(dir string) (string, error) {
		p, ok := places[dir]
		if !ok {
			p.root, p.err = allowedFolder(dir, data, roots)
			places[dir] = p
		}
		return p.root, p.err
	}
	var failures error
	visit := newVisit(dry)
	for _, src := range sources {
		name := src.Name()
		if only != "" && only != name {
			continue
		}
		if path, ok := cfg.Roots[name]; ok {
			src = constructors[name](path)
		}
		var known map[string]store.IngestCursor
		if !full {
			known, err = s.IngestCursors(name)
			if err != nil {
				return r, err
			}
		}
		var waiting error
		sessions, problem := ingest.Changes(src, since, func(session ingest.Session) bool {
			prev := known[session.Path]
			same := prev.Scope == scope+session.Metadata && (prev.RetryAt <= 0 || now.UnixNano() < prev.RetryAt) && prev.Size == session.Size && prev.Modified == session.Modified.UnixNano()
			if same && prev.Error != "" {
				waiting = errors.Join(waiting, errors.New(prev.Error))
			}
			return same
		})
		problem = errors.Join(problem, waiting)
		for _, session := range sessions {
			if ctx.Err() != nil {
				return r, ctx.Err()
			}
			prev := known[session.Path]
			var from ingest.Cursor
			if prev.Scope == scope+session.Metadata && prev.Size <= session.Size {
				if json.Unmarshal([]byte(prev.Cursor), &from) != nil {
					from = ingest.Cursor{}
				}
			}
			var turns []ingest.Turn
			var next ingest.Cursor
			var failed error
			if dir, err := realDir(session.Dir); session.Excluded || err == nil && inside(data, dir) {
				r.Skipped++
			} else {
				turns, next, failed = src.Read(session, from)
			}
			var retryAt int64
			for _, t := range turns {
				if ctx.Err() != nil {
					return r, ctx.Err()
				}
				root, err := folderOf(t.Dir)
				if err != nil {
					failed = errors.Join(failed, fmt.Errorf("%s/%s: %w", session.ID, t.TurnID, err))
					continue
				}
				if root == "" {
					r.Skipped++
					continue
				}
				if t.Ended.IsZero() {
					t.Ended = session.Modified
				}
				if t.Started.IsZero() {
					t.Started = t.Ended
				}
				if t.Ended.Before(since) {
					continue
				}
				in := area{data, root, roots, folders}
				if !t.Complete || t.Last && now.Sub(t.Ended) < 2*time.Minute {
					r.Pending++
					running := t
					if !t.Complete {
						running.Ended = now
					}
					failed = errors.Join(failed, visit.add(s, in, running, "", "", false))
					// Un turno incompleto richiede altre righe. Uno completo
					// va riletto anche a file fermo, ma solo alla scadenza.
					retryAt = -1
					if t.Complete {
						retryAt = t.Ended.Add(2 * time.Minute).UnixNano()
					}
					continue
				}
				added, err := saveTurn(ctx, s, t, in, visit)
				if ctx.Err() != nil {
					return r, ctx.Err()
				}
				if err != nil {
					failed = errors.Join(failed, fmt.Errorf("%s/%s: %w", session.ID, t.TurnID, err), visit.add(s, in, t, "", "", false))
				} else if added {
					r.Imported++
				}
			}
			problem = errors.Join(problem, failed)
			// Una lettura con --since non deve nascondere i turni anteriori.
			if !dry && since.IsZero() {
				state := store.IngestCursor{Scope: scope + session.Metadata, Size: session.Size, Modified: session.Modified.UnixNano(), RetryAt: retryAt}
				if failed != nil {
					// Il punto di lettura non avanza. Il file invariato si
					// riprova più tardi, uno cresciuto subito.
					next, state.Error = from, failed.Error()
					if again := now.Add(retryAfter).UnixNano(); retryAt <= 0 || again < retryAt {
						state.RetryAt = again
					}
				} else if retryAt != 0 {
					next = next.BeforeLast()
				}
				cursor, _ := json.Marshal(next)
				state.Cursor = string(cursor)
				if state != prev {
					problem = errors.Join(problem, s.SaveIngestCursor(name, session.Path, state))
				}
			}
		}
		if !dry {
			msg := ""
			if problem != nil {
				msg = problem.Error()
			}
			problem = errors.Join(problem, s.IngestErrors(name, msg))
		}
		if problem != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", name, problem))
		}
	}
	// I turni sono già in archivio: un errore qui non li tocca.
	if err = visit.run(ctx, s); ctx.Err() != nil {
		return r, ctx.Err()
	} else if err != nil {
		visit.problems["visita non salvata, "+store.Recorded(err)]++
		failures = errors.Join(failures, fmt.Errorf("%s: %w", visitSource, err))
	}
	r.Files, r.Note = visit.entered, visit.note(now)
	if !dry && r.Note != "" {
		// Resta finché un'altra visita non ha qualcosa da dire.
		failures = errors.Join(failures, s.IngestErrors(visitSource, r.Note))
	}
	return r, failures
}

func saveTurn(ctx context.Context, s *store.Store, t ingest.Turn, in area, v *visit) (bool, error) {
	if t.TurnID == "" || t.SessionID == "" {
		return false, errors.New("identificativo mancante")
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return false, err
	}
	i := store.Import{Source: t.Source, Session: t.SessionID, Turn: t.TurnID, Digest: fmt.Sprintf("%x", sha256.Sum256(raw)), Folder: in.root, Project: in.folders[in.root]}
	ok, err := s.PlanImport(&i)
	if err != nil || !ok {
		return false, err
	}
	saved := func(exchange string) (bool, error) {
		for _, f := range i.Touched {
			if f.New {
				v.entered++
			}
			if key := fileKey(f.Folder, f.Path); f.New && f.Kind == "observed" {
				v.observed[key] = true
			} else if f.Kind == "generated" {
				delete(v.observed, key)
			}
		}
		return true, v.add(s, in, t, i.Project, exchange, true)
	}
	if v.dry {
		if err = in.touched(ctx, s, nil, v, &i, t); err != nil {
			return false, err
		}
		return saved("")
	}
	tx, err := txn.Begin(s)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(errors.New("importazione interrotta"))
	put := func(name, text string) (store.File, error) {
		return tx.Put(store.File{Project: i.Project, Name: name, MediaType: "text/plain"}, []byte(text))
	}
	prompt, err := put("prompt", t.Prompt)
	if err != nil {
		return false, err
	}
	response, err := put("response", t.Response)
	if err != nil {
		return false, err
	}
	if err = in.touched(ctx, s, tx, v, &i, t); err != nil {
		return false, err
	}
	id := envelope.NewID("ex")
	trace := strings.ReplaceAll(id[3:], "-", "")
	if t.Model == "" {
		t.Model = "unknown"
	}
	e := envelope.Envelope{
		SchemaVersion: envelope.Version,
		Identity:      envelope.Identity{ExchangeID: id, TransactionID: tx.ID(), ParentExchangeID: i.Previous, TraceID: trace, SpanID: trace[16:]},
		Context:       envelope.Context{Interface: "cli", Actor: "user", Project: i.Project, MemoryLevel: "project"},
		Intent:        envelope.Intent{Purpose: "create", InputTypes: []string{"text"}, OutputType: "text"},
		Execution:     envelope.Execution{Engine: t.Engine, Provider: t.Source, Model: t.Model, Params: map[string]any{}, Extensions: []any{}, RoutingReason: "importazione CLI"},
		Data:          envelope.Data{Inputs: []envelope.FileRef{prompt.Ref("prompt")}, Outputs: []envelope.FileRef{response.Ref("response")}},
		Outcome:       envelope.Outcome{Status: "ok", StartedAt: t.Started, EndedAt: t.Ended, Usage: envelope.Usage{InputTokens: t.InputTokens, OutputTokens: t.OutputTokens}, Cost: envelope.Cost{Currency: "USD", Basis: "subscription"}, ContentCredentials: []any{}},
	}
	if err = tx.Import(i, e); err != nil {
		return false, err
	}
	if _, err = tx.CommitContext(ctx); err != nil {
		return false, err
	}
	return saved(id)
}
