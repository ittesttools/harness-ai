package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestQuotaResetCLI(t *testing.T) {
	t.Setenv("HARNESS_DATA", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open("")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err = s.Exhaust("", "mock", time.Now(), time.Time{}); !errors.Is(err, adapter.Quota) {
			t.Fatal(err)
		}
		var out bytes.Buffer
		c := cli{out: &out, diag: &out}
		if c.execute(t.Context(), []string{"engines", "reset", "mock"}) != 0 {
			t.Fatal(out.String())
		}
		if e, err := s.EngineState("mock"); err != nil || e.State != "available" || !e.ResetAt.IsZero() {
			t.Fatal(e, err)
		}
	})
}

// Il tetto locale si calcola: niente reset, ora UTC nel JSON e locale in tabella.
func TestEnginesLimit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HARNESS_DATA", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"engines":{"mock":{"limits":{"daily_calls":1}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(table bool, args ...string) string {
		var out bytes.Buffer
		c := cli{out: &out, diag: &out}
		if table {
			c.table = "engines"
		}
		if code := c.execute(t.Context(), args); code != 0 {
			t.Fatal(code, out.String())
		}
		return out.String()
	}
	run(false, "run", "--engine", "mock", "ciao")
	reset := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	if out := run(false, "engines"); !strings.Contains(out, `"reset_at":"`+reset.Format(time.RFC3339)+`","state_source":"local_limit"`) {
		t.Fatal(out)
	}
	if out := run(true, "engines"); !strings.Contains(out, "tetto raggiunto fino alle "+reset.Local().Format("15:04 del 02/01/2006")) || strings.Contains(out, "engines reset") {
		t.Fatal(out)
	}
}
