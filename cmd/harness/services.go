package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"harness/internal/api"
	"harness/internal/backup"
	"harness/internal/curator"
	"harness/internal/envelope"
	"harness/internal/registry"
	"harness/internal/secrets"
	"harness/internal/skills"
	"harness/internal/store"
)

func (c *cli) jobs(ctx context.Context, o options) error {
	a := o.args
	if len(a) == 0 || len(a) == 1 && a[0] == "list" {
		return c.print(c.store.Jobs(100))
	}
	if len(a) != 2 || !envelope.ValidID(a[1], "jb") {
		return errUsage
	}
	switch a[0] {
	case "retry":
		// Il consenso dato alla prima richiesta non vale per chi riprova.
		j, err := api.Retry(api.Options{Store: c.store, Catalog: c.catalog, Routes: c.routes}, a[1], func(engine string) bool {
			return o.flag("allow-cloud") || c.confirm(ctx, engine)
		})
		j.Request = nil
		if err == nil && runningPort(c.store.Dir()) == 0 {
			fmt.Fprintln(c.diag, "Il lavoro partirà con il prossimo avvio del server.")
		}
		return c.print(j, err)
	case "cancel":
		j, err := c.store.CancelJob(a[1])
		if err == nil && j.Status == "running" {
			// Solo il server che lo esegue può fermarlo.
			port := runningPort(c.store.Dir())
			if port == 0 {
				fmt.Fprintln(c.diag, "Annullamento registrato: il server è fermo e il lavoro non ripartirà.")
				j.Request = nil
				return c.print(j, nil)
			}
			if err = c.callServer(ctx, port, "/jobs/"+a[1]+"/cancel", nil); err != nil {
				return err
			}
			fmt.Fprintln(c.diag, "Annullamento richiesto.")
			j, err = c.store.Job(a[1])
		}
		j.Request = nil
		return c.print(j, err)
	}
	return errUsage
}

func (c *cli) curator(ctx context.Context, o options) error {
	a := o.args
	if len(a) == 1 && a[0] == "purge" {
		return c.purge(ctx, o)
	}
	list, err := curator.Candidates(c.store, curator.Defaults(), time.Now())
	if err != nil {
		return err
	}
	if len(a) == 0 || len(a) == 1 && a[0] == "list" {
		return c.print(list, nil)
	}
	if a[0] != "discard" || len(a) < 2 {
		return errUsage
	}
	closed, err := curator.Closure(list, a[1:])
	if err != nil {
		return err
	}
	if !o.flag("yes") {
		var chosen []store.Candidate
		for _, id := range closed {
			chosen = append(chosen, list[slices.IndexFunc(list, func(x store.Candidate) bool { return x.ID == id })])
		}
		raw, err := json.Marshal(chosen)
		if err != nil {
			return err
		}
		if _, err = renderService(c.diag, "curator", raw); err != nil {
			return err
		}
		if !c.ask(ctx, fmt.Sprintf("Scartare questi %d elementi?", len(closed))) {
			return errors.New("scarto non confermato: usare un terminale oppure --yes")
		}
	}
	rev, err := c.store.Discard(closed)
	return c.print(map[string]any{"revision": rev, "ids": closed}, err)
}

const backupKey = secrets.Backup

// vault aggiunge a restic la password custodita e il caso senza copie.
type vault struct {
	backup.Config
	keys secrets.Vault
}

func (v vault) ready() bool {
	_, err := os.Stat(filepath.Join(v.Repo, "config"))
	return err == nil
}

// password crea la chiave solo per un repository nuovo. Se le copie ci sono già,
// un Portachiavi che non risponde è un errore: una chiave nuova non le aprirebbe.
// In una cassaforte esterna la password non si crea mai.
func (v vault) password(ctx context.Context) (string, error) {
	value, err := v.keys.Get(ctx, backupKey)
	if err == nil {
		return value, nil
	}
	if _, own := v.keys.(*secrets.Keychain); !own {
		return "", fmt.Errorf("password del backup non letta: %w", err)
	}
	if v.ready() {
		return "", errors.New("password del backup non leggibile dal Portachiavi")
	}
	names, listErr := v.keys.List(ctx)
	if listErr != nil || slices.Contains(names, backupKey) {
		return "", err
	}
	var b [32]byte
	rand.Read(b[:])
	value = base64.RawURLEncoding.EncodeToString(b[:])
	return value, v.keys.Keep(ctx, backupKey, value, false)
}

// copyKey porta nella cartella nuova ciò che serve per aprire i backup: la
// password, o le chiavi della cassaforte esterna se la copia ne usa una.
func (v vault) copyKey(ctx context.Context, dest string) error {
	dest, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	cfg, err := loadSettings(dest)
	if err != nil {
		return err
	}
	if cfg.Vault.External() {
		for _, name := range cfg.Vault.Access() {
			value, err := secrets.New(v.DataDir).Get(ctx, name)
			if err == nil {
				err = secrets.New(dest).Keep(ctx, name, value, false)
			}
			if err != nil {
				return fmt.Errorf("la chiave della cassaforte esterna non è passata alla cartella nuova: usare lì harness secrets set %s", name)
			}
		}
		return nil
	}
	if err = v.copyPassword(ctx, dest); err != nil {
		return errors.New("la password dei backup non è passata alla cartella nuova: usare lì harness backup import-key")
	}
	return nil
}

func (v vault) copyPassword(ctx context.Context, dest string) error {
	value, err := v.keys.Get(ctx, backupKey)
	if err != nil {
		return err
	}
	return secrets.New(dest).Keep(ctx, backupKey, value, false)
}

// importKey accetta da stdin una password esportata, solo se apre le copie.
func (c *cli) importKey(ctx context.Context, v vault, replace bool) error {
	if !v.ready() {
		return errors.New("nessun backup nel percorso configurato: controllare backup.repo in config.json")
	}
	if terminal(c.in) {
		return errors.New("passare la password da una pipe, per esempio: pbpaste | harness backup import-key")
	}
	raw, err := readLimit(c.in, secrets.MaxSize+2)
	if err != nil {
		return err
	}
	value := strings.TrimSpace(string(raw))
	v.Password = func(context.Context) (string, error) { return value, nil }
	if _, err = v.Config.List(ctx); err != nil {
		if errors.Is(err, backup.ErrPassword) {
			return err
		}
		return fmt.Errorf("password non salvata, i backup non si leggono: %w", err)
	}
	if err = v.keys.Keep(ctx, backupKey, value, replace); err != nil {
		if errors.Is(err, secrets.ErrDifferent) {
			return fmt.Errorf("%w: conservarne una copia prima di usare import-key --replace", err)
		}
		return err
	}
	fmt.Fprintln(c.diag, "Password salvata nel Portachiavi.")
	return nil
}
func (v vault) List(ctx context.Context) ([]backup.Item, error) {
	if !v.ready() {
		return []backup.Item{}, nil
	}
	return v.Config.List(ctx)
}

// backups restituisce nil, come interfaccia, se restic manca.
func (c *cli) backups(cfg registry.Settings) api.Backups {
	restic := resticPath(cfg.Backup.Restic)
	if restic == "" {
		return nil
	}
	dir := c.store.Dir()
	repo := cfg.Backup.Repo
	if repo == "" {
		repo = filepath.Join("backups", "restic")
	}
	if !filepath.IsAbs(repo) {
		repo = filepath.Join(dir, repo)
	}
	v := vault{Config: backup.Config{Restic: restic, Repo: repo, DataDir: dir}, keys: cfg.Vault.Open(dir)}
	v.Password = v.password
	return v
}

// resticPath cerca nell'ordine: configurazione, strumenti di sviluppo, PATH.
func resticPath(configured string) string {
	candidates := []string{configured}
	if configured == "" {
		candidates = nil
		if exe, err := os.Executable(); err == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(exe), "..", ".toolchain", "tools", "restic"))
		}
		candidates = append(candidates, "restic")
	}
	for _, x := range candidates {
		if path, err := exec.LookPath(x); err == nil {
			if path, err = filepath.Abs(path); err == nil {
				return path
			}
		}
	}
	return ""
}

func (c *cli) backup(ctx context.Context, o options) error {
	a := o.args
	if o.has("replace") && (len(a) != 1 || a[0] != "import-key") {
		return errUsage
	}
	cfg, err := loadSettings(c.store.Dir())
	if err != nil {
		return err
	}
	if len(a) == 1 && a[0] == "export-key" {
		return c.exportKey(ctx, cfg)
	}
	b := c.backups(cfg)
	if len(a) == 1 && a[0] == "import-key" && b != nil {
		return c.importKey(ctx, b.(vault), o.flag("replace"))
	}
	if b == nil {
		return errors.New("restic non trovato: indicare il percorso in config.json, campo backup.restic")
	}
	switch {
	case len(a) == 0 || len(a) == 1 && a[0] == "list":
		return c.print(b.List(ctx))
	case len(a) == 1 && a[0] == "create":
		item, err := b.Create(ctx, c.store)
		if err != nil {
			return err
		}
		place := "nel Portachiavi"
		if cfg.Vault.External() {
			place = "nella cassaforte esterna"
		}
		fmt.Fprintln(c.diag, "Senza la password, conservata "+place+", questa copia non si può leggere. Metterne una al sicuro con: harness backup export-key")
		return c.print(item, nil)
	case len(a) == 3 && a[0] == "restore":
		if err := b.(vault).Restore(ctx, a[1], a[2]); err != nil {
			return fmt.Errorf("ripristino non riuscito: %w", err)
		}
		// Nel Portachiavi la password è legata alla cartella dati.
		if err := b.(vault).copyKey(ctx, a[2]); err != nil {
			fmt.Fprintln(c.diag, "Copia ricomposta, ma "+err.Error()+".")
		}
		if c.table == "" {
			return c.print(map[string]any{"id": a[1], "data_dir": a[2]}, nil)
		}
		fmt.Fprintf(c.out, "Copia ricomposta e controllata in %s. L'archivio in uso non è cambiato; per usare questa copia avviare harness con HARNESS_DATA impostato su quella cartella. Gli accessi creati con tokens vanno rifatti.\n", a[2])
		return nil
	case len(a) == 2 && a[0] == "verify":
		if err := b.Verify(ctx, a[1]); err != nil {
			return fmt.Errorf("prova di ripristino fallita: %w", err)
		}
		return c.print(map[string]any{"id": a[1], "verify_ok": true}, nil)
	}
	return errUsage
}

// exportKey mostra la password solo a chi è davanti a un terminale.
func (c *cli) exportKey(ctx context.Context, cfg registry.Settings) error {
	if !terminal(c.out) || !c.ask(ctx, "Chi legge questa password può aprire tutti i backup. Mostrarla?") {
		return errors.New("password non mostrata: serve una conferma da terminale")
	}
	value, err := cfg.Vault.Open(c.store.Dir()).Get(ctx, backupKey)
	if err != nil && cfg.Vault.External() {
		return err
	}
	if err != nil {
		return errors.New("password non trovata: creare prima un backup")
	}
	_, err = fmt.Fprintln(c.out, value)
	return err
}

func (c *cli) tokens(_ context.Context, o options) error {
	a := o.args
	switch {
	case len(a) == 0 || len(a) == 1 && a[0] == "list":
		return c.print(c.store.Tokens())
	case len(a) == 2 && a[0] == "revoke":
		return c.store.RevokeToken(a[1])
	case len(a) == 2 && a[0] == "add":
		var scopes []string
		for _, value := range o.values["scope"] {
			scopes = append(scopes, strings.Split(value, ",")...)
		}
		face := o.get("interface")
		if face == "" {
			face = "agent"
		}
		var expires time.Time
		if o.has("days") {
			days, err := o.number("days", 0)
			if err != nil || days > 36500 {
				return errUsage
			}
			expires = time.Now().AddDate(0, 0, days)
		}
		t, value, err := c.store.AddToken(a[1], scopes, o.values["project"], face, expires)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.diag, "Il valore del token compare solo ora: conservarlo.")
		if c.table != "" {
			_, err = fmt.Fprintln(c.out, value)
			return err
		}
		return c.print(struct {
			store.Token
			Value string `json:"token"`
		}{t, value}, nil)
	}
	return errUsage
}

// renderService stampa le tabelle dei comandi del server. Restituisce false se
// il comando o la forma dei dati non è tra quelle previste.
func renderService(w io.Writer, command string, data []byte) (bool, error) {
	tw := newTabwriter(w)
	row := func(cells ...string) { fmt.Fprintln(tw, strings.Join(cells, "\t")) }
	empty := func(text string) (bool, error) {
		_, err := fmt.Fprintln(w, text)
		return true, err
	}
	switch command {
	case "jobs":
		list, err := decodeOneOrList[store.Job](data)
		if err != nil {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Nessun lavoro.")
		}
		row("CREATO", "STATO", "MOTORE", "TENTATIVI", "RICHIESTA", "ERRORE", "ID")
		for _, j := range list {
			row(localTime(j.CreatedAt), jobText(j.Status), cleanText(j.Engine), fmt.Sprint(j.Attempts), clipText(j.Title, 40), clipText(j.Error, 60), j.ID)
		}
	case "curator":
		var list []store.Candidate
		if json.Unmarshal(data, &list) != nil {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Niente da scartare.")
		}
		row("CONTENUTO", "LIVELLO", "MOTIVO", "SPAZIO", "SCARTABILE", "ID")
		for _, x := range list {
			yes := "no, serve ad altri dati"
			if x.Deletable {
				yes = "sì"
			}
			row(clipText(x.Preview, 40), levelText(x.Level), cleanText(x.Reason), bytesText(x.Bytes), yes, x.ID)
		}
	case "skills":
		list, err := decodeOneOrList[skills.Skill](data)
		if err != nil {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Nessuna skill. Aggiungerne una con: harness skills add CARTELLA")
		}
		row("NOME", "DESCRIZIONE", "DIMENSIONE", "STATO")
		for _, x := range list {
			state := "valida"
			if x.Error != "" {
				state = "non valida: " + clipText(x.Error, 80)
			}
			row(cleanText(x.Name), clipText(x.Description, 60), bytesText(x.Bytes), state)
		}
	case "backup":
		list, err := decodeOneOrList[backup.Item](data)
		if err != nil || len(list) > 0 && list[0].CreatedAt == "" {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Nessun backup.")
		}
		row("CREATO", "DIMENSIONE", "ULTIMA PROVA", "ID")
		for _, x := range list {
			proof := "mai provato"
			if x.VerifyError != "" {
				proof = "esito non leggibile"
			} else if x.VerifiedAt != "" {
				proof = localTime(x.VerifiedAt) + ", fallita"
				if x.VerifyOK {
					proof = localTime(x.VerifiedAt) + ", riuscita"
				}
			}
			row(localTime(x.CreatedAt), bytesText(x.Bytes), proof, x.ID)
		}
	case "categories":
		var list []store.Category
		if json.Unmarshal(data, &list) != nil {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Nessuna categoria. Aggiungerne una con: harness categories add NOME --description TESTO")
		}
		row("NOME", "PROGETTO", "SCAMBI", "DESCRIZIONE")
		for _, x := range list {
			project := x.Project
			if project == "" {
				project = "tutti"
			}
			description := clipText(x.Description, 60)
			if description == "" {
				description = "(manca: si assegna solo a mano)"
			}
			row(cleanText(x.Name), project, fmt.Sprint(x.Count), description)
		}
	case "proposals":
		var list []store.Proposal
		if json.Unmarshal(data, &list) != nil {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Nessuna proposta in attesa.")
		}
		// Il testo va letto per intero prima di decidere: niente colonne.
		for _, x := range list {
			fmt.Fprintf(w, "%s  %s, %s, proposta da %s il %s\n", x.ID, memoryKindText(x.Kind), levelText(x.Level), cleanText(x.Actor), localTime(x.CreatedAt))
			fmt.Fprintf(w, "  Progetto: %s\n  Testo: %s\n", x.Project, cleanText(x.Text))
			for _, y := range x.Sources {
				fmt.Fprintf(w, "  Fonte: %s\n", y.ID)
			}
			for _, n := range x.Neighbors {
				fmt.Fprintf(w, "  Molto simile a %s (parole %.0f%%, significato %.0f%%): %s\n", n.ID, 100*n.Words, 100*n.Meaning, clipText(n.Prompt+" "+n.Response, 100))
			}
			if !x.Compared {
				fmt.Fprintln(w, "  Confrontata solo per parole: il modello non era disponibile.")
			}
			fmt.Fprintln(w)
		}
	case "tokens":
		var list []store.Token
		if json.Unmarshal(data, &list) != nil {
			return false, nil
		}
		if len(list) == 0 {
			return empty("Nessun token.")
		}
		row("NOME", "AMBITI", "PROGETTI", "INTERFACCIA", "STATO", "ID")
		for _, t := range list {
			projects := "tutti"
			if len(t.Projects) > 0 {
				projects = strings.Join(t.Projects, ",")
			}
			state := "valido"
			if t.RevokedAt != "" {
				state = "revocato"
			} else if end, err := time.Parse(time.RFC3339Nano, t.ExpiresAt); err == nil {
				state = "scade " + localTime(t.ExpiresAt)
				if !time.Now().Before(end) {
					state = "scaduto"
				}
			}
			row(cleanText(t.Name), strings.Join(t.Scopes, ","), projects, t.Interface, state, t.ID)
		}
	default:
		return false, nil
	}
	return true, tw.Flush()
}

func memoryKindText(kind string) string {
	if text, ok := map[string]string{"": "Senza tipo", "decision": "Decisione", "fact": "Fatto", "instruction": "Istruzione", "result": "Risultato"}[kind]; ok {
		return text
	}
	return cleanText(kind)
}

func jobText(status string) string {
	if text, ok := map[string]string{"queued": "In coda", "running": "In corso", "done": "Finito", "failed": "Fallito", "cancelled": "Annullato"}[status]; ok {
		return text
	}
	return cleanText(status)
}
