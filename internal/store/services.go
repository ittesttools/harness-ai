package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"harness/internal/envelope"
)

const DefaultProject = "pr_00000000-0000-7000-8000-000000000001"

type Project struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Cloud          string `json:"cloud"`
	DefaultEngine  string `json:"default_engine,omitempty"`
	FallbackEngine string `json:"fallback_engine,omitempty"`
	Archived       bool   `json:"archived"`
}

const projectColumns = "SELECT id,name,cloud,coalesce(default_engine,''),coalesce(fallback_engine,''),archived FROM projects"

func scanProject(row scanner) (Project, error) {
	var p Project
	err := row.Scan(&p.ID, &p.Name, &p.Cloud, &p.DefaultEngine, &p.FallbackEngine, &p.Archived)
	return p, err
}
func (s *Store) Project(id string) (Project, error) {
	if id == "" {
		id = DefaultProject
	}
	return scanProject(s.db.QueryRow(projectColumns+" WHERE id=?", id))
}
func (s *Store) Projects() ([]Project, error) {
	rows, err := s.db.Query(projectColumns + " ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (s *Store) SaveProject(p Project) (Project, error) {
	if p.ID == "" {
		p.ID = envelope.NewID("pr")
	}
	if p.Cloud == "" {
		p.Cloud = "ask"
	}
	if !envelope.ValidID(p.ID, "pr") || strings.TrimSpace(p.Name) == "" || (p.Cloud != "ask" && p.Cloud != "deny" && p.Cloud != "allow") {
		return p, errors.New("progetto non valido")
	}
	_, err := s.db.Exec(`INSERT INTO projects(id,name,cloud,default_engine,fallback_engine,archived) VALUES(?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,cloud=excluded.cloud,default_engine=excluded.default_engine,
 fallback_engine=excluded.fallback_engine,archived=excluded.archived`, p.ID, p.Name, p.Cloud, p.DefaultEngine, p.FallbackEngine, p.Archived)
	return p, err
}

// ProjectPatch indica i campi da cambiare. Quelli assenti restano come sono,
// anche se un altro processo li modifica nello stesso momento.
type ProjectPatch struct {
	Name           *string `json:"name"`
	Cloud          *string `json:"cloud"`
	DefaultEngine  *string `json:"default_engine"`
	FallbackEngine *string `json:"fallback_engine"`
	Archived       *bool   `json:"archived"`
}

func (s *Store) UpdateProject(id string, c ProjectPatch) (Project, error) {
	if c.Name != nil && strings.TrimSpace(*c.Name) == "" || c.Cloud != nil && *c.Cloud != "ask" && *c.Cloud != "deny" && *c.Cloud != "allow" {
		return Project{}, errors.New("progetto non valido")
	}
	return scanProject(s.db.QueryRow(`UPDATE projects SET name=coalesce(?,name),cloud=coalesce(?,cloud),
 default_engine=coalesce(?,default_engine),fallback_engine=coalesce(?,fallback_engine),archived=coalesce(?,archived)
 WHERE id=? RETURNING id,name,cloud,coalesce(default_engine,''),coalesce(fallback_engine,''),archived`,
		c.Name, c.Cloud, c.DefaultEngine, c.FallbackEngine, c.Archived, id))
}

type Limits struct {
	DailyCalls    int64   `json:"daily_calls"`
	DailyTokens   int64   `json:"daily_tokens"`
	MonthlyAmount float64 `json:"monthly_amount"`
}

var ErrLimit error = &Fault{"limit_reached", "tetto di utilizzo raggiunto"}

// ErrOverLimit riguarda la sola richiesta: aspettare non la farebbe entrare.
var ErrOverLimit error = &Fault{"over_limit", "la richiesta supera da sola il tetto del motore: accorciarla, oppure alzare il tetto o abbassare output_tokens in config.json"}

// limitReset dice da quando la richiesta rientra nei tetti, ora vuota se ci sta
// già. busy: entrerebbe senza le prenotazioni delle chiamate in corso.
func limitReset(tx *sql.Tx, engine string, at time.Time, tokens int64, cost envelope.Cost, l Limits) (reset time.Time, busy bool, err error) {
	at = at.UTC()
	day := at.Format(time.DateOnly)
	nextMonth := time.Date(at.Year(), at.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	monthEnd := nextMonth.Format("2006-01")
	rows, err := tx.Query(`SELECT held,coalesce(sum(CASE WHEN substr(t,1,10)=? THEN calls END),0),
   coalesce(sum(CASE WHEN substr(t,1,10)=? THEN tokens END),0),coalesce(sum(amount),0)
   FROM (SELECT 0 held,started_at t,1 calls,input_tokens+output_tokens tokens,amount FROM engine_usage WHERE provisional=0 AND call_id NOT GLOB ? AND engine=? AND started_at>=? AND started_at<?
   UNION ALL SELECT 1,created_at,calls,tokens,amount FROM reservations WHERE engine=? AND created_at>=? AND created_at<?) GROUP BY held ORDER BY held`,
		day, day, cliCallPrefix+"*", engine, day[:7], monthEnd, engine, day[:7], monthEnd)
	if err != nil {
		return reset, false, err
	}
	defer rows.Close()
	over := func(calls, used int64, amount float64) time.Time {
		if l.MonthlyAmount > 0 && amount+cost.Amount > l.MonthlyAmount+1e-10 {
			return nextMonth
		}
		if l.DailyCalls > 0 && calls >= l.DailyCalls || l.DailyTokens > 0 && tokens > l.DailyTokens-used {
			return at.Truncate(24*time.Hour).AddDate(0, 0, 1)
		}
		return time.Time{}
	}
	var calls, used int64
	var amount float64
	for rows.Next() {
		var held bool
		var c, u int64
		var a float64
		if err = rows.Scan(&held, &c, &u, &a); err != nil {
			return reset, false, err
		}
		calls, used, amount = calls+c, used+u, amount+a
		if !held {
			reset = over(calls, used, amount)
		}
	}
	busy = reset.IsZero() && !over(calls, used, amount).IsZero()
	return reset, busy, rows.Err()
}

// La transazione IMMEDIATE serializza lettura e prenotazione anche tra processi.
// Un workspace vivo mantiene le prenotazioni fino alla pubblicazione dei consumi:
// la stima di una chiamata avviata è già compresa nella sua prenotazione.
func (s *Store) Reserve(txID, id, engine string, at time.Time, timeout time.Duration, tokens int64, cost envelope.Cost, l Limits) error {
	if tokens < 0 || cost.Amount < 0 {
		return ErrLimit
	}
	if l.DailyTokens > 0 && tokens > l.DailyTokens || l.MonthlyAmount > 0 && cost.Amount > l.MonthlyAmount+1e-10 {
		return ErrOverLimit
	}
	var blocked error
	err := s.write(func(tx *sql.Tx) error {
		state, err := currentState(tx, engine)
		if err != nil {
			return err
		}
		if blocked = state.Wait(engine); blocked != nil {
			return nil
		}
		reset, busy, err := limitReset(tx, engine, at, tokens, cost, l)
		if err != nil {
			return err
		}
		if busy {
			// Lo spazio manca solo per chiamate in corso, che spesso consumano meno.
			reset = at.Add(time.Minute)
		}
		if !reset.IsZero() {
			blocked = &EngineWait{Engine: engine, ResetAt: reset, Cause: ErrLimit}
			return nil
		}
		r, err := tx.Exec(`INSERT INTO reservations(id,engine,transaction_id,created_at,expires_at,tokens,amount,currency)
   SELECT ?,?,id,?,?,?,?,? FROM transactions WHERE id=? AND status='open'`, id, engine, at.UTC().Format(time.RFC3339Nano), at.Add(timeout).UTC().Format(time.RFC3339Nano), tokens, cost.Amount, cost.Currency, txID)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return ErrClosed
		}
		return nil
	})
	if err != nil {
		return err
	}
	return blocked
}
func (s *Store) Adjust(id string, u envelope.Usage, cost envelope.Cost) error {
	_, err := s.db.Exec("UPDATE reservations SET tokens=?,amount=? WHERE id=?", u.InputTokens+u.OutputTokens, cost.Amount, id)
	return err
}

type Totals struct {
	Calls            int64   `json:"calls"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	Errors           int64   `json:"errors"`
	Estimated        int64   `json:"estimated_calls"`
	Amount           float64 `json:"amount"`
	EstimatedListUSD float64 `json:"estimated_list_usd"`
	Unpriced         int64   `json:"unpriced_calls"`
	// Own esclude le chiamate importate dalle CLI, come i tetti.
	Own int64 `json:"-"`
}
type Daily struct {
	Date   string `json:"date"`
	Engine string `json:"engine"`
	Totals
}
type UsageReport struct {
	Daily    []Daily `json:"daily"`
	Totals   Totals  `json:"totals"`
	Currency string  `json:"currency"`
}

func (s *Store) LatestModel(engine string) (string, error) {
	var name string
	err := s.db.QueryRow("SELECT model FROM engine_usage WHERE provisional=0 AND engine=? AND model NOT IN ('','unknown',engine) ORDER BY started_at DESC LIMIT 1", engine).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

func (s *Store) Usage(days int) (UsageReport, error) { return s.UsageWithPrices(days, nil) }

type Price func(engine, name string, input, output int64) (float64, bool)

func (s *Store) UsageWithPrices(days int, price Price) (UsageReport, error) {
	return s.UsageFor(nil, days, price)
}

// UsageFor conta solo le chiamate degli scambi che i progetti possono vedere.
// Quelle fallite o temporanee non hanno un progetto: le conta solo chi vede tutto.
func (s *Store) UsageFor(projects []string, days int, price Price) (UsageReport, error) {
	out := UsageReport{Daily: []Daily{}, Currency: "USD"}
	if days < 1 || days > 36500 {
		return out, errors.New("intervallo non valido")
	}
	// Le soglie del listino si applicano alla singola chiamata.
	rows, err := s.db.Query(hiddenNodes+`SELECT substr(started_at,1,10),engine,model,basis,input_tokens,output_tokens,status<>'ok',estimated,amount,call_id NOT GLOB ?3
 FROM engine_usage WHERE provisional=0 AND started_at>=?2 AND (json_array_length(?1)=0
 OR exchange_id IN (SELECT id FROM exchanges) AND exchange_id NOT IN (SELECT id FROM hidden)) ORDER BY 1 DESC,2`, jsonList(projects), time.Now().UTC().AddDate(0, 0, 1-days).Format(time.DateOnly), cliCallPrefix+"*")
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var date, engine, model, basis string
		var c Totals
		if err = rows.Scan(&date, &engine, &model, &basis, &c.InputTokens, &c.OutputTokens, &c.Errors, &c.Estimated, &c.Amount, &c.Own); err != nil {
			return out, err
		}
		if basis == "subscription" {
			var known bool
			if price != nil {
				c.EstimatedListUSD, known = price(engine, model, c.InputTokens, c.OutputTokens)
			}
			if !known {
				c.Unpriced = 1
			}
		}
		n := len(out.Daily)
		if n == 0 || out.Daily[n-1].Date != date || out.Daily[n-1].Engine != engine {
			out.Daily = append(out.Daily, Daily{Date: date, Engine: engine})
		}
		for _, t := range []*Totals{&out.Totals, &out.Daily[len(out.Daily)-1].Totals} {
			t.Calls++
			t.InputTokens += c.InputTokens
			t.OutputTokens += c.OutputTokens
			t.Errors += c.Errors
			t.Estimated += c.Estimated
			t.Amount += c.Amount
			t.EstimatedListUSD += c.EstimatedListUSD
			t.Unpriced += c.Unpriced
			t.Own += c.Own
		}
	}
	return out, rows.Err()
}
