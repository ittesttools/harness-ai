// Stampa leggibile di uno scambio, pulizia dei codici di controllo e consigli
// sugli errori dei motori.
package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"harness/internal/adapter"
	"harness/internal/envelope"
)

// renderShow scrive un riepilogo di una riga per campo, poi i testi completi.
func renderShow(w io.Writer, e envelope.Envelope, level, prompt, response string) error {
	tw := newTabwriter(w)
	fmt.Fprintf(tw, "Scambio\t%s\n", cleanText(e.Identity.ExchangeID))
	fmt.Fprintf(tw, "Quando\t%s\n", localTime(e.Outcome.StartedAt.Format("2006-01-02T15:04:05Z07:00")))
	fmt.Fprintf(tw, "Motore e modello\t%s\t%s\n", cleanText(e.Execution.Engine), modelText(e.Execution.Model))
	fmt.Fprintf(tw, "Perché questo motore\t%s\n", cleanText(e.Execution.RoutingReason))
	fmt.Fprintf(tw, "Progetto\t%s\n", cleanText(e.Context.Project))
	fmt.Fprintf(tw, "Livello\t%s\n", levelText(level))
	fmt.Fprintf(tw, "Stato\t%s\n", statusText(e.Outcome.Status))
	fmt.Fprintf(tw, "Token in entrata\t%s\n", tokenText(e.Outcome.Usage.InputTokens, e.Outcome.Usage.Estimated))
	fmt.Fprintf(tw, "Token in uscita\t%s\n", tokenText(e.Outcome.Usage.OutputTokens, e.Outcome.Usage.Estimated))
	if err := tw.Flush(); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "\nRichiesta\n%s\nRisposta\n%s\n", plainText(prompt), plainText(response)); err != nil {
		return err
	}
	return nil
}

func tokenText(n int64, estimated bool) string {
	if estimated {
		return "circa " + thousands(n)
	}
	return thousands(n)
}

// cleaner toglie le sequenze ANSI e i caratteri di controllo, tranne a capo e
// tabulazioni. Lo stato resta tra un pezzo e l'altro.
type cleaner struct {
	state   byte   // 0 testo, 'e' dopo ESC, '[' sequenza, ']' titolo, '\\' ESC nel titolo
	pending string // inizio di un carattere UTF-8 spezzato
}

func (c *cleaner) clean(delta string) string {
	s := c.pending + delta
	c.pending = ""
	var b strings.Builder
	for i := 0; i < len(s); {
		if !utf8.FullRuneInString(s[i:]) {
			c.pending = s[i:]
			break
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch c.state {
		case 'e':
			c.state = 0
			if r == '[' || r == ']' {
				c.state = byte(r)
			}
			continue
		case '[':
			if r >= 0x40 && r <= 0x7e {
				c.state = 0
			}
			if r != '\n' {
				continue
			}
		case ']', '\\':
			switch {
			case r == 0x07 || c.state == '\\' && r == '\\':
				c.state = 0
			case r == 0x1b:
				c.state = '\\'
			default:
				c.state = ']'
			}
			if r != '\n' {
				continue
			}
		}
		// Un a capo chiude comunque una sequenza lasciata a metà.
		c.state = 0
		switch {
		case r == 0x1b:
			c.state = 'e'
		case r == utf8.RuneError && size == 1, unicode.IsControl(r) && r != '\n' && r != '\t', unicode.Is(unicode.Bidi_Control, r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// plainText pulisce un testo già completo.
func plainText(s string) string {
	var c cleaner
	return c.clean(s)
}

// explain dice che cosa è successo e che cosa fare. Il dettaglio dopo il
// trattino è già stato filtrato dall'adattatore.
func explain(err error) string {
	var hint string
	switch {
	case errors.Is(err, adapter.Unavailable):
		hint = "Motore non disponibile. Controlla con `harness doctor`."
	case errors.Is(err, adapter.Quota):
		hint = "Quota del motore esaurita. Attendi il ripristino o scegli un altro motore con --engine."
	case errors.Is(err, adapter.Auth):
		hint = "Accesso al motore scaduto. Apri la sua riga di comando e accedi di nuovo."
	case errors.Is(err, adapter.Timeout):
		hint = "Il motore non ha risposto in tempo. Riprova o aumenta timeout_seconds in config.json."
	default:
		return err.Error()
	}
	if _, detail, ok := strings.Cut(err.Error(), " — "); ok {
		hint += " Dettaglio: " + detail
	}
	return hint
}
