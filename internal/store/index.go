package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"time"

	"harness/internal/semantic"
	_ "modernc.org/sqlite/vec"
)

// ErrIndexModel ferma chi indicizza con un modello diverso da quello scelto per ultimo.
var ErrIndexModel = errors.New("l'indice è passato a un altro modello: riavviare chi usa quello precedente")

var (
	indexWait  = 5 * time.Minute  // per una chiamata, avvio del modello compreso
	indexAgain = 10 * time.Minute // fra due giri senza novità e prima di riprovare un rifiuto
)

// UseModel va chiamato prima di condividere lo store. Chi lo apre chiude il modello.
func (s *Store) UseModel(m semantic.Embedder) { s.model = m }

// remote vale se il modello manda i testi fuori da questo computer.
func (s *Store) remote() bool {
	r, ok := s.model.(interface{ Remote() bool })
	return ok && r.Remote()
}

type IndexStatus struct {
	Model     string `json:"model"`
	Dimension int    `json:"dimension"`
	Total     int    `json:"total"`
	Missing   int    `json:"missing"`
	Failed    int    `json:"failed"`   // mancanti perché il modello li ha rifiutati
	Excluded  int    `json:"excluded"` // mai inviati a un servizio remoto, fuori dal totale
}

// Scambi e file hanno la stessa forma: e.id, e.version, due testi e i loro ruoli.
type indexed struct{ texts, from, first, second string }

var indexSources = []indexed{{"prompt,response", indexSource, "prompt", "response"}, {"text,''", fileSource, "text", ""}}

const fileSource = ` FROM file_texts e JOIN states s ON s.id=e.id AND s.version=e.version
 JOIN file_fts ON file_fts.rowid=e.fts_rowid WHERE s.until IS NULL AND trim(text,char(9,10,13,32))<>'' `
const indexSource = ` FROM exchanges e JOIN states s ON s.id=e.id
 JOIN exchange_fts ON exchange_fts.rowid=e.fts_rowid WHERE s.until IS NULL
 AND (trim(prompt,char(9,10,13,32))<>'' OR trim(response,char(9,10,13,32))<>'') `
const missing = `NOT EXISTS(SELECT 1 FROM semantic_chunks c WHERE c.id=e.id AND c.version=e.version AND c.model=?)`

// sendable tiene solo ciò che può uscire: nessuna origine privata o in progetti
// che non ammettono sempre il cloud. L'indice non può chiedere un consenso.
const sendable = ` AND (e.id,e.version) NOT IN (WITH RECURSIVE kept(id,v) AS (
 SELECT n.id,n.version FROM nodes n LEFT JOIN projects p ON p.id=n.project WHERE coalesce(p.cloud,'')<>'allow'
 UNION SELECT v.id,v.version FROM file_versions v JOIN files f ON f.id=v.id WHERE f.private=1
 UNION SELECT src,sv FROM kept CROSS JOIN edges ON dst=id AND dv=v) SELECT id,v FROM kept)
 AND NOT EXISTS(SELECT 1 FROM edges g JOIN files f ON f.id=g.src WHERE g.dst=e.id AND g.dv=0 AND g.kind IN ('generated','observed') AND f.private=1) `

func (s *Store) indexable(x indexed) string {
	if s.remote() {
		return x.from + sendable
	}
	return x.from
}

func (s *Store) IndexStatus() (st IndexStatus, err error) {
	if s.model != nil {
		st.Model = s.model.ID()
	}
	if err = s.db.QueryRow("SELECT coalesce((SELECT dim FROM semantic_index WHERE model=?),0)", st.Model).Scan(&st.Dimension); err != nil {
		return
	}
	for _, x := range indexSources {
		var total, absent, failed, all int
		if err = s.db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE `+missing+`),
 count(*) FILTER(WHERE EXISTS(SELECT 1 FROM semantic_failures f WHERE f.id=e.id AND f.version=e.version) AND `+missing+`)`+s.indexable(x),
			st.Model, st.Model).Scan(&total, &absent, &failed); err != nil {
			return
		}
		if s.remote() {
			if err = s.db.QueryRow("SELECT count(*)" + x.from).Scan(&all); err != nil {
				return
			}
			st.Excluded += all - total
		}
		st.Total, st.Missing, st.Failed = st.Total+total, st.Missing+absent, st.Failed+failed
	}
	return
}

func blobVector(v []float32) []byte {
	b, _ := binary.Append(nil, binary.LittleEndian, v)
	return b
}

type passage struct {
	semantic.Chunk
	role   string
	part   int
	vector []byte
}

// indexModel restituisce modello e dimensione dell'indice, vuoti se non c'è ancora.
func (s *Store) indexModel() (model string, dim int, err error) {
	err = s.db.QueryRow("SELECT model,dim FROM semantic_index").Scan(&model, &dim)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

func (s *Store) vectors(ctx context.Context, texts []string) ([][]float32, error) {
	ctx, cancel := context.WithTimeout(ctx, indexWait)
	defer cancel()
	vectors, err := s.model.Embed(ctx, semantic.Document, texts)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(texts) {
		return nil, errors.New("numero di vettori errato")
	}
	for _, v := range vectors {
		if len(v) == 0 || len(v) != len(vectors[0]) {
			return nil, errors.New("dimensione dei vettori incoerente")
		}
	}
	return vectors, nil
}

// probe distingue il servizio spento da un testo rifiutato.
func (s *Store) probe(ctx context.Context) (int, error) {
	v, err := s.vectors(ctx, []string{"prova"})
	if err != nil {
		return 0, err
	}
	return len(v[0]), nil
}

// claim sceglie il modello dell'indice. I vettori precedenti si tolgono solo
// quando il modello nuovo risponde.
func (s *Store) claim(ctx context.Context, rebuild bool) error {
	id := s.model.ID()
	model, _, err := s.indexModel()
	if err != nil || model == id && !rebuild {
		return err
	}
	dim, err := s.probe(ctx)
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		for _, q := range []string{"DELETE FROM semantic_chunks", "DELETE FROM semantic_failures",
			"UPDATE categories SET vector=NULL", "UPDATE classification SET category=NULL,score=0,stamp='' WHERE chosen=0"} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT INTO semantic_index VALUES(1,?,?) ON CONFLICT(one) DO UPDATE SET model=excluded.model,dim=excluded.dim", id, dim)
		return err
	})
}

// Index completa l'indice di scambi e file, compresi quelli rifiutati in precedenza, e le categorie.
func (s *Store) Index(ctx context.Context, rebuild bool) error {
	if s.model == nil {
		return semantic.Disabled
	}
	if err := s.claim(ctx, rebuild); err != nil {
		return err
	}
	if err := s.fill(ctx, math.MaxInt64); err != nil {
		return err
	}
	return s.categorize(ctx)
}

// passages calcola i brani di uno scambio o di un file e i loro vettori, fuori transazione.
func (s *Store) passages(ctx context.Context, x indexed, first, second string) (parts []passage, dim int, err error) {
	for _, field := range []struct{ role, text string }{{x.first, first}, {x.second, second}} {
		for i, c := range semantic.Chunks(field.text) {
			parts = append(parts, passage{Chunk: c, role: field.role, part: i})
		}
	}
	for i := 0; i < len(parts); i += 32 {
		batch := parts[i:min(i+32, len(parts))]
		texts := make([]string, len(batch))
		for j, p := range batch {
			texts[j] = p.Text
		}
		vectors, err := s.vectors(ctx, texts)
		if err != nil {
			return nil, 0, err
		}
		if dim == 0 {
			dim = len(vectors[0])
		}
		if len(vectors[0]) != dim {
			return nil, 0, errors.New("dimensione dei vettori incoerente")
		}
		for j, v := range vectors {
			batch[j].vector = blobVector(v)
		}
	}
	return parts, dim, nil
}

// refused rimanda uno scambio o un file che il modello non accetta, con attesa crescente.
func (s *Store) refused(id string, version int64) error {
	base := int64(indexAgain / time.Second)
	_, err := s.db.Exec(`INSERT INTO semantic_failures SELECT id,version,1,?2+?3 FROM states WHERE id=?1 AND version=?4 AND until IS NULL
 ON CONFLICT(id,version) DO UPDATE SET tries=tries+1,retry_at=?2+min(86400,?3<<min(tries,10))`, id, time.Now().Unix(), base, version)
	return err
}

// fill completa prima gli scambi, poi i file.
func (s *Store) fill(ctx context.Context, due int64) error {
	for _, x := range indexSources {
		if err := s.fillFrom(ctx, x, due); err != nil {
			return err
		}
	}
	return nil
}

// fillFrom calcola fuori transazione. Uno scambio o un file compare solo a brani completi.
// Un rifiuto precedente si riprova se la sua attesa finisce entro due.
func (s *Store) fillFrom(ctx context.Context, x indexed, due int64) error {
	model := s.model.ID()
	next := `SELECT e.id,e.version,` + x.texts + s.indexable(x) + " AND e.id>? AND " + missing + `
 AND NOT EXISTS(SELECT 1 FROM semantic_failures f WHERE f.id=e.id AND f.version=e.version AND f.retry_at>?) ORDER BY e.id LIMIT 1`
	var last string
	var renewed bool
	for {
		var id, first, second string
		var version int64
		err := s.db.QueryRowContext(ctx, next, last, model, due).Scan(&id, &version, &first, &second)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		last = id
		parts, dim, err := s.passages(ctx, x, first, second)
		if err != nil || len(parts) == 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				// Se nemmeno un testo breve passa, il problema è il servizio.
				if _, off := s.probe(ctx); off != nil {
					return off
				}
			}
			if err = s.refused(id, version); err != nil {
				return err
			}
			continue
		}
		var changed bool
		err = s.write(func(tx *sql.Tx) error {
			var current string
			var size int
			if err := tx.QueryRow("SELECT model,dim FROM semantic_index").Scan(&current, &size); err != nil {
				return err
			}
			if current != model {
				return ErrIndexModel
			}
			if changed = size != dim; changed {
				return nil
			}
			// Ricontrolla lo stato dopo la chiamata al modello, anche in caso di purge.
			var active bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM states WHERE id=? AND version=? AND until IS NULL)", id, version).Scan(&active); err != nil || !active {
				return err
			}
			for _, q := range []string{"DELETE FROM semantic_chunks WHERE id=?", "DELETE FROM semantic_failures WHERE id=?"} {
				if _, err := tx.Exec(q, id); err != nil {
					return err
				}
			}
			for _, p := range parts {
				if _, err := tx.ExecContext(ctx, "INSERT INTO semantic_chunks VALUES(?,?,?,?,?,?,?,?,?)", id, version, model, dim, p.role, p.part, p.Start, p.End, p.vector); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if changed {
			// Stesso nome, altra dimensione: dietro il servizio c'è un altro modello.
			if renewed {
				return errors.New("il servizio dei vettori cambia dimensione da una chiamata all'altra")
			}
			renewed = true
			if err = s.claim(ctx, true); err != nil {
				return err
			}
			last = ""
		}
	}
}

// RunIndex osserva anche i commit delle CLI esterne. Sceglie il modello una sola
// volta: se poi un altro processo lo cambia, la sua configurazione è più recente.
// report, se c'è, riceve l'esito di ogni giro.
func (s *Store) RunIndex(ctx context.Context, report func(error)) {
	delay := time.Second
	var previous int64 = -1
	var beat string
	var claimed bool
	var done time.Time
	for ctx.Err() == nil {
		rev, err := s.Revision()
		var pulse string
		if err == nil {
			pulse, err = s.pulse()
		}
		if err == nil && (rev != previous || pulse != beat || time.Since(done) >= indexAgain) {
			if !claimed {
				err = s.claim(ctx, false)
				claimed = err == nil
			}
			if err == nil {
				err = s.fill(ctx, time.Now().Unix())
			}
			if err == nil {
				err = s.categorize(ctx)
			}
			if errors.Is(err, ErrIndexModel) {
				if report != nil {
					report(err)
				}
				return
			}
			done = time.Now()
		}
		if report != nil && ctx.Err() == nil {
			report(err)
		}
		if err != nil {
			delay = min(5*time.Minute, delay*2)
		} else {
			previous, beat = rev, pulse
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
