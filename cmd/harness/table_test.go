package main

import (
	"bytes"
	"harness/internal/store"
	"strings"
	"testing"
	"unicode/utf8"
)

func renderToString(t *testing.T, command string, value any) string {
	t.Helper()
	var buf bytes.Buffer
	if err := renderTable(&buf, command, value); err != nil {
		t.Fatalf("renderTable(%q): %v", command, err)
	}
	return buf.String()
}

func sampleEngine() engineRow {
	var e engineRow
	e.ID = "eng-1"
	e.Name = "gpt-4o"
	e.Model = "gpt-4o-2024-08-06"
	e.Local = true
	e.Health.State = "ok"
	e.UsageToday.Calls = 5
	e.LimitCalls = 3
	e.UsageToday.InputTokens = 100
	e.UsageToday.OutputTokens = 50
	e.Limits.DailyCalls = 40
	return e
}

func TestRenderEngines(t *testing.T) {
	out := renderToString(t, "engines", []engineRow{sampleEngine()})
	for _, want := range []string{"MOTORE", "MODELLO", "DOVE", "STATO", "CHIAMATE OGGI", "TOKEN OGGI", "Locale", "Pronto", "3 di 40 (5 con le CLI)", "150"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
}

func TestRenderEnginesVuoto(t *testing.T) {
	out := renderToString(t, "engines", []engineRow{})
	if strings.TrimSpace(out) != "Nessun motore." {
		t.Errorf("atteso 'Nessun motore.', ottenuto %q", out)
	}
}

func TestRenderTableScartaControllo(t *testing.T) {
	e := sampleEngine()
	e.Name = "ross\x1b[31m"
	out := renderToString(t, "engines", []engineRow{e})
	if strings.Contains(out, "\x1b") {
		t.Fatalf("byte ESC presente nell'output: %q", out)
	}
}

func TestRenderDoctor(t *testing.T) {
	doc := doctorDoc{Archivio: "ok", Engines: []engineRow{sampleEngine()}}
	out := renderToString(t, "doctor", doc)
	if !strings.Contains(out, "Archivio: integro") {
		t.Errorf("manca l'esito dell'archivio:\n%s", out)
	}
	if !strings.Contains(out, "MOTORE") {
		t.Errorf("manca la tabella dei motori:\n%s", out)
	}
}

func TestRenderUsage(t *testing.T) {
	var day usageDay
	day.Date = "2024-05-01"
	day.Engine = "gpt-4o"
	day.Calls = 12
	day.InputTokens = 1000
	day.OutputTokens = 500
	day.EstimatedListUSD = 1.5
	doc := usageDoc{Daily: []usageDay{day}, Totals: day}
	out := renderToString(t, "usage", doc)
	for _, want := range []string{"GIORNO", "MOTORE", "CHIAMATE", "TOKEN IN", "TOKEN OUT", "ERRORI", "LISTINO USD", "Totale", "1.50", "stima"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
	if strings.TrimSpace(renderToString(t, "usage", usageDoc{})) != "Nessun dato di utilizzo." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderTransactions(t *testing.T) {
	var tx txRow
	tx.ID = "tx-1"
	tx.Status = "committed"
	tx.StartedAt = "2024-05-01T10:00:00Z"
	tx.EndedAt = "2024-05-01T10:00:02.5Z"
	out := renderToString(t, "transactions", []txRow{tx})
	for _, want := range []string{"INIZIO", "STATO", "DURATA", "ERRORE", "ID", "Confermata", "2.5"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
	tx.Status = "open"
	tx.EndedAt = ""
	out = renderToString(t, "transactions", []txRow{tx})
	if !strings.Contains(out, "Aperta") || !strings.Contains(out, "–") {
		t.Errorf("durata mancante non gestita:\n%s", out)
	}
	if strings.TrimSpace(renderToString(t, "transactions", []txRow{})) != "Nessuna transazione." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderRevisions(t *testing.T) {
	var r revRow
	r.Revision = 7
	r.CreatedAt = "2024-05-01T10:00:00Z"
	r.Kind = "manual"
	from := int64(4)
	r.RestoredFrom = &from
	out := renderToString(t, "revisions", []store.Revision{{Revision: 7, CreatedAt: r.CreatedAt, Kind: r.Kind, RestoredFrom: &from}})
	for _, want := range []string{"REVISIONE", "QUANDO", "TIPO", "7", "ripristino della 4"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
	if strings.TrimSpace(renderToString(t, "revisions", []revRow{})) != "Nessuna revisione." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderProjects(t *testing.T) {
	p := projectRow{ID: "prj-1", Name: "Casa", Cloud: "allow", Archived: true}
	out := renderToString(t, "projects", p) // singolo oggetto
	for _, want := range []string{"NOME", "CLOUD", "MOTORE", "RIPIEGO", "ID", "Consentito", "automatico", "nessuno", "(archiviato)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
	p.Cloud = "ask"
	out = renderToString(t, "projects", []projectRow{p})
	if !strings.Contains(out, "Chiedi prima") {
		t.Errorf("cloud 'ask' non tradotto:\n%s", out)
	}
	if strings.TrimSpace(renderToString(t, "projects", []projectRow{})) != "Nessun progetto." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderFiles(t *testing.T) {
	f := fileRow{ID: "file-1", Version: 3, Name: "nota.txt", MediaType: "text/plain", Level: "step", Labels: []string{"private"}, Size: 1500}
	out := renderToString(t, "files", store.File{ID: f.ID, Version: f.Version, Name: f.Name, MediaType: f.MediaType, Level: f.Level, Labels: f.Labels, Size: f.Size})
	for _, want := range []string{"NOME", "TIPO", "LIVELLO", "VERSIONE", "DIMENSIONE", "RISERVATO", "ID", "Step", "1.5 KB", "sì"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
	f.Labels = nil
	f.Size = 2_500_000
	out = renderToString(t, "files", []fileRow{f})
	if !strings.Contains(out, "no") || !strings.Contains(out, "2.5 MB") {
		t.Errorf("dimensione o riservatezza errate:\n%s", out)
	}
	if strings.TrimSpace(renderToString(t, "files", []fileRow{})) != "Nessun file." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderSearch(t *testing.T) {
	var s searchRow
	s.Level = "step"
	s.ExcerptPrompt = strings.Repeat("á", 150)
	s.ExcerptResponse = "tutto ok"
	s.Envelope.Identity.ExchangeID = "ex-1"
	s.Envelope.Execution.Engine = "gpt-4o"
	s.Envelope.Outcome.StartedAt = "2024-05-01T09:30:00Z"
	out := renderToString(t, "search", []searchRow{s})
	for _, want := range []string{"ex-1", "gpt-4o", "Step", "richiesta:", "risposta:"} {
		if !strings.Contains(out, want) {
			t.Errorf("output senza %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(out, "\n\n") {
		t.Errorf("manca la riga vuota finale: %q", out)
	}
	trovata := false
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "  richiesta: ") {
			continue
		}
		trovata = true
		body := strings.TrimPrefix(line, "  richiesta: ")
		if n := utf8.RuneCountInString(body); n != 100 {
			t.Errorf("attese 100 rune, ottenute %d", n)
		}
		if !utf8.ValidString(body) {
			t.Error("UTF-8 non valido")
		}
	}
	if !trovata {
		t.Error("riga della richiesta non trovata")
	}
	if strings.TrimSpace(renderToString(t, "search", []searchRow{})) != "Nessuno scambio." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderSecrets(t *testing.T) {
	out := renderToString(t, "secrets", []string{"chiave-a", "chiave-b"})
	if out != "chiave-a\nchiave-b\n" {
		t.Errorf("atteso un segreto per riga, ottenuto %q", out)
	}
	if strings.TrimSpace(renderToString(t, "secrets", []string{})) != "Nessun segreto." {
		t.Errorf("elenco vuoto non gestito")
	}
}

func TestRenderComandoSconosciuto(t *testing.T) {
	out := renderToString(t, "sconosciuto", map[string]any{"a": 1})
	if !strings.Contains(out, "{\n  \"a\": 1") {
		t.Errorf("atteso JSON indentato, ottenuto %q", out)
	}
}

func TestThousands(t *testing.T) {
	casi := []struct {
		n    int64
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1.000"},
		{-1234567, "-1.234.567"},
	}
	for _, c := range casi {
		if got := thousands(c.n); got != c.want {
			t.Errorf("thousands(%d) = %q, atteso %q", c.n, got, c.want)
		}
	}
}

func TestCleanText(t *testing.T) {
	got := cleanText("a\x1b[31mb\nc\td")
	if strings.ContainsAny(got, "\x1b\n\t") {
		t.Errorf("caratteri di controllo residui: %q", got)
	}
	if got != "a[31mb c d" {
		t.Errorf("pulizia inattesa: %q", got)
	}
}

func TestClipTextRune(t *testing.T) {
	long := strings.Repeat("àéì", 60) // 180 rune
	got := clipText(long, 100)
	if n := utf8.RuneCountInString(got); n != 100 {
		t.Errorf("attese 100 rune, ottenute %d", n)
	}
	if !utf8.ValidString(got) {
		t.Error("UTF-8 non valido")
	}
	if clipText("ciao", 100) != "ciao" {
		t.Error("testo corto non lasciato intatto")
	}
}

func TestLocalTime(t *testing.T) {
	if got := localTime("2024-05-01T09:30:00Z"); !strings.Contains(got, "2024") {
		t.Errorf("data non leggibile: %q", got)
	}
	if got := localTime("testo\x1b"); got != "testo" {
		t.Errorf("atteso il testo ripulito, ottenuto %q", got)
	}
}

func TestBytesText(t *testing.T) {
	casi := []struct {
		n    int64
		want string
	}{
		{512, "512 B"},
		{1500, "1.5 KB"},
		{2_500_000, "2.5 MB"},
		{3_000_000_000, "3.0 GB"},
	}
	for _, c := range casi {
		if got := bytesText(c.n); got != c.want {
			t.Errorf("bytesText(%d) = %q, atteso %q", c.n, got, c.want)
		}
	}
}
