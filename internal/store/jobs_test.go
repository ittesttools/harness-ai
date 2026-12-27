package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func openJobs(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func addTestJob(t *testing.T, s *Store, lane string) Job {
	t.Helper()
	j, err := s.AddJob(Job{Project: DefaultProject, Lane: lane, Request: json.RawMessage(`{"n":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func checkMessages(t *testing.T, s *Store, j Job, want int) {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM goqite WHERE CAST(body AS TEXT)=?`, j.ID).Scan(&n); err != nil || n != want {
		t.Fatalf("%s: %d messaggi, attesi %d, errore %v", j.ID, n, want, err)
	}
}

func TestJobs(t *testing.T) {
	dir := t.TempDir()
	s := openJobs(t, dir)
	if list, err := s.Jobs(0); err != nil || list == nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if _, err := s.Job("assente"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{LaneLocal, ""}, {LaneCloud, "{"}, {"", "{}"}, {"altra", "{}"}} {
		if _, err := s.AddJob(Job{Project: DefaultProject, Lane: pair[0], Request: json.RawMessage(pair[1])}); err == nil {
			t.Errorf("accettato %q", pair)
		}
	}
	j, err := s.AddJob(Job{Project: DefaultProject, Lane: LaneCloud, Request: json.RawMessage(`{}`),
		Status: JobFailed, Error: "vecchio", ExchangeID: "ex", Attempts: 3, Interruptions: 1})
	if err != nil || j.Status != JobQueued || j.Error != "" || j.ExchangeID != "" || j.Attempts != 0 || j.Interruptions != 0 {
		t.Errorf("inserimento: %+v, %v", j, err)
	}
	if _, err := s.db.Exec("UPDATE jobs SET error=NULL WHERE id=?", j.ID); err != nil {
		t.Fatal(err)
	}
	if list, err := s.Jobs(1); err != nil || len(list) != 1 || list[0].ID != j.ID || list[0].Request != nil || list[0].Error != "" {
		t.Fatal(list, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openJobs(t, dir)
	q, err := s.queue(j.Lane)
	if err != nil {
		t.Fatal(err)
	}
	if msg, err := q.Receive(t.Context()); err != nil || msg == nil || string(msg.Body) != j.ID {
		t.Fatal(msg, err)
	}
}

func TestJobMessages(t *testing.T) {
	s := openJobs(t, t.TempDir())
	j := addTestJob(t, s, LaneLocal)
	if _, err := s.CancelJob(j.ID); err != nil {
		t.Fatal(err)
	}
	checkMessages(t, s, j, 0)
	if _, err := s.CancelJob(j.ID); err == nil || err.Error() != "il lavoro è già concluso" {
		t.Fatal(err)
	}
	if _, err := s.RetryJob(j.ID); err != nil {
		t.Fatal(err)
	}
	checkMessages(t, s, j, 1)
	if _, err := s.db.Exec(`INSERT INTO goqite(queue, body, priority) VALUES('local',?,2),('local',?,1)`, []byte("assente"), []byte(j.ID)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, msg, err := s.NextJob(ctx, LaneLocal)
	if err != nil || got.ID != j.ID || string(got.Request) != string(j.Request) || got.Attempts != 1 || msg == "" {
		t.Fatal(got, msg, err)
	}
	if err := s.KeepJob(ctx, j.Lane, msg); err != nil {
		t.Fatal(err)
	}
	if err := s.DelayJob(j.ID, j.Lane, msg, "attendi", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.DelayJob(j.ID, j.Lane, msg, "doppio", 0); err != nil {
		t.Fatal(err)
	}
	checkMessages(t, s, j, 1)
	if next, msg, err := s.NextJob(ctx, j.Lane); err != nil || next.ID != "" || msg != "" {
		t.Fatal(next, msg, err)
	}
	if got, err := s.Job(j.ID); err != nil || got.Status != JobQueued || got.Error != "attendi" {
		t.Fatal(got, err)
	}
}

func TestRecoverJobMessages(t *testing.T) {
	s := openJobs(t, t.TempDir())
	a := addTestJob(t, s, LaneLocal)
	b := addTestJob(t, s, LaneCloud)
	c := addTestJob(t, s, LaneCloud)
	if _, err := s.db.Exec(`DELETE FROM goqite WHERE queue='cloud'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO goqite(queue,body) VALUES('local',?),('local',?)`, []byte(a.ID), []byte(b.ID)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.RecoverJobs(); err != nil {
			t.Fatal(err)
		}
		for _, j := range []Job{a, b, c} {
			checkMessages(t, s, j, 1)
		}
	}
	for _, lane := range []string{LaneLocal, LaneCloud, LaneCloud} {
		j, msg, err := s.NextJob(t.Context(), lane)
		if err != nil || j.Lane != lane || msg == "" {
			t.Fatal(j, err)
		}
		if err := s.EndJob(j.ID, lane, msg, JobDone, "ex", ""); err != nil {
			t.Fatal(err)
		}
		checkMessages(t, s, j, 0)
	}
}

// Il testo lascia la coda quando il lavoro riesce e resta se si può riprovare.
func TestJobRequestCleared(t *testing.T) {
	s := openJobs(t, t.TempDir())
	for status, want := range map[string]string{JobDone: "{}", JobFailed: `{"n":1}`, JobCancelled: `{"n":1}`} {
		j := addTestJob(t, s, LaneLocal)
		_, msg, err := s.NextJob(t.Context(), LaneLocal)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.EndJob(j.ID, LaneLocal, msg, status, "", ""); err != nil {
			t.Fatal(err)
		}
		if j, err = s.Job(j.ID); err != nil || string(j.Request) != want {
			t.Fatal(status, string(j.Request), err)
		}
		if status != JobDone {
			continue
		}
		// Ripulisce anche i lavori riusciti con una versione precedente.
		if _, err = s.db.Exec("UPDATE jobs SET request='{\"n\":1}' WHERE id=?", j.ID); err != nil {
			t.Fatal(err)
		}
		if err = s.RecoverJobs(); err != nil {
			t.Fatal(err)
		}
		if j, err = s.Job(j.ID); err != nil || string(j.Request) != want {
			t.Fatal(string(j.Request), err)
		}
	}
}
