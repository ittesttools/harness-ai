// Package journal scrive e legge il registro del programma, logs/harness.log.
// Le righe portano solo identificativi, codici e testi scritti nel sorgente:
// mai richieste, risposte, segreti o messaggi dei motori.
package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"
)

const keep = 5 // file in tutto, compreso quello in uso

var maxSize int64 = 10 << 20 // cambia solo nei test

func name(dir string, n int) string {
	path := filepath.Join(dir, "logs", "harness.log")
	if n > 0 {
		path += fmt.Sprintf(".%d", n)
	}
	return path
}

// file è condiviso con gli altri processi: ognuno aggiunge righe intere e si
// accorge da solo che un altro ha ruotato.
type file struct {
	mu   sync.Mutex
	dir  string
	f    *os.File
	torn bool // l'ultima riga è rimasta a metà, per esempio a disco pieno
}

func (j *file) open() (err error) {
	if j.f != nil {
		j.f.Close()
	}
	// La cartella non si ricrea: se l'archivio è stato tolto non deve rinascere.
	j.f, err = os.OpenFile(name(j.dir, 0), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	return err
}

// ready lascia aperto il file in uso, con lo spazio per n byte.
func (j *file) ready(n int) error {
	if j.f == nil {
		if err := j.open(); err != nil {
			return err
		}
	}
	for range 10 {
		mine, err := j.f.Stat()
		if err != nil {
			return err
		}
		now, err := os.Lstat(name(j.dir, 0))
		if err != nil || !os.SameFile(mine, now) {
			if err = j.open(); err != nil {
				return err
			}
			continue
		}
		if mine.Size() == 0 || mine.Size()+int64(n) <= maxSize {
			return nil
		}
		// Chi ottiene il lock dopo un altro trova il file già spostato e ripete.
		if err = syscall.Flock(int(j.f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return err
		}
		if now, err = os.Lstat(name(j.dir, 0)); err == nil && os.SameFile(mine, now) {
			for i := keep - 1; i > 0; i-- {
				if err = os.Rename(name(j.dir, i-1), name(j.dir, i)); err != nil && !errors.Is(err, os.ErrNotExist) {
					_ = syscall.Flock(int(j.f.Fd()), syscall.LOCK_UN)
					return err
				}
			}
		}
		if err = j.open(); err != nil {
			return err
		}
	}
	return errors.New("registro conteso")
}

func (j *file) Write(line []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ready(len(line) + 1); err != nil {
		return 0, err
	}
	out := line
	if j.torn {
		out = append([]byte("\n"), line...)
	}
	n, err := j.f.Write(out)
	j.torn = j.torn && n == 0 || n > 0 && n < len(out)
	if err != nil {
		return 0, err
	}
	return len(line), nil
}

// known sono i soli campi ammessi: un altro non arriva al file nemmeno per sbaglio.
var known = []string{"component", "exchange", "run", "job", "engine", "code", "type", "stack"}

func field(_ []string, a slog.Attr) slog.Attr {
	switch {
	case a.Key == slog.TimeKey:
		return slog.Time("time", a.Value.Time().UTC())
	case a.Key == slog.LevelKey:
		return a
	case a.Key == slog.MessageKey:
		a.Key = "event"
		return a
	case !slices.Contains(known, a.Key), a.Value.Kind() == slog.KindString && a.Value.String() == "":
		return slog.Attr{}
	}
	return a
}

// foreign registra solo il fatto: il testo delle librerie può citare dati.
type foreign struct{ logger *slog.Logger }

func (w foreign) Write(p []byte) (int, error) {
	w.logger.Warn("messaggio di una libreria", "component", "go")
	return len(p), nil
}

// Start manda al registro slog e log. stop ripristina ciò che c'era.
func Start(dir string) (stop func(), err error) {
	if err = os.MkdirAll(filepath.Join(dir, "logs"), 0700); err != nil {
		return nil, err
	}
	j := &file{dir: dir}
	if err = j.open(); err != nil {
		return nil, err
	}
	previous, out, flags := slog.Default(), log.Writer(), log.Flags()
	// Un errore di scrittura, per esempio a disco pieno, si ferma in slog.
	logger := slog.New(slog.NewJSONHandler(j, &slog.HandlerOptions{ReplaceAttr: field}))
	slog.SetDefault(logger)
	log.SetFlags(flags)
	log.SetOutput(foreign{logger})
	return func() {
		log.SetFlags(flags)
		log.SetOutput(out)
		slog.SetDefault(previous)
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.f != nil {
			j.f.Close()
			j.f = nil
		}
	}, nil
}

// Entry è una riga del registro.
type Entry struct {
	Time      time.Time  `json:"time"`
	Level     slog.Level `json:"level"`
	Component string     `json:"component,omitempty"`
	Event     string     `json:"event"`
	Exchange  string     `json:"exchange,omitempty"`
	Run       string     `json:"run,omitempty"`
	Job       string     `json:"job,omitempty"`
	Engine    string     `json:"engine,omitempty"`
	Code      string     `json:"code,omitempty"`
	Type      string     `json:"type,omitempty"`
	Stack     string     `json:"stack,omitempty"`
}

// Levels sono i livelli accettati da Read, dal meno grave.
var Levels = []string{"info", "warn", "error"}

// Read restituisce le righe dalla più recente, dal livello indicato in su e
// precedenti a before, se c'è. Righe con la stessa ora non si separano mai: per
// questo possono superare limit.
func Read(dir, level string, limit int, before time.Time) ([]Entry, error) {
	least := slog.LevelInfo
	if level != "" {
		if err := least.UnmarshalText([]byte(level)); err != nil {
			return nil, err
		}
	}
	out := []Entry{}
	for i := range keep {
		raw, err := os.ReadFile(name(dir, i))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for len(raw) > 0 {
			at := bytes.LastIndexByte(raw, '\n')
			line := raw[at+1:]
			raw = raw[:max(at, 0)]
			var e Entry
			// Una riga rimasta a metà si salta.
			if len(line) == 0 || json.Unmarshal(line, &e) != nil || e.Level < least || !before.IsZero() && !e.Time.Before(before) {
				continue
			}
			if len(out) >= limit && !e.Time.Equal(out[len(out)-1].Time) {
				return out, nil
			}
			out = append(out, e)
		}
	}
	return out, nil
}
