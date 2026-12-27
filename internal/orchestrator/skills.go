package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"harness/internal/skills"
	"harness/internal/store"
)

const MaxSkills = 4

// Nel registro restano solo questi testi; il dettaglio dopo il trattino, con il
// nome della skill, arriva a chi ha fatto la richiesta.
var (
	ErrSkill        error = &store.Fault{Code: "invalid_skill", Text: "skill non utilizzabile"}
	ErrSkillChanged error = &store.Fault{Code: "skill_changed", Text: "una skill dello scambio non è più quella di allora: indicare di nuovo le skill da usare"}
)

// SkillsDir è la cartella delle skill dentro quella dei dati.
func SkillsDir(data string) string { return filepath.Join(data, "skills") }

// skillRef è la traccia di una skill nella busta: SHA256 è l'impronta di SKILL.md.
type skillRef struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// inheritSkills riprende le skill di uno scambio da rilanciare, con la loro impronta.
func (r *Request) inheritSkills(extensions []any) {
	r.pinned = map[string]string{}
	for _, x := range extensions {
		m, _ := x.(map[string]any)
		name, _ := m["name"].(string)
		if m["kind"] == "skill" && name != "" {
			r.Skills = append(r.Skills, name)
			r.pinned[name], _ = m["sha256"].(string)
		}
	}
}

// loadSkills legge le istruzioni. Solo testo: nessun file della skill si esegue.
func (o *Runner) loadSkills(r *Request) error {
	r.instructions, r.skillRefs = "", []any{}
	if len(r.Skills) > MaxSkills {
		return fmt.Errorf("%w — massimo %d per richiesta", ErrSkill, MaxSkills)
	}
	dir := SkillsDir(o.Store.Dir())
	var bodies []string
	for i, name := range r.Skills {
		if slices.Contains(r.Skills[:i], name) {
			return fmt.Errorf("%w — “%s” è ripetuta", ErrSkill, name)
		}
		s, body, err := skills.Load(dir, name)
		if err == nil && strings.ContainsRune(body, 0) {
			err = errors.New("contiene un carattere NUL")
		}
		if want, ok := r.pinned[name]; ok && (err != nil || s.SHA256 != want) {
			return fmt.Errorf("%w — si tratta di “%s”", ErrSkillChanged, name)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w — “%s” non esiste", ErrSkill, name)
		}
		if err != nil {
			return fmt.Errorf("%w — “%s”: %s", ErrSkill, name, strings.ReplaceAll(err.Error(), dir, "skills"))
		}
		bodies = append(bodies, body)
		r.skillRefs = append(r.skillRefs, skillRef{"skill", s.Name, s.SHA256})
	}
	r.instructions = strings.Join(bodies, "\n\n")
	return nil
}
