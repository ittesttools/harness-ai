package adapter

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Isolation racchiude una CLI cloud: vede la propria configurazione e la cartella
// vuota della chiamata, mai il resto della cartella utente né l'archivio.
type Isolation interface {
	// Ready dice perché l'isolamento non può funzionare, nil se può.
	Ready(context.Context) error
	// Wrap restituisce il programma da avviare al posto della CLI e i suoi argomenti.
	Wrap(c cell) (string, []string, error)
	// Refused riconosce nella prima riga di errore un rifiuto dell'isolamento.
	Refused(line string) error
}

// cell è ciò che serve per isolare una chiamata.
type cell struct {
	kind             string // tipo di motore
	home, data, work string
	path             string // eseguibile della CLI
	args             []string
}

// isolation sceglie per sistema. Non c'è modo di farne a meno.
func isolation(system string) Isolation {
	switch system {
	case "darwin":
		return sandboxExec{seatbelt}
	case "linux":
		return bubblewrap{bwrap}
	}
	return noIsolation{}
}

func newIsolation() Isolation { return isolation(runtime.GOOS) }

type noIsolation struct{}

func (noIsolation) Ready(context.Context) error {
	return blocked("isolamento non disponibile su questo sistema, i motori cloud da riga di comando non partono")
}
func (n noIsolation) Wrap(cell) (string, []string, error) { return "", nil, n.Ready(nil) }
func (noIsolation) Refused(string) error                  { return nil }

// Percorso fisso, come per sandbox-exec: PATH non deve poterlo sostituire.
const bwrap = "/usr/bin/bwrap"

type bubblewrap struct{ path string }

// linuxAccess è l'equivalente di homeAccess: su Linux non c'è il Portachiavi.
var linuxAccess = map[string][]string{
	"codex":       {".codex"},
	"claude":      {".claude", ".claude.json"},
	"antigravity": {".gemini"},
}

func (b bubblewrap) present() error {
	if _, err := os.Stat(b.path); err != nil {
		return blocked("manca " + bwrap + " (pacchetto bubblewrap), senza isolamento i motori cloud non partono")
	}
	return nil
}

// Ready prova davvero a creare i namespace: averlo installato non basta.
func (b bubblewrap) Ready(ctx context.Context) error {
	if err := b.present(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.path, "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "--proc", "/proc", "/bin/true")
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if refused := b.Refused(line); refused != nil {
		return refused
	}
	return blocked("bwrap non funziona")
}

func (bubblewrap) Refused(line string) error {
	if !strings.HasPrefix(line, "bwrap: ") {
		return nil
	}
	s := strings.ToLower(line)
	for _, sign := range []string{"namespace", "uid map", "gid map", "permission denied", "operation not permitted"} {
		if strings.Contains(s, sign) {
			return blocked("il sistema nega a bwrap i namespace utente: su Ubuntu 23.10 e successivi li blocca AppArmor, serve un profilo che li conceda a " + bwrap)
		}
	}
	return blocked("bwrap non ha avviato il motore")
}

func (b bubblewrap) Wrap(c cell) (string, []string, error) {
	if err := b.present(); err != nil {
		return "", nil, err
	}
	for _, path := range []*string{&c.home, &c.data, &c.work} {
		var err error
		if *path, err = quoted(*path); err != nil {
			return "", nil, err
		}
	}
	// bwrap risolve il sorgente sul sistema ospite prima di montarlo.
	for _, name := range linuxAccess[c.kind] {
		path := filepath.Join(c.home, name)
		real, err := filepath.EvalSymlinks(path)
		switch {
		case os.IsNotExist(err):
			// Anche un link pendente va rifiutato, altrimenti può tornare valido.
			if _, err = os.Lstat(path); os.IsNotExist(err) {
				continue
			}
			return "", nil, blocked("accesso della CLI con collegamento simbolico")
		case err != nil:
			return "", nil, blocked("accesso della CLI non verificabile")
		case real != path:
			return "", nil, blocked("accesso della CLI con collegamento simbolico")
		}
	}
	real, err := filepath.EvalSymlinks(c.path)
	if err != nil {
		return "", nil, Unavailable
	}
	args, err := bwrapArgs(c, real)
	return b.path, args, err
}

// bwrapArgs non tocca il disco: percorsi già risolti, real è la CLI senza
// collegamenti. L'ordine conta, ogni montaggio copre i precedenti.
func bwrapArgs(c cell, real string) ([]string, error) {
	access, ok := linuxAccess[c.kind]
	if !ok {
		return nil, blocked("motore senza regole di isolamento")
	}
	if c.home == "/" {
		return nil, blocked("la cartella utente non può essere la radice del disco")
	}
	args := []string{
		"--die-with-parent", "--new-session", "--unshare-all", "--share-net",
		"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
		// In /run ci sono D-Bus e Docker, che farebbero partire programmi fuori
		// dall'isolamento. Tornano solo i file per risolvere i nomi.
		"--tmpfs", "/run",
	}
	for _, dir := range []string{"/run/systemd/resolve", "/run/NetworkManager", "/run/resolvconf"} {
		args = append(args, "--ro-bind-try", dir, dir)
	}
	args = append(args, "--tmpfs", c.home)
	if within(real, c.home) && !within(c.path, c.home) {
		// Un collegamento esterno può passare per file della cartella utente ora nascosti.
		c.path = real
	}
	args = append(args, program(c.home, c.path, real)...)
	for _, name := range access {
		path := filepath.Join(c.home, name)
		args = append(args, "--bind-try", path, path)
	}
	args = append(args, "--tmpfs", c.data, "--bind", c.work, c.work, "--chdir", c.work, "--setenv", "TMPDIR", "/tmp", c.path)
	return append(args, c.args...), nil
}

// program riporta nella cartella utente vuota la sola CLI, se è installata lì.
func program(home, path, real string) (args []string) {
	if before, _, ok := strings.Cut(real, "/lib/node_modules/"); ok && within(real, home) {
		// Pacchetto npm: servono anche le dipendenze e il node accanto.
		for _, dir := range []string{before + "/lib/node_modules", before + "/bin"} {
			args = append(args, "--ro-bind-try", dir, dir)
		}
		if within(path, before+"/bin") {
			return args
		}
	} else if within(real, home) {
		args = append(args, "--ro-bind", real, real)
	}
	if path != real && within(path, home) {
		args = append(args, "--symlink", real, path)
	}
	return args
}

// within dice se path è dir o sta al suo interno.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}
