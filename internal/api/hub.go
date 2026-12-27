// Package api contiene i mattoni del server locale: eventi delle corse e controlli delle richieste.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"harness/internal/store"
)

var ErrRun = errors.New("corsa non trovata")

const (
	maxData     = 8 << 20   // byte di Data conservati per corsa
	maxFinal    = 16 << 10  // parte di maxData riservata all'evento terminale
	maxFinished = 200       // corse finite conservate
	maxKept     = 128 << 20 // byte di Data di tutte le corse finite
)

// Record è un evento di una corsa. Data è condiviso tra i clienti: non va modificato.
type Record struct {
	ID   int64
	Type string
	Data []byte
}

type stream struct {
	owner     string   // chi l'ha avviata
	exchanges []string // scambi persistenti, solo dopo il commit
	cancel    context.CancelFunc
	records   []Record      // solo aggiunte: ID = posizione + 1
	size      int           // somma dei Data
	sealed    bool          // evento terminale già scritto, il resto si ignora
	done      bool          // run è terminata
	ended     time.Time     // valido se done
	changed   chan struct{} // chiuso e ricreato a ogni novità
}

// Hub conserva gli eventi delle corse e li invia a chi le segue. Le corse
// appartengono al server: un cliente che si scollega non le ferma.
type Hub struct {
	ctx  context.Context
	keep time.Duration // per quanto si conservano le corse finite
	room int           // byte massimi per tutte le corse finite

	mu     sync.Mutex // protegge tutto ciò che segue, compresi i campi di stream
	runs   map[string]*stream
	active int
	idle   *sync.Cond // active è tornato a zero
}

// NewHub crea un Hub; ctx è la vita del server.
func NewHub(ctx context.Context) *Hub {
	h := &Hub{ctx: ctx, keep: 10 * time.Minute, room: maxKept, runs: map[string]*stream{}}
	h.idle = sync.NewCond(&h.mu)
	return h
}

// Start avvia run in sottofondo. Un ID già presente non riavvia nulla: chi ripete
// la richiesta segue la corsa che c'è già.
func (h *Hub) Start(id string, run func(ctx context.Context, emit func(kind string, value any))) {
	h.StartFor(id, "", run)
}

// StartFor è come Start e annota chi la avvia, che decide chi può seguirla.
func (h *Hub) StartFor(id, owner string, run func(ctx context.Context, emit func(kind string, value any))) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prune()
	if h.runs[id] != nil {
		return
	}
	ctx, cancel := context.WithCancel(h.ctx)
	r := &stream{owner: owner, cancel: cancel, changed: make(chan struct{})}
	h.runs[id] = r
	h.active++
	go func() {
		defer h.finish(r)
		defer func() {
			if p := recover(); p != nil {
				// Il valore può contenere dati dell'utente: basta il suo tipo.
				slog.Error("corsa interrotta da un panic", "component", "server", "run", id, "type", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
				h.fail(r, "errore interno")
			}
		}()
		run(ctx, func(kind string, value any) { h.emit(id, r, kind, value) })
	}()
}

// committed associa l'intera corsa agli scambi conservati. La lista è immutabile.
func (h *Hub) committed(id string, ids []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.runs[id]; r != nil {
		r.exchanges = ids
	}
}

// retained verifica anche le eliminazioni di altre istanze prima di rileggere
// i testi. Non tiene il lock dell'Hub durante la lettura del database.
func (h *Hub) retained(id string, exists func([]string) (bool, error)) (bool, error) {
	h.mu.Lock()
	r := h.find(id)
	if r == nil {
		h.mu.Unlock()
		return false, nil
	}
	ids := r.exchanges
	h.mu.Unlock()
	if len(ids) == 0 {
		return true, nil
	}
	ok, err := exists(ids)
	if err == nil && !ok {
		h.mu.Lock()
		if h.runs[id] == r {
			delete(h.runs, id)
		}
		h.mu.Unlock()
	}
	return ok, err
}

// Owner restituisce chi ha avviato la corsa.
func (h *Hub) Owner(id string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.find(id)
	if r == nil {
		return "", false
	}
	return r.owner, true
}

// find ignora e toglie una corsa scaduta. Va chiamata con il lock dell'Hub; chi
// ha già il puntatore continua a leggerla.
func (h *Hub) find(id string) *stream {
	r := h.runs[id]
	if r != nil && r.done && time.Since(r.ended) >= h.keep {
		delete(h.runs, id)
		return nil
	}
	return r
}

// prune toglie le corse finite scadute e, oltre il numero o lo spazio massimo,
// le prime concluse. L'ultima resta sempre: qualcuno la sta per leggere.
// Chi ne sta ancora seguendo una la riceve fino in fondo.
func (h *Hub) prune() {
	var finished []string
	size := 0
	for id, r := range h.runs {
		if !r.done {
			continue
		}
		if time.Since(r.ended) >= h.keep {
			delete(h.runs, id)
		} else {
			finished = append(finished, id)
			size += r.size
		}
	}
	slices.SortFunc(finished, func(a, b string) int { return h.runs[a].ended.Compare(h.runs[b].ended) })
	for len(finished) > maxFinished || len(finished) > 1 && size > h.room {
		size -= h.runs[finished[0]].size
		delete(h.runs, finished[0])
		finished = finished[1:]
	}
}

func (h *Hub) emit(id string, r *stream, kind string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		slog.Error("evento della corsa non scritto", "component", "server", "run", id, store.Logged(err))
		h.fail(r, "errore interno")
		return
	}
	// Lo spazio riservato fa sì che l'esito di un commit arrivi sempre: il
	// limite ferma la corsa prima, quando si può ancora annullare.
	limit := maxData - maxFinal
	if terminal(kind) {
		limit = maxData
	}
	h.mu.Lock()
	tooBig := r.size+len(data) > limit
	if !tooBig {
		r.add(kind, data)
	}
	h.mu.Unlock()
	if tooBig {
		h.fail(r, "risposta troppo grande")
	}
}

func terminal(kind string) bool { return kind == "RUN_FINISHED" || kind == "RUN_ERROR" }

// fail scrive l'unico errore finale della corsa e la annulla.
func (h *Hub) fail(r *stream, message string) {
	data, _ := json.Marshal(map[string]string{"type": "RUN_ERROR", "message": message})
	h.mu.Lock()
	r.add("RUN_ERROR", data)
	h.mu.Unlock()
	r.cancel()
}

func (h *Hub) finish(r *stream) {
	r.cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	r.done, r.ended = true, time.Now()
	r.wake()
	h.prune()
	h.active--
	if h.active == 0 {
		h.idle.Broadcast()
	}
}

// add e wake vanno chiamate con il lock dell'Hub.
func (r *stream) add(kind string, data []byte) {
	if r.sealed || r.done {
		return
	}
	r.records = append(r.records, Record{ID: int64(len(r.records)) + 1, Type: kind, Data: data})
	r.size += len(data)
	r.sealed = terminal(kind)
	r.wake()
}
func (r *stream) wake() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// Follow invia gli eventi con ID maggiore di after, poi i nuovi fino alla fine
// della corsa. send è chiamata senza lock: un cliente lento rallenta solo sé stesso.
func (h *Hub) Follow(ctx context.Context, id string, after int64, send func(Record) error) error {
	h.mu.Lock()
	r := h.find(id)
	h.mu.Unlock()
	if r == nil {
		return ErrRun
	}
	next := max(after, 0)
	for {
		h.mu.Lock()
		var batch []Record
		if next < int64(len(r.records)) {
			batch = r.records[next:]
		}
		done, changed := r.done, r.changed
		h.mu.Unlock()
		for _, record := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := send(record); err != nil {
				return err
			}
			next = record.ID
		}
		if done {
			return nil
		}
		if len(batch) > 0 {
			continue
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Cancel annulla la corsa; se è già finita non fa nulla.
func (h *Hub) Cancel(id string) error {
	h.mu.Lock()
	r := h.find(id)
	h.mu.Unlock()
	if r == nil {
		return ErrRun
	}
	r.cancel()
	return nil
}

// Wait attende la fine di tutte le corse; non le annulla.
func (h *Hub) Wait() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for h.active > 0 {
		h.idle.Wait()
	}
}
