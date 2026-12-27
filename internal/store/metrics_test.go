package store

import (
	"testing"
	"time"

	"harness/internal/envelope"
)

func TestSpread(t *testing.T) {
	var list []int64
	if spread(list) != nil {
		t.Fatal("dato inventato")
	}
	for i := range 20 {
		list = append(list, int64(20-i))
	}
	if s := spread(list); s.P50 != 10 || s.P95 != 19 {
		t.Fatal(*s)
	}
	if s := spread([]int64{7}); s.P50 != 7 || s.P95 != 7 {
		t.Fatal(*s)
	}
}

func TestJobWaited(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.AddJob(Job{Project: DefaultProject, Request: []byte("{}"), Lane: LaneLocal, Engine: "mock"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.JobLoad(nil); err != nil || n != (JobLoad{Queued: 1}) {
		t.Fatal(n, err)
	}
	time.Sleep(20 * time.Millisecond)
	j, _, err := s.NextJob(t.Context(), LaneLocal)
	if err != nil || j.Waited < 20*time.Millisecond || j.Waited > time.Minute {
		t.Fatal(j.Waited, err)
	}
}

func TestMetricFailureDoesNotRollBackCommit(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.db.Exec(`CREATE TRIGGER metric_failure BEFORE INSERT ON metrics
		BEGIN SELECT RAISE(ROLLBACK, 'scrittura simulata fallita'); END`); err != nil {
		t.Fatal(err)
	}
	w, err := s.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Measure(Metric{ID: envelope.NewID("ex"), Engine: "mock", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Commit(Batch{}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = s.db.QueryRow("SELECT status FROM transactions WHERE id=?", w.ID()).Scan(&status); err != nil || status != "committed" {
		t.Fatal(status, err)
	}
}
