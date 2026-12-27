package main

import (
	"context"
	"errors"
	"fmt"

	"harness/internal/orchestrator"
	"harness/internal/skills"
)

func init() { services["skills"] = (*cli).skills }

func (c *cli) skills(ctx context.Context, o options) error {
	a, dir := o.args, orchestrator.SkillsDir(c.store.Dir())
	switch {
	case len(a) == 0 || len(a) == 1 && a[0] == "list":
		return c.print(skills.List(dir))
	case len(a) == 2 && a[0] == "show":
		s, body, err := skills.Load(dir, a[1])
		if err != nil {
			return err
		}
		if c.table != "" {
			_, err = fmt.Fprintf(c.out, "%s: %s\n\n%s\n", s.Name, plainText(s.Description), plainText(body))
			return err
		}
		return c.print(struct {
			skills.Skill
			Body string `json:"body"`
		}{s, body}, nil)
	case len(a) == 2 && a[0] == "add":
		s, err := skills.Install(a[1], dir, o.flag("yes"))
		if errors.Is(err, skills.ErrExists) {
			if !c.ask(ctx, "Una skill con questo nome c'è già. Sostituirla?") {
				return fmt.Errorf("%w: usare --yes per sostituirla", err)
			}
			s, err = skills.Install(a[1], dir, true)
		}
		return c.print(s, err)
	}
	return errUsage
}
