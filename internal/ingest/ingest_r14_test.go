package ingest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Una riga in history riguarda una conversazione: le altre non si rileggono.
func TestStoriaAntigravityPerSessione(t *testing.T) {
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"a", "b"} {
		write(filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl"), "{}\n")
	}
	history := filepath.Join(root, "history.jsonl")
	row := `{"conversationId":"a","workspace":"/a"}` + "\n"
	write(history, row)
	read := func() map[string]string {
		list, err := Changes(NewAntigravity(root), time.Time{}, func(Session) bool { return false })
		if err != nil || len(list) != 2 {
			t.Fatal(list, err)
		}
		out := map[string]string{}
		for _, s := range list {
			out[s.ID] = s.Metadata
		}
		return out
	}
	before := read()
	write(history, row+`{"conversationId":"b","workspace":"/b"}`+"\n"+row)
	after := read()
	if after["a"] != before["a"] || after["b"] == before["b"] {
		t.Fatal(before, after)
	}
}
