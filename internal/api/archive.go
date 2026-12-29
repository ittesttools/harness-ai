package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"harness/internal/adapter"
	"harness/internal/backup"
	"harness/internal/curator"
	"harness/internal/envelope"
	"harness/internal/orchestrator"
	"harness/internal/policy"
	"harness/internal/registry"
	"harness/internal/semantic"
	"harness/internal/skills"
	"harness/internal/store"
	"harness/internal/txn"
)

func (s *Server) status(w http.ResponseWriter, _ *http.Request, p principal) error {
	counts, err := s.Store.Counts(p.projects())
	if err != nil {
		return err
	}
	view := map[string]any{"version": s.Version, "data_dir": s.Store.Dir(), "counts": counts}
	if !p.limited() {
		rev, err := s.Store.Revision()
		if err != nil {
			return err
		}
		size, err := s.Store.DiskBytes()
		if err != nil {
			return err
		}
		view["revision"], view["disk_bytes"] = rev, size
	}
	writeJSON(w, http.StatusOK, view)
	return nil
}

type engineView struct {
	registry.Entry
	store.EngineState
	Health adapter.Health `json:"health"`
	Today  store.Totals   `json:"usage_today"`
	// LimitCalls sono le sole chiamate dell'harness, quelle che contano per i tetti.
	LimitCalls int64 `json:"limit_calls_today"`
}

func (s *Server) engines(w http.ResponseWriter, r *http.Request, p principal) error {
	report, err := s.Store.UsageFor(p.projects(), 1, nil)
	if err != nil {
		return err
	}
	list := []engineView{}
	for _, id := range s.Catalog.IDs() {
		e := s.Catalog[id]
		if e.Model == "unknown" {
			// Il modello vero si conosce solo dopo una chiamata.
			if e.Model, err = s.Store.LatestModel(id); err != nil {
				return err
			}
		}
		if info, ok := registry.Lookup(e.Type, e.Model); ok {
			e.ModelInfo = &info
		}
		state, err := s.Store.EngineStatus(id, e.Limits, e.Cost)
		if err != nil {
			return err
		}
		view := engineView{Entry: e, EngineState: state}
		for _, d := range report.Daily {
			if d.Engine == id {
				view.Today, view.LimitCalls = d.Totals, d.Own
			}
		}
		list = append(list, view)
	}
	var wg sync.WaitGroup
	for i := range list {
		if list[i].State == "exhausted" {
			list[i].Health = adapter.Health{State: "exhausted", Detail: "quota esaurita"}
			continue
		}
		wg.Go(func() { list[i].Health = list[i].Entry.Health(r.Context()) })
	}
	wg.Wait()
	for i := range list {
		if list[i].Type == adapter.OpenAI && list[i].Health.State == "ok" {
			list[i].Model = list[i].Health.Detail
		}
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

// resetEngine azzera a mano lo stato di quota e sveglia i lavori in attesa.
func (s *Server) resetEngine(w http.ResponseWriter, r *http.Request, _ principal) error {
	id := r.PathValue("id")
	if _, ok := s.Catalog[id]; !ok {
		return errNotFound
	}
	if err := s.Store.ResetEngine(id); err != nil {
		return err
	}
	if s.queue != nil {
		s.queue.Wake()
	}
	writeJSON(w, http.StatusOK, map[string]string{"engine": id, "state": "available"})
	return nil
}

func (s *Server) projects(w http.ResponseWriter, _ *http.Request, p principal) error {
	list, err := s.Store.Projects()
	if err != nil {
		return err
	}
	out := []store.Project{}
	for _, x := range list {
		if p.sees(x.ID) {
			out = append(out, x)
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) patch(w http.ResponseWriter, r *http.Request) (store.ProjectPatch, error) {
	var c store.ProjectPatch
	if err := decode(w, r, true, &c); err != nil {
		return c, err
	}
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		if name == "" || utf8.RuneCountInString(name) > 200 {
			return c, invalid("Il nome del progetto è obbligatorio, massimo 200 caratteri.")
		}
		c.Name = &name
	}
	if c.Cloud != nil && !oneOf(*c.Cloud, "allow", "ask", "deny") {
		return c, invalid("Uso del cloud non valido.")
	}
	return c, errors.Join(s.known(c.DefaultEngine), s.known(c.FallbackEngine))
}

func (s *Server) addProject(w http.ResponseWriter, r *http.Request, p principal) error {
	// Chi vede solo alcuni progetti non vedrebbe quello appena creato.
	if p.limited() {
		return errScope
	}
	c, err := s.patch(w, r)
	if err != nil {
		return err
	}
	if c.Name == nil {
		return invalid("Il nome del progetto è obbligatorio, massimo 200 caratteri.")
	}
	if c.Cloud != nil && *c.Cloud == "allow" && !p.can("cloud") {
		return errLoosen
	}
	x := store.Project{Name: *c.Name}
	for _, f := range []struct{ to, from *string }{{&x.Cloud, c.Cloud}, {&x.DefaultEngine, c.DefaultEngine}, {&x.FallbackEngine, c.FallbackEngine}} {
		if f.from != nil {
			*f.to = *f.from
		}
	}
	x.Archived = c.Archived != nil && *c.Archived
	if x, err = s.Store.SaveProject(x); err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, x)
	return nil
}

var errLoosen = refuse(http.StatusForbidden, "forbidden", "Per consentire l'uso del cloud in un progetto serve un token con ambito cloud.")

func (s *Server) editProject(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := pathID(r, "pr")
	if err != nil {
		return err
	}
	if !p.sees(id) {
		return errNotFound
	}
	c, err := s.patch(w, r)
	if err != nil {
		return err
	}
	if c.Cloud != nil && *c.Cloud != "deny" && !p.can("cloud") {
		// L'interfaccia invia sempre tutti i campi: conta solo un cambiamento.
		now, err := s.Store.Project(id)
		if err != nil {
			return err
		}
		if now.Cloud != *c.Cloud {
			return errLoosen
		}
		c.Cloud = nil
	}
	x, err := s.Store.UpdateProject(id, c)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, x)
	return nil
}

// current mostra nella busta il livello di oggi: una promozione non riscrive
// la busta conservata.
func current(x store.Exchange) store.Exchange {
	x.Envelope.Context.MemoryLevel = x.Level
	return x
}

func (s *Server) exchanges(w http.ResponseWriter, r *http.Request, p principal) error {
	q := r.URL.Query()
	limit, err := number(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	f := store.Filter{Project: q.Get("project"), Query: q.Get("q"), Engine: q.Get("engine"), Level: q.Get("level"), Category: q.Get("category"), Cursor: q.Get("cursor"), Limit: limit + 1, Projects: p.projects()}
	if f.Project != "" && !p.sees(f.Project) {
		return errNotFound
	}
	if f.Cursor != "" && !envelope.ValidID(f.Cursor, "ex") {
		return invalid("Parametro cursor non valido.")
	}
	if strings.ContainsRune(f.Query, 0) {
		return invalid("Rimuovere il carattere NUL dalla ricerca.")
	}
	result, err := s.searchArchive(r, f, limit)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

// visibleExchange non distingue uno scambio assente da uno di un altro progetto.
func (s *Server) visibleExchange(r *http.Request, p principal) (store.Exchange, error) {
	id, err := pathID(r, "ex")
	if err != nil {
		return store.Exchange{}, err
	}
	return s.exchangeFor(id, p)
}
func (s *Server) exchangeFor(id string, p principal) (store.Exchange, error) {
	x, err := s.Store.Exchange(id)
	if err != nil {
		return store.Exchange{}, err
	}
	origins, _, err := s.Store.ExchangeOrigins(id)
	if err == nil && !p.seesAll(origins) {
		err = errNotFound
	}
	if err != nil {
		return store.Exchange{}, err
	}
	return x, nil
}
func (s *Server) exchange(w http.ResponseWriter, r *http.Request, p principal) error {
	x, err := s.visibleExchange(r, p)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, current(x))
	return nil
}

// skills elenca anche quelle non valide, con il motivo.
func (s *Server) skills(w http.ResponseWriter, _ *http.Request, _ principal) error {
	dir := orchestrator.SkillsDir(s.Store.Dir())
	list, err := skills.List(dir)
	if err != nil {
		return err
	}
	for i := range list {
		// Dove stanno sul disco non serve a chi le usa.
		list[i].Path = ""
		list[i].Error = strings.ReplaceAll(list[i].Error, dir, "skills")
	}
	return items(w, list)
}

type fileView struct {
	store.FileInfo
	Bytes int64 `json:"bytes"`
}

func (s *Server) files(w http.ResponseWriter, r *http.Request, p principal) error {
	q := r.URL.Query()
	f := store.FileFilter{Projects: p.projects(), Project: q.Get("project"), Name: q.Get("q"), Folder: q.Get("folder"), Label: q.Get("label"),
		Type: q.Get("type"), All: q.Get("all") == "true", Text: q.Get("text"), Mode: q.Get("mode")}
	if f.Project != "" && !p.sees(f.Project) {
		return errNotFound
	}
	if !oneOf(q.Get("all"), "", "true", "false") {
		return invalid("Parametro all non valido.")
	}
	if !oneOf(f.Mode, "", "auto", "words", "meaning") {
		return invalid("Modalità di ricerca non valida.")
	}
	if f.Mode != "" && strings.TrimSpace(f.Text) == "" {
		return invalid("Indicare il testo da cercare.")
	}
	if strings.ContainsRune(f.Text, 0) {
		return invalid("Rimuovere il carattere NUL dalla ricerca.")
	}
	found, err := s.Store.ListFiles(r.Context(), f)
	if errors.Is(err, semantic.Disabled) || errors.Is(err, semantic.Unavailable) {
		return errSemantic
	}
	if err != nil {
		return err
	}
	if found.Mode == "" {
		return items(w, fileViews(found.Items))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": fileViews(found.Items), "mode": found.Mode, "fallback": found.Fallback})
	return nil
}

func fileViews(list []store.FileInfo) []fileView {
	out := []fileView{}
	for _, f := range list {
		out = append(out, fileView{f, f.Size})
	}
	return out
}

func (s *Server) visibleFile(id string, version int64, p principal) (store.File, error) {
	f, err := s.Store.File(id, version)
	if err != nil {
		return store.File{}, err
	}
	origins, _, err := s.Store.Origins(f)
	if err == nil && !p.seesAll(origins) {
		err = errNotFound
	}
	if err != nil {
		return store.File{}, err
	}
	return f, nil
}
func (s *Server) file(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := pathID(r, "fl")
	if err != nil {
		return err
	}
	version, err := fileVersion(r)
	if err != nil {
		return err
	}
	f, err := s.visibleFile(id, version, p)
	if err != nil {
		return err
	}
	return s.showFile(w, http.StatusOK, f, p)
}
func (s *Server) showFile(w http.ResponseWriter, status int, f store.File, p principal) error {
	info, err := s.Store.InfoFor(f.ID, f.Version, p.projects())
	if err != nil {
		return err
	}
	writeJSON(w, status, fileView{info, info.Size})
	return nil
}

func (s *Server) versions(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := pathID(r, "fl")
	if err != nil {
		return err
	}
	version, err := fileVersion(r)
	if err != nil {
		return err
	}
	if _, err = s.visibleFile(id, version, p); err != nil {
		return err
	}
	list, err := s.Store.Versions(id, p.projects())
	if err != nil {
		return err
	}
	return items(w, fileViews(list))
}

func (s *Server) diff(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := pathID(r, "fl")
	if err != nil {
		return err
	}
	var v [2]int64
	for i, key := range []string{"from", "to"} {
		if v[i], err = strconv.ParseInt(r.URL.Query().Get(key), 10, 64); err != nil || v[i] < 1 {
			return invalid("Parametro " + key + " non valido.")
		}
		if _, err = s.visibleFile(id, v[i], p); err != nil {
			return err
		}
	}
	text, err := s.Store.DiffFile(id, v[0], v[1])
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": v[0], "to": v[1], "diff": text})
	return nil
}

// editable è un file visibile di un progetto aperto.
func (s *Server) editable(r *http.Request, p principal) (store.File, error) {
	id, err := pathID(r, "fl")
	if err != nil {
		return store.File{}, err
	}
	f, err := s.visibleFile(id, 0, p)
	if err != nil {
		return store.File{}, err
	}
	project, err := s.Store.Project(f.Project)
	if err == nil && project.Archived {
		err = policy.ErrArchived
	}
	return f, err
}

// editFile sposta, rinomina o cambia le etichette, sempre con una versione nuova.
func (s *Server) editFile(w http.ResponseWriter, r *http.Request, p principal) error {
	f, err := s.editable(r, p)
	if err != nil {
		return err
	}
	var body struct {
		Folder, Name *string
		Labels       []string
	}
	if err = decode(w, r, true, &body); err != nil {
		return err
	}
	if body.Folder == nil && body.Name == nil && body.Labels == nil {
		return invalid("Indicare cartella, nome o etichette.")
	}
	change := store.File{ID: f.ID, Labels: body.Labels}
	if body.Folder != nil {
		change.Folder = "/" + *body.Folder
	}
	if body.Name != nil {
		if change.Name = *body.Name; strings.TrimSpace(change.Name) == "" {
			return store.ErrPath
		}
	}
	info, err := txn.Edit(r.Context(), s.Store, change)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, fileView{info, info.Size})
	return nil
}

func (s *Server) restoreFile(w http.ResponseWriter, r *http.Request, p principal) error {
	f, err := s.editable(r, p)
	if err != nil {
		return err
	}
	var body struct{ Version int64 }
	if err = decode(w, r, true, &body); err != nil {
		return err
	}
	if body.Version < 1 {
		return invalid("Versione non valida.")
	}
	if _, err = s.visibleFile(f.ID, body.Version, p); err != nil {
		return err
	}
	info, err := txn.RestoreFile(r.Context(), s.Store, f.ID, body.Version)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, fileView{info, info.Size})
	return nil
}

// inline elenca i soli tipi che il browser può mostrare: SVG e HTML possono
// contenere script e si scaricano soltanto.
var inline = []string{"text/plain", "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif"}

func fileVersion(r *http.Request) (int64, error) {
	raw := r.URL.Query().Get("version")
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 {
		return 0, invalid("Parametro version non valido.")
	}
	return n, nil
}

func (s *Server) content(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := pathID(r, "fl")
	if err != nil {
		return err
	}
	version, err := fileVersion(r)
	if err != nil {
		return err
	}
	f, err := s.visibleFile(id, version, p)
	if err != nil {
		return err
	}
	data, err := s.Store.ReadFile(id, f.Version)
	if err != nil {
		return err
	}
	media, _, err := mime.ParseMediaType(f.MediaType)
	if err != nil {
		media = "application/octet-stream"
	}
	disposition := "attachment"
	if slices.Contains(inline, media) {
		disposition = "inline"
	}
	if media == "text/plain" {
		media += "; charset=utf-8"
	}
	name := cleanName(f.Name)
	h := w.Header()
	h.Set("Content-Type", media)
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	return nil
}

type graphNode struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
}
type graphEdge struct {
	From        string `json:"from"`
	FromVersion int64  `json:"from_version"`
	To          string `json:"to"`
	ToVersion   int64  `json:"to_version"`
	Rel         string `json:"rel"`
}

func (s *Server) provenance(w http.ResponseWriter, r *http.Request, p principal) error {
	id, err := pathID(r, "fl")
	if err != nil {
		return err
	}
	version, err := fileVersion(r)
	if err != nil {
		return err
	}
	if _, err = s.visibleFile(id, version, p); err != nil {
		return err
	}
	g, err := s.Store.ProvenanceAt(id, version)
	if err != nil {
		return err
	}
	nodes, edges := []graphNode{}, []graphEdge{}
	seen := map[string]bool{}
	for _, n := range g.Nodes {
		if !p.sees(n.Project) {
			continue
		}
		seen[n.ID] = true
		label := n.Name
		if n.Kind == "exchange" {
			label = "Scambio con " + n.Model
		}
		nodes = append(nodes, graphNode{n.ID, n.Version, n.Kind, label})
	}
	for _, e := range g.Edges {
		if seen[e.From] && seen[e.To] {
			edges = append(edges, graphEdge{e.From, e.FromVersion, e.To, e.ToVersion, e.Kind})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "edges": edges})
	return nil
}

// upload accetta un file per richiesta, con i campi project, folder e private.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, p principal) error {
	// Il margine copre intestazioni e altri campi del modulo.
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+1<<20)
	parts, err := r.MultipartReader()
	if err != nil {
		return invalid("Serve un modulo multipart con il campo file.")
	}
	var data []byte
	f := store.File{Level: "project"}
	found := false
	for {
		part, err := parts.NextPart()
		if err == io.EOF {
			break
		}
		if errors.As(err, new(*http.MaxBytesError)) {
			return err
		}
		if err != nil {
			return invalid("Modulo multipart non valido.")
		}
		top := int64(1 << 10)
		if part.FormName() == "file" {
			top = maxUpload
		}
		raw, err := io.ReadAll(io.LimitReader(part, top+1))
		if errors.As(err, new(*http.MaxBytesError)) {
			return err
		}
		if err != nil {
			return invalid("Modulo multipart non valido.")
		}
		if int64(len(raw)) > top {
			return refuse(http.StatusRequestEntityTooLarge, "too_large", "Contenuto troppo grande: massimo 64 MiB per file.")
		}
		switch part.FormName() {
		case "project":
			f.Project = string(raw)
		case "folder":
			f.Folder = string(raw)
		case "private":
			if string(raw) == "true" {
				f.Labels = []string{"private"}
			} else if string(raw) != "false" {
				return invalid("Campo private non valido.")
			}
		case "file":
			if found {
				return invalid("Un solo file per richiesta.")
			}
			found, data = true, raw
			f.Name = cleanName(part.FileName())
			f.MediaType = mediaType(part.Header.Get("Content-Type"), f.Name, raw)
		default:
			return invalid("Campo del modulo sconosciuto.")
		}
	}
	if !found {
		return invalid("Serve un modulo multipart con il campo file.")
	}
	if f.Project, err = p.project(f.Project); err != nil {
		return err
	}
	project, err := s.Store.Project(f.Project)
	if err != nil {
		return err
	}
	if project.Archived {
		return policy.ErrArchived
	}
	info, err := txn.Save(r.Context(), s.Store, f, data)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, fileView{info, info.Size})
	return nil
}

// mediaType si fida del tipo dichiarato solo se è valido e non generico.
func mediaType(declared, name string, data []byte) string {
	for _, value := range []string{declared, mime.TypeByExtension(filepath.Ext(name))} {
		if media, _, err := mime.ParseMediaType(value); err == nil && media != "application/octet-stream" {
			return media
		}
	}
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
		return "text/plain"
	}
	return "application/octet-stream"
}

func (s *Server) promote(w http.ResponseWriter, r *http.Request, p principal) error {
	var body struct{ Kind, ID, Level string }
	if err := decode(w, r, true, &body); err != nil {
		return err
	}
	if body.Level != "longterm" {
		return invalid("Si può promuovere solo a lungo termine.")
	}
	var level string
	switch {
	case body.Kind == "exchange" && envelope.ValidID(body.ID, "ex"):
		x, err := s.exchangeFor(body.ID, p)
		if err != nil {
			return err
		}
		level = x.Level
	case body.Kind == "file" && envelope.ValidID(body.ID, "fl"):
		f, err := s.visibleFile(body.ID, 0, p)
		if err != nil {
			return err
		}
		level = f.Level
	default:
		return invalid("Tipo o ID non valido.")
	}
	if level == body.Level {
		return refuse(http.StatusConflict, "conflict", "Il dato è già a lungo termine.")
	}
	rev, err := s.Store.Promote(body.ID, body.Level)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": rev})
	return nil
}

func (s *Server) candidates(w http.ResponseWriter, _ *http.Request, p principal) error {
	list, err := curator.Candidates(s.Store, curator.Defaults(), time.Now())
	if err != nil {
		return err
	}
	out := []store.Candidate{}
	visible, err := s.Store.VisibleIDs(p.projects())
	if err != nil {
		return err
	}
	for _, c := range list {
		if !visible[c.ID] {
			continue
		}
		used := []string{}
		for _, id := range c.UsedBy {
			if visible[id] {
				used = append(used, id)
			}
		}
		c.UsedBy = used
		out = append(out, c)
	}
	return items(w, out)
}

func (s *Server) discard(w http.ResponseWriter, r *http.Request, p principal) error {
	var body struct{ IDs []string }
	if err := decode(w, r, true, &body); err != nil {
		return err
	}
	if len(body.IDs) == 0 {
		return invalid("L'elenco di scarto è vuoto.")
	}
	list, err := curator.Candidates(s.Store, curator.Defaults(), time.Now())
	if err != nil {
		return err
	}
	byID := map[string]store.Candidate{}
	for _, c := range list {
		byID[c.ID] = c
	}
	visible, err := s.Store.VisibleIDs(p.projects())
	if err != nil {
		return err
	}
	// Per un token limitato un dato nascosto e uno inesistente sono uguali.
	for _, id := range body.IDs {
		if p.limited() && !visible[id] {
			return errNotFound
		}
	}
	closed, err := curator.Closure(list, body.IDs)
	if errors.Is(err, curator.ErrNotCandidate) || errors.Is(err, curator.ErrNotDeletable) {
		return refuse(http.StatusConflict, "not_deletable", "Un elemento scelto non si può scartare: ricarica l'elenco.")
	}
	if err != nil {
		return err
	}
	var missing []string
	for _, id := range closed {
		if p.limited() && !visible[id] {
			return refuse(http.StatusForbidden, "forbidden", "L'elenco comprende dati di altri progetti.")
		}
		if !slices.Contains(body.IDs, id) {
			missing = append(missing, "“"+byID[id].Preview+"”")
		}
	}
	// Si scarta solo ciò che è stato mostrato: l'elenco completo torna indietro.
	if n := len(missing); n > 0 {
		names := strings.Join(missing[:min(n, 5)], ", ")
		if n > 5 {
			names += fmt.Sprintf(" e altri %d", n-5)
		}
		return &problem{status: http.StatusConflict, code: "incomplete_selection", ids: closed, message: "Vanno scartati insieme anche: " + names + ". Sceglili e riprova."}
	}
	rev, err := s.Store.Discard(closed)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": rev, "ids": closed})
	return nil
}

func (s *Server) transactions(w http.ResponseWriter, _ *http.Request, p principal) error {
	list, err := s.Store.TransactionsFor(p.projects(), 200)
	if err != nil {
		return err
	}
	titles, err := s.Store.TransactionTitles()
	if err != nil {
		return err
	}
	type view struct {
		store.Transaction
		Summary string `json:"summary,omitempty"`
	}
	out := []view{}
	for _, t := range list {
		out = append(out, view{t, titles[t.ID]})
	}
	return items(w, out)
}

func (s *Server) revisions(w http.ResponseWriter, _ *http.Request, p principal) error {
	list, err := s.Store.Revisions()
	if err != nil {
		return err
	}
	if list == nil {
		list = []store.Revision{}
	}
	if p.limited() {
		allowed, err := s.Store.ProjectRevisions(p.projects())
		if err != nil {
			return err
		}
		list = slices.DeleteFunc(list, func(r store.Revision) bool { return !allowed[r.Revision] })
	}
	return items(w, list)
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request, p principal) error {
	// Un ripristino tocca tutti i progetti.
	if p.limited() {
		return errScope
	}
	n, err := strconv.ParseInt(r.PathValue("n"), 10, 64)
	if err != nil || n < 0 {
		return errNotFound
	}
	rev, err := txn.Restore(s.Store, n)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": rev})
	return nil
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request, p principal) error {
	days, err := number(r, "days", 30, 366)
	if err != nil {
		return err
	}
	report, err := registry.Usage(s.Store, s.Catalog, p.projects(), days)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, report)
	return nil
}

func (s *Server) backupsReady(p principal) error {
	// Un backup contiene tutti i progetti.
	if p.limited() {
		return errScope
	}
	if s.Backups == nil {
		return refuse(http.StatusServiceUnavailable, "unavailable", "Backup non disponibile: manca restic.")
	}
	return nil
}
func (s *Server) backups(w http.ResponseWriter, r *http.Request, p principal) error {
	if p.limited() {
		return errScope
	}
	// Senza restic la pagina deve comunque aprirsi.
	if s.Backups == nil {
		return items(w, []backup.Item{})
	}
	list, err := s.Backups.List(r.Context())
	if err != nil {
		return backupProblem(err)
	}
	if list == nil {
		list = []backup.Item{}
	}
	return items(w, list)
}
func backupProblem(err error) error {
	return refuse(http.StatusInternalServerError, "backup_failed", "Backup: "+err.Error())
}

func (s *Server) createBackup(w http.ResponseWriter, _ *http.Request, p principal) error {
	if err := s.backupsReady(p); err != nil {
		return err
	}
	if !s.backup.TryLock() {
		return errBusy
	}
	defer s.backup.Unlock()
	// La chiusura della pagina non interrompe il backup; l'arresto del server sì.
	item, err := s.Backups.Create(s.ctx, s.Store)
	if err != nil {
		return backupProblem(err)
	}
	writeJSON(w, http.StatusCreated, item)
	return nil
}

var errBusy = refuse(http.StatusConflict, "busy", "Un backup o una prova di ripristino è già in corso.")

func (s *Server) verifyBackup(w http.ResponseWriter, r *http.Request, p principal) error {
	if err := s.backupsReady(p); err != nil {
		return err
	}
	if !s.backup.TryLock() {
		return errBusy
	}
	defer s.backup.Unlock()
	if err := s.Backups.Verify(s.ctx, r.PathValue("id")); err != nil {
		return backupProblem(err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": r.PathValue("id"), "verify_ok": true})
	return nil
}
