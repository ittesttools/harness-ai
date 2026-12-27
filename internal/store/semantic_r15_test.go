package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/semantic"
)

const (
	mioR15   = "pr_00000000-0000-7000-8000-000000000001"
	altroR15 = "pr_00000000-0000-7000-8000-000000000002"
)

type modelloR15 struct {
	mu      sync.Mutex
	nome    string
	dim     int
	spento  bool
	fermo   bool
	fuori   bool
	rifiuta string
	visti   []string
}

func (m *modelloR15) ID() string   { return m.nome }
func (m *modelloR15) Close() error { return nil }
func (m *modelloR15) Remote() bool { return m.fuori }
func (m *modelloR15) Embed(ctx context.Context, _ semantic.Kind, texts []string) ([][]float32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fermo {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if m.spento {
		return nil, semantic.Unavailable
	}
	m.visti = append(m.visti, texts...)
	var out [][]float32
	for _, text := range texts {
		if m.rifiuta != "" && strings.Contains(text, m.rifiuta) {
			return nil, errors.New("testo rifiutato")
		}
		v := make([]float32, max(2, m.dim))
		v[1] = 1
		if strings.Contains(text, "vettura") {
			v[0], v[1] = 1, 0
		}
		out = append(out, v)
	}
	return out, nil
}

func archivioR15(t *testing.T, m semantic.Embedder) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if m != nil {
		s.UseModel(m)
	}
	return s
}

// scambioR15 scrive le sole tabelle lette da ricerca e indice.
func scambioR15(t *testing.T, s *Store, project, prompt string) string {
	t.Helper()
	id := envelope.NewID("ex")
	at := time.Now().UTC()
	raw, err := json.Marshal(envelope.Envelope{
		SchemaVersion: envelope.Version,
		Identity:      envelope.Identity{ExchangeID: id, TransactionID: envelope.NewID("tx"), TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16)},
		Context:       envelope.Context{Interface: "cli", Actor: "utente", Project: project, MemoryLevel: "project"},
		Intent:        envelope.Intent{Purpose: "create", InputTypes: []string{"text"}, OutputType: "text"},
		Execution:     envelope.Execution{Engine: "mock", Provider: "mock", Model: "mock", Local: true, Params: map[string]any{}, Extensions: []any{}, RoutingReason: "prova"},
		Data: envelope.Data{Inputs: []envelope.FileRef{{FileID: envelope.NewID("fl"), Version: 1, MediaType: "text/plain", Role: "prompt"}},
			Outputs: []envelope.FileRef{{FileID: envelope.NewID("fl"), Version: 1, MediaType: "text/plain", Role: "response"}}},
		Outcome: envelope.Outcome{Status: "ok", StartedAt: at, EndedAt: at, Cost: envelope.Cost{Currency: "EUR", Basis: "local"}, ContentCredentials: []any{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.change("test", nil, func(tx *sql.Tx, rev int64) error {
		if err := node(tx, id, 0, project, "project", rev); err != nil {
			return err
		}
		r, err := tx.Exec("INSERT INTO exchange_fts VALUES(?,?,'')", id, prompt)
		if err != nil {
			return err
		}
		row, err := r.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO exchanges(id,engine,envelope,fts_rowid) VALUES(?,'mock',?,?)", id, string(raw), row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func idsR15(r SearchResult) (ids []string) {
	for _, x := range r.Items {
		ids = append(ids, x.Envelope.Identity.ExchangeID)
	}
	return
}

func statoR15(t *testing.T, s *Store, want IndexStatus) {
	t.Helper()
	st, err := s.IndexStatus()
	st.Model, st.Dimension = "", 0
	if err != nil || st != want {
		t.Fatal(st, err)
	}
}

// Una domanda intera non compare mai come frase nel testo salvato.
func TestR15ParoleInAuto(t *testing.T) {
	m := &modelloR15{nome: "finto"}
	s := archivioR15(t, m)
	scambioR15(t, s, mioR15, "il pane si cuoce in un forno come quello di casa")
	good := scambioR15(t, s, mioR15, "la configurazione del router è nel file principale")
	scambioR15(t, s, mioR15, "un elenco di vele e di barche")
	// Senza vettori conta solo la parte a parole.
	q := "Come si cambia la configurazione di un router?"
	r, err := s.SearchContext(t.Context(), Filter{Query: q})
	if err != nil || r.Mode != "auto" || !slices.Equal(idsR15(r), []string{good}) {
		t.Fatal(r.Mode, idsR15(r), err)
	}
	if r, err = s.SearchContext(t.Context(), Filter{Query: q, Mode: "words"}); err != nil || len(r.Items) != 0 {
		t.Fatal(idsR15(r), err)
	}
	if got := Terms("Che cosa è il perche\u0301 di Router e ROUTER?"); !slices.Equal(got, []string{"perche\u0301", "router"}) {
		t.Fatal(got)
	}
	if got := Terms("che cos'è"); len(got) == 0 {
		t.Fatal("domanda senza parole")
	}
}

func TestR15ScambioRifiutato(t *testing.T) {
	m := &modelloR15{nome: "finto", rifiuta: "veleno"}
	s := archivioR15(t, m)
	scambioR15(t, s, mioR15, "uno")
	scambioR15(t, s, mioR15, "veleno")
	scambioR15(t, s, mioR15, "tre")
	if err := s.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	statoR15(t, s, IndexStatus{Total: 3, Missing: 1, Failed: 1})
	// In sottofondo si aspetta; poi si riprova e l'attesa cresce.
	at := func() (tries, retry int64) {
		if err := s.db.QueryRow("SELECT tries,retry_at FROM semantic_failures").Scan(&tries, &retry); err != nil {
			t.Fatal(err)
		}
		return
	}
	_, first := at()
	m.visti = nil
	if err := s.fill(t.Context(), time.Now().Unix()); err != nil || len(m.visti) != 0 {
		t.Fatal(m.visti, err)
	}
	if err := s.fill(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if tries, retry := at(); tries != 2 || retry <= first {
		t.Fatal(tries, retry, first)
	}
	// Il servizio spento non è colpa dello scambio.
	scambioR15(t, s, mioR15, "quattro")
	m.spento = true
	if err := s.Index(t.Context(), false); !errors.Is(err, semantic.Unavailable) {
		t.Fatal(err)
	}
	statoR15(t, s, IndexStatus{Total: 4, Missing: 2, Failed: 1})
	m.spento, m.rifiuta = false, ""
	if err := s.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	statoR15(t, s, IndexStatus{Total: 4})
}

func TestR15DueModelli(t *testing.T) {
	old, recent := &modelloR15{nome: "vecchio"}, &modelloR15{nome: "nuovo"}
	server := archivioR15(t, old)
	cli, err := Open(server.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	cli.UseModel(recent)
	scambioR15(t, server, mioR15, "vettura")
	stopped := make(chan struct{})
	go func() { defer close(stopped); server.RunIndex(t.Context(), nil) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if st, err := server.IndexStatus(); err != nil || time.Now().After(deadline) {
			t.Fatal(st, err)
		} else if st.Missing == 0 {
			break
		}
	}
	if err = cli.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	// Uno scambio nuovo sveglia il server, che deve cedere e non rifare l'indice.
	scambioR15(t, server, mioR15, "treno")
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("il server indicizza ancora con il modello vecchio")
	}
	statoR15(t, cli, IndexStatus{Total: 2, Missing: 1})
	r, err := server.SearchContext(t.Context(), Filter{Query: "treno"})
	if err != nil || !r.Fallback || len(r.Items) != 1 {
		t.Fatal(r, err)
	}
	// Ricostruire a servizio spento non cancella ciò che c'è.
	recent.spento = true
	if err = cli.Index(t.Context(), true); !errors.Is(err, semantic.Unavailable) {
		t.Fatal(err)
	}
	statoR15(t, cli, IndexStatus{Total: 2, Missing: 1})
	// Stesso nome, altra dimensione: si riparte da capo una volta sola.
	recent.spento, recent.dim = false, 3
	if err = cli.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if st, err := cli.IndexStatus(); err != nil || st.Dimension != 3 || st.Missing != 0 {
		t.Fatal(st, err)
	}
}

func TestR15ServizioRemoto(t *testing.T) {
	m := &modelloR15{nome: "remoto", fuori: true}
	s := archivioR15(t, m)
	ids := map[string]string{}
	for _, cloud := range []string{"allow", "ask", "deny"} {
		p, err := s.SaveProject(Project{Name: cloud, Cloud: cloud})
		if err != nil {
			t.Fatal(err)
		}
		ids[cloud] = p.ID
		scambioR15(t, s, p.ID, "testo "+cloud)
	}
	secret := scambioR15(t, s, ids["allow"], "testo privato")
	if _, err := s.change("test", nil, func(tx *sql.Tx, rev int64) error {
		if _, err := tx.Exec("INSERT INTO files(id,project,private) VALUES('fl',?,1)", ids["allow"]); err != nil {
			return err
		}
		if err := node(tx, "fl", 1, ids["allow"], "project", rev); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO file_versions VALUES('fl',1,'n','text/plain','[]',?,1)", strings.Repeat("0", 64)); err != nil {
			return err
		}
		return edge(tx, secret, 0, "fl", 1, "used")
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if want := []string{"prova", "testo allow"}; !slices.Equal(m.visti, want) {
		t.Fatal(m.visti)
	}
	statoR15(t, s, IndexStatus{Total: 1, Excluded: 3})
	// Anche la domanda è un dato del progetto.
	m.visti = nil
	r, err := s.SearchContext(t.Context(), Filter{Query: "testo", Project: ids["deny"]})
	if err != nil || !r.Fallback || len(r.Items) != 1 || len(m.visti) != 0 {
		t.Fatal(r, m.visti, err)
	}
	if _, err = s.Recall(t.Context(), Filter{Query: "testo", Project: ids["ask"]}, []string{"testo"}, 99); err != nil || len(m.visti) != 0 {
		t.Fatal(m.visti, err)
	}
}

func TestR15ServizioFermo(t *testing.T) {
	defer func(q, i time.Duration) { queryWait, indexWait = q, i }(queryWait, indexWait)
	queryWait, indexWait = 20*time.Millisecond, 20*time.Millisecond
	m := &modelloR15{nome: "finto"}
	s := archivioR15(t, m)
	scambioR15(t, s, mioR15, "vettura")
	m.fermo = true
	start := time.Now()
	r, err := s.SearchContext(t.Context(), Filter{Query: "vettura"})
	if err != nil || !r.Fallback || len(r.Items) != 1 {
		t.Fatal(r, err)
	}
	if _, err = s.SearchContext(t.Context(), Filter{Query: "vettura", Mode: "meaning"}); !errors.Is(err, semantic.Unavailable) {
		t.Fatal(err)
	}
	if err = s.Index(t.Context(), false); err == nil {
		t.Fatal("servizio fermo ignorato")
	}
	if spent := time.Since(start); spent > 5*time.Second {
		t.Fatal("attesa senza limite", spent)
	}
	statoR15(t, s, IndexStatus{Total: 1, Missing: 1})
}

// L'ordine non deve dire quali parole sono frequenti in un progetto nascosto.
func TestR15ClassificaCieca(t *testing.T) {
	order := func(hidden string) []string {
		s := archivioR15(t, &modelloR15{nome: "finto"})
		a := scambioR15(t, s, mioR15, "alfa")
		scambioR15(t, s, mioR15, "beta")
		for range 30 {
			scambioR15(t, s, altroR15, hidden)
		}
		r, err := s.SearchContext(t.Context(), Filter{Query: "alfa beta", Projects: []string{mioR15}})
		if err != nil || len(r.Items) != 2 {
			t.Fatal(r, err)
		}
		return []string{fmt.Sprint(idsR15(r)[0] == a)}
	}
	if x, y := order("alfa"), order("beta"); !slices.Equal(x, y) {
		t.Fatal("l'ordine dipende dai dati nascosti", x, y)
	}
}

// Il cursore ricevuto con il servizio spento deve valere per la pagina dopo.
func TestR15CursoreDopoRipiego(t *testing.T) {
	m := &modelloR15{nome: "finto", spento: true}
	s := archivioR15(t, m)
	for range 60 {
		scambioR15(t, s, mioR15, "vettura")
	}
	r, err := s.SearchContext(t.Context(), Filter{Query: "vettura", Limit: 51})
	if err != nil || !r.Fallback || len(r.Items) != 51 {
		t.Fatal(len(r.Items), err)
	}
	for _, off := range []bool{true, false} {
		m.spento = off
		next, err := s.SearchContext(t.Context(), Filter{Query: "vettura", Limit: 51, Cursor: idsR15(r)[49]})
		if err != nil || next.Mode != "words" || len(next.Items) != 10 {
			t.Fatal(next.Mode, len(next.Items), err)
		}
	}
}
