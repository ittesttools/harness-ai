package queue

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"harness/internal/store"
)

// Exec esegue un lavoro e restituisce l'ID dello scambio.
type Exec func(ctx context.Context, job store.Job) (exchangeID string, err error)

type Options struct {
	Cloud     int
	Attempts  int
	Poll      time.Duration
	Backoff   func(attempt int) time.Duration
	Retryable func(error) bool
	Reason    func(error) string
	Done      func(store.Job)
}

const (
	maxCloud  = 8
	keepAlive = 20 * time.Second
)

func (o Options) withDefaults() Options {
	if o.Cloud <= 0 {
		o.Cloud = 2
	}
	if o.Cloud > maxCloud {
		o.Cloud = maxCloud
	}
	if o.Attempts <= 0 {
		o.Attempts = 3
	}
	if o.Poll <= 0 {
		o.Poll = 500 * time.Millisecond
	}
	if o.Backoff == nil {
		o.Backoff = func(attempt int) time.Duration {
			d := 10 * time.Second
			for i := 1; i < attempt; i++ {
				d *= 4
				if d >= 10*time.Minute {
					return 10 * time.Minute
				}
			}
			return d
		}
	}
	if o.Retryable == nil {
		o.Retryable = func(error) bool { return false }
	}
	if o.Reason == nil {
		o.Reason = func(err error) string { return err.Error() }
	}
	return o
}

// archive è la parte di store.Store usata dalla coda. I test la sostituiscono
// per simulare un archivio occupato.
type archive interface {
	Job(id string) (store.Job, error)
	NextJob(ctx context.Context, lane string) (store.Job, string, error)
	KeepJob(ctx context.Context, lane, message string) error
	EndJobWithResult(id, lane, message, status, exchange, reason string) (store.Job, error)
	WaitJob(job store.Job, wait *store.EngineWait) error
	DelayJob(id, lane, message, reason string, wait time.Duration) error
	CancelJob(id string) (store.Job, error)
	RecoverJobsWithFailures() ([]store.Job, error)
}

type Queue struct {
	s    archive
	exec Exec
	o    Options

	wake    []chan struct{}
	mu      sync.Mutex
	running map[string]context.CancelFunc
	pending map[string]bool
}

func New(s *store.Store, exec Exec, o Options) *Queue {
	o = o.withDefaults()
	wake := make([]chan struct{}, o.Cloud+1)
	for i := range wake {
		wake[i] = make(chan struct{}, 1)
	}
	return &Queue{
		s:       s,
		exec:    exec,
		o:       o,
		wake:    wake,
		running: map[string]context.CancelFunc{},
		pending: map[string]bool{},
	}
}

// Wake sveglia subito i lavoratori dopo un inserimento.
func (q *Queue) Wake() {
	for _, w := range q.wake {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// Run avvia un lavoratore per la corsia local e Cloud per la corsia cloud.
func (q *Queue) Run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	var closed []store.Job
	err := patient(ctx, func() (err error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		if closed, err = q.s.RecoverJobsWithFailures(); err == nil {
			clear(q.pending)
		}
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	for _, job := range closed {
		q.notify(job)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, len(q.wake))
	for i, w := range q.wake {
		lane := store.LaneLocal
		if i > 0 {
			lane = store.LaneCloud
		}
		wg.Add(1)
		go func(lane string, w <-chan struct{}) {
			defer wg.Done()
			if err := q.worker(ctx, lane, w); err != nil {
				errs <- err
				cancel()
			}
		}(lane, w)
	}
	wg.Wait()
	close(errs)
	return <-errs
}

func (q *Queue) worker(ctx context.Context, lane string, wake <-chan struct{}) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		var job store.Job
		var msg string
		err := patient(ctx, func() (err error) {
			job, msg, err = q.s.NextJob(ctx, lane)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if job.ID == "" {
			select {
			case <-ctx.Done():
				return nil
			case <-wake:
			case <-time.After(q.o.Poll):
			}
			continue
		}
		if err := q.run(ctx, lane, job, msg); err != nil {
			return err
		}
	}
}

// patient ripete un'operazione finché un altro processo tiene occupato
// l'archivio. Un blocco passeggero non deve fermare il server.
func patient(ctx context.Context, fn func() error) error {
	for wait := 50 * time.Millisecond; ; wait = min(2*wait, 5*time.Second) {
		err := fn()
		if !store.Busy(err) {
			return err
		}
		slog.Warn("archivio occupato, nuovo tentativo", "component", "coda", store.Logged(err))
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

// outcome è l'esito di un tentativo, prima di confrontarlo con l'archivio.
type outcome struct {
	status, exchange, reason string
	wait                     time.Duration
	blocked                  *store.EngineWait
}

func (q *Queue) run(ctx context.Context, lane string, job store.Job, msg string) error {
	jctx, cancel := context.WithCancel(ctx)
	defer cancel()
	q.mu.Lock()
	q.running[job.ID] = cancel
	if q.pending[job.ID] {
		delete(q.pending, job.ID)
		cancel()
	}
	q.mu.Unlock()

	result := outcome{status: store.JobDone}
	var execErr error
	if jctx.Err() == nil {
		// Prima di cambiare stato attendi anche l'ultimo rinnovo del messaggio.
		stop := make(chan struct{})
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			t := time.NewTicker(keepAlive)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-jctx.Done():
					return
				case <-t.C:
					// Un messaggio scaduto non fa ripartire un lavoro in corso.
					if err := q.s.KeepJob(jctx, lane, msg); err != nil && jctx.Err() == nil {
						slog.Warn("rinnovo del lavoro non riuscito", "component", "coda", "job", job.ID, store.Logged(err))
					}
				}
			}
		}()
		result.exchange, execErr = q.call(jctx, job)
		close(stop)
		<-stopped
	}
	if execErr != nil && jctx.Err() == nil {
		result = outcome{status: store.JobFailed}
		if errors.As(execErr, &result.blocked) {
			result.status = store.JobQueued
		} else if errors.Is(execErr, errPanic) {
			result.reason = errPanic.Error()
		} else {
			result.reason = q.o.Reason(execErr)
			if job.Attempts < q.o.Attempts && q.o.Retryable(execErr) {
				result.status = store.JobQueued
				result.wait = q.o.Backoff(job.Attempts)
			}
		}
	}
	var final store.Job
	err := patient(ctx, func() (err error) {
		final, err = q.settle(ctx, jctx, job, msg, result)
		return err
	})
	switch {
	case final.Status == store.JobFailed:
		slog.Warn("lavoro fallito", "component", "coda", "job", job.ID, "engine", job.Engine, store.Logged(execErr))
	case final.ID != "":
		slog.Info("lavoro concluso: "+final.Status, "component", "coda", "job", job.ID, "engine", job.Engine, "exchange", final.ExchangeID)
	case execErr != nil:
		slog.Info("lavoro rimandato", "component", "coda", "job", job.ID, "engine", job.Engine, store.Logged(execErr))
	}
	if final.ID != "" {
		q.notify(final)
	}
	if store.Busy(err) {
		return nil // il server si ferma: il lavoro resta running per il prossimo avvio
	}
	return err
}

// settle chiude il tentativo e restituisce il lavoro se è concluso. Cancel deve
// osservare lo stesso stato: tutto avviene sotto il mutex, senza funzioni del chiamante.
func (q *Queue) settle(ctx, jctx context.Context, job store.Job, msg string, r outcome) (final store.Job, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer func() {
		// Dopo l'unlock un altro lavoratore può già riprendere lo stesso lavoro.
		if !store.Busy(err) {
			delete(q.running, job.ID)
		}
	}()
	now, err := q.s.Job(job.ID)
	if err != nil {
		return store.Job{}, err
	}
	if now.Status == store.JobDone {
		// Lo ha chiuso il commit dello scambio: nessun arresto o annullamento
		// arrivato dopo può cambiarlo.
		return now, nil
	}
	switch {
	case now.CancelRequested, jctx.Err() != nil && ctx.Err() == nil:
		r = outcome{status: store.JobCancelled, reason: "Annullato"}
	case ctx.Err() != nil:
		return store.Job{}, nil // resta running per il prossimo avvio
	case r.blocked != nil:
		return store.Job{}, q.s.WaitJob(job, r.blocked)
	case r.status == store.JobQueued:
		return store.Job{}, q.s.DelayJob(job.ID, job.Lane, msg, r.reason, r.wait)
	}
	return q.s.EndJobWithResult(job.ID, job.Lane, msg, r.status, r.exchange, r.reason)
}

var errPanic = errors.New("errore interno")

// call esegue exec trasformando un panic in errore del lavoro.
func (q *Queue) call(ctx context.Context, job store.Job) (exchangeID string, err error) {
	defer func() {
		if recover() != nil {
			exchangeID = ""
			err = errPanic
		}
	}()
	return q.exec(ctx, job)
}

func (q *Queue) notify(job store.Job) {
	if q.o.Done != nil {
		q.o.Done(job)
	}
}

// Cancel annulla un lavoro in coda o in esecuzione.
func (q *Queue) Cancel(id string) (store.Job, error) {
	q.mu.Lock()
	job, err := q.s.CancelJob(id)
	if err == nil && job.Status == store.JobRunning {
		if cancel := q.running[id]; cancel != nil {
			cancel()
		} else {
			// NextJob ha già fatto il commit, ma run non è ancora entrato.
			q.pending[id] = true
		}
	}
	q.mu.Unlock()
	if err == nil && job.Status == store.JobCancelled {
		q.notify(job)
	}
	return job, err
}
