package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
)

// Le struct qui sotto replicano solo i campi che servono alla stampa: così la
// resa non dipende dai tipi interni del pacchetto.

type engineRow struct {
	State   string `json:"state"`
	ResetAt string `json:"reset_at"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Model   string `json:"model"`
	Local   bool   `json:"local"`
	Health  struct {
		State  string `json:"state"`
		Detail string `json:"detail"`
	} `json:"health"`
	UsageToday struct {
		Calls        int64 `json:"calls"`
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage_today"`
	LimitCalls int64 `json:"limit_calls_today"`
	Limits     struct {
		DailyCalls  int64 `json:"daily_calls"`
		DailyTokens int64 `json:"daily_tokens"`
	} `json:"limits"`
}

type doctorDoc struct {
	Archivio string      `json:"archivio"`
	Vault    vaultInfo   `json:"vault"`
	Engines  []engineRow `json:"engines"`
}

type usageDay struct {
	Date             string  `json:"date"`
	Engine           string  `json:"engine"`
	Calls            int64   `json:"calls"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	Errors           int64   `json:"errors"`
	EstimatedListUSD float64 `json:"estimated_list_usd"`
}

type usageDoc struct {
	Daily  []usageDay `json:"daily"`
	Totals usageDay   `json:"totals"`
}

type txRow struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at"`
	Error     string `json:"error"`
}

type revRow struct {
	Revision     int64  `json:"revision"`
	CreatedAt    string `json:"created_at"`
	Kind         string `json:"kind"`
	RestoredFrom *int64 `json:"restored_from"`
}

type projectRow struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Cloud          string `json:"cloud"`
	DefaultEngine  string `json:"default_engine"`
	FallbackEngine string `json:"fallback_engine"`
	Archived       bool   `json:"archived"`
}

type fileRow struct {
	ID        string   `json:"id"`
	Version   int64    `json:"version"`
	Folder    string   `json:"folder"`
	Name      string   `json:"name"`
	UpdatedAt string   `json:"updated_at"`
	Producer  string   `json:"producer"`
	Engine    string   `json:"engine"`
	Exchange  string   `json:"exchange_id"`
	Request   string   `json:"request"`
	SHA256    string   `json:"sha256"`
	MediaType string   `json:"media_type"`
	Level     string   `json:"level"`
	Labels    []string `json:"labels"`
	Size      int64    `json:"size"`
}

type searchRow struct {
	Level           string `json:"level"`
	ExcerptPrompt   string `json:"excerpt_prompt"`
	ExcerptResponse string `json:"excerpt_response"`
	Envelope        struct {
		Identity struct {
			ExchangeID string `json:"exchange_id"`
		} `json:"identity"`
		Execution struct {
			Engine string `json:"engine"`
		} `json:"execution"`
		Outcome struct {
			StartedAt string `json:"started_at"`
		} `json:"outcome"`
	} `json:"envelope"`
}

// renderTable stampa value in forma leggibile per il comando indicato. Se il
// comando è sconosciuto o il JSON non ha la forma attesa, stampa il JSON
// indentato: mai perdere i dati.
func renderTable(w io.Writer, command string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	switch command {
	case "ingest":
		tw := newTabwriter(w)
		if report, ok := value.(importReport); ok {
			label := "IMPORTATI"
			if report.Dry {
				label = "DA IMPORTARE"
			}
			fmt.Fprintln(tw, label+"\tSALTATI\tIN ATTESA\tFILE")
			fmt.Fprintf(tw, "%d\t%d\t%d\t%d\n", report.Imported, report.Skipped, report.Pending, report.Files)
			if report.Note != "" {
				if err := tw.Flush(); err != nil {
					return err
				}
				fmt.Fprintln(w, cleanText(report.Note))
			}
		} else {
			var list []struct {
				Source, Session, Turn, Errors string
				Ended                         string `json:"ended_at"`
				Skipped                       map[string]int
			}
			if err := json.Unmarshal(data, &list); err != nil {
				return writeIndented(w, data)
			}
			fmt.Fprintln(tw, "FONTE\tSESSIONE\tULTIMO TURNO\tFINE\tERRORI")
			for _, x := range list {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", cleanText(x.Source), cleanText(x.Session), cleanText(x.Turn), localTime(x.Ended), cleanText(x.Errors))
			}
			first := true
			for _, x := range list {
				for _, why := range slices.Sorted(maps.Keys(x.Skipped)) {
					if first {
						if err := tw.Flush(); err != nil {
							return err
						}
						fmt.Fprintln(tw, "\nFONTE\tFILE SALTATI\tMOTIVO")
						first = false
					}
					fmt.Fprintf(tw, "%s\t%d\t%s\n", cleanText(x.Source), x.Skipped[why], cleanText(why))
				}
			}
		}
		return tw.Flush()
	case "engines":
		var list []engineRow
		if err := json.Unmarshal(data, &list); err != nil {
			return writeIndented(w, data)
		}
		return renderEngines(w, list)
	case "doctor":
		var doc doctorDoc
		if err := json.Unmarshal(data, &doc); err != nil {
			return writeIndented(w, data)
		}
		if doc.Archivio == "ok" {
			if _, err := fmt.Fprintln(w, "Archivio: integro"); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(w, "Archivio: %s\n", cleanText(doc.Archivio)); err != nil {
				return err
			}
		}
		if doc.Vault.Name != "" {
			state := "risponde"
			if doc.Vault.State != "ok" {
				state = "non risponde: " + cleanText(doc.Vault.Detail)
			}
			if _, err := fmt.Fprintf(w, "Segreti: %s, %s\n", cleanText(doc.Vault.Name), state); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		return renderEngines(w, doc.Engines)
	case "usage":
		var doc usageDoc
		if err := json.Unmarshal(data, &doc); err != nil {
			return writeIndented(w, data)
		}
		return renderUsage(w, doc)
	case "transactions":
		var list []txRow
		if err := json.Unmarshal(data, &list); err != nil {
			return writeIndented(w, data)
		}
		return renderTransactions(w, list)
	case "revisions":
		var list []revRow
		if err := json.Unmarshal(data, &list); err != nil {
			return writeIndented(w, data)
		}
		return renderRevisions(w, list)
	case "projects":
		list, err := decodeOneOrList[projectRow](data)
		if err != nil {
			return writeIndented(w, data)
		}
		return renderProjects(w, list)
	case "files":
		list, err := decodeOneOrList[fileRow](data)
		if err != nil {
			return writeIndented(w, data)
		}
		return renderFiles(w, list)
	case "versions":
		var list []fileRow
		if err := json.Unmarshal(data, &list); err != nil {
			return writeIndented(w, data)
		}
		return renderVersions(w, list)
	case "search":
		var list []searchRow
		if err := json.Unmarshal(data, &list); err != nil {
			return writeIndented(w, data)
		}
		return renderSearch(w, list)
	case "secrets":
		var list []string
		if err := json.Unmarshal(data, &list); err != nil {
			return writeIndented(w, data)
		}
		if len(list) == 0 {
			_, err := fmt.Fprintln(w, "Nessun segreto.")
			return err
		}
		for _, s := range list {
			if _, err := fmt.Fprintln(w, cleanText(s)); err != nil {
				return err
			}
		}
		return nil
	default:
		if command == "stats" || command == "log" {
			if ok, err := renderWatch(w, command, data); ok {
				return err
			}
		}
		if ok, err := renderService(w, command, data); ok {
			return err
		}
		return writeIndented(w, data)
	}
}

func writeIndented(w io.Writer, data []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		_, err := w.Write(data)
		return err
	}
	_, err := buf.WriteTo(w)
	return err
}

// decodeOneOrList accetta sia un elenco sia un singolo oggetto.
func decodeOneOrList[T any](data []byte) ([]T, error) {
	var list []T
	if err := json.Unmarshal(data, &list); err == nil {
		return list, nil
	}
	var one T
	var fields map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(data, &one), json.Unmarshal(data, &fields)); err != nil {
		return nil, err
	}
	if _, ok := fields["id"]; !ok {
		return nil, errors.New("oggetto senza id")
	}
	return []T{one}, nil
}

func newTabwriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
}

func renderEngines(w io.Writer, list []engineRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Nessun motore.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "MOTORE\tMODELLO\tDOVE\tSTATO\tCHIAMATE OGGI\tTOKEN OGGI")
	for _, e := range list {
		dove := "Cloud"
		if e.Local {
			dove = "Locale"
		}
		stato := cleanText(e.Health.Detail)
		if e.Health.State == "ok" {
			stato = "Pronto"
		}
		if e.State == "exhausted" {
			stato = "Quota esaurita fino a " + cleanText(e.ResetAt)
		}
		calls := thousands(e.UsageToday.Calls)
		if e.Limits.DailyCalls > 0 {
			calls = fmt.Sprintf("%s di %s", thousands(e.LimitCalls), thousands(e.Limits.DailyCalls))
			if e.UsageToday.Calls != e.LimitCalls {
				calls += fmt.Sprintf(" (%s con le CLI)", thousands(e.UsageToday.Calls))
			}
		}
		tokens := thousands(e.UsageToday.InputTokens + e.UsageToday.OutputTokens)
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			cleanText(e.Name), modelText(e.Model), dove, stato, calls, tokens)
	}
	return tw.Flush()
}

func renderUsage(w io.Writer, doc usageDoc) error {
	if len(doc.Daily) == 0 {
		_, err := fmt.Fprintln(w, "Nessun dato di utilizzo.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "GIORNO\tMOTORE\tCHIAMATE\tTOKEN IN\tTOKEN OUT\tERRORI\tLISTINO USD")
	for _, d := range doc.Daily {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			cleanText(d.Date), cleanText(d.Engine), thousands(d.Calls),
			thousands(d.InputTokens), thousands(d.OutputTokens),
			thousands(d.Errors), usdText(d.EstimatedListUSD))
	}
	fmt.Fprintf(tw, "Totale\t\t%s\t%s\t%s\t%s\t%s\n",
		thousands(doc.Totals.Calls), thousands(doc.Totals.InputTokens),
		thousands(doc.Totals.OutputTokens), thousands(doc.Totals.Errors),
		usdText(doc.Totals.EstimatedListUSD))
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w, "Il valore di listino è una stima: con gli abbonamenti non c'è spesa a consumo.")
	return err
}

func renderTransactions(w io.Writer, list []txRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Nessuna transazione.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "INIZIO\tSTATO\tDURATA\tERRORE\tID")
	for _, t := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			localTime(t.StartedAt), statusText(t.Status), durationText(t.StartedAt, t.EndedAt),
			cleanText(t.Error), cleanText(t.ID))
	}
	return tw.Flush()
}

func renderRevisions(w io.Writer, list []revRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Nessuna revisione.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "REVISIONE\tQUANDO\tTIPO")
	for _, r := range list {
		tipo := kindText(r.Kind)
		if r.RestoredFrom != nil {
			tipo = fmt.Sprintf("ripristino della %d", *r.RestoredFrom)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\n", r.Revision, localTime(r.CreatedAt), tipo)
	}
	return tw.Flush()
}

func renderProjects(w io.Writer, list []projectRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Nessun progetto.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "NOME\tCLOUD\tMOTORE\tRIPIEGO\tID")
	for _, p := range list {
		nome := cleanText(p.Name)
		if p.Archived {
			nome += " (archiviato)"
		}
		engine := cleanText(p.DefaultEngine)
		if engine == "" {
			engine = "automatico"
		}
		fallback := cleanText(p.FallbackEngine)
		if fallback == "" {
			fallback = "nessuno"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", nome, cloudText(p.Cloud), engine, fallback, cleanText(p.ID))
	}
	return tw.Flush()
}

func renderFiles(w io.Writer, list []fileRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Nessun file.")
		return err
	}
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "NOME\tTIPO\tLIVELLO\tVERSIONE\tDIMENSIONE\tRISERVATO\tPRODOTTO DA\tDATA\tID")
	for _, f := range list {
		riservato := "no"
		for _, l := range f.Labels {
			if cleanText(l) == "private" {
				riservato = "sì"
				break
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\n",
			cleanText(path.Join(f.Folder, f.Name)), cleanText(f.MediaType), levelText(f.Level),
			f.Version, bytesText(f.Size), riservato, producerText(f), localTime(f.UpdatedAt), cleanText(f.ID))
	}
	return tw.Flush()
}

// producerText nomina il motore o l'utente. Un file che poteva essere già
// cambiato quando è stato letto non si attribuisce con certezza.
func producerText(f fileRow) string {
	switch f.Producer {
	case "user":
		return "utente"
	case "unknown":
		if f.Engine == "" {
			return "incerto"
		}
		return "incerto (toccato da " + cleanText(f.Engine) + ")"
	}
	return cleanText(f.Engine)
}

func renderVersions(w io.Writer, list []fileRow) error {
	tw := newTabwriter(w)
	fmt.Fprintln(tw, "VERSIONE\tDATA\tNOME\tDIMENSIONE\tIMPRONTA\tPRODOTTO DA\tSCAMBIO\tRICHIESTA")
	for _, f := range list {
		request := []rune(cleanText(strings.Join(strings.Fields(f.Request), " ")))
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", f.Version, localTime(f.UpdatedAt), cleanText(path.Join(f.Folder, f.Name)), bytesText(f.Size),
			f.SHA256[:min(12, len(f.SHA256))], producerText(f), cleanText(f.Exchange), string(request[:min(60, len(request))]))
	}
	return tw.Flush()
}

// renderSearch non è una tabella: per ogni scambio una riga di intestazione,
// due righe rientrate con richiesta e risposta, poi una riga vuota.
func renderSearch(w io.Writer, list []searchRow) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "Nessuno scambio.")
		return err
	}
	for _, s := range list {
		data := localTime(s.Envelope.Outcome.StartedAt)
		engine := cleanText(s.Envelope.Execution.Engine)
		id := cleanText(s.Envelope.Identity.ExchangeID)
		if _, err := fmt.Fprintf(w, "%s  %s  %s  %s\n", data, engine, levelText(s.Level), id); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "  richiesta: %s\n", clipText(s.ExcerptPrompt, 100)); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "  risposta: %s\n", clipText(s.ExcerptResponse, 100)); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
	}
	return nil
}

// cleanText toglie i caratteri di controllo dai testi che arrivano dai dati:
// a capo e tabulazioni diventano uno spazio, il resto viene scartato.
func cleanText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			// scartato
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// clipText taglia a max rune valide (non byte), aggiungendo i punti di
// ellisse quando il testo viene troncato.
func clipText(s string, max int) string {
	s = cleanText(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	return string(r[:max-1]) + "…"
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var parts []string
	for len(s) > 3 {
		parts = append([]string{s[len(s)-3:]}, parts...)
		s = s[:len(s)-3]
	}
	parts = append([]string{s}, parts...)
	out := strings.Join(parts, ".")
	if neg {
		return "-" + out
	}
	return out
}

func localTime(s string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		return cleanText(s)
	}
	return t.Local().Format("02/01/2006 15:04")
}

func bytesText(n int64) string {
	const (
		kb = 1000
		mb = kb * 1000
		gb = mb * 1000
	)
	switch {
	case n < kb:
		return fmt.Sprintf("%d B", n)
	case n < mb:
		return fmt.Sprintf("%.1f KB", float64(n)/kb)
	case n < gb:
		return fmt.Sprintf("%.1f MB", float64(n)/mb)
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/gb)
	}
}

func usdText(n float64) string {
	return strconv.FormatFloat(n, 'f', 2, 64)
}

func statusText(status string) string {
	switch status {
	case "committed":
		return "Confermata"
	case "rolled_back":
		return "Annullata"
	case "open":
		return "Aperta"
	case "ok":
		return "Riuscito"
	case "error":
		return "Fallito"
	case "cancelled":
		return "Annullato"
	default:
		return cleanText(status)
	}
}

func cloudText(cloud string) string {
	switch cloud {
	case "allow":
		return "Consentito"
	case "ask":
		return "Chiedi prima"
	case "deny":
		return "Solo locale"
	default:
		return cleanText(cloud)
	}
}

func levelText(level string) string {
	switch level {
	case "step":
		return "Step"
	case "operation":
		return "Operazione"
	case "project":
		return "Progetto"
	case "longterm":
		return "Lungo termine"
	default:
		return cleanText(level)
	}
}

func durationText(started, ended string) string {
	if strings.TrimSpace(ended) == "" {
		return "–"
	}
	s, err1 := time.Parse(time.RFC3339, strings.TrimSpace(started))
	e, err2 := time.Parse(time.RFC3339, strings.TrimSpace(ended))
	if err1 != nil || err2 != nil {
		return "–"
	}
	return fmt.Sprintf("%.1f", e.Sub(s).Seconds())
}

func terminal(w any) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func modelText(model string) string {
	if model == "" || model == "unknown" {
		return "non dichiarato"
	}
	return cleanText(model)
}

func kindText(kind string) string {
	switch kind {
	case "init":
		return "inizio"
	case "commit":
		return "nuovi dati"
	case "observed":
		return "file osservati"
	default:
		return cleanText(kind)
	}
}
