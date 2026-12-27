package api

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"sync"
	"time"
)

type startReply map[string]string
type starter func(http.ResponseWriter, *http.Request, principal) (startReply, error)

type startKey struct {
	token string
	key   [32]byte
}
type started struct {
	path  string
	body  [32]byte
	reply startReply
	at    time.Time
}
type startCache struct {
	sync.Mutex
	entries map[startKey]started
}

// submit conserva solo gli avvii accettati. Consenso e altri errori non
// prenotano la chiave. La risposta può perdersi anche dopo il commit.
func (s *Server) submit(next starter) handler {
	return func(w http.ResponseWriter, r *http.Request, p principal) error {
		var reply startReply
		var err error
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSON))
			if readErr != nil {
				return readErr
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			reply, err = s.startOnce(startKey{p.token.ID, sha256.Sum256([]byte(key))}, sha256.Sum256(raw), next, w, r, p)
		} else {
			reply, err = next(w, r, p)
		}
		if err == nil {
			writeJSON(w, http.StatusAccepted, reply)
		}
		return err
	}
}

// La sezione critica termina prima di scrivere al cliente e non attende
// il motore. Due POST simultanei non possono avviare due corse.
func (s *Server) startOnce(key startKey, body [32]byte, next starter, w http.ResponseWriter, r *http.Request, p principal) (startReply, error) {
	c := &s.starts
	c.Lock()
	defer c.Unlock()
	if c.entries == nil {
		c.entries = make(map[startKey]started)
	}
	var jobs int
	var oldest startKey
	for k, x := range c.entries {
		if id := x.reply["run_id"]; id != "" {
			if _, ok := s.hub.Owner(id); !ok {
				delete(c.entries, k)
			}
		} else if time.Since(x.at) >= s.hub.keep {
			delete(c.entries, k)
		} else {
			if jobs == 0 || x.at.Before(c.entries[oldest].at) {
				oldest = k
			}
			jobs++
		}
	}
	if x, ok := c.entries[key]; ok {
		if x.path != r.URL.Path || x.body != body {
			return nil, refuse(409, "conflict", "Idempotency-Key già usata per un'altra richiesta.")
		}
		return x.reply, nil
	}
	reply, err := next(w, r, p)
	if err == nil {
		if reply["job_id"] != "" && jobs >= maxFinished {
			delete(c.entries, oldest)
		}
		c.entries[key] = started{r.URL.Path, body, reply, time.Now()}
	}
	return reply, err
}
