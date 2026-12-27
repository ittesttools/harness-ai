package ingest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, "2026-01-02T"+s+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

var cases = []struct {
	src      Source
	sessions int
	want     []Turn
}{
	{NewCodex("testdata/codex"), 1, []Turn{
		{Source: "codex", SessionID: "00000000-0000-0000-0000-000000000001", TurnID: "t1", Dir: "/prova/a", Engine: "codex", Model: "modello-x",
			Prompt: "crea un file", Response: "fatto", Files: []FileTouch{{"/prova/a/a.txt", OpCreate}, {"/prova/a/b.txt", OpEdit}},
			Started: at("10:00:01"), Ended: at("10:00:07"), InputTokens: 100, OutputTokens: 10, Complete: true},
		{Source: "codex", SessionID: "00000000-0000-0000-0000-000000000001", TurnID: "t2", Dir: "/prova/a", Engine: "codex", Model: "modello-x",
			Prompt: "e adesso?", Started: at("10:01:00"), Ended: at("10:01:02"), InputTokens: 150, OutputTokens: 5, Last: true},
	}},
	{NewClaude("testdata/claude"), 1, []Turn{
		{Source: "claude-code", SessionID: "s1", TurnID: "u1", Dir: "/prova", Engine: "claude", Model: "modello-y",
			Prompt: "scrivi due file\n\nanzi, tre", Response: "tutto finito", Files: []FileTouch{{"/prova/a.txt", OpCreate}, {"/prova/b.txt", OpEdit}},
			Started: at("10:00:01"), Ended: at("10:00:07"), InputTokens: 116, OutputTokens: 13, Complete: true},
		{Source: "claude-code", SessionID: "s1", TurnID: "u2", Dir: "/altra", Engine: "claude", Model: "modello-y",
			Prompt: "/pulisci il testo", Started: at("10:01:00"), Ended: at("10:01:01"), InputTokens: 4, OutputTokens: 2, Last: true},
	}},
	{NewAntigravity("testdata/antigravity"), 2, []Turn{
		{Source: "antigravity", SessionID: "conv-1", TurnID: "conv-1:0", Dir: "/prova/g", Engine: "gemini", Model: "modello-z",
			Prompt: "cerca e scrivi", Response: "ecco la risposta intera", Files: []FileTouch{{"/prova/g/a.md", OpCreate}, {"/prova/g/b.md", OpEdit}},
			Started: at("10:00:00"), Ended: at("10:00:03"), InputTokens: 35, OutputTokens: 7, Complete: true, Last: true},
	}},
}

func diff(t *testing.T, got, want []Turn) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", " ")
		w, _ := json.MarshalIndent(want, "", " ")
		t.Fatalf("turni diversi\navuti %s\nattesi %s", g, w)
	}
}

func TestFormati(t *testing.T) {
	for _, c := range cases {
		t.Run(c.src.Name(), func(t *testing.T) {
			list, err := c.src.Sessions(time.Time{})
			if err != nil || len(list) != c.sessions {
				t.Fatalf("sessioni %d, errore %v", len(list), err)
			}
			var got []Turn
			for _, s := range list {
				turns, cur, err := c.src.Read(s, Cursor{})
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, turns...)
				if again, same, err := c.src.Read(s, cur); err != nil || len(again) != 0 || same != cur {
					t.Fatalf("rilettura senza novità: %v %+v %v", again, same, err)
				}
			}
			diff(t, got, c.want)
			if none, err := c.src.Sessions(time.Now().Add(time.Hour)); err != nil || len(none) != 0 {
				t.Fatalf("since ignorato: %v %v", none, err)
			}
		})
	}
}

// Il file cresce a pezzi tagliati anche a metà riga: tenendo l'ultima versione
// di ogni turno si ottiene lo stesso risultato della lettura intera.
func TestRipresa(t *testing.T) {
	for _, c := range cases {
		t.Run(c.src.Name(), func(t *testing.T) {
			list, _ := c.src.Sessions(time.Time{})
			for _, s := range list {
				data, err := os.ReadFile(s.Path)
				if err != nil {
					t.Fatal(err)
				}
				whole, _, err := c.src.Read(s, Cursor{})
				if err != nil {
					t.Fatal(err)
				}
				for _, step := range []int{37, 200, 1000} {
					s.Path = filepath.Join(t.TempDir(), "s.jsonl")
					var cur Cursor
					var order []string
					last := map[string]Turn{}
					for n := step; ; n += step {
						if err := os.WriteFile(s.Path, data[:min(n, len(data))], 0o600); err != nil {
							t.Fatal(err)
						}
						turns, next, err := c.src.Read(s, cur)
						if err != nil {
							t.Fatal(err)
						}
						// Il cursore deve sopravvivere al salvataggio.
						raw, _ := json.Marshal(next)
						cur = Cursor{}
						if err := json.Unmarshal(raw, &cur); err != nil {
							t.Fatal(err)
						}
						for _, turn := range turns {
							if _, ok := last[turn.TurnID]; !ok {
								order = append(order, turn.TurnID)
							}
							last[turn.TurnID] = turn
						}
						if n >= len(data) {
							break
						}
					}
					var got []Turn
					for i, id := range order {
						// Vale al momento della lettura: poi ne è iniziato un altro.
						turn := last[id]
						turn.Last = whole[i].Last
						got = append(got, turn)
					}
					diff(t, got, whole)
				}
			}
		})
	}
}

func TestSostituitoOAccorciato(t *testing.T) {
	src := NewAntigravity("")
	row := func(text string) string {
		return `{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>` + text + `</USER_REQUEST>"}` + "\n"
	}
	s := Session{ID: "x", Path: filepath.Join(t.TempDir(), "s.jsonl")}
	var cur Cursor
	for _, text := range []string{"una richiesta", "UNA RICHIESTA", "corta", "corta e poi più lunga di prima"} {
		if err := os.WriteFile(s.Path, []byte(row(text)), 0o600); err != nil {
			t.Fatal(err)
		}
		turns, next, err := src.Read(s, cur)
		if err != nil || len(turns) != 1 || turns[0].Prompt != text {
			t.Fatalf("%q: %+v %v", text, turns, err)
		}
		cur = next
	}
	if err := os.Remove(s.Path); err != nil {
		t.Fatal(err)
	}
	if _, next, err := src.Read(s, cur); err == nil || next != cur {
		t.Fatal("file sparito: atteso un errore con il cursore invariato")
	}
}

func TestRigaTroppoLunga(t *testing.T) {
	defer func(n int) { maxLine = n }(maxLine)
	maxLine = 100 << 10
	exact := strings.Repeat("b", maxLine-1)
	in := "a\n" + strings.Repeat("x", 3*maxLine) + "\n" + exact + "\nc\nmonca"
	var got []string
	end, err := eachLine(bytes.NewBufferString(in), 0, func(off int64, raw []byte) {
		if !strings.HasPrefix(in[off:], string(raw)) {
			t.Fatalf("posizione %d sbagliata", off)
		}
		got = append(got, strings.TrimSpace(string(raw)))
	})
	if err != nil || end != int64(len(in)-len("monca")) || !reflect.DeepEqual(got, []string{"a", exact, "c"}) {
		t.Fatalf("righe %d, fine %d, errore %v", len(got), end, err)
	}
}

func TestClaudeInterrottoEConsumiParziali(t *testing.T) {
	s := Session{ID: "x", Path: filepath.Join(t.TempDir(), "s.jsonl")}
	rows := `{"type":"user","uuid":"u1","message":{"content":"ciao"}}
{"type":"assistant","message":{"id":"m1","stop_reason":null,"usage":{"output_tokens":1},"content":[{"type":"text","text":"guardo"}]}}
{"type":"assistant","message":{"id":"m1","stop_reason":null,"usage":{"output_tokens":8},"content":[{"type":"tool_use"}]}}
{"type":"user","uuid":"u2","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}
{"type":"user","uuid":"u3","message":{"content":[{"type":"image"}]}}
{"type":"assistant","isApiErrorMessage":true,"message":{"id":"m2","model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"API Error"}]}}
`
	if err := os.WriteFile(s.Path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, _, err := NewClaude("").Read(s, Cursor{})
	if err != nil || len(turns) != 2 {
		t.Fatalf("%+v %v", turns, err)
	}
	if a := turns[0]; a.Response != "" || a.OutputTokens != 8 || !a.Complete {
		t.Fatalf("interrotto: %+v", a)
	}
	if b := turns[1]; b.TurnID != "u3" || b.Prompt != "" || b.Response != "" || !b.Complete {
		t.Fatalf("solo immagine: %+v", b)
	}
}

func TestStripReminders(t *testing.T) {
	for in, want := range map[string]string{
		"<system-reminder>a</system-reminder>\nciao\n<system-reminder>b</system-reminder>": "ciao",
		"che cos'è <system-reminder>x</system-reminder> qui?":                              "che cos'è <system-reminder>x</system-reminder> qui?",
		"<system-reminder>mai chiuso":                                                      "<system-reminder>mai chiuso",
		"</system-reminder>":                                                               "</system-reminder>",
	} {
		if got := stripReminders(in); got != want {
			t.Errorf("%q: avuto %q, atteso %q", in, got, want)
		}
	}
}

func TestRadiceAssente(t *testing.T) {
	root := filepath.Join(t.TempDir(), "manca")
	for _, s := range []Source{NewCodex(root), NewClaude(root), NewAntigravity(root)} {
		if list, err := s.Sessions(time.Time{}); err != nil || len(list) != 0 {
			t.Errorf("%s: %v %v", s.Name(), list, err)
		}
	}
}

func TestRiscritturaCentrale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	src := NewClaude("")
	var cursor Cursor
	for i, text := range []string{"prima", "dopo!"} {
		padding := strings.Repeat(" ", 2048)
		data := padding + "\n" + `{"type":"user","uuid":"u","message":{"content":"` + text + `"}}` + "\n" + padding + "\n"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		when := time.Unix(100+int64(i), 0)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
		turns, next, err := src.Read(Session{Path: path}, cursor)
		if err != nil || len(turns) != 1 || turns[0].Prompt != text {
			t.Fatal(turns, err)
		}
		cursor = next
	}
}

func TestIdentificativoMancante(t *testing.T) {
	for src, rows := range map[Source]string{
		NewClaude(""): `{"type":"user","message":{"content":"ciao"}}`,
		NewCodex(""): `{"type":"event_msg","payload":{"type":"task_started"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":"ciao"}}`,
	} {
		path := filepath.Join(t.TempDir(), "s")
		if err := os.WriteFile(path, []byte(rows+"\n"+rows+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		turns, c, err := src.Read(Session{Path: path}, Cursor{})
		if err == nil || len(turns) != 0 || c.Offset != 0 {
			t.Fatal(src, turns, c, err)
		}
	}
}

func TestDataTrascrizioneIntera(t *testing.T) {
	root := t.TempDir()
	logs := filepath.Join(root, "brain", "s", ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"transcript.jsonl", "transcript_full.jsonl"} {
		path := filepath.Join(logs, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		when := time.Unix(int64(i)*100, 0)
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	list, err := NewAntigravity(root).Sessions(time.Unix(50, 0))
	if err != nil || len(list) != 1 || list[0].Modified.Unix() != 100 || filepath.Base(list[0].Path) != "transcript_full.jsonl" {
		t.Fatal(list, err)
	}
}

func TestErroreConRisultatiParziali(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-ok.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// ELOOP è riproducibile anche se i permessi di lettura non sono restrittivi.
	if err := os.Symlink("ciclo", filepath.Join(root, "ciclo")); err != nil {
		t.Fatal(err)
	}
	src := NewCodex(root)
	list, err := src.Sessions(time.Time{})
	if err == nil || len(list) != 1 || list[0].Path != path {
		t.Fatal(list, err)
	}
	if err = os.Remove(filepath.Join(root, "ciclo")); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(path); err == nil {
		f.Close()
		return
	}
	if _, err = src.Sessions(time.Time{}); err == nil {
		t.Fatal("errore di apertura perso")
	}
	if _, err = Changes(src, time.Time{}, func(Session) bool { return true }); err != nil {
		t.Fatal("riaperto un file invariato", err)
	}
}

func TestEsitoClaudeSenzaPatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	rows := `{"type":"user","uuid":"a","message":{"content":"ciao"}}
{"type":"user","message":{"content":[{"type":"tool_result"}]},"toolUseResult":{"filePath":"a","structuredPatch":null}}
{"type":"user","message":{"content":[{"type":"tool_result","is_error":true}]},"toolUseResult":{"filePath":"b","structuredPatch":[]}}
{"type":"user","message":{"content":[{"type":"tool_result"}]},"toolUseResult":{"filePath":"c","structuredPatch":{}}}
`
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	turns, _, err := NewClaude("").Read(Session{Path: path}, Cursor{})
	if err != nil || len(turns) != 1 || len(turns[0].Files) != 0 {
		t.Fatal(turns, err)
	}
}
