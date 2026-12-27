package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"harness/internal/semantic"
)

var (
	ErrCategory = errors.New("categoria inesistente o di un altro progetto")
	ErrMemory   = errors.New("dati della memoria non validi")
)

// Soglie usate se la configurazione non ne indica: dipendono dal modello.
const (
	categoryThreshold = 0.4
	similarThreshold  = 0.7
)

var memoryKinds = []string{"", "decision", "fact", "instruction", "result"}

// Tune prende le soglie dalla configurazione. Va chiamato insieme a UseModel.
func (s *Store) Tune(c semantic.Config) {
	s.categoryMin, s.similarMin = c.CategoryThreshold, c.SimilarThreshold
}

func threshold(value, fallback float64) float64 {
	if value == 0 {
		return fallback
	}
	return value
}

// Category vale per tutti se Project è vuoto. Count conta gli scambi correnti.
type Category struct {
	Name        string `json:"name"`
	Project     string `json:"project,omitempty"`
	Description string `json:"description"`
	Count       int    `json:"count"`
}

func (s *Store) Categories(projects []string) ([]Category, error) {
	rows, err := s.db.Query(hiddenNodes+`SELECT name,project,description,(SELECT count(*) FROM classification k
 JOIN states ON states.id=k.id AND until IS NULL WHERE k.category=c.id AND k.id NOT IN (SELECT id FROM hidden))
 FROM categories c WHERE project='' OR json_array_length(?1)=0 OR project IN (SELECT value FROM json_each(?1))
 ORDER BY name,project`, jsonList(projects))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Category{}
	for rows.Next() {
		var c Category
		if err = rows.Scan(&c.Name, &c.Project, &c.Description, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveCategory crea una categoria o ne cambia la descrizione.
func (s *Store) SaveCategory(c Category) (Category, error) {
	c.Name, c.Description, c.Count = strings.TrimSpace(c.Name), strings.TrimSpace(c.Description), 0
	if n := utf8.RuneCountInString(c.Name); n == 0 || n > 60 || strings.ContainsFunc(c.Name, unicode.IsControl) {
		return c, fmt.Errorf("%w: il nome della categoria è obbligatorio, massimo 60 caratteri", ErrMemory)
	}
	if utf8.RuneCountInString(c.Description) > 1000 || strings.ContainsRune(c.Description, 0) {
		return c, fmt.Errorf("%w: descrizione della categoria, massimo 1000 caratteri", ErrMemory)
	}
	if c.Project != "" {
		if _, err := s.Project(c.Project); err != nil {
			return c, err
		}
	}
	return c, s.write(func(tx *sql.Tx) error {
		// Ciò che dipendeva dalla descrizione precedente non vale più, anche senza modello.
		if _, err := tx.Exec(`UPDATE classification SET category=NULL,score=0,stamp='' WHERE chosen=0 AND category IN
 (SELECT id FROM categories WHERE name=? AND project=? AND description<>?)`, c.Name, c.Project, c.Description); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO categories(name,project,description) VALUES(?,?,?) ON CONFLICT(name,project) DO UPDATE SET
 vector=CASE WHEN description=excluded.description THEN vector END,name=excluded.name,description=excluded.description`, c.Name, c.Project, c.Description)
		return err
	})
}

// RemoveCategory lascia senza categoria gli scambi scelti a mano.
func (s *Store) RemoveCategory(name, project string) error {
	r, err := s.db.Exec("DELETE FROM categories WHERE name=? AND project=?", strings.TrimSpace(name), project)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrNotFound)
	}
	return nil
}

// Choice è la scelta dell'utente: un campo nil non cambia, Kind vuoto toglie il
// tipo, Auto restituisce la categoria al calcolo automatico.
type Choice struct {
	Category *string `json:"category"`
	Kind     *string `json:"kind"`
	Auto     bool    `json:"auto"`
}

func (s *Store) Classify(id string, c Choice) error {
	if c.Category == nil && c.Kind == nil && !c.Auto || c.Category != nil && c.Auto {
		return fmt.Errorf("%w: indicare una categoria, un tipo o il ritorno all'automatico", ErrMemory)
	}
	if c.Kind != nil && !slices.Contains(memoryKinds, *c.Kind) {
		return fmt.Errorf("%w: il tipo è decision, fact, instruction o result", ErrMemory)
	}
	return s.write(func(tx *sql.Tx) error {
		var project string
		if err := tx.QueryRow("SELECT project FROM nodes JOIN states USING(id,version) WHERE id=? AND version=0 AND until IS NULL", id).Scan(&project); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO classification(id) VALUES(?) ON CONFLICT DO NOTHING", id); err != nil {
			return err
		}
		if c.Kind != nil {
			if _, err := tx.Exec("UPDATE classification SET kind=? WHERE id=?", *c.Kind, id); err != nil {
				return err
			}
		}
		if c.Auto {
			_, err := tx.Exec("UPDATE classification SET category=NULL,chosen=0,score=0,stamp='' WHERE id=?", id)
			return err
		}
		if c.Category == nil {
			return nil
		}
		var category int64
		// A parità di nome vale quella del progetto.
		err := tx.QueryRow("SELECT id FROM categories WHERE name=? AND project IN ('',?) ORDER BY project DESC LIMIT 1", strings.TrimSpace(*c.Category), project).Scan(&category)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCategory
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE classification SET category=?,chosen=1,score=0,stamp='' WHERE id=?", category, id)
		return err
	})
}

// stamp riassume soglia e categorie: se cambia, l'automatico si ricalcola.
func (s *Store) stamp(q queryer) (string, error) {
	rows, err := q.Query("SELECT id,project,description,vector IS NOT NULL FROM categories ORDER BY id")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	h := sha256.New()
	fmt.Fprint(h, threshold(s.categoryMin, categoryThreshold))
	for rows.Next() {
		var id int64
		var project, description string
		var ready bool
		if err = rows.Scan(&id, &project, &description, &ready); err != nil {
			return "", err
		}
		fmt.Fprintf(h, "|%d %q %q %t", id, project, description, ready)
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:16]), rows.Err()
}

// pulse cambia quando c'è da ricalcolare: le categorie non creano revisioni.
func (s *Store) pulse() (string, error) {
	stamp, err := s.stamp(s.db)
	if err != nil {
		return "", err
	}
	var open int
	err = s.db.QueryRow("SELECT count(*) FROM classification WHERE chosen=0 AND stamp=''").Scan(&open)
	return fmt.Sprint(stamp, open), err
}

// describe calcola i vettori mancanti delle descrizioni, le sole chiamate al
// modello che servono alle categorie.
func (s *Store) describe(ctx context.Context) error {
	query := "SELECT id,project,description FROM categories WHERE vector IS NULL AND description<>''"
	if s.remote() {
		query += " AND (project='' OR project IN (SELECT id FROM projects WHERE cloud='allow'))"
	}
	rows, err := s.db.Query(query)
	if err != nil {
		return err
	}
	type item struct {
		id                   int64
		project, description string
	}
	var list []item
	for rows.Next() {
		var x item
		if err = rows.Scan(&x.id, &x.project, &x.description); err != nil {
			break
		}
		list = append(list, x)
	}
	err = errors.Join(err, rows.Err())
	rows.Close()
	if err != nil {
		return err
	}
	for _, x := range list {
		v, err := s.embed(ctx, x.project, x.description)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// Una descrizione rifiutata non deve fermare le altre categorie.
			if _, off := s.probe(ctx); off != nil {
				return off
			}
			continue
		}
		if _, err = s.db.Exec(`UPDATE categories SET vector=? WHERE id=? AND description=?
 AND EXISTS(SELECT 1 FROM semantic_index WHERE model=? AND dim=?)`, blobVector(v), x.id, x.description, s.model.ID(), len(v)); err != nil {
			return err
		}
	}
	return nil
}

// categorize assegna la categoria più vicina con i vettori già nell'indice, a
// blocchi per non trattenere l'archivio. Le scelte dell'utente restano fuori.
// CROSS JOIN fissa l'ordine: altrimenti ogni blocco rilegge tutti i vettori.
func (s *Store) categorize(ctx context.Context) error {
	if err := s.describe(ctx); err != nil {
		return err
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var n int64
		err := s.write(func(tx *sql.Tx) error {
			var model string
			if err := tx.QueryRow("SELECT model FROM semantic_index").Scan(&model); err != nil {
				return err
			}
			if model != s.model.ID() {
				return ErrIndexModel
			}
			stamp, err := s.stamp(tx)
			if err != nil {
				return err
			}
			r, err := tx.Exec(`WITH todo AS MATERIALIZED (SELECT e.id,n.project FROM exchanges e JOIN nodes n ON n.id=e.id AND n.version=0
 JOIN states s ON s.id=e.id AND s.until IS NULL WHERE EXISTS(SELECT 1 FROM semantic_chunks h WHERE h.id=e.id AND h.model=?1)
 AND NOT EXISTS(SELECT 1 FROM classification k WHERE k.id=e.id AND (k.chosen=1 OR k.stamp=?2)) LIMIT 500),
 scored AS (SELECT t.id,c.id AS category,1-min(vec_distance_cosine(h.vector,c.vector)) AS score
 FROM todo t CROSS JOIN semantic_chunks h ON h.id=t.id AND h.model=?1
 CROSS JOIN categories c ON length(c.vector)=4*h.dim AND c.project IN ('',t.project) GROUP BY t.id,c.id),
 best AS (SELECT id,category,max(score) AS score FROM scored GROUP BY id)
 INSERT INTO classification(id,category,score,stamp)
 SELECT t.id,b.category,coalesce(b.score,0),?2 FROM todo t LEFT JOIN best b ON b.id=t.id AND b.score>=?3 WHERE true
 ON CONFLICT(id) DO UPDATE SET category=excluded.category,score=excluded.score,stamp=excluded.stamp WHERE chosen=0`,
				model, stamp, threshold(s.categoryMin, categoryThreshold))
			if err != nil {
				return err
			}
			n, err = r.RowsAffected()
			return err
		})
		if err != nil || n == 0 {
			return err
		}
	}
}
