package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"harness/internal/api"
	"harness/internal/notice"
	"harness/internal/queue"
	"harness/internal/registry"
	"harness/internal/semantic"
	"harness/internal/store"
)

const (
	version     = "0.6.0"
	defaultPort = 7788
	stopWithin  = 10 * time.Second
)

// services sono i comandi legati al server; gli altri stanno in dispatch.
var services = map[string]func(*cli, context.Context, options) error{
	"index": (*cli).index, "serve": (*cli).serve, "open": (*cli).open, "launchd": (*cli).launchd, "jobs": (*cli).jobs,
	"curator": (*cli).curator, "backup": (*cli).backup, "tokens": (*cli).tokens,
}

func loadSettings(dir string) (registry.Settings, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return registry.Settings{}, nil
	}
	if err != nil {
		return registry.Settings{}, err
	}
	return registry.ParseSettings(raw)
}

func portOf(o options) (int, error) {
	n, err := o.number("port", defaultPort)
	if err != nil || n > 65535 || len(o.args) != 0 {
		return 0, errUsage
	}
	return n, nil
}

// mainToken legge il token principale o lo crea al primo avvio.
func mainToken(dir string) (string, error) {
	path := filepath.Join(dir, "token")
	value, err := readToken(path)
	if errors.Is(err, os.ErrNotExist) {
		var b [32]byte
		rand.Read(b[:])
		value := "hrm_" + base64.RawURLEncoding.EncodeToString(b[:])
		tmp, err := os.CreateTemp(dir, ".token-") // nasce con permessi 0600
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp.Name())
		if _, err = tmp.WriteString(value + "\n"); err == nil {
			err = tmp.Sync()
		}
		if closing := tmp.Close(); err == nil {
			err = closing
		}
		if err != nil {
			return "", err
		}
		// Link non sostituisce un token creato intanto da un altro processo.
		if err = os.Link(tmp.Name(), path); err == nil {
			return value, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		return mainToken(dir)
	}
	if err != nil {
		return "", err
	}
	if len(value) < 32 {
		return "", errors.New("il file token è troppo corto: eliminarlo, ne verrà creato uno nuovo")
	}
	return value, nil
}

// readToken non segue un link messo al posto del file: il contenuto di un altro
// file diventerebbe la credenziale principale. Controlli e permessi valgono per
// il file aperto, non per il nome.
func readToken(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return "", errors.New("il file token è un collegamento: eliminarlo, ne verrà creato uno nuovo")
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(owner.Uid) != os.Geteuid() {
		return "", errors.New("il file token non è un file normale di questo utente: eliminarlo, ne verrà creato uno nuovo")
	}
	if err = f.Chmod(0600); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4<<10))
	return strings.TrimSpace(string(raw)), err
}

func lockPath(dir string) string { return filepath.Join(dir, store.ServerLock) }

// serverLock garantisce un solo server per cartella dati. Il kernel lo rilascia
// alla morte del processo; il contenuto è la porta in uso.
func serverLock(ctx context.Context, dir string) (*os.File, error) {
	f, err := os.OpenFile(lockPath(dir), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// runningPort tiene il lock per un istante: qualche tentativo lo supera.
	for range 10 {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err == nil {
		err = f.Truncate(0)
	} else if errors.Is(err, syscall.EWOULDBLOCK) {
		err = errors.New("un server è già attivo per questa cartella dati")
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// runningPort restituisce la porta del server attivo, zero se non c'è.
func runningPort(dir string) int {
	f, err := os.Open(lockPath(dir))
	if err != nil {
		return 0
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil {
		return 0
	}
	raw, _ := io.ReadAll(io.LimitReader(f, 16))
	port, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return port
}

func (c *cli) serve(ctx context.Context, o options) error {
	port, err := portOf(o)
	if err != nil {
		return err
	}
	lock, err := serverLock(ctx, c.store.Dir())
	if err != nil {
		return err
	}
	defer lock.Close()
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("porta %d non disponibile: %w", port, err)
	}
	return c.serveOn(ctx, ln, lock)
}

// serveOn lavora finché ctx è valido, poi si ferma in ordine.
func (c *cli) serveOn(ctx context.Context, ln net.Listener, lock *os.File) error {
	defer ln.Close()
	dir := c.store.Dir()
	cfg, err := loadSettings(dir)
	if err != nil {
		return err
	}
	token, err := mainToken(dir)
	if err != nil {
		return err
	}
	life, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := c.store.Reclaim(); err != nil {
		slog.Warn("spazio non recuperato dopo un'eliminazione", "component", "server", store.Logged(err))
		fmt.Fprintln(c.diag, "Spazio non ancora recuperato dopo un'eliminazione:", err)
	}
	model, modelErr := semantic.New(cfg.Semantic)
	if modelErr == nil {
		c.store.UseModel(model)
		c.store.Tune(cfg.Semantic)
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			c.store.RunIndex(life, func(err error) { c.indexing.report("indicizzazione", err) })
		}()
		defer func() { cancel(); <-finished; model.Close() }()
	} else if !errors.Is(modelErr, semantic.Disabled) {
		c.indexing.report("indicizzazione", modelErr)
		fmt.Fprintln(c.diag, modelErr)
	}
	server := api.New(life, api.Options{Store: c.store, Catalog: c.catalog, Routes: c.routes, Token: token, Version: version, Backups: c.backups(cfg)})
	center := &notice.Center{To: notice.System(), Wants: cfg.Notifications.Wants}
	done := func(j store.Job) {
		title, text := jobNotice(j)
		center.Send(notice.Job, j.ID+j.Status, title, text)
	}
	jobs := queue.New(c.store, server.Exec, queue.Options{Cloud: cfg.CloudJobs, Retryable: api.Retryable, Reason: api.Reason, Done: done})
	server.UseQueue(jobs)
	port := ln.Addr().(*net.TCPAddr).Port
	// Gli SSE durano quanto la corsa: nessun limite di scrittura.
	web := &http.Server{Handler: server.Handler(port), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	failed := make(chan error, 2)
	queued := make(chan struct{})
	imported := make(chan struct{})
	watched := make(chan struct{})
	guard := &sentinel{store: c.store, catalog: c.catalog, center: center, tasks: map[string]*trouble{"importazione": &c.importing, "indicizzazione": &c.indexing}}
	go func() { defer close(watched); guard.watch(life) }()
	go func() {
		defer close(imported)
		ticks := time.NewTicker(30 * time.Second)
		defer ticks.Stop()
		c.watchSessions(life, ticks.C)
	}()
	go func() {
		defer close(queued)
		if err := jobs.Run(life); err != nil && life.Err() == nil {
			failed <- fmt.Errorf("coda dei lavori: %w", err)
		}
	}()
	go func() {
		if err := web.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	if _, err = lock.WriteAt([]byte(strconv.Itoa(port)+"\n"), 0); err != nil {
		failed <- err
	}
	slog.Info("server avviato", "component", "server")
	fmt.Fprintf(c.diag, "Harness attivo su http://127.0.0.1:%d\n", port)
	select {
	case <-ctx.Done():
	case err = <-failed:
	}
	slog.Info("server in arresto", "component", "server", store.Logged(err))
	// Prima si fermano corse e lavori: gli SSE finiscono con loro.
	cancel()
	stop, release := context.WithTimeout(context.Background(), stopWithin)
	defer release()
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		if web.Shutdown(stop) != nil {
			web.Close()
		}
		server.Wait()
		<-queued
		<-imported
		<-watched
	}()
	select {
	case <-idle:
	case <-stop.Done():
		slog.Warn("arresto forzato: il lavoro interrotto riprenderà al prossimo avvio", "component", "server")
	}
	return err
}

// opener è il programma che apre un indirizzo nel browser.
func opener(system string) string {
	if system == "darwin" {
		return "/usr/bin/open"
	}
	return "xdg-open"
}

// openURL e startServer cambiano solo nei test.
var (
	openURL = func(ctx context.Context, address string) error {
		return exec.CommandContext(ctx, opener(runtime.GOOS), address).Run()
	}
	startServer = spawnServer
)

func (c *cli) open(ctx context.Context, o options) error {
	port, err := portOf(o)
	if err != nil {
		return err
	}
	dir := c.store.Dir()
	active := runningPort(dir)
	if active == 0 {
		if active, err = startServer(ctx, dir, port); err != nil {
			return err
		}
	}
	// Indirizzo e argomenti sono visibili ad altri: ci va solo un codice monouso.
	var one struct{ Code string }
	if err = c.callServer(ctx, active, "/session/code", &one); err != nil {
		return err
	}
	if one.Code == "" {
		return errors.New("il server non ha dato un codice di accesso")
	}
	if err = openURL(ctx, fmt.Sprintf("http://127.0.0.1:%d/#token=%s", active, url.QueryEscape(one.Code))); err != nil {
		return fmt.Errorf("browser non avviato: aprire http://127.0.0.1:%d", active)
	}
	fmt.Fprintf(c.diag, "Harness aperto nel browser, porta %d\n", active)
	return nil
}

// spawnServer avvia il server staccato dal terminale e aspetta che risponda.
func spawnServer(ctx context.Context, dir string, port int) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	logPath := filepath.Join(dir, "server.log")
	out, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	defer out.Close()
	cmd := exec.Command(exe, "serve", "--port", strconv.Itoa(port))
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = append(os.Environ(), "HARNESS_DATA="+dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return 0, err
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		if active := runningPort(dir); active != 0 {
			return active, nil
		}
		select {
		case <-exited:
			return 0, fmt.Errorf("il server non è partito: vedere %s", logPath)
		case <-ctx.Done():
			return 0, fmt.Errorf("il server non risponde: vedere %s", logPath)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (c *cli) launchd(_ context.Context, o options) error {
	if len(o.args) != 1 || o.args[0] != "print" {
		return errUsage
	}
	o.args = nil
	port, err := portOf(o)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	plist, err := launchAgent(exe, c.store.Dir(), os.Getenv("PATH"), port)
	if err != nil {
		return err
	}
	fmt.Fprintln(c.diag, "Salvare in ~/Library/LaunchAgents/it.harness.server.plist, poi: launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/it.harness.server.plist")
	_, err = io.WriteString(c.out, plist)
	return err
}

func launchAgent(exe, dir, path string, port int) (string, error) {
	var failure error
	text := func(s string) string {
		var b bytes.Buffer
		if err := xml.EscapeText(&b, []byte(s)); err != nil {
			failure = err
		}
		return b.String()
	}
	out := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>it.harness.server</string>
	<key>ProgramArguments</key>
	<array><string>%s</string><string>serve</string><string>--port</string><string>%d</string></array>
	<key>EnvironmentVariables</key>
	<dict><key>HARNESS_DATA</key><string>%s</string><key>PATH</key><string>%s</string></dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
	<key>ExitTimeOut</key><integer>15</integer>
	<key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, text(exe), port, text(dir), text(path), text(filepath.Join(dir, "server.log")))
	return out, failure
}

// callServer chiede al server attivo ciò che solo lui può fare. out può essere nil.
func (c *cli) callServer(ctx context.Context, port int, path string, out any) error {
	token, err := mainToken(c.store.Dir())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/v1%s", port, path), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	// Senza proxy: il token non deve mai uscire dal Mac.
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return errors.New("il server non risponde")
	}
	defer res.Body.Close()
	if res.StatusCode < 300 {
		if out == nil {
			return nil
		}
		return json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(out)
	}
	var body struct{ Error struct{ Message string } }
	if json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&body) != nil || body.Error.Message == "" {
		return fmt.Errorf("il server ha risposto %d", res.StatusCode)
	}
	return errors.New(body.Error.Message)
}
