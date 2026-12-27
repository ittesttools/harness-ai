package adapter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBwrapArgs(t *testing.T) {
	t.Parallel()
	c := cell{kind: Claude, home: "/home/u", data: "/home/u/.config/harness", work: "/tmp/harness-1", path: "/home/u/.local/bin/claude", args: []string{"-p"}}
	real := "/home/u/.local/share/claude/versions/2"
	args, err := bwrapArgs(c, real)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(args, " ") + " "
	// L'ordine è la protezione: ogni montaggio copre i precedenti.
	at := -1
	for _, part := range []string{
		"--die-with-parent ", "--unshare-all --share-net ", "--ro-bind / / ", "--tmpfs /run ", "--tmpfs /home/u ",
		"--ro-bind " + real + " " + real + " ", "--symlink " + real + " " + c.path + " ",
		"--bind-try /home/u/.claude /home/u/.claude ", "--bind-try /home/u/.claude.json ",
		"--tmpfs /home/u/.config/harness ", "--bind /tmp/harness-1 /tmp/harness-1 ", "--chdir /tmp/harness-1 ", c.path + " -p ",
	} {
		next := strings.Index(all, part)
		if next <= at {
			t.Fatal(part, all)
		}
		at = next
	}
	if strings.Contains(all, "/home/u/.local /home/u/.local ") || strings.Contains(all, ".codex") {
		t.Fatal(all)
	}
	// npm: node e dipendenze, mai l'intero prefisso.
	c.kind, c.path = Codex, "/home/u/.nvm/v22/bin/codex"
	args, err = bwrapArgs(c, "/home/u/.nvm/v22/lib/node_modules/@openai/codex/bin/codex.js")
	if all = strings.Join(args, " "); err != nil || !strings.Contains(all, "--ro-bind-try /home/u/.nvm/v22/bin /home/u/.nvm/v22/bin ") || strings.Contains(all, "/home/u/.nvm/v22 ") || strings.Contains(all, "--symlink") {
		t.Fatal(all, err)
	}
	// Installata nel sistema: niente da riportare. Collegata da fuori: parte il file vero.
	c.path = "/usr/bin/codex"
	if args, err = bwrapArgs(c, c.path); err != nil || strings.Count(strings.Join(args, " "), "/usr/bin/codex") != 1 {
		t.Fatal(args, err)
	}
	if args, err = bwrapArgs(c, "/home/u/codex"); err != nil || !slices.Equal(args[len(args)-2:], []string{"/home/u/codex", "-p"}) {
		t.Fatal(args, err)
	}
	c.home = "/"
	if _, err = bwrapArgs(c, c.path); err == nil {
		t.Fatal("radice accettata come cartella utente")
	}
	if _, err = bwrapArgs(cell{kind: "altro", home: "/home/u"}, ""); err == nil {
		t.Fatal("tipo senza regole accettato")
	}
}

// Il finto bwrap risponde come quello vero quando i namespace sono negati.
func TestIsolationRefusal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	started := filepath.Join(t.TempDir(), "avviato")
	cli := script(t, "touch '"+started+"'\n"+answer)
	denied := script(t, "echo 'bwrap: setting up uid map: Permission denied' >&2; exit 1")
	for _, x := range []struct {
		cage Isolation
		want string
	}{
		{bubblewrap{denied}, "AppArmor"}, {bubblewrap{denied + "-assente"}, "bubblewrap"}, {isolation("plan9"), "non disponibile"},
	} {
		e := New(Options{ID: "c", Type: Codex, Path: cli, Data: t.TempDir(), Timeout: 10 * time.Second}).(*engine)
		e.cage = x.cage
		if _, err := e.Generate(t.Context(), Request{}, nil); !errors.Is(err, Unavailable) || !strings.Contains(err.Error(), x.want) {
			t.Fatal(x.want, err)
		}
		if h := e.Health(t.Context()); h.State != "unavailable" || !strings.Contains(h.Detail, x.want) {
			t.Fatal(x.want, h)
		}
	}
	if _, err := os.Stat(started); !os.IsNotExist(err) {
		t.Fatal("motore avviato senza isolamento")
	}
	if isolation("darwin") != (sandboxExec{seatbelt}) || isolation("linux") != (bubblewrap{bwrap}) {
		t.Fatal("isolamento sbagliato")
	}
}

func TestOpenAISecret(t *testing.T) {
	for address, want := range map[string]bool{
		"http://127.0.0.1:8080": true, "http://127.9.9.9": true, "http://[::1]:80": true, "https://127.0.0.1": true,
		"http://localhost:8080": false, "http://127.0.0.1.example.com": false, "http://127.0.0.1@example.com": false,
		"http://127.1": false, "http://0.0.0.0": false, "http://192.168.1.2": false, "https://example.com": false, "": false,
	} {
		if Loopback(address) != want {
			t.Fatal(address)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("la sandbox vieta l'ascolto su loopback")
	} else if err != nil {
		t.Fatal(err)
	}
	const key = "chiave-riservata"
	reply := sse
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || strings.Contains(r.URL.String(), key) {
			t.Error("segreto fuori posto")
		}
		if r.URL.Path == "/v1/models" {
			t.Error("con model dichiarato non serve chiedere l'elenco")
		}
		fmt.Fprint(w, reply)
	}))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	var broken error
	e := New(Options{ID: "x", Type: OpenAI, URL: "http://" + l.Addr().String(), Model: "scelto", Timeout: 5 * time.Second,
		Secret: func(context.Context) (string, error) { return key, broken }})
	if r, err := e.Generate(t.Context(), Request{Prompt: "x"}, nil); err != nil || r.Text != "è!" {
		t.Fatal(r, err)
	}
	reply = `data: {"error":{"code":"401","message":"chiave errata: ` + key + `"}}` + "\n\n"
	if _, err := e.Generate(t.Context(), Request{Prompt: "x"}, nil); !errors.Is(err, Auth) || strings.Contains(err.Error(), key) {
		t.Fatal(err)
	}
	broken = errors.New(key)
	if _, err := e.Generate(t.Context(), Request{Prompt: "x"}, nil); !errors.Is(err, Unavailable) || strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "segreto") {
		t.Fatal(err)
	}
}

func TestIsolationPrivatePaths(t *testing.T) {
	home, data, work := t.TempDir(), t.TempDir(), t.TempDir()
	path := script(t, answer)
	c := cell{kind: Codex, home: home, data: data, work: work, path: path}
	if err := os.Symlink(data, filepath.Join(home, ".codex")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (bubblewrap{path}).Wrap(c); !errors.Is(err, Unavailable) {
		t.Fatalf("bwrap accetta un accesso che punta all'archivio: %v", err)
	}

	local := filepath.Join(home, ".local")
	if err := os.Mkdir(local, 0700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(local, "codex")
	if err := os.WriteFile(program, []byte(answer), 0700); err != nil {
		t.Fatal(err)
	}
	p, err := profile(c.kind, c.home, c.data, c.work, program)
	if err != nil {
		t.Fatal(err)
	}
	local, err = quoted(local)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p, `(subpath "`+local+`")`) || !strings.Contains(p, `(allow file-read-data (literal "`+filepath.Join(local, "codex")+`"))`) {
		t.Fatal(p)
	}
}
