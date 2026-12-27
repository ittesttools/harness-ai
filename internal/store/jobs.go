package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"maragu.dev/goqite"

	"harness/internal/envelope"
)

// Stati dei lavori.
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobDone      = "done"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
)

// Rifiuti dovuti allo stato del lavoro, che può cambiare tra lettura e azione.
var (
	ErrJobEnded   error = &Fault{"job_ended", "il lavoro è già concluso"}
	ErrJobRetry   error = &Fault{"job_retry", "si riprovano solo i lavori falliti o annullati"}
	errJobStopped error = &Fault{"job_stopped", "lavoro annullato o non più in esecuzione"}
)

// Corsie: una coda goqite per corsia, con nome uguale alla corsia.
const (
	LaneLocal = "local"
	LaneCloud = "cloud"
)

const (
	jobTimeout = 60 * time.Second
	jobLimit   = 100
	jobMax     = 500
)

// Job è un lavoro di analisi in coda.
type Job struct {
	ID            string          `json:"id"`
	Project       string          `json:"project"`
	Status        string          `json:"status"`
	Request       json.RawMessage `json:"request,omitempty"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
	Attempts      int             `json:"attempts"`
	Error         string          `json:"error,omitempty"`
	Lane          string          `json:"lane"`
	Title         string          `json:"title"`
	Engine        string          `json:"engine"`
	ExchangeID    string          `json:"exchange_id,omitempty"`
	Interruptions int             `json:"interruptions"`
	// CancelRequested resta vero finché chi esegue il lavoro non lo ferma.
	CancelRequested bool `json:"cancel_requested,omitempty"`
	// Waited è l'attesa dall'ultimo ingresso in coda, nota solo a chi lo esegue.
	Waited time.Duration `json:"-"`
}

func (s *Store) queue(lane string) (*goqite.Queue, error) {
	if lane != LaneLocal && lane != LaneCloud {
		return nil, fmt.Errorf("corsia sconosciuta: %q", lane)
	}
	return goqite.New(goqite.NewOpts{DB: s.db, MaxReceive: 1000000, Name: lane, Timeout: jobTimeout}), nil
}

const jobColumns = `id, project, status, created_at, updated_at, attempts, coalesce(error,''), lane, title, engine, coalesce(exchange_id,''), interruptions, cancel_requested`

func scanJob(row scanner) (Job, error) {
	var j Job
	var req string
	err := row.Scan(&j.ID, &j.Project, &j.Status, &j.CreatedAt, &j.UpdatedAt, &j.Attempts,
		&j.Error, &j.Lane, &j.Title, &j.Engine, &j.ExchangeID, &j.Interruptions, &j.CancelRequested, &req)
	if err != nil {
		return Job{}, err
	}
	if req != "" {
		j.Request = json.RawMessage(req)
	}
	return j, nil
}

func jobInTx(tx *sql.Tx, id string) (Job, error) {
	return scanJob(tx.QueryRow(`SELECT `+jobColumns+`, request FROM jobs WHERE id=?`, id))
}

func sendJob(tx *sql.Tx, q *goqite.Queue, id string, delay time.Duration) error {
	return q.SendTx(context.Background(), tx, goqite.Message{Body: []byte(id), Delay: delay})
}

// Elimina anche eventuali duplicati, che altrimenti aggirerebbero il ritardo.
func deleteJobMessages(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`DELETE FROM goqite WHERE queue IN (?,?) AND CAST(body AS TEXT)=?`, LaneLocal, LaneCloud, id)
	return err
}

// AddJob inserisce un lavoro in coda e pubblica il messaggio nella sua corsia.
func (s *Store) AddJob(j Job) (Job, error) {
	if len(j.Request) == 0 {
		return Job{}, errors.New("la richiesta è vuota")
	}
	if !json.Valid(j.Request) {
		return Job{}, errors.New("richiesta non valida")
	}
	q, err := s.queue(j.Lane)
	if err != nil {
		return Job{}, err
	}
	j.ID = envelope.NewID("jb")
	j.Status = JobQueued
	j.Attempts = 0
	j.Interruptions = 0
	j.CancelRequested = false
	j.Error = ""
	j.ExchangeID = ""
	j.CreatedAt = now()
	j.UpdatedAt = j.CreatedAt
	err = s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO jobs(id, project, status, request, created_at, updated_at, attempts, error, lane, title, engine, exchange_id, interruptions)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,'',0)`,
			j.ID, j.Project, j.Status, string(j.Request), j.CreatedAt, j.UpdatedAt, j.Attempts, j.Error, j.Lane, j.Title, j.Engine)
		if err != nil {
			return err
		}
		return sendJob(tx, q, j.ID, 0)
	})
	if err != nil {
		return Job{}, err
	}
	return j, nil
}

// Jobs elenca i lavori dal più recente, senza il corpo della richiesta.
func (s *Store) Jobs(limit int) ([]Job, error) { return s.JobsFor(nil, limit) }

// noRequest prende il posto della richiesta di un lavoro riuscito: il testo
// resta solo nello scambio, che ha le sue regole di accesso e di scarto.
const noRequest = "{}"

// jobVisible, dopo hiddenNodes, è vera se i progetti in ?1 possono vedere il
// lavoro con tutto ciò che usa: scambio prodotto, scambio da rilanciare e
// allegati. Un lavoro di cui non si conosce più l'origine resta nascosto.
const jobVisible = `(json_array_length(?1)=0 OR project IN (SELECT value FROM json_each(?1))
 AND (exchange_id<>'' OR request<>'` + noRequest + `')
 AND (exchange_id='' OR exchange_id IN (SELECT id FROM nodes) AND exchange_id NOT IN (SELECT id FROM hidden))
 AND NOT EXISTS (SELECT 1 FROM (SELECT json_extract(request,'$.parent') AS used
  UNION ALL SELECT value FROM json_each(request,'$.request.file_ids'))
  WHERE used<>'' AND (used NOT IN (SELECT id FROM nodes) OR used IN (SELECT id FROM hidden))))`

// JobsFor elenca i lavori visibili ai progetti: il limite vale dopo il filtro.
func (s *Store) JobsFor(projects []string, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = jobLimit
	}
	if limit > jobMax {
		limit = jobMax
	}
	rows, err := s.db.Query(hiddenNodes+`SELECT `+jobColumns+`, '' FROM jobs WHERE `+jobVisible+`
		ORDER BY created_at DESC, id DESC LIMIT ?2`, jsonList(projects), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Job legge un lavoro completo, con la richiesta.
func (s *Store) Job(id string) (Job, error) { return s.JobFor(nil, id) }

// JobFor è come Job, ma per i progetti che non lo vedono il lavoro non esiste.
func (s *Store) JobFor(projects []string, id string) (Job, error) {
	return scanJob(s.db.QueryRow(hiddenNodes+`SELECT `+jobColumns+`, request FROM jobs WHERE id=?2 AND `+jobVisible, jsonList(projects), id))
}

// NextJob prende un messaggio dalla corsia: se il lavoro è ancora in coda lo
// porta a running e restituisce lavoro e ID del messaggio. Coda vuota: Job{} e nil.
func (s *Store) NextJob(ctx context.Context, lane string) (Job, string, error) {
	q, err := s.queue(lane)
	if err != nil {
		return Job{}, "", err
	}
	var job Job
	var msg string
	err = s.write(func(tx *sql.Tx) error {
		// Un'attesa decisa con l'orologio avanti va riesaminata subito.
		if _, err := tx.Exec(`UPDATE goqite SET timeout='' WHERE received=0 AND timeout<>'' AND CAST(body AS TEXT) IN
			(SELECT id FROM jobs WHERE wait_engine<>'' AND status='queued' AND updated_at>?)`, time.Now().Add(clockSlack).UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		for {
			m, err := q.ReceiveTx(ctx, tx)
			if err != nil {
				return err
			}
			if m == nil {
				return nil
			}
			id := string(m.Body)
			j, err := jobInTx(tx, id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if j.Status != JobQueued || j.Lane != lane {
				if err := q.DeleteTx(ctx, tx, m.ID); err != nil {
					return err
				}
				continue
			}
			state, err := currentState(tx, j.Engine)
			if err != nil {
				return err
			}
			var wait *EngineWait
			if errors.As(state.Wait(j.Engine), &wait) {
				// Solo una scelta automatica con ripiego richiede ancora il router.
				var fallback bool
				if err = tx.QueryRow(`SELECT coalesce(json_extract(request,'$.automatic'),0) AND coalesce(fallback_engine,'')<>'' FROM jobs JOIN projects ON jobs.project=projects.id WHERE jobs.id=?`, id).Scan(&fallback); err != nil {
					return err
				}
				if !fallback {
					if err = parkJob(tx, q, j.ID, wait); err != nil {
						return err
					}
					continue
				}
			}
			if since, err := time.Parse(time.RFC3339Nano, j.UpdatedAt); err == nil {
				j.Waited = max(0, time.Since(since))
			}
			ts := now()
			if err := tx.QueryRow(`UPDATE jobs SET wait_engine='',error=iif(wait_engine<>'','',error),status=?,attempts=attempts+1,updated_at=?
 WHERE id=? RETURNING coalesce(error,'')`, JobRunning, ts, id).Scan(&j.Error); err != nil {
				return err
			}
			j.Status = JobRunning
			j.Attempts++
			j.UpdatedAt = ts
			job = j
			msg = string(m.ID)
			return nil
		}
	})
	if err != nil {
		return Job{}, "", err
	}
	return job, msg, nil
}

// KeepJob prolunga il messaggio di 60 secondi.
func (s *Store) KeepJob(ctx context.Context, lane, message string) error {
	q, err := s.queue(lane)
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		return q.ExtendTx(ctx, tx, goqite.ID(message), jobTimeout)
	})
}

// finishJob chiude il lavoro nella transazione che salva il suo scambio: tra i
// due non esiste un istante in cui un arresto possa farlo ripetere.
func finishJob(tx *sql.Tx, id, transaction, exchange string) error {
	res, err := tx.Exec(`UPDATE jobs SET status=?, request=?, exchange_id=?, transaction_id=?, error='', updated_at=?
		WHERE id=? AND status=? AND cancel_requested=0`, JobDone, noRequest, exchange, transaction, now(), id, JobRunning)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.Join(errJobStopped, err)
	}
	return deleteJobMessages(tx, id)
}

// EndJob chiude un lavoro in esecuzione e cancella sempre il messaggio.
func (s *Store) EndJob(id, lane, message, status, exchange, reason string) error {
	_, err := s.EndJobWithResult(id, lane, message, status, exchange, reason)
	return err
}

// EndJobWithResult rilegge l'esito nella stessa transazione, prima che un
// altro processo possa rimettere il lavoro in coda con RetryJob.
func (s *Store) EndJobWithResult(id, lane, message, status, exchange, reason string) (Job, error) {
	switch status {
	case JobDone, JobFailed, JobCancelled:
	default:
		return Job{}, fmt.Errorf("stato non valido: %q", status)
	}
	q, err := s.queue(lane)
	if err != nil {
		return Job{}, err
	}
	var out Job
	err = s.write(func(tx *sql.Tx) error {
		// Un lavoro fallito o annullato tiene la richiesta: serve a riprovarlo.
		j, err := scanJob(tx.QueryRow(`UPDATE jobs SET status=?, request=iif(?=?,?,request), exchange_id=?, error=?, updated_at=?
			WHERE id=? AND lane=? AND status=? RETURNING `+jobColumns+`, request`,
			status, status, JobDone, noRequest, exchange, reason, now(), id, lane, JobRunning))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		out = j
		return q.DeleteTx(context.Background(), tx, goqite.ID(message))
	})
	if err != nil {
		return Job{}, err
	}
	return out, nil
}

// DelayJob rimanda un lavoro in esecuzione: torna in coda con un nuovo messaggio.
// Se intanto ne è stato chiesto l'annullamento, lo chiude.
func (s *Store) DelayJob(id, lane, message, reason string, wait time.Duration) error {
	q, err := s.queue(lane)
	if err != nil {
		return err
	}
	if wait < 0 {
		return errors.New("ritardo negativo")
	}
	return s.write(func(tx *sql.Tx) error {
		var status string
		err := tx.QueryRow(`UPDATE jobs SET status=iif(cancel_requested,?,?), error=iif(cancel_requested,?,?), updated_at=?
			WHERE id=? AND lane=? AND status=? RETURNING status`,
			JobCancelled, JobQueued, cancelledText, reason, now(), id, lane, JobRunning).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := deleteJobMessages(tx, id); err != nil || status == JobCancelled {
			return err
		}
		return sendJob(tx, q, id, wait)
	})
}

const cancelledText = "Annullato"

// CancelJob annulla un lavoro in coda. Per uno in esecuzione conserva la
// richiesta, che vale anche dopo un arresto: fermarlo spetta a chi lo esegue.
func (s *Store) CancelJob(id string) (Job, error) {
	var out Job
	err := s.write(func(tx *sql.Tx) error {
		j, err := jobInTx(tx, id)
		if err != nil {
			return err
		}
		switch j.Status {
		case JobQueued:
			out, err = scanJob(tx.QueryRow(`UPDATE jobs SET wait_engine='',status=?, error=?, updated_at=? WHERE id=?
				RETURNING `+jobColumns+`, request`, JobCancelled, cancelledText, now(), id))
			if err != nil {
				return err
			}
			return deleteJobMessages(tx, id)
		case JobRunning:
			_, err = tx.Exec("UPDATE jobs SET cancel_requested=1 WHERE id=?", id)
			out = j
			out.CancelRequested = true
			return err
		}
		return ErrJobEnded
	})
	if err != nil {
		return Job{}, err
	}
	return out, nil
}

// RetryJob rimette in coda un lavoro fallito o annullato, senza controlli su
// chi lo chiede: per una persona usare la rotta o il comando, che li fanno.
func (s *Store) RetryJob(id string) (Job, error) { return s.RetryJobWith(id, nil) }

// RetryJobWith sostituisce anche la richiesta, con identità e consenso di chi
// riprova. Una richiesta vuota lascia quella che c'è.
func (s *Store) RetryJobWith(id string, request json.RawMessage) (Job, error) {
	if len(request) > 0 && !json.Valid(request) {
		return Job{}, errors.New("richiesta non valida")
	}
	var out Job
	err := s.write(func(tx *sql.Tx) error {
		j, err := jobInTx(tx, id)
		if err != nil {
			return err
		}
		if j.Status != JobFailed && j.Status != JobCancelled {
			return ErrJobRetry
		}
		q, err := s.queue(j.Lane)
		if err != nil {
			return err
		}
		if len(request) > 0 {
			j.Request = request
		}
		ts := now()
		if _, err := tx.Exec(`UPDATE jobs SET status=?, request=?, attempts=0, interruptions=0, cancel_requested=0, error='', exchange_id='', transaction_id=NULL, updated_at=? WHERE id=?`, JobQueued, string(j.Request), ts, id); err != nil {
			return err
		}
		if err := deleteJobMessages(tx, id); err != nil {
			return err
		}
		if err := sendJob(tx, q, id, 0); err != nil {
			return err
		}
		j.Status = JobQueued
		j.Attempts = 0
		j.Interruptions = 0
		j.CancelRequested = false
		j.Error = ""
		j.ExchangeID = ""
		j.UpdatedAt = ts
		out = j
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return out, nil
}

// RecoverJobs riprende i lavori interrotti da un arresto e rinvia i messaggi mancanti.
func (s *Store) RecoverJobs() error {
	_, err := s.RecoverJobsWithFailures()
	return err
}

// RecoverJobsWithFailures restituisce alla coda i lavori da notificare dopo il
// commit: quelli annullati prima dell'arresto e quelli interrotti due volte.
func (s *Store) RecoverJobsWithFailures() ([]Job, error) {
	var closed []Job
	err := s.write(func(tx *sql.Tx) error {
		// Le versioni precedenti lasciavano il testo nei lavori riusciti.
		if _, err := tx.Exec("UPDATE jobs SET request=? WHERE status=? AND request<>?", noRequest, JobDone, noRequest); err != nil {
			return err
		}
		// Conserva un solo messaggio per lavoro in attesa, nella corsia giusta,
		// senza anticipare i tentativi già programmati.
		if _, err := tx.Exec(`DELETE FROM goqite WHERE queue IN (?,?) AND rowid NOT IN (
			SELECT min(m.rowid) FROM goqite m JOIN jobs j ON j.id=CAST(m.body AS TEXT)
			WHERE j.status=? AND j.lane=m.queue GROUP BY j.id)`, LaneLocal, LaneCloud, JobQueued); err != nil {
			return err
		}
		rows, err := tx.Query(`UPDATE jobs SET status=iif(cancel_requested,?,?), error=iif(cancel_requested,?,?), updated_at=?
			WHERE status=? AND (cancel_requested=1 OR interruptions<>0) RETURNING `+jobColumns+`, request`,
			JobCancelled, JobFailed, cancelledText, "Interrotto due volte dal riavvio", now(), JobRunning)
		if err != nil {
			return err
		}
		for rows.Next() {
			j, err := scanJob(rows)
			if err != nil {
				rows.Close()
				return err
			}
			closed = append(closed, j)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE jobs SET status=?, interruptions=1, updated_at=? WHERE status=?`,
			JobQueued, now(), JobRunning); err != nil {
			return err
		}
		// I tetti possono essere cambiati in config.json: si ricalcolano all'avvio.
		if _, err := tx.Exec(`UPDATE goqite SET timeout='' WHERE received=0 AND CAST(body AS TEXT) IN
			(SELECT id FROM jobs WHERE wait_engine GLOB ? AND status=?)`, localWait+"*", JobQueued); err != nil {
			return err
		}

		// Comprende anche i lavori appena rimessi in coda dopo l'arresto.
		type item struct{ id, lane string }
		var missing []item
		rows, err = tx.Query(`SELECT id, lane FROM jobs WHERE status=? AND id NOT IN
			(SELECT CAST(body AS TEXT) FROM goqite WHERE queue IN (?,?)) ORDER BY created_at, id`, JobQueued, LaneLocal, LaneCloud)
		if err != nil {
			return err
		}
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.id, &it.lane); err != nil {
				rows.Close()
				return err
			}
			missing = append(missing, it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, it := range missing {
			q, err := s.queue(it.lane)
			if err != nil {
				return err
			}
			if err := sendJob(tx, q, it.id, 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return closed, nil
}

// WaitJob restituisce il tentativo e rilegge lo stato sotto lock: un reset
// avvenuto durante il rilascio del lavoro lo rende subito eseguibile.
func (s *Store) WaitJob(job Job, wait *EngineWait) error {
	q, err := s.queue(job.Lane)
	if err != nil {
		return err
	}
	return s.write(func(tx *sql.Tx) error {
		var cancelled bool
		err := tx.QueryRow(`UPDATE jobs SET status=iif(cancel_requested,'cancelled','queued'), attempts=attempts-1,error=?,updated_at=? WHERE id=? AND status='running' RETURNING cancel_requested`, cancelledText, now(), job.ID).Scan(&cancelled)
		if err != nil {
			return err
		}
		if cancelled {
			return deleteJobMessages(tx, job.ID)
		}
		if !errors.Is(wait, ErrLimit) {
			engine := wait.Engine
			state, err := currentState(tx, engine)
			if err != nil {
				return err
			}
			wait = nil
			errors.As(state.Wait(engine), &wait)
		}
		return parkJob(tx, q, job.ID, wait)
	})
}

// localWait distingue in wait_engine un tetto locale: riguarda il solo lavoro,
// quindi lo stato del motore non lo sposta.
const localWait = "limit:"

// parkJob rinvia un lavoro; senza attesa lo rende subito eseguibile.
func parkJob(tx *sql.Tx, q *goqite.Queue, id string, wait *EngineWait) error {
	var engine, reason string
	var until time.Time
	if wait != nil {
		engine, reason, until = wait.Engine, waiting(wait), wait.ResetAt
		if errors.Is(wait, ErrLimit) {
			engine = localWait + engine
		}
	}
	if _, err := tx.Exec("UPDATE jobs SET wait_engine=?,error=?,updated_at=? WHERE id=?", engine, reason, now(), id); err != nil {
		return err
	}
	if err := deleteJobMessages(tx, id); err != nil {
		return err
	}
	// goqite tronca ai millisecondi: evita di riprendere il messaggio in anticipo.
	if until.Nanosecond()%int(time.Millisecond) != 0 {
		until = until.Truncate(time.Millisecond).Add(time.Millisecond)
	}
	return sendJob(tx, q, id, max(0, time.Until(until)))
}
