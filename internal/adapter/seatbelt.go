package adapter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const seatbelt = "/usr/bin/sandbox-exec"

// homeAccess elenca ciò che ogni CLI usa nella cartella utente per accesso e
// configurazione. Tutto il resto della cartella utente è vietato.
var homeAccess = map[string][]string{
	"codex":       {".codex"},
	"claude":      {".claude", ".claude.json", "Library/Keychains"},
	"antigravity": {".gemini", "Library/Keychains"},
}

func blocked(detail string) error { return &engineMessage{code: Unavailable, detail: detail} }

// NotReady è Unavailable con una spiegazione scritta da harness.
func NotReady(detail string) error { return blocked(detail) }

// quoted risolve i collegamenti simbolici, perché la gabbia confronta i
// percorsi reali, e rifiuta ciò che potrebbe uscire dalla stringa del profilo.
func quoted(path string) (string, error) {
	if path == "" {
		return "", blocked("cartella da proteggere non indicata")
	}
	path, err := filepath.Abs(path)
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return "", blocked("cartella da proteggere non accessibile")
	}
	// Il volume dati ha un secondo nome, che la gabbia non riconosce.
	if short, ok := strings.CutPrefix(path, "/System/Volumes/Data/"); ok {
		path = "/" + short
	}
	if strings.ContainsAny(path, `"\`) || strings.ContainsFunc(path, unicode.IsControl) {
		return "", blocked("percorso con virgolette o barre rovesciate non ammesso")
	}
	return path, nil
}

// profile vieta alla CLI la cartella utente e la cartella dati. Vale l'ultima
// regola che corrisponde: deny e allow devono nominare le stesse operazioni.
func profile(kind, home, data, work, program string) (string, error) {
	access, ok := homeAccess[kind]
	if !ok {
		return "", blocked("motore senza regole di isolamento")
	}
	for _, path := range []*string{&home, &data, &work, &program} {
		var err error
		if *path, err = quoted(*path); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	rule := func(action, filter, path string) {
		b.WriteString("(" + action + " (" + filter + ` "` + path + "\"))\n")
	}
	b.WriteString("(version 1)\n(allow default)\n")
	rule("deny file-read-data file-write*", "subpath", home)
	for _, name := range access {
		rule("allow file-read-data file-write*", "subpath", filepath.Join(home, name))
	}
	rule("allow file-read-data", "literal", home)
	if within(program, home) {
		rule("allow file-read-data", "literal", program)
	}
	rule("deny file-read-data file-write*", "subpath", data)
	// La cartella vuota creata per questa chiamata può trovarsi nelle precedenti.
	rule("allow file-read-data file-write*", "subpath", work)
	return b.String(), nil
}

type sandboxExec struct{ path string }

func (s sandboxExec) Ready(context.Context) error {
	if _, err := os.Stat(s.path); err != nil {
		return blocked("manca sandbox-exec, senza isolamento i motori cloud non partono")
	}
	return nil
}
func (s sandboxExec) Wrap(c cell) (string, []string, error) {
	if err := s.Ready(nil); err != nil {
		return "", nil, err
	}
	p, err := profile(c.kind, c.home, c.data, c.work, c.path)
	if err != nil {
		return "", nil, err
	}
	return s.path, append([]string{"-p", p, c.path}, c.args...), nil
}
func (sandboxExec) Refused(line string) error {
	if strings.HasPrefix(line, "sandbox-exec: ") {
		return blocked("sandbox-exec non ha avviato il motore")
	}
	return nil
}
