package orchestrator

import (
	"context"
	"errors"

	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/store"
)

// Plan è ciò che una richiesta farebbe se partisse adesso.
type Plan struct {
	Request Request
	Project store.Project
	Engine  registry.Entry
	Reason  string
	// Carry sono i vincoli dei dati letti fin qui, da passare allo step dopo.
	Carry Carry
}

// Carry porta origini e privacy da uno step al successivo.
type Carry struct {
	sources map[string]bool
	private bool
}

// Preflight ripete senza effetti i controlli che precedono la chiamata al
// motore, così chi avvia la corsa può chiedere il consenso prima. La corsa li
// ripete comunque: permessi e dati possono cambiare. Con ErrConsent il piano è
// valido. after sono i vincoli lasciati dagli step precedenti. parent è lo scambio da rilanciare, vuoto per una richiesta nuova.
func (o *Runner) Preflight(ctx context.Context, parent string, r Request, after Carry) (Plan, error) {
	r.parent = parent
	rev, err := o.Store.Revision()
	if err != nil {
		return Plan{}, err
	}
	project, engine, reason, err := o.admit(ctx, Pipeline{}, &r, nil, rev)
	plan := Plan{Request: r, Project: project, Engine: engine, Reason: reason}
	if err != nil && !errors.Is(err, policy.ErrConsent) {
		return plan, err
	}
	d := newInputs(r, project)
	d.private, d.pictures = after.private, make([]picture, r.images)
	for id := range after.sources {
		d.sources[id] = true
	}
	add := func(f store.File) error {
		origins, private, err := o.Store.Origins(f)
		if err != nil {
			return err
		}
		if !d.sees(origins) {
			return store.ErrNotFound
		}
		for _, id := range origins {
			d.sources[id] = true
		}
		d.private = d.private || private || policy.Private(f)
		return nil
	}
	if parent != "" {
		// Rilancio e nuovo turno ereditano i vincoli delle proprie origini.
		if err = o.lineage(&d, parent); err != nil {
			return plan, err
		}
		for _, ref := range r.refs {
			f, err := o.Store.File(ref.FileID, ref.Version)
			if err != nil {
				return plan, err
			}
			if err = add(f); err != nil {
				return plan, err
			}
		}
	}
	if parent == "" || r.ContinueChat {
		for _, id := range r.FileIDs {
			f, err := o.Store.FileAt(id, rev)
			if err != nil {
				return plan, err
			}
			if f.Project != project.ID {
				return plan, store.ErrNotFound
			}
			if err = add(f); err != nil {
				return plan, err
			}
		}
	}
	if parent == "" && r.UseContext {
		if err = o.recall(ctx, &d, r, project, engine, rev); err != nil {
			return plan, err
		}
	}
	plan.Carry = Carry{d.sources, d.private}
	return plan, d.check(o.Store, engine, r.allows(engine))
}
