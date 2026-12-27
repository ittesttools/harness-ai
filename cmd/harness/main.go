// Comando harness per eseguire operazioni e consultare l'archivio.
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"harness/internal/adapter"
	"harness/internal/envelope"
	"harness/internal/journal"
	"harness/internal/orchestrator"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/secrets"
	"harness/internal/semantic"
	"harness/internal/store"
	"harness/internal/txn"
)

const usage = `Uso di harness
  run [testo|-] [--project ID --purpose SCOPO --type TIPO --engine MOTORE
      --file ID --skill NOME --context --level LIVELLO --allow-cloud --json]
  rerun ID [--engine MOTORE --purpose SCOPO --type TIPO --project ID --skill NOME
      --allow-cloud --json] (senza --skill riprende quelle di partenza, --skill= nessuna)
  pipeline run NOME|file.json [testo] [--project ID --allow-cloud --json]
      | list | show NOME | save NOME file.json | rm NOME
  stats [--days N] | log [--level info|warn|error] [--limit N]
  engines [reset NOME] | doctor | usage [--days N] | transactions | revisions | restore REV
  projects [add NOME | set ID] [--name NOME --cloud allow|ask|deny
      --default-engine MOTORE --fallback-engine MOTORE --archived=true|false]
  index [--rebuild] | index status
  search [testo] [--mode auto|words|meaning] [--project ID --level LIVELLO --engine MOTORE --category NOME --limit N --cursor ID]
  show ID | promote ID [--level longterm]
  categories [list | add NOME [--description TESTO] | rm NOME] [--project ID] (senza --project valgono per tutti)
  classify ID [NOME | --auto] [--kind decision|fact|instruction|result]
  proposals [list | accept ID [--replaces ID --level project|longterm] | reject ID]
  files [--project ID --folder CARTELLA --label ETICHETTA --type TIPO --name TESTO --all] (--all mostra anche richieste e risposte)
  files search TESTO [--mode auto|words|meaning] [stessi filtri]
  files add PERCORSO [--project ID --folder CARTELLA --label ETICHETTA --id ID]
  files move ID [CARTELLA/][NOME] | files label ID --private|--public|--label ETICHETTA
  files versions ID | files diff ID V1 V2 | files restore ID V
  files get ID [--version N] | files provenance ID
  skills [list | show NOME | add CARTELLA [--yes]]
  secrets [list | set NOME | rm NOME] (valore solo da stdin)
  serve [--port 7788] | open [--port 7788] | launchd print [--port 7788]
  mcp [--port 7788] (per agenti, con il token in HARNESS_TOKEN)
  ingest [--since 7d] [--source NOME] [--dry-run] [--full] [--json] | ingest status [--json]
  jobs [list | cancel ID | retry ID [--allow-cloud]]
  curator [list | discard ID… | purge [--days 30]] [--yes]
  backup [create | list | verify ID | restore ID CARTELLA
      | export-key | import-key [--replace]]
  tokens [list | add NOME --scope read,run,curate,admin,cloud [--project ID]
      [--interface agent] [--days N] | revoke ID]
Per testo che inizia con un trattino usare -- prima del testo. --file e --skill sono ripetibili.`

var errUsage = errors.New("argomenti non validi, consultare harness --help")

type options struct {
	values map[string][]string
	args   []string
}

func (o options) get(key string) string {
	v := o.values[key]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}
func (o options) has(k string) bool  { return len(o.values[k]) > 0 }
func (o options) flag(k string) bool { return o.get(k) == "true" }
func (o options) number(k string, fallback int) (int, error) {
	if !o.has(k) {
		return fallback, nil
	}
	n, err := strconv.Atoi(o.get(k))
	if err != nil || n < 1 {
		return 0, errUsage
	}
	return n, nil
}
func parse(command string, args []string) (options, error) {
	o := options{values: map[string][]string{}}
	flags := map[string]string{
		"ingest":   "since source dry-run full",
		"run":      "project purpose type engine file skill context level allow-cloud",
		"rerun":    "project purpose type engine skill allow-cloud",
		"pipeline": "allow-cloud project", "projects": "cloud name default-engine engine fallback-engine archived",
		"index": "rebuild", "search": "project level engine category limit cursor mode", "files": "project folder type all mode label private public id name media-type version level",
		"categories": "project description", "classify": "kind auto", "proposals": "replaces level",
		"promote": "level", "usage": "days", "stats": "days", "log": "level limit", "show": "", "transactions": "", "revisions": "", "restore": "", "engines": "", "doctor": "", "secrets": "",
		"mcp": "port", "serve": "port", "open": "port", "launchd": "port", "jobs": "allow-cloud", "curator": "yes days", "skills": "yes", "backup": "replace", "tokens": "scope project interface days",
	}
	allowed, ok := flags[command]
	if !ok {
		return o, errUsage
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			o.args = append(o.args, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			o.args = append(o.args, arg)
			continue
		}
		key, v, has := strings.Cut(arg[2:], "=")
		if !slices.Contains(strings.Fields(allowed+" json"), key) {
			return o, errUsage
		}
		if slices.Contains([]string{"context", "allow-cloud", "json", "private", "public", "archived", "yes", "replace", "dry-run", "full", "rebuild", "auto", "all"}, key) {
			if !has {
				v = "true"
			}
			if v != "true" && v != "false" {
				return o, errUsage
			}
		} else if !has {
			i++
			if i >= len(args) || strings.HasPrefix(args[i], "--") {
				return o, errUsage
			}
			v = args[i]
		}
		o.values[key] = append(o.values[key], v)
	}
	return o, nil
}

type cli struct {
	in        io.Reader
	out, diag io.Writer

	// table è il comando da stampare in forma leggibile; vuoto = JSON.
	table string

	store   *store.Store
	catalog registry.Catalog
	routes  []registry.Route

	importing, indexing trouble // attività di fondo del server
}

func main() {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// nohup chiede di sopravvivere alla chiusura del terminale.
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), signals...)
	// Senza questo canale scrivere su uno stdout chiuso termina il processo. Il
	// segnale non annulla da solo: arriva anche da un motore che non legge stdin.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	c := cli{in: os.Stdin, out: os.Stdout, diag: os.Stderr}
	code := c.execute(ctx, os.Args[1:])
	cancel()
	os.Exit(code)
}
func (c *cli) execute(ctx context.Context, args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(c.out, usage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	err := c.dispatch(ctx, args[0], args[1:])
	if err == nil {
		return 0
	}
	if errors.Is(err, store.ErrNotFound) {
		err = errors.New("dato non trovato")
	}
	fmt.Fprintln(c.diag, explain(err))
	switch {
	case errors.Is(err, errUsage), errors.Is(err, orchestrator.ErrInput), errors.Is(err, orchestrator.ErrSkill), errors.Is(err, registry.ErrAttachment), errors.Is(err, secrets.ErrInput):
		return 2
	case policy.Is(err):
		return 3
	case errors.Is(err, adapter.Unavailable):
		return 4
	}
	return 1
}
func (c *cli) print(value any, err error) error {
	if err != nil {
		return err
	}
	if c.table == "" {
		return json.NewEncoder(c.out).Encode(value)
	}
	return renderTable(c.out, c.table, value)
}

// text restituisce il contenuto del file con il ruolo indicato, vuoto se assente.
func (c *cli) text(refs []envelope.FileRef, role string) (string, error) {
	for _, r := range refs {
		if r.Role != role {
			continue
		}
		b, err := c.store.ReadFile(r.FileID, r.Version)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return "", nil
}

func (c *cli) dispatch(ctx context.Context, command string, args []string) error {
	o, err := parse(command, args)
	if err != nil {
		return err
	}
	a := o.args
	if o.get("json") != "true" && terminal(c.out) {
		c.table = command
	}
	open := store.Open
	if command == "ingest" && (o.flag("dry-run") || len(a) > 0) {
		open = store.OpenIngestView
	}
	s, err := open("")
	if err != nil {
		return err
	}
	defer s.Close()
	c.store = s
	// Le viste non creano nulla. Senza registro si lavora lo stesso.
	if s.Writable() {
		if stop, err := journal.Start(s.Dir()); err != nil {
			fmt.Fprintln(c.diag, "Registro non disponibile:", err)
		} else {
			defer stop()
		}
	}
	if command == "ingest" {
		return c.ingest(ctx, o)
	}
	if command == "secrets" {
		return c.secrets(ctx, a)
	}
	c.catalog, c.routes, err = registry.LoadAll(s.Dir())
	if err != nil {
		return err
	}
	if (command == "search" || command == "files" && len(a) > 0 && a[0] == "search") && o.get("mode") != "words" || o.flag("context") || command == "pipeline" && len(a) > 0 && a[0] == "run" {
		model, err := c.openModel()
		if err != nil && !errors.Is(err, semantic.Disabled) {
			fmt.Fprintln(c.diag, err)
		}
		if model != nil {
			defer model.Close()
		}
	}
	if service, ok := services[command]; ok {
		return service(c, ctx, o)
	}
	switch command {
	case "run", "rerun", "pipeline":
		if command == "pipeline" && (len(a) < 2 || a[0] != "run") {
			return c.chains(a)
		}
		return c.run(ctx, command, o)
	case "projects":
		return c.projects(o)
	case "files":
		return c.files(ctx, o)
	case "search":
		limit, err := o.number("limit", 50)
		if err != nil {
			return err
		}
		result, err := s.SearchContext(ctx, store.Filter{Mode: o.get("mode"), Project: o.get("project"), Query: strings.Join(a, " "), Level: o.get("level"), Engine: o.get("engine"), Category: o.get("category"), Limit: limit, Cursor: o.get("cursor")})
		if c.table == "" && (o.has("mode") || o.flag("json")) {
			return c.print(result, err)
		}
		if result.Fallback {
			fmt.Fprintln(c.diag, "Ricerca per significato non disponibile, uso le parole.")
		}
		return c.print(result.Items, err)
	case "restore", "promote", "show":
		if len(a) != 1 {
			return errUsage
		}
		if command == "show" {
			x, err := s.Exchange(a[0])
			if err != nil {
				return err
			}
			if c.table == "" {
				return c.print(x, nil)
			}
			prompt, err := c.text(x.Envelope.Data.Inputs, "prompt")
			if err != nil {
				return err
			}
			response, err := c.text(x.Envelope.Data.Outputs, "response")
			if err != nil {
				return err
			}
			return renderShow(c.out, x.Envelope, x.Level, prompt, response)
		}
		if command == "promote" {
			level := o.get("level")
			if level == "" {
				level = "longterm"
			}
			return c.print(s.Promote(a[0], level))
		}
		n, err := strconv.ParseInt(a[0], 10, 64)
		if err != nil || n < 0 {
			return errUsage
		}
		return c.print(txn.Restore(s, n))
	}
	if len(a) != 0 {
		return errUsage
	}
	switch command {
	case "transactions":
		return c.print(s.Transactions())
	case "revisions":
		return c.print(s.Revisions())
	case "usage":
		days, err := o.number("days", 30)
		if err != nil || days > 36500 {
			return errUsage
		}
		return c.print(s.Usage(days))

	}
	return errUsage
}
func (c *cli) projects(o options) error {
	a := o.args
	if len(a) == 0 {
		return c.print(c.store.Projects())
	}
	text := func(key string) *string {
		if !o.has(key) {
			return nil
		}
		v := o.get(key)
		return &v
	}
	patch := store.ProjectPatch{Name: text("name"), Cloud: text("cloud"), DefaultEngine: text("default-engine"), FallbackEngine: text("fallback-engine")}
	if patch.DefaultEngine == nil {
		patch.DefaultEngine = text("engine")
	}
	if o.has("archived") {
		v := o.flag("archived")
		patch.Archived = &v
	}
	for _, id := range []*string{patch.DefaultEngine, patch.FallbackEngine} {
		if id == nil || *id == "" {
			continue
		}
		if _, ok := c.catalog[*id]; !ok {
			return errUsage
		}
	}
	if patch.Name != nil && strings.TrimSpace(*patch.Name) == "" || patch.Cloud != nil && !slices.Contains([]string{"ask", "allow", "deny"}, *patch.Cloud) {
		return errUsage
	}
	switch {
	case a[0] == "set" && len(a) == 2:
		return c.print(c.store.UpdateProject(a[1], patch))
	case a[0] == "add" && len(a) <= 2:
		p := store.Project{Cloud: o.get("cloud"), FallbackEngine: o.get("fallback-engine"), Archived: o.flag("archived")}
		if patch.DefaultEngine != nil {
			p.DefaultEngine = *patch.DefaultEngine
		}
		if patch.Name != nil {
			p.Name = *patch.Name
		} else if len(a) == 2 {
			p.Name = a[1]
		}
		if strings.TrimSpace(p.Name) == "" {
			return errUsage
		}
		return c.print(c.store.SaveProject(p))
	}
	return errUsage
}
func readLimit(r io.Reader, n int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, n+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > n {
		return nil, errUsage
	}
	return b, nil
}
func (c *cli) files(ctx context.Context, o options) error {
	a := o.args
	if len(a) == 0 || a[0] == "search" {
		f := store.FileFilter{Project: o.get("project"), Name: o.get("name"), Folder: o.get("folder"), Label: o.get("label"), Type: o.get("type"), All: o.flag("all"), Mode: o.get("mode")}
		if len(a) > 0 {
			f.Text = strings.Join(a[1:], " ")
		}
		if (len(a) > 0) != (strings.TrimSpace(f.Text) != "") || len(a) == 0 && f.Mode != "" {
			return errUsage
		}
		found, err := c.store.ListFiles(ctx, f)
		if found.Fallback && f.Mode != "" {
			fmt.Fprintln(c.diag, "Ricerca per significato non disponibile, uso le parole.")
		}
		return c.print(found.Items, err)
	}
	version := func(i int) int64 {
		n, _ := strconv.ParseInt(a[i], 10, 64)
		return n
	}
	switch {
	case a[0] == "diff" && len(a) == 4:
		if version(2) < 1 || version(3) < 1 {
			return errUsage
		}
		text, err := c.store.DiffFile(a[1], version(2), version(3))
		if err == nil {
			_, err = io.WriteString(c.out, text)
		}
		return err
	case a[0] == "restore" && len(a) == 3:
		if version(2) < 1 {
			return errUsage
		}
		if err := c.editable(a[1]); err != nil {
			return err
		}
		return c.print(txn.RestoreFile(ctx, c.store, a[1], version(2)))
	case a[0] == "move" && len(a) == 3:
		f := store.File{ID: a[1], Name: a[2]}
		if strings.HasSuffix(a[2], "/") {
			f.Folder, f.Name = a[2], ""
		} else if strings.TrimSpace(a[2]) == "" {
			return errUsage
		}
		if err := c.editable(a[1]); err != nil {
			return err
		}
		return c.print(txn.Edit(ctx, c.store, f))
	}
	if len(a) != 2 {
		return errUsage
	}
	switch a[0] {
	case "versions":
		if c.table != "" {
			c.table = "versions"
		}
		return c.print(c.store.Versions(a[1], nil))
	case "label":
		if o.has("label") {
			if o.has("private") || o.has("public") {
				return errUsage
			}
			if err := c.editable(a[1]); err != nil {
				return err
			}
			// Un'etichetta vuota le toglie tutte.
			labels := slices.DeleteFunc(slices.Clone(o.values["label"]), func(l string) bool { return strings.TrimSpace(l) == "" })
			return c.print(txn.Edit(ctx, c.store, store.File{ID: a[1], Labels: labels}))
		}
		if o.has("private") == o.has("public") || !o.flag("private") && !o.flag("public") {
			return errUsage
		}
		if err := c.store.SetPrivate(a[1], o.flag("private")); err != nil {
			return err
		}
		return c.print(c.store.File(a[1], 0))
	case "get":
		n, err := o.number("version", 0)
		if err != nil {
			return err
		}
		b, err := c.store.ReadFile(a[1], int64(n))
		if err != nil {
			return err
		}
		_, err = c.out.Write(b)
		return err
	case "provenance":
		return c.print(c.store.Provenance(a[1]))
	case "add":
		var reader io.Reader = c.in
		if a[1] != "-" {
			f, err := os.Open(a[1])
			if err != nil {
				return err
			}
			defer f.Close()
			reader = f
		}
		b, err := readLimit(reader, adapter.MaxImage)
		if err == nil && len(b) > orchestrator.MaxInput && adapter.ImageType(b) == "" {
			err = errUsage
		}
		if err != nil {
			return err
		}
		project := o.get("project")
		if o.has("id") && project == "" {
			prev, err := c.store.File(o.get("id"), 0)
			if err != nil {
				return err
			}
			project = prev.Project
		}
		p, err := c.store.Project(project)
		if err != nil {
			return err
		}
		if p.Archived {
			return policy.ErrArchived
		}
		file := store.File{ID: o.get("id"), Folder: o.get("folder"), Name: o.get("name"), Project: p.ID, Labels: o.values["label"], MediaType: o.get("media-type"), Level: o.get("level")}
		if file.ID == "" && file.MediaType == "" {
			file.MediaType = cmp.Or(adapter.ImageType(b), "text/plain")
		}
		if file.Name == "" {
			file.Name = filepath.Base(a[1])
		}
		if o.flag("private") {
			file.Labels = append(file.Labels, "private")
		}
		if file.Level != "" && file.Level != "project" && file.Level != "longterm" {
			return errUsage
		}
		return c.print(txn.Save(ctx, c.store, file, b))
	}
	return errUsage
}

// editable rifiuta le modifiche ai file di un progetto archiviato.
func (c *cli) editable(id string) error {
	f, err := c.store.File(id, 0)
	if err != nil {
		return err
	}
	p, err := c.store.Project(f.Project)
	if err == nil && p.Archived {
		err = policy.ErrArchived
	}
	return err
}
func (c *cli) secrets(ctx context.Context, a []string) error {
	cfg, err := loadSettings(c.store.Dir())
	if err != nil {
		return err
	}
	v := cfg.Vault.Open(c.store.Dir())
	// Le chiavi che aprono la cassaforte esterna restano nel Portachiavi.
	if len(a) == 2 && slices.Contains(cfg.Vault.Access(), a[1]) {
		v = secrets.New(c.store.Dir())
	}
	reserved := func(name string) bool { return !cfg.Vault.External() && strings.EqualFold(name, backupKey) }
	if len(a) > 1 && reserved(a[1]) {
		return fmt.Errorf("%s è la chiave dei backup: senza, le copie non si aprono più. Si gestisce solo con harness backup export-key", backupKey)
	}
	switch {
	case len(a) == 0 || len(a) == 1 && a[0] == "list":
		names, err := v.List(ctx)
		return c.print(slices.DeleteFunc(names, reserved), err)
	case len(a) == 2 && a[0] == "rm":
		return v.Remove(ctx, a[1])
	case len(a) == 2 && a[0] == "set":
		if f, ok := c.in.(*os.File); ok {
			if stat, err := f.Stat(); err == nil && stat.Mode()&os.ModeCharDevice != 0 {
				return fmt.Errorf("%w. Passare il valore da una pipe per evitare l’eco sul terminale", errUsage)
			}
		}
		b, err := readLimit(c.in, secrets.MaxSize+2)
		if err != nil {
			return errUsage
		}
		return v.Set(ctx, a[1], strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"))
	}
	return errUsage
}
func (c *cli) confirm(ctx context.Context, id string) bool {
	return c.ask(ctx, fmt.Sprintf("Autorizzare l'invio al cloud con %s?", id))
}

// ask vale no senza un terminale: nessuno può aver letto la domanda.
func (c *cli) ask(ctx context.Context, question string) bool {
	f, ok := c.in.(*os.File)
	if !ok {
		return false
	}
	stat, err := f.Stat()
	if err != nil || stat.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	fmt.Fprint(c.diag, question+" [s/N] ")
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(f).ReadString('\n')
		answer <- strings.ToLower(strings.TrimSpace(line))
	}()
	select {
	case <-ctx.Done():
		return false
	case a := <-answer:
		return a == "s" || a == "si" || a == "sì"
	}
}
func (c *cli) run(ctx context.Context, command string, o options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	written := false
	// Su terminale i motori mandano codici di colore: vanno tolti dal testo.
	var clean *cleaner
	if terminal(c.out) {
		clean = &cleaner{}
	}
	runner := orchestrator.Runner{Store: c.store, Catalog: c.catalog, Routes: c.routes, Confirm: c.confirm}
	emit := func(e orchestrator.Event) {
		if !o.flag("json") && e.Type == "TEXT_MESSAGE_CONTENT" {
			written = true
			delta := e.Delta
			if clean != nil {
				delta = clean.clean(e.Delta)
			}
			if _, err := fmt.Fprint(c.out, delta); err != nil {
				cancel()
			}
		}
		if written && e.Type == "TEXT_MESSAGE_END" {
			written = false
			fmt.Fprintln(c.out)
		}
	}
	var result orchestrator.Result
	var err error
	a := o.args
	req := orchestrator.Request{Project: o.get("project"), Engine: o.get("engine"), Purpose: o.get("purpose"), OutputType: o.get("type"), MemoryLevel: o.get("level"), FileIDs: o.values["file"], Skills: slices.DeleteFunc(o.values["skill"], func(s string) bool { return s == "" }), UseContext: o.flag("context"), AllowCloud: o.flag("allow-cloud")}
	switch command {
	case "pipeline":
		p, errChain := c.chain(a[1:], o)
		if errChain != nil {
			return errChain
		}
		p.AllowCloud = p.AllowCloud || req.AllowCloud
		result, err = runner.Pipeline(ctx, p, emit)
	case "rerun":
		if len(a) != 1 || !envelope.ValidID(a[0], "ex") {
			return errUsage
		}
		result, err = runner.Rerun(ctx, a[0], req, emit)
	case "run":
		if len(a) == 0 || len(a) == 1 && a[0] == "-" {
			b, readErr := readLimit(c.in, orchestrator.MaxInput)
			if readErr != nil {
				return readErr
			}
			req.Prompt = string(b)
		} else {
			req.Prompt = strings.Join(a, " ")
		}
		result, err = runner.Run(ctx, req, emit)
	}
	if err != nil {
		return err
	}
	if o.flag("json") {
		return c.print(result, nil)
	}
	return nil
}
