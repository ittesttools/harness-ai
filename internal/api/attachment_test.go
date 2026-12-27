package api

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

// Un'immagine segue le stesse strade del testo: consenso, coda, rifiuto prima di partire.
func TestImageRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.project("Foto", "ask")
	const png = "\x89PNG\r\n\x1a\n\x00\x01"
	id := f.read(201, f.uploadAs(testToken, map[string]string{"project": p}, "foto.txt", png))["id"].(string)
	seen := make(chan string, 1)
	f.engine("codex", func(_ context.Context, r adapter.Request, _ func(adapter.Delta)) (adapter.Result, error) {
		data := ""
		for _, a := range r.Attachments {
			raw, _ := os.ReadFile(a.Path)
			data += a.Type + string(raw)
		}
		seen <- data
		return adapter.Result{Text: "ok", Model: "m"}, nil
	})
	body := map[string]any{"project": p, "prompt": "guarda", "engine": "mock", "file_ids": []string{id}, "background": true}
	if m := f.call(400, "POST", "/api/v1/runs", body); code(m) != "unsupported_attachment" || !strings.Contains(at(m, "error", "message").(string), "mock non accetta immagini") {
		t.Fatal(m)
	}
	body["engine"] = "codex"
	if m := f.call(409, "POST", "/api/v1/runs", body); code(m) != consentCode {
		t.Fatal(m)
	}
	body["cloud_engine"] = "codex"
	f.withQueue(t.Context())
	job := f.call(202, "POST", "/api/v1/runs", body)["job_id"].(string)
	select {
	case got := <-seen:
		if got != "image/png"+png {
			t.Fatalf("%q", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("lavoro non partito")
	}
	for range 2000 {
		if j, err := f.s.Store.Job(job); err != nil || j.Status == store.JobFailed {
			t.Fatal(j, err)
		} else if j.Status == store.JobDone {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("lavoro non concluso")
}
