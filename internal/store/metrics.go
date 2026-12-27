package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"harness/internal/envelope"
)

// Metric misura una chiamata a un motore.
type Metric struct {
	ID, Engine, Model, Purpose string
	Origins                    []string // progetti dei dati usati
	StartedAt                  time.Time
	Queued, Duration           time.Duration
	First                      *time.Duration // manca se non è arrivato testo
	Usage                      envelope.Usage
	Error                      string // codice, vuoto se riuscita
}

// Measure lascia la misura nel workspace: entra nell'archivio con la chiusura
// della transazione, anche annullata.
func (w *Workspace) Measure(m Metric) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.owner == nil {
		return ErrClosed
	}
	if !envelope.ValidID(m.ID, "ex") {
		return errors.New("ID della chiamata non valido")
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(w.root(), "metric-"+m.ID+".json"), raw, 0600)
}

const metricTime = "2006-01-02T15:04:05.000Z"

// saveMetrics scrive in una transazione propria, dopo quella della corsa.
func (w *Workspace) saveMetrics() {
	paths, _ := filepath.Glob(filepath.Join(w.root(), "metric-*.json"))
	var metrics []Metric
	for _, path := range paths {
		var m Metric
		raw, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(raw, &m)
		}
		if err != nil {
			slog.Warn("misura non letta", "component", "archivio", Logged(err))
			continue
		}
		metrics = append(metrics, m)
	}
	if len(metrics) == 0 {
		return
	}
	err := w.s.write(func(tx *sql.Tx) error {
		for _, m := range metrics {
			var first any
			if m.First != nil {
				first = m.First.Milliseconds()
			}
			if _, err := tx.Exec("INSERT OR REPLACE INTO metrics VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)", m.ID, m.Engine, m.Model, m.Purpose, jsonList(m.Origins), m.StartedAt.UTC().Format(metricTime),
				m.Queued.Milliseconds(), first, m.Duration.Milliseconds(), m.Usage.InputTokens, m.Usage.OutputTokens, m.Usage.Estimated, m.Error); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("misure non salvate", "component", "archivio", Logged(err))
	}
}

// Spread sono mediana e 95° percentile, in millisecondi.
type Spread struct {
	P50 int64 `json:"p50"`
	P95 int64 `json:"p95"`
}

func spread(list []int64) *Spread {
	if len(list) == 0 {
		return nil
	}
	slices.Sort(list)
	at := func(p float64) int64 { return list[int(math.Ceil(p*float64(len(list))))-1] }
	return &Spread{at(.5), at(.95)}
}

type DailyMetrics struct {
	Date         string `json:"date"`
	Calls        int64  `json:"calls"`
	Failed       int64  `json:"failed"`
	OutputTokens int64  `json:"output_tokens"`
	DurationP50  *int64 `json:"duration_p50_ms"`
	durations    []int64
}

// EngineMetrics riassume un motore. Durate, primo testo e velocità vengono dalle
// sole chiamate riuscite: un rifiuto immediato farebbe sembrare veloce il motore.
type EngineMetrics struct {
	Engine          string           `json:"engine"`
	Calls           int64            `json:"calls"`
	Failed          int64            `json:"failed"`
	Errors          map[string]int64 `json:"errors"`
	Queued          *Spread          `json:"queued_ms"`
	First           *Spread          `json:"first_text_ms"`
	Duration        *Spread          `json:"duration_ms"`
	TokensPerSecond *float64         `json:"tokens_per_second"`
	Estimated       int64            `json:"estimated_calls"` // token stimati da noi
	Daily           []*DailyMetrics  `json:"daily"`
}

// Metrics riassume gli ultimi giorni, in UTC come i consumi.
func (s *Store) Metrics(projects []string, days int) ([]*EngineMetrics, error) {
	if days < 1 || days > 36500 {
		return nil, errors.New("intervallo non valido")
	}
	rows, err := s.db.Query(`SELECT engine,substr(started_at,1,10),queued_ms,first_ms,duration_ms,output_tokens,estimated,error FROM metrics
 WHERE started_at>=?2 AND (json_array_length(?1)=0 OR NOT EXISTS(SELECT 1 FROM json_each(origins) WHERE value NOT IN (SELECT value FROM json_each(?1))))
 ORDER BY engine,started_at`, jsonList(projects), time.Now().UTC().AddDate(0, 0, 1-days).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*EngineMetrics{}
	var queued, first, took []int64
	var tokens, busy int64
	closeEngine := func() {
		if len(out) == 0 {
			return
		}
		e := out[len(out)-1]
		e.Queued, e.First, e.Duration = spread(queued), spread(first), spread(took)
		if busy > 0 {
			speed := float64(tokens) * 1000 / float64(busy)
			e.TokensPerSecond = &speed
		}
		for _, d := range e.Daily {
			if x := spread(d.durations); x != nil {
				d.DurationP50 = &x.P50
			}
		}
		queued, first, took, tokens, busy = nil, nil, nil, 0, 0
	}
	for rows.Next() {
		var engine, date, code string
		var wait, duration, output, estimated int64
		var text sql.NullInt64
		if err = rows.Scan(&engine, &date, &wait, &text, &duration, &output, &estimated, &code); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Engine != engine {
			closeEngine()
			out = append(out, &EngineMetrics{Engine: engine, Errors: map[string]int64{}})
		}
		e := out[len(out)-1]
		if n := len(e.Daily); n == 0 || e.Daily[n-1].Date != date {
			e.Daily = append(e.Daily, &DailyMetrics{Date: date})
		}
		d := e.Daily[len(e.Daily)-1]
		e.Calls++
		d.Calls++
		e.Estimated += estimated
		d.OutputTokens += output
		queued = append(queued, wait)
		if code != "" {
			e.Failed++
			d.Failed++
			e.Errors[code]++
			continue
		}
		took, d.durations = append(took, duration), append(d.durations, duration)
		tokens, busy = tokens+output, busy+duration
		if text.Valid {
			first = append(first, text.Int64)
		}
	}
	closeEngine()
	return out, rows.Err()
}

// Failing dice se le ultime tre chiamate al motore sono fallite. Annullamenti e
// quota non contano: i primi li decide l'utente, la seconda ha il suo stato.
func (s *Store) Failing(engine string) (failing bool, err error) {
	err = s.db.QueryRow(`SELECT count(*)=3 AND min(error<>'')=1 FROM (SELECT error FROM metrics
 WHERE engine=? AND error NOT IN ('cancelled','quota_exhausted') ORDER BY started_at DESC LIMIT 3)`, engine).Scan(&failing)
	return
}

// JobLoad conta i lavori visibili non ancora conclusi.
type JobLoad struct {
	Queued  int64 `json:"queued"`
	Running int64 `json:"running"`
}

func (s *Store) JobLoad(projects []string) (n JobLoad, err error) {
	err = s.db.QueryRow(hiddenNodes+`SELECT count(*) FILTER(WHERE status='queued'),count(*) FILTER(WHERE status='running') FROM jobs
 WHERE status IN ('queued','running') AND `+jobVisible, jsonList(projects)).Scan(&n.Queued, &n.Running)
	return
}
