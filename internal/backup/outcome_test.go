package backup

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestConcurrentOutcomes(t *testing.T) {
	t.Parallel()
	c := Config{DataDir: t.TempDir()}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			if err := c.record(fmt.Sprintf("%08x", i), nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 16 {
		if r, err := c.outcome(fmt.Sprintf("%08x", i)); err != nil || !r.OK {
			t.Fatal(i, r, err)
		}
	}
}

// Gli esiti già scritti nel vecchio file restano visibili.
func TestLegacyOutcomes(t *testing.T) {
	t.Parallel()
	c := Config{DataDir: t.TempDir()}
	dir := filepath.Join(c.DataDir, "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "verify.json"), []byte(`{"abcdef01":{"at":"2026-01-01T00:00:00Z","ok":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := c.legacy()["abcdef01"]; !got.OK {
		t.Fatal(got)
	}
}
