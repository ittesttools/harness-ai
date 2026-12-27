package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/semantic"
)

func etichette(t *testing.T, s *Store, id string) (string, bool, string) {
	t.Helper()
	x, err := s.Exchange(id)
	if err != nil {
		t.Fatal(err)
	}
	return x.Category, x.CategoryChosen, x.Kind
}

func categoria(t *testing.T, s *Store, id, want string, chosen bool) {
	t.Helper()
	if name, by, _ := etichette(t, s, id); name != want || by != chosen {
		t.Fatalf("categoria %q, scelta %v; attese %q, %v", name, by, want, chosen)
	}
}

func riesci(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testo(v string) *string { return &v }

func progettiN3b(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.db.Exec("INSERT INTO projects(id,name,cloud) VALUES(?,'uno','allow'),(?,'due','ask') ON CONFLICT DO UPDATE SET cloud=excluded.cloud", mioR15, altroR15)
	riesci(t, err)
}

func TestR16LimiteDopoLaVisibilita(t *testing.T) {
	for _, withModel := range []bool{false, true} {
		t.Run(fmt.Sprint(withModel), func(t *testing.T) {
			s := archivioR15(t, nil)
			if withModel {
				s.UseModel(&modelloR15{nome: "finto"})
			}
			progettiN3b(t, s)
			source := scambioR15(t, s, mioR15, "appunti")
			visible := scambioR15(t, s, mioR15, "rinnovare la vettura del deposito comunale")
			for i := range 51 {
				id := scambioR15(t, s, altroR15, fmt.Sprintf("rinnovare la vettura del deposito comunale domani %d", i))
				_, err := s.Promote(id, "longterm")
				riesci(t, err)
			}
			if withModel {
				riesci(t, s.Index(t.Context(), false))
			}
			p, err := s.Propose(t.Context(), proposta("rinnovare la vettura del deposito comunale domani", source), []string{mioR15})
			riesci(t, err)
			if p.Compared != withModel || len(p.Neighbors) != 1 || p.Neighbors[0].ID != visible {
				t.Fatal(p.Neighbors)
			}
			p, err = s.Proposal(p.ID, nil)
			riesci(t, err)
			if len(p.Neighbors) != maxNeighbors {
				t.Fatal(p.Neighbors)
			}
		})
	}
}

func TestN3bCategorie(t *testing.T) {
	m := &modelloR15{nome: "uno"}
	s := archivioR15(t, m)
	progettiN3b(t, s)
	auto := scambioR15(t, s, mioR15, "la vettura nuova")
	altro := scambioR15(t, s, altroR15, "una vettura altrui")
	mano := scambioR15(t, s, mioR15, "vettura scelta a mano")
	resto := scambioR15(t, s, mioR15, "il pane")
	for _, c := range []Category{{Name: "Mezzi", Project: mioR15, Description: "ogni vettura"}, {Name: "A mano"}} {
		_, err := s.SaveCategory(c)
		riesci(t, err)
	}
	riesci(t, s.Classify(mano, Choice{Category: testo("a mano")}))
	riesci(t, s.Index(t.Context(), false))
	categoria(t, s, auto, "Mezzi", false)
	categoria(t, s, altro, "", false) // la categoria è di un altro progetto
	categoria(t, s, mano, "A mano", true)
	categoria(t, s, resto, "", false) // sotto la soglia
	if err := s.Classify(altro, Choice{Category: testo("Mezzi")}); !errors.Is(err, ErrCategory) {
		t.Fatal(err)
	}

	// Il filtro vale in ogni modalità.
	for _, f := range []Filter{{}, {Query: "vettura", Mode: "words"}, {Query: "vettura", Mode: "auto"}, {Query: "vettura", Mode: "meaning"}} {
		f.Category = "mezzi"
		r, err := s.SearchContext(t.Context(), f)
		if err != nil || !slices.Equal(idsR15(r), []string{auto}) || r.Items[0].Category != "Mezzi" {
			t.Fatal(f.Mode, idsR15(r), err)
		}
	}

	// Cambiare la descrizione costa una sola chiamata, per la descrizione.
	m.visti = nil
	_, err := s.SaveCategory(Category{Name: "Mezzi", Project: mioR15, Description: "cibo"})
	riesci(t, err)
	categoria(t, s, auto, "", false)
	riesci(t, s.Index(t.Context(), false))
	if !slices.Equal(m.visti, []string{"cibo"}) {
		t.Fatal(m.visti)
	}
	categoria(t, s, auto, "", false)
	categoria(t, s, resto, "Mezzi", false)
	categoria(t, s, mano, "A mano", true)

	// Un altro modello ricalcola; la soglia arriva dalla configurazione.
	altroModello := &modelloR15{nome: "due", dim: 3}
	s.UseModel(altroModello)
	riesci(t, s.Index(t.Context(), false))
	if !slices.Contains(altroModello.visti, "cibo") {
		t.Fatal(altroModello.visti)
	}
	categoria(t, s, resto, "Mezzi", false)

	// La scelta si ritira solo a mano, e sopravvive alla fine della categoria.
	riesci(t, s.RemoveCategory("A mano", ""))
	riesci(t, s.Index(t.Context(), false))
	categoria(t, s, mano, "", true)
	riesci(t, s.Classify(mano, Choice{Auto: true}))
	_, err = s.SaveCategory(Category{Name: "Mezzi", Project: mioR15, Description: "vettura"})
	riesci(t, err)
	riesci(t, s.Index(t.Context(), false))
	categoria(t, s, mano, "Mezzi", false)

	list, err := s.Categories([]string{altroR15})
	if err != nil || len(list) != 0 {
		t.Fatal("categorie di un progetto nascosto", list, err)
	}
	if list, err = s.Categories(nil); err != nil || len(list) != 1 || list[0].Count != 2 {
		t.Fatal(list, err)
	}
}

// inclinato dà vettori a 60 gradi dalle categorie: somiglianza 0,5 circa.
type inclinato struct{ modelloR15 }

func (m *inclinato) Embed(ctx context.Context, k semantic.Kind, texts []string) ([][]float32, error) {
	out, err := m.modelloR15.Embed(ctx, k, texts)
	for i := range out {
		if k == semantic.Document {
			out[i][0], out[i][1] = 0.6, 0.8
		}
	}
	return out, err
}

func TestN3bSoglia(t *testing.T) {
	s := archivioR15(t, &inclinato{modelloR15{nome: "inclinato"}})
	id := scambioR15(t, s, mioR15, "testo")
	_, err := s.SaveCategory(Category{Name: "Mezzi", Description: "vettura"})
	riesci(t, err)
	for _, x := range []struct {
		min  float64
		want string
	}{{0, "Mezzi"}, {0.7, ""}, {0.55, "Mezzi"}} {
		s.Tune(semantic.Config{CategoryThreshold: x.min})
		riesci(t, s.Index(t.Context(), false))
		categoria(t, s, id, x.want, false)
	}
}

// Le categorie non creano revisioni: il server deve accorgersene lo stesso.
func TestN3bCategoriaColServerAcceso(t *testing.T) {
	s := archivioR15(t, &modelloR15{nome: "uno"})
	id := scambioR15(t, s, mioR15, "la vettura")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.RunIndex(ctx, nil) }()
	defer func() { cancel(); <-done }()
	wait := func(want string) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if name, _, _ := etichette(t, s, id); name == want {
				return
			}
		}
		t.Fatal("categoria mai arrivata: ", want)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		st, err := s.IndexStatus()
		if err == nil && st.Dimension > 0 && st.Missing == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal(st, err)
		}
	}
	_, err := s.SaveCategory(Category{Name: "Mezzi", Description: "vettura"})
	riesci(t, err)
	wait("Mezzi")
	riesci(t, s.RemoveCategory("mezzi", ""))
	wait("")
}

func TestN3bTipoSenzaModello(t *testing.T) {
	s := archivioR15(t, nil)
	id := scambioR15(t, s, mioR15, "la vettura")
	_, err := s.SaveCategory(Category{Name: "Mezzi", Description: "vettura"})
	riesci(t, err)
	if _, _, kind := etichette(t, s, id); kind != "" {
		t.Fatal("tipo indovinato: ", kind)
	}
	riesci(t, s.Classify(id, Choice{Category: testo("Mezzi"), Kind: testo("fact")}))
	if name, chosen, kind := etichette(t, s, id); name != "Mezzi" || !chosen || kind != "fact" {
		t.Fatal(name, chosen, kind)
	}
	if err = s.Classify(id, Choice{Kind: testo("altro")}); !errors.Is(err, ErrMemory) {
		t.Fatal(err)
	}
	if err = s.Classify("ex_mancante", Choice{Kind: testo("fact")}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	riesci(t, s.Classify(id, Choice{Kind: testo("")}))
	if name, _, kind := etichette(t, s, id); name != "Mezzi" || kind != "" {
		t.Fatal(name, kind)
	}
}

func proposta(text string, sources ...string) Proposal {
	p := Proposal{Project: mioR15, Text: text, Actor: "agente", Interface: "agent"}
	for _, id := range sources {
		p.Sources = append(p.Sources, Source{ID: id})
	}
	return p
}

func TestN3bControlli(t *testing.T) {
	m := &modelloR15{nome: "uno"}
	s := archivioR15(t, m)
	progettiN3b(t, s)
	fonte := scambioR15(t, s, mioR15, "appunti del pane")
	auto := scambioR15(t, s, mioR15, "la vettura")
	pane := scambioR15(t, s, mioR15, "il pane si cuoce nel forno di casa")
	fuori := scambioR15(t, s, altroR15, "la vettura segreta")

	// Senza indice il confronto è solo a parole, e lo si dice.
	p, err := s.Propose(t.Context(), proposta("il pane si cuoce nel forno di casa nuova", fonte), nil)
	riesci(t, err)
	if p.Compared || len(p.Neighbors) != 1 || p.Neighbors[0].ID != pane || p.Neighbors[0].Words < similarWords || p.Neighbors[0].Meaning != 0 {
		t.Fatal(p.Compared, p.Neighbors)
	}
	riesci(t, s.Index(t.Context(), false))
	// Per significato trova parole diverse; la fonte e gli altri progetti restano fuori.
	p, err = s.Propose(t.Context(), proposta("comprare una vettura elettrica", fonte), nil)
	riesci(t, err)
	if !p.Compared || len(p.Neighbors) != 1 || p.Neighbors[0].ID != auto || p.Neighbors[0].Meaning < 0.99 || p.Neighbors[0].Words != 0 {
		t.Fatal(p.Compared, p.Neighbors)
	}
	// Un ricordo a lungo termine vale per ogni progetto, ma chi non lo vede non lo sa.
	_, err = s.Promote(fuori, "longterm")
	riesci(t, err)
	p, err = s.Propose(t.Context(), proposta("una vettura rossa", fonte), []string{mioR15})
	riesci(t, err)
	if len(p.Neighbors) != 1 {
		t.Fatal("vicino nascosto rivelato", p.Neighbors)
	}
	if p, err = s.Proposal(p.ID, nil); err != nil || len(p.Neighbors) != 2 {
		t.Fatal(p.Neighbors, err)
	}

	double := func(text, want string) {
		t.Helper()
		var d *DuplicateError
		if _, err := s.Propose(t.Context(), proposta(text, fonte), nil); !errors.As(err, &d) || want != "" && d.ID != want {
			t.Fatal(err)
		}
	}
	double(" la vettura\n", auto)
	double("una vettura rossa", p.ID)
	double("la vettura segreta", fuori)
	for _, bad := range []Proposal{proposta("senza fonti"), proposta("  ", fonte), proposta(strings.Repeat("x", maxProposal+1), fonte), {Project: mioR15, Text: "x", Kind: "altro", Sources: []Source{{ID: fonte}}}} {
		if _, err := s.Propose(t.Context(), bad, nil); !errors.Is(err, ErrMemory) {
			t.Fatal(err)
		}
	}

	// Verso un servizio remoto va solo ciò che il progetto e le fonti ammettono.
	m.fuori = true
	m.visti = nil
	x := proposta("testo riservato", fonte)
	x.Project = altroR15
	if p, err = s.Propose(t.Context(), x, nil); err != nil || p.Compared || len(m.visti) != 0 {
		t.Fatal(p.Compared, m.visti, err)
	}
	if p, err = s.Propose(t.Context(), proposta("testo ammesso", fonte), nil); err != nil || !p.Compared {
		t.Fatal(p.Compared, err)
	}

	// Un vicino scartato non si mostra più; la purga toglie le proposte nate dalla fonte.
	_, err = s.Discard([]string{fonte, auto})
	riesci(t, err)
	list, err := s.Proposals(nil)
	if err != nil || len(list) != 5 {
		t.Fatal(len(list), err)
	}
	for _, p := range list {
		if slices.ContainsFunc(p.Neighbors, func(n Neighbor) bool { return n.ID == auto }) {
			t.Fatal(p.Neighbors)
		}
	}
	found, err := s.Purgeable(time.Now().Add(time.Hour))
	riesci(t, err)
	_, err = s.Purge(time.Now().Add(time.Hour), found.IDs)
	riesci(t, err)
	if list, err = s.Proposals(nil); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}

// La sostituzione è comune all'importazione: le scelte dell'utente passano al
// turno cresciuto, gli allegati e i file di altri scambi restano aperti.
func TestN3bSostituzioneComune(t *testing.T) {
	s := archivioR15(t, nil)
	old, fresh := scambioR15(t, s, mioR15, "prima"), scambioR15(t, s, mioR15, "dopo")
	_, err := s.SaveCategory(Category{Name: "Mezzi"})
	riesci(t, err)
	riesci(t, s.Classify(old, Choice{Category: testo("Mezzi"), Kind: testo("result")}))
	x, err := s.Exchange(old)
	riesci(t, err)
	e := x.Envelope
	attached := envelope.FileRef{FileID: envelope.NewID("fl"), Version: 1, MediaType: "text/plain", Role: "reference"}
	e.Data.Inputs = append(e.Data.Inputs, attached)
	raw, err := json.Marshal(e)
	riesci(t, err)
	_, err = s.db.Exec("UPDATE exchanges SET envelope=? WHERE id=?", string(raw), old)
	riesci(t, err)
	_, err = s.change("test", nil, func(tx *sql.Tx, rev int64) error {
		for _, id := range []string{attached.FileID, e.Data.Inputs[0].FileID, e.Data.Outputs[0].FileID} {
			if err := node(tx, id, 1, mioR15, "project", rev); err != nil {
				return err
			}
		}
		return nil
	})
	riesci(t, err)
	now, err := s.Exchange(fresh)
	riesci(t, err)
	_, err = s.change("commit", nil, func(tx *sql.Tx, rev int64) error { return replace(tx, rev, old, now.Envelope) })
	riesci(t, err)
	if name, chosen, kind := etichette(t, s, fresh); name != "Mezzi" || !chosen || kind != "result" {
		t.Fatal(name, chosen, kind)
	}
	open, err := s.VisibleIDs(nil)
	if err != nil || open[old] || !open[attached.FileID] || open[e.Data.Inputs[0].FileID] || open[e.Data.Outputs[0].FileID] {
		t.Fatal(open, err)
	}
}
