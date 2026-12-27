package queue

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"harness/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func addJob(t *testing.T, s *store.Store, lane string) store.Job {
	t.Helper()
	j, err := s.AddJob(store.Job{
		Project: store.DefaultProject,
		Lane:    lane,
		Title:   "lavoro",
		Engine:  "mock",
		Request: json.RawMessage(`{"prompt":"ciao"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func waitStatus(t *testing.T, s *store.Store, id, status string) store.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, err := s.Job(id)
		if err == nil && j.Status == status {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("il lavoro %s non raggiunge lo stato %s", id, status)
	return store.Job{}
}

func runQueue(t *testing.T, s *store.Store, exec Exec, o Options) (context.CancelFunc, <-chan error) {
	t.Helper()
	o.Poll = 5 * time.Millisecond
	o.Backoff = func(int) time.Duration { return time.Millisecond }
	q := New(s, exec, o)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	errc := make(chan error, 1)
	go func() { errc <- q.Run(ctx); close(errc) }()
	t.Cleanup(func() { cancel(); <-errc })
	return cancel, errc
}

// stopRunning avvia una coda con exec bloccante e la arresta con il lavoro in corso.
func stopRunning(t *testing.T, s *store.Store, id string) {
	t.Helper()
	started := make(chan struct{}, 1)
	exec := func(ctx context.Context, job store.Job) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "ex", nil
	}
	cancel, errc := runQueue(t, s, exec, Options{})
	select {
	case <-started:
	case err := <-errc:
		t.Fatal("coda terminata prima di exec", err)
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	waitStatus(t, s, id, store.JobRunning)
}

func TestCorsie(t *testing.T) {
	s := newStore(t)
	var mu sync.Mutex
	active := map[string]int{}
	peak := map[string]int{}
	cloud := make(chan struct{})
	done := make(chan store.Job, 4)
	exec := func(ctx context.Context, job store.Job) (string, error) {
		mu.Lock()
		active[job.Lane]++
		if active[job.Lane] > peak[job.Lane] {
			peak[job.Lane] = active[job.Lane]
		}
		if job.Lane == store.LaneCloud && active[job.Lane] == 2 {
			close(cloud)
		}
		mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-cloud:
		}
		mu.Lock()
		active[job.Lane]--
		mu.Unlock()
		return "ex-" + job.ID, nil
	}
	for i := 0; i < 2; i++ {
		addJob(t, s, store.LaneLocal)
	}
	for i := 0; i < 2; i++ {
		addJob(t, s, store.LaneCloud)
	}
	cancel, errc := runQueue(t, s, exec, Options{Done: func(j store.Job) { done <- j }})
	for range 4 {
		select {
		case j := <-done:
			if j.Status != store.JobDone || j.ExchangeID != "ex-"+j.ID || len(j.Request) == 0 {
				t.Fatal(j)
			}
		case err := <-errc:
			t.Fatal("lavori non conclusi", err)
		}
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if peak[store.LaneLocal] != 1 {
		t.Fatalf("lavori locali in parallelo: %d", peak[store.LaneLocal])
	}
	if peak[store.LaneCloud] < 2 {
		t.Fatalf("lavori cloud non in parallelo: %d", peak[store.LaneCloud])
	}
}

func TestTentativi(t *testing.T) {
	errRetry := errors.New("ripetibile")
	s := newStore(t)
	var mu sync.Mutex
	n := 0
	exec := func(ctx context.Context, job store.Job) (string, error) {
		mu.Lock()
		n++
		c := n
		mu.Unlock()
		if c < 3 {
			return "", errRetry
		}
		return "ex-ok", nil
	}
	cancel, errc := runQueue(t, s, exec, Options{
		Retryable: func(err error) bool { return errors.Is(err, errRetry) },
	})
	a := addJob(t, s, store.LaneLocal)
	got := waitStatus(t, s, a.ID, store.JobDone)
	if got.Attempts != 3 || got.ExchangeID != "ex-ok" {
		t.Fatalf("esito %+v", got)
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}

	s2 := newStore(t)
	cancel2, errc2 := runQueue(t, s2, func(ctx context.Context, job store.Job) (string, error) {
		return "", errors.New("grave")
	}, Options{})
	b := addJob(t, s2, store.LaneLocal)
	got2 := waitStatus(t, s2, b.ID, store.JobFailed)
	if got2.Attempts != 1 || got2.Error != "grave" {
		t.Fatalf("esito %+v", got2)
	}
	cancel2()
	if err := <-errc2; err != nil {
		t.Fatal(err)
	}
}

func TestAnnullamento(t *testing.T) {
	s := newStore(t)
	done := make(chan store.Job, 3)
	started := make(chan struct{}, 1)
	exec := func(ctx context.Context, job store.Job) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		return "ex", nil
	}
	q := New(s, exec, Options{Poll: 5 * time.Millisecond, Done: func(j store.Job) { done <- j }})
	queued := addJob(t, s, store.LaneLocal)
	if got, err := q.Cancel(queued.ID); err != nil || got.Status != store.JobCancelled {
		t.Fatal(got, err)
	}
	select {
	case got := <-done:
		if got.ID != queued.ID || got.Status != store.JobCancelled {
			t.Fatal(got)
		}
	default:
		t.Fatal("annullamento in coda non notificato")
	}
	running := addJob(t, s, store.LaneLocal)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	errc := make(chan error, 1)
	go func() { errc <- q.Run(ctx); close(errc) }()
	defer func() { cancel(); <-errc }()
	select {
	case <-started:
	case err := <-errc:
		t.Fatal("lavoro non avviato", err)
	}
	if _, err := q.Cancel(running.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.ID != running.ID || got.Status != store.JobCancelled || got.Error != "Annullato" {
			t.Fatal(got)
		}
	case err := <-errc:
		t.Fatal("annullamento non notificato", err)
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestCancelPrimaDiExec(t *testing.T) {
	s := newStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	calls := 0
	q := New(s, func(context.Context, store.Job) (string, error) {
		calls++
		return "ex", nil
	}, Options{})
	for _, beforeClaim := range []bool{true, false} {
		j := addJob(t, s, store.LaneLocal)
		claim := func() (store.Job, string) {
			t.Helper()
			job, msg, err := s.NextJob(ctx, j.Lane)
			if err != nil || job.ID != j.ID {
				t.Fatal(job, err)
			}
			return job, msg
		}
		if beforeClaim {
			if _, err := q.Cancel(j.ID); err != nil {
				t.Fatal(err)
			}
		} else {
			// Finestra esatta fra il commit di NextJob e la registrazione.
			job, msg := claim()
			for range 2 {
				if _, err := q.Cancel(j.ID); err != nil {
					t.Fatal(err)
				}
			}
			q.run(ctx, j.Lane, job, msg)
		}
		if got, err := s.Job(j.ID); err != nil || got.Status != store.JobCancelled || calls != 0 {
			t.Fatal(got, calls, err)
		}
		if _, err := s.RetryJob(j.ID); err != nil {
			t.Fatal(err)
		}
		job, msg := claim()
		q.run(ctx, j.Lane, job, msg)
		if got, err := s.Job(j.ID); err != nil || got.Status != store.JobDone || calls != 1 {
			t.Fatal(got, calls, err)
		}
		calls = 0
	}
}

func TestCancelDuranteEsito(t *testing.T) {
	s := newStore(t)
	j := addJob(t, s, store.LaneCloud)
	var q *Queue
	q = New(s, func(context.Context, store.Job) (string, error) {
		return "", errors.New("temporaneo")
	}, Options{Retryable: func(error) bool {
		if _, err := q.Cancel(j.ID); err != nil {
			t.Error(err)
		}
		return true
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	job, msg, err := s.NextJob(ctx, j.Lane)
	if err != nil {
		t.Fatal(err)
	}
	q.run(ctx, j.Lane, job, msg)
	if got, err := s.Job(j.ID); err != nil || got.Status != store.JobCancelled {
		t.Fatal(got, err)
	}
}

func TestRipresaDopoArresto(t *testing.T) {
	s := newStore(t)
	a := addJob(t, s, store.LaneLocal)
	stopRunning(t, s, a.ID)

	ok := func(ctx context.Context, job store.Job) (string, error) { return "ex-ok", nil }
	cancel, errc := runQueue(t, s, ok, Options{})
	got := waitStatus(t, s, a.ID, store.JobDone)
	if got.Interruptions != 1 || got.ExchangeID != "ex-ok" {
		t.Fatalf("esito %+v", got)
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}

	b := addJob(t, s, store.LaneLocal)
	stopRunning(t, s, b.ID)
	stopRunning(t, s, b.ID)
	done := make(chan store.Job, 1)
	cancel2, errc2 := runQueue(t, s, ok, Options{Done: func(j store.Job) { done <- j }})
	got = waitStatus(t, s, b.ID, store.JobFailed)
	if got.Attempts != 2 || got.Interruptions != 1 || got.Error != "Interrotto due volte dal riavvio" {
		t.Fatalf("motivo %q", got.Error)
	}
	cancel2()
	if err := <-errc2; err != nil {
		t.Fatal(err)
	}
	select {
	case j := <-done:
		if j.ID != b.ID || j.Error != got.Error || j.Status != store.JobFailed {
			t.Fatal(j)
		}
	default:
		t.Fatal("seconda interruzione non notificata")
	}
}

func TestPanic(t *testing.T) {
	s := newStore(t)
	var mu sync.Mutex
	first := true
	exec := func(ctx context.Context, job store.Job) (string, error) {
		mu.Lock()
		f := first
		first = false
		mu.Unlock()
		if f {
			panic("boom")
		}
		return "ex-ok", nil
	}
	cancel, errc := runQueue(t, s, exec, Options{})
	a := addJob(t, s, store.LaneLocal)
	b := addJob(t, s, store.LaneLocal)
	got := waitStatus(t, s, a.ID, store.JobFailed)
	if got.Error != "errore interno" {
		t.Fatalf("motivo %q", got.Error)
	}
	waitStatus(t, s, b.ID, store.JobDone)
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestRetry(t *testing.T) {
	s := newStore(t)
	cancel, errc := runQueue(t, s, func(ctx context.Context, job store.Job) (string, error) {
		return "", errors.New("grave")
	}, Options{})
	j := addJob(t, s, store.LaneLocal)
	waitStatus(t, s, j.ID, store.JobFailed)
	cancel()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	again, err := s.RetryJob(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Status != store.JobQueued || again.Attempts != 0 || again.Error != "" {
		t.Fatalf("esito %+v", again)
	}
	cancel2, errc2 := runQueue(t, s, func(ctx context.Context, job store.Job) (string, error) {
		return "ex-ok", nil
	}, Options{})
	got := waitStatus(t, s, j.ID, store.JobDone)
	if got.ExchangeID != "ex-ok" {
		t.Fatalf("esito %+v", got)
	}
	cancel2()
	if err := <-errc2; err != nil {
		t.Fatal(err)
	}
}
