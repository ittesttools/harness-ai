package main

import (
	"context"

	"harness/internal/store"
	"harness/internal/txn"
)

func init() {
	services["categories"], services["classify"], services["proposals"] = (*cli).categories, (*cli).classify, (*cli).proposals
}

func (c *cli) categories(_ context.Context, o options) error {
	a := o.args
	switch {
	case len(a) == 0 || len(a) == 1 && a[0] == "list":
		return c.print(c.store.Categories(nil))
	case len(a) == 2 && a[0] == "add":
		return c.print(c.store.SaveCategory(store.Category{Name: a[1], Project: o.get("project"), Description: o.get("description")}))
	case len(a) == 2 && a[0] == "rm":
		return c.store.RemoveCategory(a[1], o.get("project"))
	}
	return errUsage
}

func (c *cli) classify(_ context.Context, o options) error {
	a := o.args
	if len(a) == 0 || len(a) > 2 {
		return errUsage
	}
	choice := store.Choice{Auto: o.flag("auto")}
	if len(a) == 2 {
		choice.Category = &a[1]
	}
	if o.has("kind") {
		kind := o.get("kind")
		choice.Kind = &kind
	}
	if err := c.store.Classify(a[0], choice); err != nil {
		return err
	}
	x, err := c.store.Exchange(a[0])
	return c.print(map[string]any{"id": a[0], "category": x.Category, "category_chosen": x.CategoryChosen, "kind": x.Kind}, err)
}

// proposals decide a nome di chi sta al terminale.
func (c *cli) proposals(ctx context.Context, o options) error {
	a := o.args
	if len(a) == 0 || len(a) == 1 && a[0] == "list" {
		return c.print(c.store.Proposals(nil))
	}
	if len(a) != 2 {
		return errUsage
	}
	switch a[0] {
	case "accept":
		p, err := c.store.Proposal(a[1], nil)
		if err != nil {
			return err
		}
		id, err := txn.Approve(ctx, c.store, store.Approval{Proposal: p, Replaces: o.get("replaces"), By: "utente"}, o.get("level"))
		return c.print(map[string]string{"id": p.ID, "status": "accepted", "exchange_id": id}, err)
	case "reject":
		if _, err := c.store.Proposal(a[1], nil); err != nil {
			return err
		}
		return c.print(map[string]string{"id": a[1], "status": "rejected"}, c.store.RejectProposal(a[1], "utente"))
	}
	return errUsage
}
