package main

import (
	"context"
	"errors"
	"fmt"

	"harness/internal/semantic"
)

func (c *cli) openModel() (semantic.Embedder, error) {
	cfg, err := loadSettings(c.store.Dir())
	if err != nil {
		return nil, err
	}
	m, err := semantic.New(cfg.Semantic)
	if err == nil {
		c.store.UseModel(m)
		c.store.Tune(cfg.Semantic)
	}
	return m, err
}

func (c *cli) index(ctx context.Context, o options) error {
	status := len(o.args) == 1 && o.args[0] == "status"
	if len(o.args) != 0 && (!status || o.has("rebuild")) {
		return errUsage
	}
	m, err := c.openModel()
	if err != nil && !(status && errors.Is(err, semantic.Disabled)) {
		return err
	}
	if m != nil {
		defer m.Close()
	}
	if !status {
		if err = c.store.Index(ctx, o.flag("rebuild")); err != nil {
			return err
		}
	}
	st, err := c.store.IndexStatus()
	if err != nil {
		return err
	}
	if o.flag("json") {
		return c.print(st, nil)
	}
	if st.Model == "" {
		st.Model = "non configurato"
	}
	_, err = fmt.Fprintf(c.out, "Modello %s, dimensione %d, totale %d, mancanti %d, di cui rifiutati dal modello %d\n", st.Model, st.Dimension, st.Total, st.Missing, st.Failed)
	if err == nil && st.Excluded > 0 {
		_, err = fmt.Fprintf(c.out, "Esclusi %d: il servizio è remoto e questi dati sono privati o di progetti senza cloud \"allow\"\n", st.Excluded)
	}
	return err
}
