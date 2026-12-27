package secrets

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Vault custodisce i segreti: il Portachiavi, oppure una cassaforte esterna.
type Vault interface {
	Get(ctx context.Context, name string) (string, error)
	Set(ctx context.Context, name, value string) error
	Remove(ctx context.Context, name string) error
	List(ctx context.Context) ([]string, error)
	Keep(ctx context.Context, name, value string, replace bool) error
}

var ErrReadOnly = errors.New("questo segreto si gestisce nella cassaforte esterna: harness può solo leggerlo")

// ErrCommand apre ogni errore della cassaforte a comando. Il seguito lo scrive
// harness: ciò che stampa la CLI non esce mai da qui.
var ErrCommand = errors.New("cassaforte esterna")

func failed(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCommand}, args...)...)
}

// Config è la voce vault di config.json. Vuota indica il Portachiavi.
type Config struct {
	Type           string            `json:"type,omitempty"`
	Get            []string          `json:"get,omitempty"`
	Field          string            `json:"field,omitempty"`
	Refs           map[string]string `json:"refs,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"` // 20 se manca

	broken bool
}

// UnmarshalJSON rimanda gli errori a Validate, che li spiega: una voce scritta
// male, per esempio field, cambierebbe il valore letto.
func (c *Config) UnmarshalJSON(raw []byte) error {
	type plain Config
	*c = Config{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	c.broken = dec.Decode((*plain)(c)) != nil
	return nil
}

const placeholder = "{ref}"

var variable = regexp.MustCompile("^[a-zA-Z_][a-zA-Z0-9_]*$")

// Validate non ripete mai i valori: potrebbero essere segreti scritti per errore.
func (c Config) Validate() error {
	if c.broken {
		return errors.New("vault: voce sconosciuta o valore di tipo sbagliato")
	}
	switch c.Type {
	case "", "keychain":
		if len(c.Get)+len(c.Refs)+len(c.Env)+c.TimeoutSeconds != 0 || c.Field != "" {
			return errors.New("vault: get, field, refs, env e timeout_seconds valgono solo con type command")
		}
		return nil
	case "command":
	default:
		return errors.New("vault: type deve essere keychain o command")
	}
	if len(c.Get) < 2 || c.Get[0] == "" || strings.Contains(c.Get[0], placeholder) || !strings.Contains(strings.Join(c.Get[1:], "\n"), placeholder) {
		return errors.New("vault: get deve contenere il programma e, fra gli argomenti, " + placeholder)
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 300 {
		return errors.New("vault: timeout_seconds deve stare fra 1 e 300")
	}
	for name, ref := range c.Refs {
		if !ValidName(name) {
			return errors.New("vault: in refs c'è un nome non valido")
		}
		// Un trattino iniziale diventerebbe un'opzione della CLI.
		if ref == "" || ref[0] == '-' || strings.ContainsRune(ref, 0) {
			return fmt.Errorf("vault: identificativo di %s non valido in refs", name)
		}
	}
	for key, source := range c.Env {
		if !variable.MatchString(key) {
			return errors.New("vault: in env c'è un nome di variabile non valido")
		}
		kind, name, _ := strings.Cut(source, ":")
		if !(kind == "keychain" && ValidName(name) || kind == "env" && variable.MatchString(name)) {
			return fmt.Errorf("vault: %s in env deve valere keychain:NOME o env:NOME, mai il valore in chiaro", key)
		}
		if _, both := c.Refs[name]; kind == "keychain" && (both || strings.EqualFold(name, Backup)) {
			return fmt.Errorf("vault: %s in env usa un nome del Portachiavi già destinato ad altro", key)
		}
	}
	return nil
}

// External dice se i segreti stanno fuori dal Portachiavi.
func (c Config) External() bool { return c.Type == "command" }

// Access elenca i nomi del Portachiavi che servono per aprire la cassaforte
// esterna: restano gestiti da harness.
func (c Config) Access() []string {
	var names []string
	for _, source := range c.Env {
		if name, ok := strings.CutPrefix(source, "keychain:"); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// String nomina la cassaforte in uso.
func (c Config) String() string {
	if c.External() {
		return "comando " + filepath.Base(c.Get[0])
	}
	return "Portachiavi"
}

// Open sceglie la cassaforte per una configurazione già controllata.
func (c Config) Open(dir string) Vault {
	if c.External() {
		return &command{c, New(dir)}
	}
	return New(dir)
}

// Check prova la cassaforte: di quella esterna legge un segreto, quello dei
// backup se c'è, e lo scarta.
func (c Config) Check(ctx context.Context, dir string) error {
	v := c.Open(dir)
	names, err := v.List(ctx)
	if err != nil || !c.External() {
		return err
	}
	if len(names) == 0 {
		return failed("nessun nome in vault.refs")
	}
	name := names[0]
	if c.ref(Backup) != "" {
		name = Backup
	}
	_, err = v.Get(ctx, name)
	return err
}

// ref accetta anche il nome breve backup per la password delle copie.
func (c Config) ref(name string) string {
	if ref := c.Refs[name]; ref != "" || name != Backup {
		return ref
	}
	return c.Refs["backup"]
}

// command legge i segreti con la CLI di una cassaforte esterna.
type command struct {
	Config
	keys *Keychain
}

func (c *command) Set(context.Context, string, string) error        { return ErrReadOnly }
func (c *command) Remove(context.Context, string) error             { return ErrReadOnly }
func (c *command) Keep(context.Context, string, string, bool) error { return ErrReadOnly }
func (c *command) List(ctx context.Context) ([]string, error) {
	return append([]string{}, slices.Sorted(maps.Keys(c.Refs))...), ctx.Err()
}

func (c *command) Get(ctx context.Context, name string) (string, error) {
	if !ValidName(name) {
		return "", ErrInput
	}
	ref := c.ref(name)
	if ref == "" {
		return "", failed("manca %s in vault.refs", name)
	}
	args := slices.Clone(c.Config.Get)
	for i := range args[1:] {
		args[i+1] = strings.ReplaceAll(args[i+1], placeholder, ref)
	}
	path, err := exec.LookPath(args[0])
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return "", failed("programma non trovato, indicare in vault.get il percorso completo")
	}
	env, err := c.environ(ctx, filepath.Dir(path))
	if err != nil {
		return "", err
	}
	out, err := c.run(ctx, path, args[1:], env)
	if err != nil {
		return "", err
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
	if c.Field != "" {
		var doc map[string]json.RawMessage
		var text *string
		if json.Unmarshal(out, &doc) != nil || json.Unmarshal(doc[c.Field], &text) != nil || text == nil {
			return "", failed("la risposta non è un oggetto JSON con il testo indicato da vault.field")
		}
		value = *text
	}
	if value == "" || len(value) > MaxSize || strings.ContainsRune(value, 0) {
		return "", failed("valore vuoto, troppo lungo o non valido")
	}
	return value, nil
}

func (c *command) environ(ctx context.Context, bin string) ([]string, error) {
	env := []string{"LANG=en_US.UTF-8", "PATH=" + bin + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, key := range []string{"HOME", "USER", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	for key, source := range c.Env {
		kind, name, _ := strings.Cut(source, ":")
		value := os.Getenv(name)
		if kind == "keychain" {
			var err error
			if value, err = c.keys.Get(ctx, name); err != nil {
				return nil, failed("%s non si legge dal Portachiavi, salvarlo con harness secrets set %s", key, name)
			}
		}
		if value == "" {
			return nil, failed("la variabile d'ambiente per %s è vuota o assente", key)
		}
		env = append(env, key+"="+value)
	}
	return env, nil
}

const maxOutput = 1 << 20

// output si ferma al limite e chiude il programma.
type output struct {
	buf  bytes.Buffer
	full bool
	stop func()
}

func (o *output) Write(p []byte) (int, error) {
	if o.buf.Len()+len(p) > maxOutput {
		o.full = true
		o.stop()
		return 0, ErrCommand
	}
	return o.buf.Write(p)
}

func (c *command) run(ctx context.Context, path string, args, env []string) ([]byte, error) {
	seconds := cmp.Or(c.TimeoutSeconds, 20)
	limited, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(limited, path, args...)
	out := &output{stop: cancel}
	cmd.Dir, cmd.Env, cmd.Stdout = "/", env, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if cmd.Start() != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, failed("programma non avviato")
	}
	err := cmd.Wait()
	killGroup(cmd.Process.Pid)
	switch {
	case out.full:
		return nil, failed("risposta troppo lunga")
	// Un processo rimasto in sottofondo non invalida una risposta completa.
	case err == nil, errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.ExitCode() == 0:
		return out.buf.Bytes(), nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case limited.Err() != nil:
		return nil, failed("nessuna risposta entro %d secondi", seconds)
	}
	return nil, failed("il programma è terminato con un errore (codice %d)", cmd.ProcessState.ExitCode())
}

// killGroup ripete il segnale perché un figlio creato durante il primo invio
// può sfuggirgli.
func killGroup(pid int) {
	for limit := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if errors.Is(syscall.Kill(-pid, syscall.SIGKILL), syscall.ESRCH) || time.Now().After(limit) {
			return
		}
	}
}
