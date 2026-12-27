package main

import (
	"context"

	"harness/internal/adapter"
	"harness/internal/registry"
	"harness/internal/store"
)

func init() { services["engines"], services["doctor"] = (*cli).engines, (*cli).doctor }

type engineInfo struct {
	registry.Entry
	store.EngineState
	Health adapter.Health `json:"health"`
	Today  store.Totals   `json:"usage_today"`
	// LimitCalls esclude le chiamate importate dalle CLI, come i tetti.
	LimitCalls int64 `json:"limit_calls_today"`
}

// vaultInfo dice quale cassaforte è in uso e se risponde, mai che cosa contiene.
type vaultInfo struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

func (c *cli) engines(ctx context.Context, o options) error {
	a := o.args
	if len(a) == 0 {
		list, err := c.engineList(ctx)
		return c.print(list, err)
	}
	if len(a) != 2 || a[0] != "reset" {
		return errUsage
	}
	if _, ok := c.catalog[a[1]]; !ok {
		return errUsage
	}
	return c.print(map[string]string{"engine": a[1], "state": "available"}, c.store.ResetEngine(a[1]))
}

func (c *cli) doctor(ctx context.Context, o options) error {
	if len(o.args) != 0 {
		return errUsage
	}
	if err := c.store.Verify(); err != nil {
		return err
	}
	cfg, err := loadSettings(c.store.Dir())
	if err != nil {
		return err
	}
	keys := vaultInfo{Name: cfg.Vault.String(), State: "ok"}
	if err := cfg.Vault.Check(ctx, c.store.Dir()); err != nil {
		keys.State, keys.Detail = "unavailable", err.Error()
	}
	list, err := c.engineList(ctx)
	return c.print(map[string]any{"archivio": "ok", "vault": keys, "engines": list}, err)
}

func (c *cli) engineList(ctx context.Context) ([]engineInfo, error) {
	report, err := c.store.Usage(1)
	if err != nil {
		return nil, err
	}
	var list []engineInfo
	for _, id := range c.catalog.IDs() {
		e := c.catalog[id]
		state, err := c.store.EngineStatus(id, e.Limits, e.Cost)
		if err != nil {
			return nil, err
		}
		x := engineInfo{Entry: e, EngineState: state}
		if state.State == "exhausted" {
			x.Health = adapter.Health{State: "exhausted", Detail: "quota esaurita"}
			if state.Source == "local_limit" {
				x.Health.Detail = "tetto raggiunto"
			}
			if c.table != "" {
				// La tabella mostra il dettaglio, con l'ora locale; il JSON resta in UTC.
				x.Health.Detail += " fino alle " + (&store.EngineWait{Engine: id, ResetAt: state.ResetAt, Guess: state.Source == "estimate"}).When()
				x.State = ""
			}
		} else {
			x.Health = e.Health(ctx)
		}
		if e.Type == adapter.OpenAI && x.Health.State == "ok" {
			x.Model = x.Health.Detail
		}
		for _, d := range report.Daily {
			if d.Engine == id {
				x.Today, x.LimitCalls = d.Totals, d.Own
			}
		}
		list = append(list, x)
	}
	return list, nil
}
