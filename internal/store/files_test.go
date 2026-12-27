package store

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"harness/internal/envelope"
)

func fileN4(t *testing.T, s *Store, f File, text string) File {
	t.Helper()
	w, err := s.Begin()
	riesci(t, err)
	f.Version, f.Level, f.MediaType = 1, "project", "text/plain"
	if f.ID == "" {
		f.ID = envelope.NewID("fl")
	} else if f.Version, err = w.NextVersion(f.ID); err != nil {
		t.Fatal(err)
	}
	riesci(t, os.WriteFile(w.StagePath(f), []byte(text), 0600))
	_, err = w.Commit(Batch{Files: []File{f}})
	riesci(t, err)
	return f
}

func cercaN4(t *testing.T, s *Store, f FileFilter, want ...string) {
	t.Helper()
	r, err := s.ListFiles(context.Background(), f)
	riesci(t, err)
	got := []string{}
	for _, i := range r.Items {
		got = append(got, i.ID)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%+v: %v, attesi %v", f, got, want)
	}
}

func TestN4Percorsi(t *testing.T) {
	for _, x := range []struct{ folder, name, wantFolder, wantName string }{
		{"", "a", "", "a"}, {"/", "a", "", "a"}, {"/x//y/", "a", "x/y", "a"}, {"x", "y/./a", "x/y", "a"}, {"", "/x/a", "x", "a"},
	} {
		if f, n, err := CleanPath(x.folder, x.name); err != nil || f != x.wantFolder || n != x.wantName {
			t.Errorf("%+v: %q %q %v", x, f, n, err)
		}
	}
	for _, x := range [][2]string{{"..", "a"}, {"x/../y", "a"}, {"", ".."}, {"", "../a"}, {"", ""}, {"", "a/"}, {"", "."}, {"a\n", "b"}, {"", "a\x00"}} {
		if f, n, err := CleanPath(x[0], x[1]); err == nil {
			t.Errorf("%q accettato: %q %q", x, f, n)
		}
	}
}

func TestN4RicercaContenuto(t *testing.T) {
	s := archivioR15(t, nil)
	a := fileN4(t, s, File{Project: mioR15, Name: "a"}, "la vecchia automobile")
	before, err := s.Revision()
	riesci(t, err)
	fileN4(t, s, File{ID: a.ID, Project: mioR15, Name: "a"}, "una bicicletta")
	b := fileN4(t, s, File{Project: altroR15, Name: "b"}, "automobile altrui")
	fileN4(t, s, File{Project: mioR15, Name: "binario"}, "automobile\x00")
	fileN4(t, s, File{Project: mioR15, Name: "grande"}, "automobile"+strings.Repeat(" ", MaxText))
	cercaN4(t, s, FileFilter{Text: "automobile"}, b.ID)
	cercaN4(t, s, FileFilter{Text: "automobile", Projects: []string{mioR15}})
	cercaN4(t, s, FileFilter{Text: "bicicletta"}, a.ID)
	_, err = s.Restore(before)
	riesci(t, err)
	cercaN4(t, s, FileFilter{Text: "automobile"}, a.ID)
	cercaN4(t, s, FileFilter{Text: "bicicletta"})
	_, err = s.Discard([]string{a.ID})
	riesci(t, err)
	cercaN4(t, s, FileFilter{Text: "automobile"})
	p, err := s.Purgeable(time.Now().Add(time.Hour))
	riesci(t, err)
	_, err = s.Purge(time.Now().Add(time.Hour), p.IDs)
	riesci(t, err)
	var n int
	riesci(t, s.db.QueryRow("SELECT (SELECT count(*) FROM file_fts)+(SELECT count(*) FROM file_paths)+(SELECT count(*) FROM file_texts)").Scan(&n))
	if n != 0 {
		t.Fatal("restano righe", n)
	}
	riesci(t, s.Verify())
}

// I file entrano nell'indice dei vettori con le regole di R15.
func TestN4Vettori(t *testing.T) {
	m := &modelloR15{nome: "m", fuori: true}
	s := archivioR15(t, m)
	_, err := s.db.Exec("INSERT INTO projects(id,name,cloud) VALUES(?,'altro','ask')", altroR15)
	riesci(t, err)
	_, err = s.db.Exec("UPDATE projects SET cloud='allow' WHERE id=?", mioR15)
	riesci(t, err)
	a := fileN4(t, s, File{Project: mioR15, Name: "a"}, "una vettura")
	fileN4(t, s, File{Project: mioR15, Name: "p", Labels: []string{"private"}}, "vettura privata")
	c := fileN4(t, s, File{Project: altroR15, Name: "c"}, "vettura altrui")
	riesci(t, s.Index(context.Background(), false))
	if seen := strings.Join(m.visti, "|"); strings.Contains(seen, "privata") || strings.Contains(seen, "altrui") || !strings.Contains(seen, "una vettura") {
		t.Fatal(seen)
	}
	statoR15(t, s, IndexStatus{Total: 1, Excluded: 2})
	m.fuori = false
	riesci(t, s.Index(context.Background(), false))
	statoR15(t, s, IndexStatus{Total: 3})
	cercaN4(t, s, FileFilter{Project: altroR15, Text: "vettura", Mode: "meaning"}, c.ID)
	// La versione nuova toglie subito i vettori della precedente.
	fileN4(t, s, File{ID: a.ID, Project: mioR15, Name: "a"}, "altro")
	statoR15(t, s, IndexStatus{Total: 3, Missing: 1})
	riesci(t, s.Index(context.Background(), false))
	statoR15(t, s, IndexStatus{Total: 3})
}

func TestR16SuccessoreVisibile(t *testing.T) {
	s := archivioR15(t, nil)
	progettiN3b(t, s)
	f := fileN4(t, s, File{Project: mioR15, Name: "nota"}, "contenuto")
	old := scambioR15(t, s, mioR15, "richiesta iniziale")
	next := scambioR15(t, s, mioR15, "richiesta aggiornata")
	source := scambioR15(t, s, altroR15, "fonte riservata")
	_, err := s.change("commit", nil, func(tx *sql.Tx, rev int64) error {
		for _, x := range []Edge{
			{From: f.ID, FromVersion: f.Version, To: old, Kind: "generated"},
			{From: next, To: old, Kind: "derived_from"},
			{From: next, To: source, Kind: "used"},
		} {
			if err := edge(tx, x.From, x.FromVersion, x.To, x.ToVersion, x.Kind); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("UPDATE states SET until=? WHERE id=?", rev, old); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO ingested VALUES('codex','sessione','turno',?,'test','[]','ora')", next)
		return err
	})
	riesci(t, err)
	all, err := s.Info(f.ID, 0)
	riesci(t, err)
	if all.Exchange != next || all.Request != "richiesta aggiornata" {
		t.Fatal(all)
	}
	projects := []string{mioR15}
	one, err := s.InfoFor(f.ID, 0, projects)
	riesci(t, err)
	versions, err := s.Versions(f.ID, projects)
	riesci(t, err)
	list, err := s.ListFiles(t.Context(), FileFilter{Projects: projects})
	riesci(t, err)
	for _, entry := range append(append([]FileInfo{one}, versions...), list.Items...) {
		if entry.Exchange != "" || entry.Request != "" {
			t.Fatal(entry)
		}
	}
	if len(versions) != 1 || len(list.Items) != 1 {
		t.Fatal(versions, list.Items)
	}
}

// Un archivio con lo schema della 0.5.2 conserva i dati e indicizza solo i documenti.
func TestN4Aggiornamento(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	riesci(t, err)
	a := fileN4(t, s, File{Project: mioR15, Name: "a"}, "automobile")
	service := fileN4(t, s, File{Project: mioR15, Name: "richiesta"}, "automobile")
	fileN4(t, s, File{ID: service.ID, Project: mioR15, Name: "rinominata"}, "automobile")
	ex := scambioR15(t, s, mioR15, "automobile")
	_, err = s.db.Exec("UPDATE exchanges SET envelope=json_set(envelope,'$.data.inputs[0].file_id',?) WHERE id=?", service.ID, ex)
	riesci(t, err)
	riesci(t, s.Close())

	path := filepath.Join(dir, "harness.db")
	seed := filepath.Join(t.TempDir(), "origine.db")
	riesci(t, os.Rename(path, seed))
	db, err := sql.Open("sqlite", path)
	riesci(t, err)
	db.SetMaxOpenConns(1)
	defer db.Close()
	for _, name := range []string{"001_archive", "002_services", "003_routing", "004_privacy", "005_server", "006_review", "007_chains"} {
		script, err := migrations.ReadFile("migrations/" + name + ".sql")
		riesci(t, err)
		_, err = db.Exec(string(script))
		riesci(t, err)
	}
	_, err = db.Exec("ATTACH DATABASE ? AS seed", seed)
	riesci(t, err)
	_, err = db.Exec(`INSERT INTO transactions SELECT * FROM seed.transactions;
 INSERT OR REPLACE INTO revisions SELECT * FROM seed.revisions;
 INSERT INTO nodes SELECT * FROM seed.nodes;
 INSERT INTO states SELECT * FROM seed.states;
 INSERT INTO files SELECT * FROM seed.files;
 INSERT INTO file_versions SELECT * FROM seed.file_versions;
 INSERT INTO exchanges SELECT * FROM seed.exchanges;
 INSERT INTO exchange_fts(rowid,id,prompt,response) SELECT rowid,id,prompt,response FROM seed.exchange_fts;
 INSERT INTO edges SELECT * FROM seed.edges;
 PRAGMA user_version=7`)
	riesci(t, err)
	riesci(t, db.Close())

	s, err = Open(dir)
	riesci(t, err)
	defer s.Close()
	cercaN4(t, s, FileFilter{}, a.ID)
	cercaN4(t, s, FileFilter{All: true}, a.ID, service.ID)
	cercaN4(t, s, FileFilter{Text: "automobile"}, a.ID)
	x, err := s.Exchange(ex)
	riesci(t, err)
	if x.ExcerptPrompt != "automobile" {
		t.Fatal(x)
	}
	riesci(t, s.write(func(tx *sql.Tx) error { return edge(tx, a.ID, 1, ex, 0, "observed") }))
	riesci(t, s.Verify())
}

// apply ricostruisce il testo nuovo applicando le differenze al vecchio.
func apply(t *testing.T, old, diff string) string {
	t.Helper()
	lines, at := splitLines(old), 0
	var out strings.Builder
	for l := range strings.SplitAfterSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			var start, n, x, y int
			if _, err := fmt.Sscanf(l, "@@ -%d,%d +%d,%d @@", &start, &n, &x, &y); err != nil {
				t.Fatal(l, err)
			}
			if n > 0 {
				start--
			}
			for ; at < start; at++ {
				out.WriteString(lines[at])
			}
		case l == "":
		case l[0] == '+':
			out.WriteString(l[1:])
		default:
			if lines[at] != l[1:] {
				t.Fatalf("riga %d: %q, attesa %q", at, l, lines[at])
			}
			if at++; l[0] == ' ' {
				out.WriteString(l[1:])
			}
		}
	}
	return out.String() + strings.Join(lines[at:], "")
}

func TestN4Differenze(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	text := func(n int) string {
		var b strings.Builder
		for range n {
			fmt.Fprintln(&b, r.IntN(4))
		}
		return b.String()
	}
	for range 3000 {
		a, b := text(r.IntN(25)), text(r.IntN(25))
		if d := unified(a, b); apply(t, a, d) != b {
			t.Fatalf("%q %q\n%s", a, b, d)
		}
	}
	var a, b strings.Builder
	for i := range 3 * maxEdits {
		fmt.Fprintf(&a, "a%d\n", i)
		fmt.Fprintf(&b, "b%d\n", i)
	}
	if apply(t, a.String(), unified(a.String(), b.String())) != b.String() {
		t.Fatal("testi del tutto diversi")
	}
	if d := unified("a\nb", "a\nc"); !strings.Contains(d, "-b\n\\ Manca") {
		t.Fatal(d)
	}
}
