package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"harness/internal/adapter"
	"harness/internal/envelope"
)

func TestRenderShow(t *testing.T) {
	var e envelope.Envelope
	e.Identity.ExchangeID = "ex_1"
	e.Context.Project = "prj_1"
	e.Execution.Engine = "qwen"
	e.Execution.Model = "qwen3"
	e.Execution.RoutingReason = "il progetto chiede un motore locale"
	e.Outcome.Status = "ok"
	e.Outcome.StartedAt = time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	e.Outcome.Usage = envelope.Usage{InputTokens: 1200, OutputTokens: 34, Estimated: true}
	var b bytes.Buffer
	if err := renderShow(&b, e, "project", "Come stai?\n", "Bene.\x1b[31m"); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"Scambio", "ex_1", "Quando", "Motore e modello", "qwen", "qwen3",
		"Perché questo motore", "il progetto chiede un motore locale", "Progetto", "prj_1",
		"Livello", "Progetto", "Stato", "Riuscito", "circa 1.200", "34",
		"Richiesta", "Come stai?", "Risposta", "Bene."} {
		if !strings.Contains(out, want) {
			t.Errorf("manca %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("sequenze ANSI non rimosse: %q", out)
	}
}

func TestCleanerSplitSequences(t *testing.T) {
	var c cleaner
	got := c.clean("a\x1b[3") + c.clean("1mrosso\x1b[0m!")
	if got != "arosso!" {
		t.Errorf("CSI spezzato: %q", got)
	}
	c = cleaner{}
	if got := c.clean("x\x1b]") + c.clean("\x07y"); got != "xy" {
		t.Errorf("OSC spezzato: %q", got)
	}
	if got := plainText("a\x07b\tc\x1b]0;titolo\x1b\\d"); got != "ab\tcd" {
		t.Errorf("plainText: %q", got)
	}
}

// Il risultato non dipende da dove si spezza il flusso.
func TestCleanerEverySplit(t *testing.T) {
	const raw, want = "è \x1b[1;31mrosso\x1b[0m\r\n\x1b]0;titolo\x07b\x1b]8;;x\x1b\\c €", "è rosso\nbc €"
	for i := range len(raw) + 1 {
		var c cleaner
		if got := c.clean(raw[:i]) + c.clean(raw[i:]); got != want {
			t.Fatalf("taglio a %d: %q", i, got)
		}
	}
	if got := plainText("a\x1b]mai chiuso\nb"); got != "a\nb" {
		t.Errorf("sequenza aperta: %q", got)
	}
}

func TestExplain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: motore muto", adapter.Unavailable), "Controlla con `harness doctor`."},
		{fmt.Errorf("%w", adapter.Quota), "Quota del motore esaurita."},
		{fmt.Errorf("%w", adapter.Auth), "Accesso al motore scaduto."},
		{fmt.Errorf("%w — token scaduto", adapter.Timeout), "token scaduto"},
		{fmt.Errorf("%w — token scaduto", adapter.Timeout), "aumenta timeout_seconds in config.json."},
		{errors.New("dato non trovato"), "dato non trovato"},
	} {
		if got := explain(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("%q non contiene %q", got, tc.want)
		}
	}
	if got := explain(errors.New("limite — aumentare output_tokens")); got != "limite — aumentare output_tokens" {
		t.Errorf("dettaglio perso: %q", got)
	}
	if got := explain(errors.New("dato non trovato")); got != "dato non trovato" {
		t.Errorf("messaggio invariato atteso, ottenuto %q", got)
	}
}
