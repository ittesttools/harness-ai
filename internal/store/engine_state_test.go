package store

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
)

func TestEngineState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		for _, minutes := range []int{15, 30, 60, 60} {
			if err := s.Exhaust("", "mock", time.Now(), time.Time{}); !errors.Is(err, adapter.Quota) {
				t.Fatal(err)
			}
			e, err := s.EngineState("mock")
			if err != nil || e.Source != "estimate" || time.Until(e.ResetAt) != time.Duration(minutes)*time.Minute {
				t.Fatal(e, err)
			}
			time.Sleep(time.Until(e.ResetAt))
			if e, err = s.EngineState("mock"); err != nil || e.State != "available" {
				t.Fatal(e, err)
			}
		}
		var n int
		if err = s.db.QueryRow("SELECT count(*) FROM events WHERE kind='engine_state'").Scan(&n); err != nil || n != 8 {
			t.Fatal(n, err)
		}
		if err = s.ResetEngine("mock"); err != nil {
			t.Fatal(err)
		}
	})
}
