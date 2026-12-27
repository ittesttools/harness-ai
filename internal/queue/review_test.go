package queue

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"harness/internal/envelope"
	"harness/internal/store"
)

// saves è un Exec che salva davvero qualcosa e chiude il lavoro nel commit.
func saves(s *store.Store, after func(store.Job)) Exec {
	return func(ctx context.Context, job store.Job) (string, error) {
		w, err := s.Begin()
		if err != nil {
			return "", err
		}
		if ctx.Err() != nil {
			return "", errors.Join(ctx.Err(), w.Rollback(ctx.Err()))
		}
		if _, err = w.Commit(store.Batch{Job: job.ID}); err != nil {
			return "", err
		}
		if after != nil {
			after(job)
		}
		return "", nil
	}
}

func commits(t *testing.T, s *store.Store) int64 {
	t.Helper()
	rev, err := s.Revision()
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

// Arresto o annullamento subito dopo il commit: il lavoro resta finito.
func TestDoneBeatsStopAndCancel(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{true, false} {
		s := newStore(t)
		j := addJob(t, s, store.LaneCloud)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var q *Queue
		var done []store.Job
		q = New(s, saves(s, func(job store.Job) {
			if stop {
				cancel()
			} else if _, err := q.Cancel(job.ID); !errors.Is(err, store.ErrJobEnded) {
				t.Error("annullamento accettato dopo il commit", err)
			}
		}), Options{Done: func(j store.Job) { done = append(done, j) }})
		job, msg, err := s.NextJob(ctx, j.Lane)
		if err != nil {
			t.Fatal(err)
		}
		if err = q.run(ctx, j.Lane, job, msg); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Job(j.ID); err != nil || got.Status != store.JobDone || len(done) != 1 || done[0].Status != store.JobDone {
			t.Fatal(got, done, err)
		}
	}
}

// Molti arresti in istanti casuali: tanti salvataggi quanti lavori.
func TestNoDoubleSaves(t *testing.T) {
	t.Parallel()
	const total = 60
	s := newStore(t)
	for i := range total {
		addJob(t, s, []string{store.LaneLocal, store.LaneCloud}[i%2])
	}
	pending := func() (n int) {
		list, err := s.Jobs(total)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range list {
			if j.Status == store.JobQueued || j.Status == store.JobRunning {
				n++
			}
		}
		return n
	}
	for limit := time.Now().Add(30 * time.Second); pending() > 0; {
		if time.Now().After(limit) {
			t.Fatal("lavori rimasti", pending())
		}
		wait := time.Duration(5+rand.IntN(60)) * time.Millisecond
		if rand.IntN(3) == 0 {
			wait += 500 * time.Millisecond // su un Mac carico qualche lavoro deve pur finire
		}
		ctx, cancel := context.WithTimeout(t.Context(), wait)
		if err := New(s, saves(s, nil), Options{Poll: time.Millisecond}).Run(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
	}
	list, err := s.Jobs(total)
	if err != nil {
		t.Fatal(err)
	}
	var finished int64
	for _, j := range list {
		if j.Status == store.JobDone {
			finished++
		}
	}
	if got := commits(t, s); got != finished || finished == 0 {
		t.Fatalf("%d salvataggi per %d lavori finiti", got, finished)
	}
}

// Un annullamento accettato vale anche se il server si ferma prima del motore.
func TestCancelSurvivesStop(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	j := addJob(t, s, store.LaneCloud)
	var calls atomic.Int32
	// Scenario B: il lavoro risultava in corso quando il server è morto.
	if _, _, err := s.NextJob(t.Context(), j.Lane); err != nil {
		t.Fatal(err)
	}
	done := make(chan store.Job, 2)
	exec := func(context.Context, store.Job) (string, error) { calls.Add(1); return "ex", nil }
	o := Options{Poll: time.Millisecond, Done: func(j store.Job) { done <- j }}
	q := New(s, exec, o)
	if got, err := q.Cancel(j.ID); err != nil || got.Status != store.JobRunning || !got.CancelRequested {
		t.Fatal(got, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := q.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Job(j.ID); err != nil || got.Status != store.JobCancelled || calls.Load() != 0 || (<-done).ID != j.ID {
		t.Fatal(got, calls.Load(), err)
	}
	// Scenario A: annullamento e poi arresto, con il motore ancora al lavoro.
	if again, err := s.RetryJob(j.ID); err != nil || again.CancelRequested {
		t.Fatal(again, err)
	}
	job, msg, err := s.NextJob(t.Context(), j.Lane)
	if err != nil || job.ID != j.ID {
		t.Fatal(job, err)
	}
	life, stop := context.WithCancel(t.Context())
	q = New(s, func(ctx context.Context, job store.Job) (string, error) {
		if _, err := q.Cancel(job.ID); err != nil {
			t.Error(err)
		}
		stop()
		return "", ctx.Err()
	}, o)
	if err = q.run(life, j.Lane, job, msg); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Job(j.ID); err != nil || got.Status != store.JobCancelled {
		t.Fatal(got, err)
	}
}

// occupied restituisce un vero errore di lock le prime volte.
type occupied struct {
	*store.Store
	err         error
	next, close atomic.Int32
}

func (o *occupied) NextJob(ctx context.Context, lane string) (store.Job, string, error) {
	if o.next.Add(1) <= 2 {
		return store.Job{}, "", o.err
	}
	return o.Store.NextJob(ctx, lane)
}
func (o *occupied) EndJobWithResult(id, lane, message, status, exchange, reason string) (store.Job, error) {
	if o.close.Add(1) <= 2 {
		return store.Job{}, o.err
	}
	return o.Store.EndJobWithResult(id, lane, message, status, exchange, reason)
}

func TestBusyArchive(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	var conns [2]*sql.DB
	for i := range conns {
		db, err := sql.Open("sqlite", filepath.Join(s.Dir(), "harness.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		conns[i] = db
	}
	if _, err := conns[0].Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	_, busy := conns[1].Exec("BEGIN IMMEDIATE")
	if _, err := conns[0].Exec("ROLLBACK"); err != nil || !store.Busy(busy) || store.Busy(errors.New("altro")) {
		t.Fatal(busy, err)
	}
	j := addJob(t, s, store.LaneLocal)
	o := &occupied{Store: s, err: busy}
	var calls atomic.Int32
	q := New(s, func(context.Context, store.Job) (string, error) { calls.Add(1); return envelope.NewID("ex"), nil }, Options{Poll: time.Millisecond})
	q.s = o
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- q.Run(ctx) }()
	waitStatus(t, s, j.ID, store.JobDone)
	cancel()
	if err := <-errc; err != nil || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}
