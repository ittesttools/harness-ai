package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"harness/internal/orchestrator"
	"harness/internal/store"
)

// pipeline gestisce le catene salvate; run passa da run.
func (c *cli) chains(a []string) error {
	switch {
	case len(a) == 0 || len(a) == 1 && a[0] == "list":
		return c.print(c.store.Chains())
	case len(a) == 2 && a[0] == "show":
		return c.print(c.store.Chain(a[1]))
	case len(a) == 2 && a[0] == "rm":
		return c.store.DeleteChain(a[1])
	case len(a) == 3 && a[0] == "save":
		var in struct {
			Project     string            `json:"project"`
			MemoryLevel string            `json:"memory_level"`
			Steps       []store.ChainStep `json:"steps"`
		}
		if err := readJSON(a[2], &in); err != nil {
			return err
		}
		if in.Project != "" || in.MemoryLevel != "" && in.MemoryLevel != "project" {
			return errors.New("una catena salvata non conserva project e memory_level: toglierli dal file e indicare il progetto con pipeline run NOME --project ID")
		}
		for _, x := range in.Steps {
			if _, ok := c.catalog[x.Engine]; x.Engine != "" && !ok {
				return fmt.Errorf("motore sconosciuto: %s", x.Engine)
			}
		}
		return c.print(c.store.SaveChain(store.Chain{Name: a[1], Steps: in.Steps}))
	}
	return errUsage
}

func readJSON(path string, value any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := readLimit(f, 4<<20)
	if err != nil {
		return err
	}
	// Controlla tutte le chiavi, anche ripetute o con escape, mai i prompt.
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		token, err := dec.Token()
		if err != nil {
			break
		}
		name, ok := token.(string)
		if !ok || !bytes.HasPrefix(bytes.TrimLeft(raw[dec.InputOffset():], " \t\r\n"), []byte(":")) {
			continue
		}
		if strings.EqualFold(name, "allow_cloud") || strings.EqualFold(name, "cloud_engine") || strings.EqualFold(name, "cloud_engines") {
			return fmt.Errorf("%s non ammesso nella catena: usare --allow-cloud al momento dell'esecuzione", name)
		}
	}
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err = dec.Decode(value); err != nil || dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("%s non è una catena valida", path)
	}
	return nil
}

// chain legge da un file .json o tra quelle salvate, e aggiunge il testo dato.
func (c *cli) chain(a []string, o options) (p orchestrator.Pipeline, err error) {
	project := o.get("project")
	if strings.HasSuffix(a[0], ".json") {
		if err = readJSON(a[0], &p); err != nil {
			return p, err
		}
		// Il progetto decide che cosa può uscire dal Mac: mai ignorarlo.
		for _, x := range append([]string{p.Project}, stepProjects(p)...) {
			if project != "" && x != "" && x != project {
				return p, fmt.Errorf("%s indica un altro progetto: %s", a[0], x)
			}
		}
		if project != "" {
			p.Project = project
		}
	} else {
		saved, err := c.store.Chain(a[0])
		if err != nil {
			return p, err
		}
		p.Project, p.MemoryLevel = project, "project"
		for _, x := range saved.Steps {
			p.Steps = append(p.Steps, orchestrator.Request{Prompt: x.Prompt, Purpose: x.Purpose, OutputType: x.OutputType, Engine: x.Engine, UseContext: x.UseContext, Skills: x.Skills})
		}
	}
	text := strings.Join(a[1:], " ")
	if text == "-" {
		b, err := readLimit(c.in, orchestrator.MaxInput)
		if err != nil {
			return p, err
		}
		text = string(b)
	}
	prompts := make([]string, len(p.Steps))
	for i, x := range p.Steps {
		prompts[i] = x.Prompt
	}
	if prompts, err = store.Fill(prompts, text); err != nil {
		return p, err
	}
	for i := range p.Steps {
		p.Steps[i].Prompt = prompts[i]
	}
	return p, nil
}

func stepProjects(p orchestrator.Pipeline) (out []string) {
	for _, x := range p.Steps {
		out = append(out, x.Project)
	}
	return out
}
