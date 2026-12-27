package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"harness/internal/adapter"
	"harness/internal/journal"
	"harness/internal/notice"
	"harness/internal/registry"
	"harness/internal/store"
)

func init() { services["stats"], services["log"] = (*cli).stats, (*cli).log }

func (c *cli) stats(_ context.Context, o options) error {
	days, err := o.number("days", 30)
	if err != nil || days > 36500 || len(o.args) != 0 {
		return errUsage
	}
	return c.print(registry.Metrics(c.store, c.catalog, nil, days))
}

func (c *cli) log(_ context.Context, o options) error {
	limit, err := o.number("limit", 50)
	if err != nil || len(o.args) != 0 || o.has("level") && !slices.Contains(journal.Levels, o.get("level")) {
		return errUsage
	}
	return c.print(journal.Read(c.store.Dir(), o.get("level"), limit, time.Time{}))
}

// stuckAfter è da quanto un'attività deve fallire senza mai riuscire per dirla ferma.
const stuckAfter = 10 * time.Minute

// trouble ricorda da quando un'attività di fondo non riesce. Il valore vuoto è pronto.
type trouble struct {
	mu    sync.Mutex
	since time.Time
	last  string
}

func (t *trouble) report(name string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err == nil {
		t.since, t.last = time.Time{}, ""
		return
	}
	if t.since.IsZero() {
		t.since = time.Now()
	}
	// Lo stesso errore a ogni giro riempirebbe il registro.
	if code := store.Recorded(err); code != t.last {
		t.last = code
		slog.Warn(name+" non riuscita", "component", "server", store.Logged(err))
	}
}
func (t *trouble) stuck() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.since.IsZero() && time.Since(t.since) >= stuckAfter
}

// sentinel confronta lo stato di motori e attività di fondo con quello del giro
// prima. Legge l'archivio, quindi vede anche le corse di altri processi e non
// ne rallenta nessuna.
type sentinel struct {
	store   *store.Store
	catalog registry.Catalog
	center  *notice.Center
	tasks   map[string]*trouble // nome → stato
	was     map[string]condition
}

type condition struct{ quota, failing, stuck bool }

func (g *sentinel) watch(ctx context.Context) {
	ticks := time.NewTicker(30 * time.Second)
	defer ticks.Stop()
	for {
		g.check()
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
		}
	}
}

func (g *sentinel) check() {
	for _, id := range slices.Sorted(maps.Keys(g.catalog)) {
		e := g.catalog[id]
		state, err := g.store.EngineStatus(id, e.Limits, e.Cost)
		if err != nil {
			continue // archivio occupato: si riprova al prossimo giro
		}
		failing, err := g.store.Failing(id)
		if err != nil {
			continue
		}
		wait := &store.EngineWait{Engine: e.Name, ResetAt: state.ResetAt}
		g.compare(id, e.Name, condition{quota: state.State == "exhausted", failing: failing}, "Disponibile dalle "+wait.When())
	}
	for _, name := range slices.Sorted(maps.Keys(g.tasks)) {
		g.compare(name, name, condition{stuck: g.tasks[name].stuck()}, "")
	}
}

// compare avvisa dei soli cambiamenti: ciò che c'era all'avvio è già noto.
func (g *sentinel) compare(id, name string, now condition, reset string) {
	was, seen := g.was[id]
	if g.was == nil {
		g.was = map[string]condition{}
	}
	g.was[id] = now
	if !seen {
		return
	}
	tell := func(event, title, text string) {
		attr := slog.String("engine", id)
		if g.tasks[id] != nil {
			attr = slog.String("type", id)
		}
		slog.Info("cambio di stato: "+event, "component", "avvisi", attr)
		g.center.Send(event, id, "Harness: "+title, text)
	}
	if now.quota && !was.quota {
		tell(notice.Quota, "quota di "+name+" esaurita", reset)
	}
	if now.failing && !was.failing {
		tell(notice.Failing, name+" non risponde bene", "Le ultime tre chiamate sono fallite: vedere harness stats")
	}
	if now.stuck && !was.stuck {
		tell(notice.Stalled, name+" ferma", "Non riesce da oltre dieci minuti: vedere harness log")
	}
	if now == (condition{}) && was != now {
		tell(notice.Recovered, "servizio tornato", name+" funziona di nuovo")
	}
}

// jobNotice è titolo e testo dell'avviso per un lavoro concluso.
func jobNotice(j store.Job) (title, text string) {
	title = map[string]string{"done": "Harness: lavoro finito", "failed": "Harness: lavoro fallito", "cancelled": "Harness: lavoro annullato"}[j.Status]
	if title == "" {
		title = "Harness"
	}
	return title, j.ID
}

func msText(n *int64) string {
	if n == nil {
		return "–"
	}
	return fmt.Sprintf("%.1f s", float64(*n)/1000)
}

func renderStats(w io.Writer, r registry.MetricsReport) error {
	tw := newTabwriter(w)
	both := func(s *store.Spread) string {
		if s == nil {
			return "–"
		}
		return msText(&s.P50) + " / " + msText(&s.P95)
	}
	if len(r.Engines) == 0 {
		fmt.Fprintln(tw, "Nessuna chiamata misurata.")
	} else {
		fmt.Fprintln(tw, "MOTORE\tCHIAMATE\tFALLITE\tPRIMO TESTO\tDURATA\tTOKEN/S\tERRORI")
		for _, e := range r.Engines {
			speed := "–"
			if e.TokensPerSecond != nil {
				speed = fmt.Sprintf("%.1f", *e.TokensPerSecond)
			}
			var codes []string
			for _, code := range slices.Sorted(maps.Keys(e.Errors)) {
				codes = append(codes, fmt.Sprintf("%s %d", cleanText(code), e.Errors[code]))
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", cleanText(e.Engine), thousands(e.Calls), thousands(e.Failed), both(e.First), both(e.Duration), speed, strings.Join(codes, ", "))
		}
		fmt.Fprintln(tw, "\nGIORNO\tMOTORE\tCHIAMATE\tFALLITE\tDURATA")
		for _, e := range r.Engines {
			for _, d := range e.Daily {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", d.Date, cleanText(e.Engine), thousands(d.Calls), thousands(d.Failed), msText(d.DurationP50))
			}
		}
		fmt.Fprintln(tw, "\nTempi delle chiamate riuscite: mediana / 95° percentile, per giorno la mediana.")
	}
	fmt.Fprintf(tw, "Lavori in coda: %d, in corso: %d\n", r.Jobs.Queued, r.Jobs.Running)
	for _, x := range r.Exhausted {
		fmt.Fprintf(tw, "Quota esaurita: %s\n", (&store.EngineWait{Engine: x.Engine, ResetAt: x.ResetAt, Cause: adapter.Quota, Guess: x.Source == "estimate"}).Error())
	}
	return tw.Flush()
}

func renderLog(w io.Writer, list []journal.Entry) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Registro vuoto.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "ORA\tLIVELLO\tCOMPONENTE\tEVENTO\tMOTORE\tCODICE\tRIFERIMENTO")
	for _, e := range list {
		ref := e.Exchange
		for _, other := range []string{e.Job, e.Run} {
			if ref == "" {
				ref = other
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Time.Local().Format("02/01/2006 15:04:05"), e.Level, cleanText(e.Component), cleanText(e.Event), cleanText(e.Engine), cleanText(e.Code), cleanText(ref))
	}
	return tw.Flush()
}

// renderWatch stampa stats e log dai tipi stessi, false se la forma è un'altra.
func renderWatch(w io.Writer, command string, data []byte) (bool, error) {
	if command == "log" {
		var list []journal.Entry
		if json.Unmarshal(data, &list) != nil {
			return false, nil
		}
		return true, renderLog(w, list)
	}
	var r registry.MetricsReport
	if json.Unmarshal(data, &r) != nil {
		return false, nil
	}
	return true, renderStats(w, r)
}
