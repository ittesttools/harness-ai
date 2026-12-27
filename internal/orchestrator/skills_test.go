package orchestrator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"harness/internal/envelope"
	"harness/internal/policy"
	"harness/internal/store"
)

func putSkill(t *testing.T, o *Runner, name, body string) {
	t.Helper()
	dir := filepath.Join(SkillsDir(o.Store.Dir()), name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: x\n---\n"+body), 0600); err != nil {
		t.Fatal(err)
	}
}
func names(e envelope.Envelope) string {
	raw := ""
	for _, x := range e.Execution.Extensions {
		m := x.(map[string]any)
		raw += fmt.Sprint(m["kind"], ":", m["name"], ":", len(m["sha256"].(string)), " ")
	}
	return raw
}

// Le istruzioni precedono la richiesta e restano fuori dal blocco dati; la
// richiesta conservata è quella dell'utente.
func TestSkills(t *testing.T) {
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow", DefaultEngine: "codex"})
	putSkill(t, o, "breve", "Sii breve.")
	putSkill(t, o, "formale", "Dai del lei.")
	f := put(t, o, store.File{Project: p.ID, Name: "nota"}, "testo allegato")
	got := runOK(t, o, Request{Project: p.ID, Prompt: "domanda", Skills: []string{"breve", "formale"}, FileIDs: []string{f.ID}})
	at := -1
	for _, part := range []string{"Sii breve.", "Dai del lei.", "Richiesta:\ndomanda", "<dati>", "testo allegato"} {
		i := strings.Index(cloud.prompt, part)
		if i <= at {
			t.Fatalf("%q fuori posto in %q", part, cloud.prompt)
		}
		at = i
	}
	id := got.Envelopes[0].Identity.ExchangeID
	x, err := o.Store.Exchange(id)
	if err != nil || names(x.Envelope) != "skill:breve:64 skill:formale:64 " || x.ExcerptPrompt != "domanda" {
		t.Fatal(names(x.Envelope), x.ExcerptPrompt, err)
	}

	// Il rilancio le riprende finché sono le stesse.
	again := func(skills []string) error {
		_, err := o.Rerun(t.Context(), id, Request{Skills: skills}, nil)
		return err
	}
	if err = again(nil); err != nil || !strings.Contains(cloud.prompt, "Dai del lei.") {
		t.Fatal(err, cloud.prompt)
	}
	putSkill(t, o, "formale", "Dai del tu.")
	calls := cloud.calls.Load()
	if _, err = o.Preflight(t.Context(), id, Request{}, Carry{}); !errors.Is(err, ErrSkillChanged) || !strings.Contains(err.Error(), "formale") {
		t.Fatal(err)
	}
	if err = again(nil); !errors.Is(err, ErrSkillChanged) || cloud.calls.Load() != calls {
		t.Fatal(err)
	}
	if err = again([]string{"formale"}); err != nil || !strings.Contains(cloud.prompt, "Dai del tu.") || strings.Contains(cloud.prompt, "Sii breve.") {
		t.Fatal(err, cloud.prompt)
	}
	if err = again([]string{}); err != nil || strings.Contains(cloud.prompt, "istruzioni di lavoro") {
		t.Fatal(err, cloud.prompt)
	}
	if err = os.RemoveAll(filepath.Join(SkillsDir(o.Store.Dir()), "formale")); err != nil {
		t.Fatal(err)
	}
	if err = again(nil); !errors.Is(err, ErrSkillChanged) {
		t.Fatal(err)
	}

	// Ogni step di una pipeline ha le sue.
	if _, err = o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: []Request{{Prompt: "uno"}, {Prompt: "due", Skills: []string{"breve"}}}}, nil); err != nil || !strings.Contains(cloud.prompt, "Sii breve.") {
		t.Fatal(err, cloud.prompt)
	}
	calls = cloud.calls.Load()
	if _, err = o.Pipeline(t.Context(), Pipeline{Project: p.ID, Steps: []Request{{Prompt: "uno"}, {Prompt: "due", Skills: []string{"assente"}}}}, nil); !errors.Is(err, ErrSkill) || cloud.calls.Load() != calls {
		t.Fatal("quota spesa prima del controllo", err)
	}
}

func TestSkillRefusals(t *testing.T) {
	o, cloud := setup(t)
	p := project(t, o, store.Project{Cloud: "allow"})
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		putSkill(t, o, name, strings.Repeat("x", 200<<10))
	}
	putSkill(t, o, "nul", "a\x00b")
	for _, c := range []struct {
		skills []string
		detail string
	}{
		{[]string{"a", "b", "c", "d", "e"}, "massimo 4"}, {[]string{"a", "a"}, "ripetuta"}, {[]string{"assente"}, "non esiste"},
		{[]string{"../a"}, "non valido"}, {[]string{"nul"}, "NUL"},
	} {
		_, err := o.Run(t.Context(), Request{Project: p.ID, Engine: "codex", Prompt: "x", Skills: c.skills}, nil)
		if !errors.Is(err, ErrSkill) || !strings.Contains(err.Error(), c.detail) || strings.Contains(err.Error(), o.Store.Dir()) {
			t.Errorf("%v: %v", c.skills, err)
		}
	}
	// Contano nel limite di dimensione.
	big := strings.Repeat("y", MaxInput-(300<<10))
	if _, err := o.Run(t.Context(), Request{Project: p.ID, Engine: "codex", Prompt: big, Skills: []string{"a", "b"}}, nil); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	// Con un progetto solo locale non escono dal Mac.
	deny := project(t, o, store.Project{Cloud: "deny"})
	if _, err := o.Run(t.Context(), Request{Project: deny.ID, Engine: "codex", Prompt: "x", AllowCloud: true, Skills: []string{"a"}}, nil); !errors.Is(err, policy.ErrDenied) {
		t.Fatal(err)
	}
	if n := cloud.calls.Load(); n != 0 {
		t.Fatal(n)
	}
	txs, err := o.Store.Transactions()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range txs {
		if strings.Contains(x.Error, "assente") {
			t.Fatal("nome nel registro", x.Error)
		}
	}
}
