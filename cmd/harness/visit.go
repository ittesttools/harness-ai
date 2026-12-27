package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"harness/internal/ingest"
	"harness/internal/store"
	"harness/internal/txn"
)

// Limiti di una visita, una per giro di importazione.
var (
	maxVisited = 100_000 // voci di cartella
	maxEntered = 1000    // file nuovi o cambiati
)

// visitSource è la riga di ingest status riservata alle visite.
const visitSource = "cartelle"

// worked è un turno del giro, con la cartella di lavoro e il suo intervallo.
type worked struct {
	area
	dir, project, exchange string
	mine                   []string // cartelle ammesse dello stesso progetto
	start, end             time.Time
	saved                  bool // falso se è in corso o non importato: rientrerà in un altro giro
}

// visit raccoglie i turni di un giro e cerca i file scritti senza dirlo, per
// esempio con comandi di shell.
type visit struct {
	dry      bool
	entered  int
	turns    []worked
	heads    map[string]string // in prova, impronte dei file che sarebbero entrati
	observed map[string]bool   // indicati da un turno che non risulta averli scritti
	problems map[string]int
}

func fileKey(root, rel string) string { return root + "\x00" + rel }

func newVisit(dry bool) *visit {
	return &visit{dry: dry, heads: map[string]string{}, observed: map[string]bool{}, problems: map[string]int{}}
}

// add registra un turno. Uno non importato partecipa solo alla scelta.
func (v *visit) add(s *store.Store, in area, t ingest.Turn, project, exchange string, saved bool) error {
	dir, err := realDir(t.Dir)
	if err != nil {
		return err
	}
	w := worked{area: in, dir: dir, project: project, exchange: exchange, start: t.Started, end: t.Ended, saved: saved}
	if saved {
		if w.mine, err = in.projectRoots(s, project); err != nil {
			return err
		}
	}
	v.turns = append(v.turns, w)
	return nil
}

// head trova il file corrente e dice se il contenuto è nuovo.
func (v *visit) head(s *store.Store, project, root, rel, sha string) (store.File, bool, error) {
	if old, ok := v.heads[fileKey(root, rel)]; ok {
		return store.File{}, old != sha, nil
	}
	f, err := s.TouchedFile(project, root, rel)
	if errors.Is(err, sql.ErrNoRows) {
		return store.File{}, true, nil
	}
	return f, f.SHA256 != sha, err
}

// seen è un file modificato durante un turno. Senza turno l'autore è incerto.
type seen struct {
	root, rel string
	info      os.FileInfo
	turn      worked
	unknown   bool
}

func (f seen) path() string { return filepath.Join(f.root, filepath.FromSlash(f.rel)) }

// run visita le cartelle, poi legge soltanto i file scelti.
func (v *visit) run(ctx context.Context, s *store.Store) error {
	if !slices.ContainsFunc(v.turns, func(w worked) bool { return w.saved }) {
		return nil
	}
	found := v.walk(ctx)
	paths := make([]string, len(found))
	for i, f := range found {
		paths[i] = f.path()
	}
	refused := ignored(ctx, paths)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Se il limite taglia, restano i più recenti.
	slices.SortStableFunc(found, func(a, b seen) int { return b.info.ModTime().Compare(a.info.ModTime()) })
	var tx *txn.Tx
	defer func() {
		if tx != nil {
			tx.Rollback(errors.New("visita interrotta"))
		}
	}()
	var list []store.Touched
	entered := 0
	for i, f := range found {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := refused[f.path()]; err != nil {
			if err != errIgnored {
				v.problems[reason(err)]++
			}
			continue
		}
		data, _, err := load(f.path(), f.info)
		if err != nil {
			v.problems[reason(err)]++
			continue
		}
		sha := digest(data)
		file, fresh, err := v.head(s, f.turn.project, f.root, f.rel, sha)
		if err != nil {
			return err
		}
		if !fresh && (f.unknown || !v.observed[fileKey(f.root, f.rel)]) {
			continue
		}
		if fresh && entered == maxEntered {
			v.problems[fmt.Sprintf("limite di %d file, possibili altri", maxEntered)] = len(found) - i
			break
		}
		if v.dry {
			if fresh {
				v.heads[fileKey(f.root, f.rel)] = sha
				entered++
			}
			continue
		}
		if tx == nil {
			if tx, err = txn.Begin(s); err != nil {
				return err
			}
		}
		if fresh {
			if file, err = tx.Put(nextVersion(file, f.turn.project, f.root, f.rel, f.turn.mine, data), data); errors.Is(err, store.ErrPath) {
				v.problems["nome non ammesso"]++
				continue
			} else if err != nil {
				return err
			}
			entered++
		}
		link := store.Touched{ID: file.ID, Version: file.Version, Project: f.turn.project, Folder: f.root, Path: f.rel, Kind: "observed", New: fresh}
		if !f.unknown {
			link.Exchange = f.turn.exchange
		}
		list = append(list, link)
	}
	if len(list) > 0 {
		if err := tx.Observe(list); err != nil {
			return err
		}
		if _, err := tx.CommitContext(ctx); err != nil {
			return err
		}
	}
	v.entered += entered
	return nil
}

// place è una cartella da visitare, con la radice ammessa più vicina e i turni
// che la contengono: un gruppo per cartella di lavoro, dalla più lontana.
type place struct {
	path, root, rel string
	turns           [][]worked
}

// walk guarda solo nomi e orari, una volta sola per cartella, prima le più alte.
func (v *visit) walk(ctx context.Context) []seen {
	type group struct {
		dir     string
		turns   []worked
		visited bool
	}
	var groups []*group
	for _, w := range v.turns {
		i := slices.IndexFunc(groups, func(g *group) bool { return sameDir(g.dir, w.dir) })
		if i < 0 {
			i = len(groups)
			groups = append(groups, &group{dir: w.dir})
		}
		groups[i].turns = append(groups[i].turns, w)
	}
	// Una cartella viene sempre dopo quelle che la contengono.
	slices.SortStableFunc(groups, func(a, b *group) int { return cmp.Compare(len(a.dir), len(b.dir)) })
	same := func(a, b string) bool { return strings.EqualFold(a, b) && sameDir(a, b) }
	in := v.turns[0].area
	var out []seen
	left := maxVisited
	for _, g := range groups {
		if g.visited || !slices.ContainsFunc(g.turns, func(w worked) bool { return w.saved }) {
			continue
		}
		start := place{path: g.dir, root: g.turns[0].root}
		start.rel = relative(start.root, g.dir)
		if start.rel == ".." || inGit(start.rel) {
			continue
		}
		for _, other := range groups {
			if other != g && inside(other.dir, g.dir) {
				start.turns = append(start.turns, other.turns)
			}
		}
		queue := []place{start}
		for len(queue) > 0 && left > 0 && ctx.Err() == nil {
			at := queue[0]
			queue = queue[1:]
			if same(in.data, at.path) {
				continue
			}
			for _, root := range in.roots {
				if root != at.root && same(root, at.path) {
					at.root, at.rel = root, ""
				}
			}
			for _, other := range groups {
				if same(other.dir, at.path) {
					other.visited = true
					at.turns = append(slices.Clone(at.turns), other.turns)
				}
			}
			inner, _ := filepath.Rel(g.dir, at.path)
			dir, err := openIngest(filepath.Join(start.root, start.rel, inner), unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				if !missing(err) {
					v.problems["cartella illeggibile"]++
				}
				continue
			}
			for left > 0 {
				// A blocchi: una cartella enorme non si carica per intero.
				entries, err := dir.ReadDir(min(1000, left))
				left -= len(entries)
				for _, e := range entries {
					name := e.Name()
					if strings.HasPrefix(name, ".") {
						continue
					}
					if e.IsDir() {
						if name != "node_modules" && name != "vendor" {
							queue = append(queue, place{filepath.Join(at.path, name), at.root, filepath.Join(at.rel, name), at.turns})
						}
						continue
					}
					if !e.Type().IsRegular() {
						continue
					}
					info, err := e.Info()
					if err != nil {
						continue // sparito nel frattempo
					}
					f, ok := choose(at, info.ModTime())
					if !ok {
						continue
					}
					if info.Size() > maxTouched {
						v.problems[reason(errLarge)]++
						continue
					}
					f.root, f.rel, f.info = at.root, filepath.ToSlash(filepath.Join(at.rel, name)), info
					out = append(out, f)
				}
				if err != nil {
					if !errors.Is(err, io.EOF) {
						v.problems["cartella illeggibile"]++
					}
					break
				}
			}
			dir.Close()
		}
	}
	if left <= 0 {
		v.problems[fmt.Sprintf("limite di %d voci, visita incompleta", maxVisited)] = 1
	}
	return out
}

// choose assegna un orario al turno con la cartella di lavoro più vicina. Due
// turni nella stessa cartella non si distinguono. Se vince un turno non ancora
// importato il file aspetta il suo giro.
func choose(at place, changed time.Time) (seen, bool) {
	for _, group := range slices.Backward(at.turns) {
		var hits []worked
		for _, w := range group {
			if !changed.Before(w.start) && !changed.After(w.end) && (!w.saved || slices.Contains(w.mine, at.root)) {
				hits = append(hits, w)
			}
		}
		if len(hits) == 0 {
			continue
		}
		i := slices.IndexFunc(hits, func(w worked) bool { return w.saved })
		if i < 0 {
			return seen{}, false
		}
		return seen{turn: hits[i], unknown: len(hits) > 1}, true
	}
	return seen{}, false
}

// note riassume ciò che la visita non ha potuto fare, vuoto se è completa.
func (v *visit) note(now time.Time) string {
	if len(v.problems) == 0 {
		return ""
	}
	var parts []string
	for _, why := range slices.Sorted(maps.Keys(v.problems)) {
		parts = append(parts, fmt.Sprintf("%s: %d", why, v.problems[why]))
	}
	return "visita del " + now.Local().Format("02/01/2006 15:04") + " — " + strings.Join(parts, "; ")
}
