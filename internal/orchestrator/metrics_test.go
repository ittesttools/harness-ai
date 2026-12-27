package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/journal"
	"harness/internal/store"
)

// Riuscita, errore e transazione annullata dopo una chiamata riuscita lasciano
// una misura ciascuna; il registro le cita senza i loro testi.
func TestMetrics(t *testing.T) {
	o, cloud := setup(t)
	stop, err := journal.Start(o.Store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	p := project(t, o, store.Project{Cloud: "allow", DefaultEngine: "codex"})
	r := Request{Project: p.ID, Prompt: "testo riservato", Queued: 2 * time.Second}
	runOK(t, o, r)
	r.Job = "jb_assente" // il commit non trova il lavoro e annulla tutto
	if _, err = o.Run(WithRun(t.Context(), "run_prova"), r, nil); err == nil {
		t.Fatal("transazione confermata")
	}
	r.Job, cloud.err = "", adapter.Timeout
	for range 3 {
		if failing, err := o.Store.Failing("codex"); err != nil || failing {
			t.Fatal(failing, err)
		}
		if _, err = o.Run(t.Context(), r, nil); err == nil {
			t.Fatal("errore perso")
		}
		time.Sleep(2 * time.Millisecond) // l'ordine è al millisecondo
	}
	if failing, err := o.Store.Failing("codex"); err != nil || !failing {
		t.Fatal(failing, err)
	}
	list, err := o.Store.Metrics(nil, 1)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	m := list[0]
	if m.Engine != "codex" || m.Calls != 5 || m.Failed != 3 || m.Errors["timeout"] != 3 || m.Queued.P50 >= 2000 || m.Queued.P95 < 2000 || m.First == nil || m.Duration == nil || m.Daily[0].Calls != 5 {
		t.Fatalf("%+v", m)
	}
	raw, err := os.ReadFile(filepath.Join(o.Store.Dir(), "logs", "harness.log"))
	got := string(raw)
	if err != nil || strings.Contains(got, "riservato") || strings.Contains(got, "risposta") || strings.Count(got, `"code":"timeout"`) != 6 || !strings.Contains(got, `"run":"run_prova","job":"jb_assente","engine":"codex"`) {
		t.Fatal(got, err)
	}
}

// La misura non salvata non cambia l'esito.
func TestMetricLost(t *testing.T) {
	o, _ := setup(t)
	p := project(t, o, store.Project{Cloud: "allow", DefaultEngine: "codex"})
	_, err := o.Run(t.Context(), Request{Project: p.ID, Prompt: "x"}, func(e Event) {
		if e.Type != "TEXT_MESSAGE_CONTENT" {
			return
		}
		// Una cartella al posto del file: la scrittura non può riuscire.
		dirs, _ := filepath.Glob(filepath.Join(o.Store.Dir(), "work", "tx_*"))
		for _, dir := range dirs {
			os.Mkdir(filepath.Join(dir, "metric-"+e.MessageID+".json"), 0700)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if list, err := o.Store.Metrics(nil, 1); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}
