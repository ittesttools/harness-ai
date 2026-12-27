package api

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (f *fixture) skill(name, body string) {
	f.t.Helper()
	dir := filepath.Join(f.s.Store.Dir(), "skills", name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: Prova\n---\n"+body), 0600); err != nil {
		f.t.Fatal(err)
	}
}

func TestSkills(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withQueue(t.Context())
	if got := list(f.call(200, "GET", "/api/v1/skills", nil)); len(got) != 0 {
		t.Fatal(got)
	}
	f.skill("breve", "Sii breve.")
	os.MkdirAll(filepath.Join(f.s.Store.Dir(), "skills", "rotta"), 0700)
	os.WriteFile(filepath.Join(f.s.Store.Dir(), "skills", "rotta", "SKILL.md"), []byte("x"), 0600)
	w := f.as(f.token("read"), "GET", "/api/v1/skills", nil)
	if got := list(f.read(200, w)); len(got) != 2 || got[0]["name"] != "breve" || got[0]["description"] != "Prova" || got[0]["error"] != nil || got[1]["error"] == nil || strings.Contains(w.Body.String(), f.s.Store.Dir()) {
		t.Fatal(w.Body)
	}
	f.read(403, f.as(f.token("run"), "GET", "/api/v1/skills", nil))

	body := map[string]any{"prompt": "domanda", "engine": "mock", "skills": []string{"breve"}}
	env := f.ask(body)
	id, path := exchangeOf(env), "/api/v1/exchanges/"+exchangeOf(env)+"/rerun"
	if raw := fmt.Sprint(at(env, "execution", "extensions")); !strings.Contains(raw, "kind:skill") || !strings.Contains(raw, "name:breve") {
		t.Fatal(raw)
	}
	if x := f.call(200, "GET", "/api/v1/exchanges/"+id, nil); x["excerpt_prompt"] != "domanda" {
		t.Fatal(x)
	}
	body["skills"] = []string{"assente"}
	if m := f.call(400, "POST", "/api/v1/runs", body); code(m) != "invalid_skill" || !strings.Contains(at(m, "error", "message").(string), "assente") {
		t.Fatal(m)
	}

	// Un rilancio in coda ricontrolla l'impronta quando parte.
	again := func(body map[string]any) string {
		body["engine"], body["background"] = "mock", true
		j := f.job(f.call(202, "POST", path, body)["job_id"].(string), "done", "failed")
		if j.Status != "done" {
			t.Fatal(j)
		}
		x := f.call(200, "GET", "/api/v1/exchanges/"+j.ExchangeID, nil)
		return x["excerpt_response"].(string)
	}
	if got := again(map[string]any{}); !strings.Contains(got, "Sii breve.") {
		t.Fatal(got)
	}
	f.skill("breve", "Sii lungo.")
	if m := f.call(409, "POST", path, map[string]any{"engine": "mock"}); code(m) != "skill_changed" || !strings.Contains(at(m, "error", "message").(string), "breve") {
		t.Fatal(m)
	}
	if got := again(map[string]any{"skills": []string{"breve"}}); !strings.Contains(got, "Sii lungo.") {
		t.Fatal(got)
	}
	if got := again(map[string]any{"skills": []string{}}); strings.Contains(got, "istruzioni") {
		t.Fatal(got)
	}
}
