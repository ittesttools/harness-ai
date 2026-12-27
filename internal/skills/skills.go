// Package skills legge le skill nel formato aperto Agent Skills: una cartella
// per skill contenente un SKILL.md che inizia con un frontespizio YAML tra due
// righe «---» e prosegue in Markdown.
//
// Il lettore supporta solo il sottoinsieme di YAML che serve: coppie
// «chiave: valore», valori tra virgolette singole o doppie, testi a blocco
// «|» e «>» e la mappa rientrata sotto «metadata». I campi sconosciuti sono
// ignorati; i costrutti non riconosciuti producono un errore con il numero di
// riga. Nessun contenuto della cartella (scripts e simili) viene eseguito.
package skills

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// MaxSKILL è la dimensione massima accettata per un SKILL.md (256 KiB).
	MaxSKILL = 256 << 10
	// FileName è il nome del file di una skill.
	FileName = "SKILL.md"

	maxName = 64
	maxDesc = 1024
)

var nameRe = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// Skill è una skill letta da disco.
type Skill struct {
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	License       string            `json:"license"`
	Compatibility string            `json:"compatibility"`
	AllowedTools  []string          `json:"allowed_tools"`
	Metadata      map[string]string `json:"metadata"`
	Path          string            `json:"path,omitempty"`
	Bytes         int64             `json:"bytes"`
	SHA256        string            `json:"sha256,omitempty"` // impronta di SKILL.md
	Error         string            `json:"error,omitempty"`
}

// frontmatter è il sottoinsieme di YAML letto dal frontespizio.
type frontmatter struct {
	name          string
	description   string
	license       string
	compatibility string
	allowedTools  []string
	metadata      map[string]string
}

// List elenca tutte le sottocartelle di dir che contengono un SKILL.md, in
// ordine di nome. Le skill non valide compaiono comunque con Error valorizzato.
// Se dir non esiste l'elenco è vuoto (mai nil).
func List(dir string) ([]Skill, error) {
	out := []Skill{}
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s non è una directory", dir)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		st, err := root.Stat(e.Name())
		if err != nil || !st.IsDir() {
			continue
		}
		if _, err := root.Stat(e.Name() + "/" + FileName); err != nil {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		s, _, err := load(root, name)
		if err != nil {
			bad := Skill{Name: name, Path: filepath.Join(dir, name, FileName), Error: err.Error()}
			if st, serr := root.Stat(name + "/" + FileName); serr == nil {
				bad.Bytes = st.Size()
			}
			out = append(out, bad)
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// Load legge la skill «name» da dir e restituisce la skill e il corpo Markdown.
func Load(dir, name string) (Skill, string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Skill{}, "", err
	}
	defer root.Close()
	return load(root, name)
}

// Apply incolla il corpo di una skill davanti alla richiesta dell'utente.
func Apply(body, prompt string) string {
	return "Segui queste istruzioni di lavoro:\n\n" + body + "\n\n---\nRichiesta:\n" + prompt
}

// ErrExists segnala una skill già presente, da sostituire solo se richiesto.
var ErrExists = errors.New("skill già presente")

// Install convalida la skill nella cartella folder e ne copia in dir il solo
// SKILL.md: script e altri file restano dove sono.
func Install(folder, dir string, replace bool) (Skill, error) {
	folder, err := filepath.Abs(folder)
	if err != nil {
		return Skill{}, err
	}
	from, err := os.OpenRoot(filepath.Dir(folder))
	if err != nil {
		return Skill{}, err
	}
	defer from.Close()
	name := filepath.Base(folder)
	s, _, data, err := read(from, name)
	if err != nil {
		return Skill{}, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return Skill{}, err
	}
	to, err := os.OpenRoot(dir)
	if err != nil {
		return Skill{}, err
	}
	defer to.Close()
	if err = to.Mkdir(name, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return Skill{}, err
	}
	target := name + "/" + FileName
	tmp := fmt.Sprintf("%s/.%s.%d", name, FileName, os.Getpid())
	defer to.Remove(tmp)
	if err = to.WriteFile(tmp, data, 0600); err != nil {
		return Skill{}, err
	}
	if replace {
		err = to.Rename(tmp, target)
	} else if err = to.Link(tmp, target); errors.Is(err, fs.ErrExist) {
		err = ErrExists
	}
	if err != nil {
		return Skill{}, err
	}
	s.Path = filepath.Join(dir, name, FileName)
	return s, nil
}

func load(root *os.Root, name string) (Skill, string, error) {
	s, body, _, err := read(root, name)
	return s, body, err
}

// read restituisce anche i byte letti: impronta e copia valgono per quelli.
func read(root *os.Root, name string) (Skill, string, []byte, error) {
	// Il nome è validato prima di comporre qualsiasi percorso.
	if !nameRe.MatchString(name) {
		return Skill{}, "", nil, fmt.Errorf("nome skill non valido: %q (ammessi a-z, 0-9 e trattino)", name)
	}
	if err := dentro(root.Name(), name); err != nil {
		return Skill{}, "", nil, err
	}

	data, err := readFile(root, name)
	if err != nil {
		return Skill{}, "", nil, err
	}
	lines, body, err := splitFrontmatter(data)
	if err != nil {
		return Skill{}, "", nil, err
	}
	f, err := parseFrontmatter(lines)
	if err != nil {
		return Skill{}, "", nil, err
	}
	if err := f.validate(name); err != nil {
		return Skill{}, "", nil, err
	}

	return Skill{
		Name:          f.name,
		Description:   f.description,
		License:       f.license,
		Compatibility: f.compatibility,
		AllowedTools:  f.allowedTools,
		Metadata:      f.metadata,
		Path:          filepath.Join(root.Name(), name, FileName),
		Bytes:         int64(len(data)),
		SHA256:        fmt.Sprintf("%x", sha256.Sum256(data)),
	}, body, data, nil
}

func readFile(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name + "/" + FileName)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > MaxSKILL {
		return nil, fmt.Errorf("%s troppo grande: %d byte (max %d KiB)", FileName, st.Size(), MaxSKILL>>10)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSKILL+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > MaxSKILL {
		return nil, fmt.Errorf("%s troppo grande: max %d KiB", FileName, MaxSKILL>>10)
	}
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s: UTF-8 non valido", FileName)
	}
	return data, nil
}

// dentro verifica che p, risolti i collegamenti simbolici, non esca da dir.
func dentro(dir, p string) error {
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(dir, p))
	if err != nil {
		return err
	}
	if target != base && !strings.HasPrefix(target, base+string(os.PathSeparator)) {
		return fmt.Errorf("%q punta fuori da %s", p, dir)
	}
	return nil
}

// splitFrontmatter separa il frontespizio dal corpo Markdown. Le righe
// restituite sono quelle interne alle due righe «---».
func splitFrontmatter(data []byte) ([]string, string, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if strings.TrimSpace(lines[0]) != "---" {
		return nil, "", errors.New("riga 1: il file deve iniziare con la riga «---»")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, "", errors.New("frontespizio non chiuso: manca la riga «---» di chiusura")
	}
	body := strings.TrimSpace(strings.Join(lines[end+1:], "\n"))
	return lines[1:end], body, nil
}

func parseFrontmatter(lines []string) (frontmatter, error) {
	var f frontmatter
	for i := 0; i < len(lines); {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			return f, fmt.Errorf("riga %d: rientro inatteso", i+2)
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			return f, fmt.Errorf("riga %d: attesa una coppia «chiave: valore», trovato %q", i+2, trimmed)
		}
		key := strings.TrimSpace(line[:idx])
		rest := strings.TrimSpace(line[idx+1:])

		switch {
		case rest == "|" || rest == "|-" || rest == "|+" || rest == ">" || rest == ">-" || rest == ">+":
			val, n := readBlock(lines, i+1, rest[0] == '>')
			assign(&f, key, val)
			i = n
		case rest == "":
			switch key {
			case "metadata":
				m, n, err := readMap(lines, i+1)
				if err != nil {
					return f, fmt.Errorf("riga %d: %w", i+2, err)
				}
				f.metadata = m
				i = n
			case "allowed-tools":
				list, n, err := readList(lines, i+1)
				if err != nil {
					return f, fmt.Errorf("riga %d: %w", i+2, err)
				}
				f.allowedTools = list
				i = n
			default:
				return f, fmt.Errorf("riga %d: «%s» senza valore", i+2, key)
			}
		default:
			val, err := unquote(rest)
			if err != nil {
				return f, fmt.Errorf("riga %d: %w", i+2, err)
			}
			assign(&f, key, val)
			i++
		}
	}
	return f, nil
}

func assign(f *frontmatter, key, val string) {
	switch key {
	case "name":
		f.name = val
	case "description":
		f.description = val
	case "license":
		f.license = val
	case "compatibility":
		f.compatibility = val
	case "allowed-tools":
		f.allowedTools = splitTools(val)
	default:
		// campi sconosciuti: ignorati
	}
}

func (f frontmatter) validate(dirName string) error {
	switch {
	case f.name == "":
		return errors.New("«name» obbligatorio e mancante")
	case !nameRe.MatchString(f.name):
		return fmt.Errorf("«name» non valido: %q (ammessi a-z, 0-9 e trattino, max %d caratteri)", f.name, maxName)
	case f.name != dirName:
		return fmt.Errorf("«name» %q non coincide con la cartella %q", f.name, dirName)
	case f.description == "":
		return errors.New("«description» obbligatoria e mancante")
	case utf8.RuneCountInString(f.description) > maxDesc:
		return fmt.Errorf("«description» troppo lunga: %d caratteri (max %d)", utf8.RuneCountInString(f.description), maxDesc)
	}
	return nil
}

// splitTools separa per spazi e virgole, ma non dentro le parentesi:
// «Bash(git log *)» è una voce sola.
func splitTools(val string) []string {
	depth := 0
	return strings.FieldsFunc(val, func(r rune) bool {
		switch r {
		case '(':
			depth++
		case ')':
			depth = max(0, depth-1)
		}
		return depth == 0 && strings.ContainsRune(", \t\n", r)
	})
}

func unquote(s string) (string, error) {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') {
		if s[len(s)-1] != s[0] {
			return "", fmt.Errorf("valore tra virgolette non chiuso: %s", s)
		}
		return s[1 : len(s)-1], nil
	}
	return s, nil
}

func isIndented(line string) bool {
	return line != "" && (line[0] == ' ' || line[0] == '\t')
}

func indentOf(line string) int {
	n := 0
	for n < len(line) && (line[n] == ' ' || line[n] == '\t') {
		n++
	}
	return n
}

// readBlock legge un testo a blocco («|» letterale, «>» piegato) e l’indice
// della prima riga dopo il blocco.
func readBlock(lines []string, i int, fold bool) (string, int) {
	var out []string
	indent := -1
	n := i
	for n < len(lines) {
		line := strings.TrimRight(lines[n], "\r")
		if strings.TrimSpace(line) == "" {
			out = append(out, "")
			n++
			continue
		}
		if !isIndented(line) {
			break
		}
		if indent < 0 {
			indent = indentOf(line)
		}
		if indentOf(line) < indent {
			line = strings.TrimLeft(line, " \t")
		} else {
			line = line[indent:]
		}
		out = append(out, line)
		n++
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	sep := "\n"
	if fold {
		sep = " "
	}
	return strings.Join(out, sep), n
}

func readMap(lines []string, i int) (map[string]string, int, error) {
	m := map[string]string{}
	n := i
	for n < len(lines) {
		line := strings.TrimRight(lines[n], "\r")
		if strings.TrimSpace(line) == "" {
			n++
			continue
		}
		if !isIndented(line) {
			break
		}
		idx := strings.Index(line, ":")
		if idx <= 0 {
			return nil, n, fmt.Errorf("attesa «chiave: valore» dentro la mappa, trovato %q", strings.TrimSpace(line))
		}
		val, err := unquote(strings.TrimSpace(line[idx+1:]))
		if err != nil {
			return nil, n, err
		}
		m[strings.TrimSpace(line[:idx])] = val
		n++
	}
	return m, n, nil
}

func readList(lines []string, i int) ([]string, int, error) {
	var out []string
	n := i
	for n < len(lines) {
		line := strings.TrimRight(lines[n], "\r")
		if strings.TrimSpace(line) == "" {
			n++
			continue
		}
		if !isIndented(line) {
			break
		}
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- ") {
			return nil, n, fmt.Errorf("attesa una voce «- elemento», trovato %q", trimmed)
		}
		val, err := unquote(strings.TrimSpace(trimmed[2:]))
		if err != nil {
			return nil, n, err
		}
		out = append(out, val)
		n++
	}
	return out, n, nil
}
