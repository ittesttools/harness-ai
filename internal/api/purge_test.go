package api

import (
	"testing"
	"time"

	"harness/internal/store"
)

// Eliminare: solo dati già scartati, solo l'elenco visto, solo chi vede tutto.
func TestPurge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	b := f.project("B", "deny")
	id := exchangeOf(f.ask(map[string]any{"project": b, "prompt": "da eliminare", "engine": "mock"}))
	const path = "/api/v1/curator/purge"
	ids := func(days string) []any { return f.call(200, "GET", path+"?days="+days, nil)["ids"].([]any) }
	if got := ids("0"); len(got) != 0 {
		t.Fatal(got)
	}
	e, err := f.s.Store.Exchange(id)
	if err != nil {
		t.Fatal(err)
	}
	all := []string{id, e.Envelope.Data.Inputs[0].FileID, e.Envelope.Data.Outputs[0].FileID}
	if _, err = f.s.Store.Discard(all); err != nil {
		t.Fatal(err)
	}
	if got := ids("30"); len(got) != 0 {
		t.Fatal(got)
	}
	found := ids("0")
	if len(found) != 3 {
		t.Fatal(found)
	}
	f.read(403, f.as(f.token("read,run,curate,admin", b), "GET", path+"?days=0", nil))
	f.read(403, f.as(f.token("read,run,curate"), "GET", path+"?days=0", nil))
	f.call(400, "GET", path+"?days=-1", nil)
	f.call(400, "POST", path, map[string]any{"ids": found})
	f.call(409, "POST", path, map[string]any{"days": 0, "ids": found[:2]})
	if got := f.call(200, "POST", path, map[string]any{"days": 0, "ids": found}); got["exchanges"] != 1.0 || got["files"] != 2.0 {
		t.Fatal(got)
	}
	if got := ids("0"); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestPurgedPipelineEvents(t *testing.T) {
	f := newFixture(t)
	start := func() string {
		return f.call(202, "POST", "/api/v1/pipelines", `{"steps":[{"prompt":"privato","engine":"mock"},{"prompt":"seguito","engine":"mock"}]}`)["run_id"].(string)
	}
	reader := f.token("read")
	kept := start()
	f.s.Wait()
	rev, err := f.s.Store.Revision()
	if err != nil {
		t.Fatal(err)
	}
	id := start()
	f.s.Wait()
	other, err := store.Open(f.s.Store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err = other.Restore(rev); err != nil {
		t.Fatal(err)
	}
	f.follow(reader, id, "")
	p, err := other.Purgeable(time.Now())
	if err != nil || p.Exchanges != 2 {
		t.Fatal(p, err)
	}
	if _, err = other.Purge(time.Now(), p.IDs); err != nil {
		t.Fatal(err)
	}
	f.read(404, f.as(reader, "GET", "/api/v1/runs/"+id+"/events", nil))
	f.follow(reader, kept, "")
}
