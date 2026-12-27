package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"harness/internal/envelope"
	"harness/internal/semantic"
)

var (
	ErrDecided error = &Fault{"decided", "proposta già decisa"}
	ErrSource  error = &Fault{"source", "una fonte della proposta è stata scartata"}
)

// DuplicateError indica dove si trova già lo stesso testo.
type DuplicateError struct{ ID string }

func (e *DuplicateError) Error() string    { return "testo già presente: " + e.ID }
func (e *DuplicateError) Recorded() string { return "duplicate — testo già presente" }

const (
	maxProposal  = 8000 // caratteri
	maxSources   = 20
	maxNeighbors = 5
	similarWords = 0.6 // parole in comune su parole totali
	blanks       = "\t\n\v\f\r "
)

type Source struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

// Neighbor è un ricordo corrente molto simile. Words e Meaning vanno da 0 a 1.
type Neighbor struct {
	ID       string  `json:"id"`
	Words    float64 `json:"words"`
	Meaning  float64 `json:"meaning"`
	Prompt   string  `json:"excerpt_prompt,omitempty"`
	Response string  `json:"excerpt_response,omitempty"`
}

func (n Neighbor) score() float64 { return max(n.Words, n.Meaning) }

// Proposal è un ricordo proposto, fuori da A finché non è approvato.
type Proposal struct {
	ID        string     `json:"id"`
	Project   string     `json:"project"`
	Text      string     `json:"text"`
	Kind      string     `json:"kind,omitempty"`
	Level     string     `json:"level"`
	Actor     string     `json:"actor"`
	Interface string     `json:"interface"`
	CreatedAt string     `json:"created_at"`
	Status    string     `json:"status"`
	Compared  bool       `json:"meaning_checked"` // falso: confrontata solo per parole
	Sources   []Source   `json:"sources"`
	Neighbors []Neighbor `json:"neighbors"`
}

// proposalVisible usa hidden: chi non vede una fonte non vede la proposta.
const proposalVisible = ` (json_array_length(?1)=0 OR p.project IN (SELECT value FROM json_each(?1)))
 AND NOT EXISTS(SELECT 1 FROM proposal_sources x JOIN hidden ON hidden.id=x.id AND hidden.v=x.version WHERE x.proposal=p.id) `

// Proposals elenca quelle in attesa, dalla più vecchia.
func (s *Store) Proposals(projects []string) ([]Proposal, error) {
	return s.proposals(projects, "AND status='pending'", "")
}

// Proposal restituisce anche una proposta già decisa.
func (s *Store) Proposal(id string, projects []string) (Proposal, error) {
	list, err := s.proposals(projects, "AND p.id=?2", id)
	if err == nil && len(list) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Proposal{}, err
	}
	return list[0], nil
}

func (s *Store) proposals(projects []string, cond, id string) ([]Proposal, error) {
	args := []any{jsonList(projects)}
	if id != "" {
		args = append(args, id)
	}
	rows, err := s.db.Query(hiddenNodes+`SELECT p.id,p.project,text,kind,level,actor,interface,created_at,status,compared,
 (SELECT json_group_array(json_object('id',x.id,'version',x.version)) FROM proposal_sources x WHERE x.proposal=p.id),
 (SELECT json_group_array(json_object('id',v.id,'words',words,'meaning',meaning,'excerpt_prompt',substr(prompt,1,240),'excerpt_response',substr(response,1,240)))
 FROM proposal_neighbors v JOIN states s ON s.id=v.id AND s.until IS NULL JOIN exchanges e ON e.id=v.id
 JOIN exchange_fts ON exchange_fts.rowid=e.fts_rowid WHERE v.proposal=p.id AND v.id NOT IN (SELECT id FROM hidden))
 FROM proposals p WHERE `+proposalVisible+cond+" ORDER BY p.id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Proposal{}
	for rows.Next() {
		var p Proposal
		var sources, neighbors []byte
		if err = rows.Scan(&p.ID, &p.Project, &p.Text, &p.Kind, &p.Level, &p.Actor, &p.Interface, &p.CreatedAt, &p.Status, &p.Compared, &sources, &neighbors); err != nil {
			return nil, err
		}
		if err = errors.Join(json.Unmarshal(sources, &p.Sources), json.Unmarshal(neighbors, &p.Neighbors)); err != nil {
			return nil, err
		}
		sortNeighbors(p.Neighbors)
		p.Neighbors = p.Neighbors[:min(len(p.Neighbors), maxNeighbors)]
		out = append(out, p)
	}
	return out, rows.Err()
}

func sortNeighbors(list []Neighbor) {
	slices.SortFunc(list, func(a, b Neighbor) int {
		if a.score() != b.score() {
			if a.score() > b.score() {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
}

// Propose controlla e conserva una proposta. Chi chiama ha già verificato che le
// fonti siano visibili a chi propone; projects limita ciò che gli si può dire.
func (s *Store) Propose(ctx context.Context, p Proposal, projects []string) (Proposal, error) {
	p.Text = strings.Trim(p.Text, blanks)
	if p.Level == "" {
		p.Level = "project"
	}
	switch {
	case p.Text == "" || utf8.RuneCountInString(p.Text) > maxProposal || !utf8.ValidString(p.Text) || strings.ContainsRune(p.Text, 0):
		return p, fmt.Errorf("%w: il testo è obbligatorio, massimo %d caratteri", ErrMemory, maxProposal)
	case !slices.Contains(memoryKinds, p.Kind):
		return p, fmt.Errorf("%w: il tipo è decision, fact, instruction o result", ErrMemory)
	case !persistent(p.Level):
		return p, fmt.Errorf("%w: il livello è project o longterm", ErrMemory)
	case len(p.Sources) == 0 || len(p.Sources) > maxSources:
		return p, fmt.Errorf("%w: servono da 1 a %d fonti", ErrMemory, maxSources)
	}
	p.ID, p.CreatedAt, p.Status = envelope.NewID("mp"), now(), "pending"
	// Prima del modello: un doppione evidente non merita una chiamata.
	if err := s.write(func(tx *sql.Tx) error { return duplicate(tx, p, projects) }); err != nil {
		return p, err
	}
	found := map[string]Neighbor{}
	if err := s.nearWords(ctx, p, found); err != nil {
		return p, err
	}
	var err error
	if p.Compared, err = s.nearMeaning(ctx, p, found); err != nil {
		return p, err
	}
	err = s.write(func(tx *sql.Tx) error {
		if err := duplicate(tx, p, projects); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO proposals(id,project,text,kind,level,actor,interface,created_at,compared) VALUES(?,?,?,?,?,?,?,?,?)",
			p.ID, p.Project, p.Text, p.Kind, p.Level, p.Actor, p.Interface, p.CreatedAt, p.Compared); err != nil {
			return err
		}
		for _, x := range p.Sources {
			if _, err := tx.Exec("INSERT INTO proposal_sources VALUES(?,?,?) ON CONFLICT DO NOTHING", p.ID, x.ID, x.Version); err != nil {
				return err
			}
		}
		// Il limite si applica dopo la visibilità di chi leggerà la proposta.
		for _, n := range found {
			// Nel frattempo può essere stato eliminato.
			if _, err := tx.Exec("INSERT INTO proposal_neighbors SELECT ?,id,?,? FROM exchanges WHERE id=?", p.ID, n.Words, n.Meaning, n.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return p, err
	}
	// Riletta con gli occhi di chi propone: i vicini nascosti li vede solo chi può.
	return s.Proposal(p.ID, projects)
}

// duplicate cerca lo stesso testo fra i ricordi che valgono per il progetto e fra
// le altre proposte in attesa, solo in ciò che projects può vedere.
func duplicate(tx *sql.Tx, p Proposal, projects []string) error {
	var id string
	err := tx.QueryRow(hiddenNodes+`SELECT e.id FROM exchanges e JOIN nodes n ON n.id=e.id AND n.version=0
 JOIN states s ON s.id=e.id AND s.until IS NULL JOIN exchange_fts ON exchange_fts.rowid=e.fts_rowid
 WHERE (n.project=?2 OR s.level='longterm') AND e.id NOT IN (SELECT id FROM hidden) AND ?3 IN (trim(prompt,?4),trim(response,?4))
 UNION ALL SELECT p.id FROM proposals p WHERE status='pending' AND p.project=?2 AND text=?3 AND p.id<>?5 AND `+proposalVisible+" LIMIT 1",
		jsonList(projects), p.Project, p.Text, blanks, p.ID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &DuplicateError{id}
}

// near limita i confronti ai ricordi correnti che valgono per il progetto. Le
// fonti sono escluse: una proposta somiglia sempre a ciò da cui nasce.
const near = ` (n.project=? OR s.level='longterm') AND n.id NOT IN (SELECT json_extract(value,'$.id') FROM json_each(?)) `

func (p Proposal) near() []any {
	raw, _ := json.Marshal(p.Sources)
	return []any{p.Project, string(raw)}
}

func words(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range word.FindAllString(text, -1) {
		out[strings.ToLower(w)] = true
	}
	return out
}

func overlap(a, b map[string]bool) float64 {
	var both int
	for w := range a {
		if b[w] {
			both++
		}
	}
	if both == 0 {
		return 0
	}
	return float64(both) / float64(len(a)+len(b)-both)
}

func (s *Store) nearWords(ctx context.Context, p Proposal, found map[string]Neighbor) error {
	terms := Terms(p.Text)
	if len(terms) == 0 {
		return nil
	}
	for i, t := range terms {
		terms[i] = quoteTerm(t)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id,prompt,response FROM exchange_fts JOIN exchanges e ON e.fts_rowid=exchange_fts.rowid
 JOIN nodes n ON n.id=e.id AND n.version=0 JOIN states s ON s.id=e.id AND s.until IS NULL
 WHERE exchange_fts MATCH ? AND`+near, append([]any{strings.Join(terms, " OR ")}, p.near()...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	mine := words(p.Text)
	for rows.Next() {
		var id, prompt, response string
		if err = rows.Scan(&id, &prompt, &response); err != nil {
			return err
		}
		if score := max(overlap(mine, words(prompt)), overlap(mine, words(response))); score >= similarWords {
			found[id] = Neighbor{ID: id, Words: score}
		}
	}
	return rows.Err()
}

// nearMeaning dice se il confronto è avvenuto: senza modello restano le parole.
func (s *Store) nearMeaning(ctx context.Context, p Proposal, found map[string]Neighbor) (bool, error) {
	if s.model == nil {
		return false, nil
	}
	if ok, err := s.mayLeave(p); !ok || err != nil {
		return false, err
	}
	model, _, err := s.indexModel()
	if err != nil || model != s.model.ID() {
		return false, err
	}
	var texts []string
	for _, c := range semantic.Chunks(p.Text) {
		texts = append(texts, c.Text)
	}
	wait, cancel := context.WithTimeout(ctx, queryWait)
	defer cancel()
	vectors, err := s.vectors(wait, texts)
	if err != nil {
		return false, ctx.Err()
	}
	for _, v := range vectors {
		if err = s.nearVector(ctx, p, model, v, found); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (s *Store) nearVector(ctx context.Context, p Proposal, model string, v []float32, found map[string]Neighbor) error {
	args := append([]any{blobVector(v), model, len(v)}, p.near()...)
	rows, err := s.db.QueryContext(ctx, `SELECT c.id,1-min(vec_distance_cosine(c.vector,?)) AS score FROM semantic_chunks c
 JOIN nodes n ON n.id=c.id AND n.version=c.version JOIN states s ON s.id=c.id AND s.until IS NULL
 WHERE c.version=0 AND c.model=? AND c.dim=? AND`+near+"GROUP BY c.id HAVING score>=?",
		append(args, threshold(s.similarMin, similarThreshold))...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var score float64
		if err = rows.Scan(&id, &score); err != nil {
			return err
		}
		n := found[id]
		n.ID, n.Meaning = id, max(n.Meaning, score)
		found[id] = n
	}
	return rows.Err()
}

// mayLeave applica al testo proposto la regola dell'indice: verso un servizio
// remoto va solo ciò che non è privato e viene da progetti con cloud "allow".
func (s *Store) mayLeave(p Proposal) (bool, error) {
	if !s.remote() {
		return true, nil
	}
	projects := []string{p.Project}
	for _, x := range p.Sources {
		list, private, err := s.origins(x.ID, x.Version)
		if private || err != nil {
			return false, err
		}
		projects = append(projects, list...)
	}
	var ok bool
	err := s.db.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM json_each(?) LEFT JOIN projects p ON p.id=value WHERE coalesce(p.cloud,'')<>'allow')", jsonList(projects)).Scan(&ok)
	return ok, err
}

func (s *Store) RejectProposal(id, by string) error {
	return s.write(func(tx *sql.Tx) error { return decide(tx, id, "rejected", by, "") })
}

func decide(tx *sql.Tx, id, status, by, exchange string) error {
	r, err := tx.Exec(`UPDATE proposals SET status=?2,decided_at=?3,decided_by=?4,exchange_id=?5,
 text=CASE WHEN ?2='accepted' THEN '' ELSE text END WHERE id=?1 AND status='pending'`, id, status, now(), by, exchange)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return errors.Join(err, ErrDecided)
	}
	return nil
}

// Approval lega al commit la proposta da cui nasce lo scambio.
type Approval struct {
	Proposal Proposal
	Replaces string // ricordo corrente da sostituire
	By       string
	Projects []string // ciò che vede chi approva, vuoto = tutto
}

func (a Approval) claim(tx *sql.Tx, es []envelope.Envelope) error {
	p := a.Proposal
	if len(es) != 1 || es[0].Identity.ParentExchangeID != a.Replaces || es[0].Context.Project != p.Project || !persistent(es[0].Context.MemoryLevel) {
		return errors.New("approvazione non valida")
	}
	if err := decide(tx, p.ID, "accepted", a.By, es[0].Identity.ExchangeID); err != nil {
		return err
	}
	if err := duplicate(tx, p, a.Projects); err != nil {
		return err
	}
	// Una fonte può essere stata sostituita da un turno più lungo, non scartata.
	var alive int
	err := tx.QueryRow(`SELECT count(*) FROM proposal_sources x JOIN states s ON s.id=x.id AND s.since=(SELECT max(since) FROM states WHERE id=x.id)
 LEFT JOIN revisions r ON r.revision=s.until WHERE x.proposal=? AND (s.until IS NULL OR r.kind IN ('commit','observed'))`, p.ID).Scan(&alive)
	if err == nil && alive != len(p.Sources) {
		err = ErrSource
	}
	return err
}

func (a Approval) publish(tx *sql.Tx, rev int64, e envelope.Envelope) error {
	id := e.Identity.ExchangeID
	for _, x := range a.Proposal.Sources {
		kind := "derived_from"
		if x.Version > 0 {
			kind = "used"
		}
		if err := edge(tx, id, 0, x.ID, x.Version, kind); err != nil {
			return err
		}
	}
	// Dopo gli archi: un file usato come fonte resta aperto.
	if a.Replaces != "" {
		if err := replace(tx, rev, a.Replaces, e); err != nil {
			return err
		}
	}
	if a.Proposal.Kind == "" {
		return nil
	}
	_, err := tx.Exec("INSERT INTO classification(id,kind) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET kind=excluded.kind", id, a.Proposal.Kind)
	return err
}
