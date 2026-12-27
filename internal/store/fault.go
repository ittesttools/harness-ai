package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Fault è un errore con codice e spiegazione scritti nel codice sorgente. Il
// registro conserva solo questi: un testo arbitrario può citare i dati dell'utente.
type Fault struct{ Code, Text string }

func (e *Fault) Error() string    { return e.Text }
func (e *Fault) Recorded() string { return e.Code + " — " + e.Text }

// Recorded riduce un errore a ciò che si può conservare nell'archivio.
func Recorded(err error) string {
	var known interface{ Recorded() string }
	switch {
	case err == nil:
		return ""
	case errors.As(err, &known):
		return known.Recorded()
	case errors.Is(err, context.Canceled):
		return "cancelled — richiesta annullata"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout — tempo scaduto"
	case errors.Is(err, ErrNotFound):
		return "not_found — dato non trovato"
	case Busy(err):
		return "busy — archivio occupato da un altro processo"
	case errors.Is(err, fs.ErrPermission), errors.Is(err, fs.ErrNotExist):
		return "storage — file o cartella non accessibile"
	}
	return "internal — errore interno"
}

// Logged riduce un errore ai campi del registro: codice e tipo, mai il testo.
func Logged(err error) slog.Attr {
	if err == nil {
		return slog.Attr{}
	}
	code, _, _ := strings.Cut(Recorded(err), " — ")
	for next := err; next != nil; next = errors.Unwrap(next) {
		err = next
	}
	return slog.Group("", slog.String("code", code), slog.String("type", fmt.Sprintf("%T", err)))
}

// Busy riconosce il lock temporaneo di un altro processo: ripetere può bastare.
func Busy(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	primary := e.Code() & 0xff
	return primary == sqlite3.SQLITE_BUSY || primary == sqlite3.SQLITE_LOCKED
}
