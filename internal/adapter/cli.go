package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"harness/internal/envelope"
)

func executable(path string) (string, error) {
	p, err := exec.LookPath(path)
	if err != nil {
		return "", Unavailable
	}
	return filepath.Abs(p)
}
func (e *engine) args(dir string, files []Attachment) []string {
	var model []string
	if e.Model != "" {
		model = []string{"--model", e.Model}
	}
	switch e.Type {
	case Codex:
		args := append([]string{"exec"}, model...)
		for _, f := range files {
			// -i accetta più valori: deve seguirlo sempre un'altra opzione.
			args = append(args, "-i", f.Path)
		}
		return append(args, "--disable", "shell_tool", "--json", "--ephemeral", "--skip-git-repo-check", "--ignore-user-config", "--no-subagents", "--sandbox", "read-only", "-C", dir, "-")
	case Claude:
		var input []string
		if len(files) > 0 {
			input = []string{"--input-format", "stream-json"}
		}
		return append([]string{"-p", "--output-format", "stream-json", "--verbose", "--tools", "", "--no-session-persistence", "--permission-mode", "default", "--restricted", "--strict-mcp-config", "--safe-mode", "--disable-slash-commands", "--include-partial-messages"}, append(input, model...)...)
	case Antigravity:
		return append(model, "--output-format", "stream-json", "--input-format", "stream-json", "--sandbox", "--disable-slash-commands", "--no-server", "--print=")
	}
	return nil
}

// exitGrace è il tempo concesso alla CLI per uscire dopo l'evento finale.
const exitGrace = 2 * time.Second

// killGroup ripete il segnale perché un figlio creato durante il primo invio
// può sfuggirgli. Chi ha aperto una propria sessione resta fuori dal gruppo.
func killGroup(pid int) {
	for limit := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if errors.Is(syscall.Kill(-pid, syscall.SIGKILL), syscall.ESRCH) || time.Now().After(limit) {
			return
		}
	}
}

type diagnostics struct{ buf bytes.Buffer }

func (d *diagnostics) Write(p []byte) (int, error) {
	d.buf.Write(p[:min(len(p), 65536-d.buf.Len())])
	return len(p), nil
}
func (e *engine) cli(ctx context.Context, r Request, emit func(Delta)) (res Result, err error) {
	path, err := executable(e.Path)
	if err != nil {
		return res, Unavailable
	}
	dir := r.Dir
	if dir == "" {
		if dir, err = os.MkdirTemp("", "harness-"); err != nil {
			return res, Unavailable
		}
		defer os.RemoveAll(dir)
	}
	args := e.args(dir, r.Attachments)
	if args == nil {
		return res, Unavailable
	}
	program, args, err := e.cage.Wrap(cell{kind: e.Type, home: os.Getenv("HOME"), data: e.Data, work: dir, path: path, args: args})
	if err != nil {
		return res, err
	}
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	cmd.Env = []string{"LANG=en_US.UTF-8", "PATH=" + filepath.Dir(path) + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"}
	for _, key := range []string{"HOME", "USER", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	cmd.Stdin = strings.NewReader(r.Prompt)
	if e.Type == Antigravity {
		line, _ := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": r.Prompt}})
		cmd.Stdin = bytes.NewReader(append(line, '\n'))
	}
	if e.Type == Claude && len(r.Attachments) > 0 {
		content, err := r.parts(func(media, data string) any {
			return map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": media, "data": data}}
		})
		if err != nil {
			return res, err
		}
		line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
		cmd.Stdin = bytes.NewReader(append(line, '\n'))
	}
	var diag diagnostics
	cmd.Stderr = &diag
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return res, Unavailable
	}
	defer pipe.Close()
	if ctx.Err() != nil {
		return res, Classify(ctx.Err())
	}
	if err = cmd.Start(); err != nil {
		return res, Unavailable
	}
	kill := func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	complete := false
	stop := context.AfterFunc(ctx, func() {
		kill()
		// Un nipote sfuggito al segnale può tenere aperta la pipe.
		pipe.Close()
	})
	// Anche un panic dell'osservatore deve chiudere il gruppo e raccogliere il figlio.
	defer func() {
		if err != nil || !complete {
			kill()
		}
		grace := time.AfterFunc(exitGrace, kill)
		wait := cmd.Wait()
		late := !grace.Stop()
		killGroup(cmd.Process.Pid)
		stop()
		if ctx.Err() != nil {
			err = Classify(ctx.Err())
			return
		}
		if err == nil && wait != nil {
			// La risposta è completa: un processo rimasto in sottofondo o
			// un'uscita lenta, interrotta da noi, non la invalidano.
			status, _ := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if errors.Is(wait, exec.ErrWaitDelay) && cmd.ProcessState.ExitCode() == 0 || late && status.Signal() == syscall.SIGKILL {
				wait = nil
			}
		}
		if wait != nil || err != nil {
			line, _, _ := strings.Cut(strings.TrimSpace(diag.buf.String()), "\n")
			kind := diagnostic(line)
			// Un avviso generico non nasconde una causa riconosciuta.
			if report, ok := err.(*engineMessage); ok && (report.code != Failure || kind == Failure) {
				if report.code == Quota && report.ResetAt.IsZero() {
					report.ResetAt = textReset(diag.buf.String(), time.Now())
				}
				return
			}
			if refused := e.cage.Refused(line); refused != nil {
				err = refused
				return
			}
			if kind == Quota {
				err = messageError(kind, diag.buf.String())
			} else {
				err = kind
			}
		}
	}()
	reader := &io.LimitedReader{R: pipe, N: MaxOutput + 1}
	if e.Type == Antigravity {
		res, err = decodeGemini(reader, emit)
	} else {
		res, err = decodeCLI(reader, e.Type, emit)
	}
	complete = true
	if reader.N <= 0 {
		err = Failure
	}
	return res, err
}

type usage struct {
	Thinking int64 `json:"thinking_tokens"`
	Input    int64 `json:"input_tokens"`
	Output   int64 `json:"output_tokens"`
	Read     int64 `json:"cache_read_input_tokens"`
	Created  int64 `json:"cache_creation_input_tokens"`
}
type event struct {
	Type, Subtype, Model string
	Result               string
	ModelID              string `json:"model_id"`
	ModelUsage           map[string]json.RawMessage
	Thread, Turn         struct{ Model string }
	Code                 json.RawMessage
	IsError              bool `json:"is_error"`
	APIStatus            int  `json:"api_error_status"`
	Error                json.RawMessage
	Usage                *usage
	Item                 struct{ Type, Text string }
	Message              json.RawMessage
	Event                struct {
		Type  string
		Delta struct{ Type, Text string }
	}
}

func decodeCLI(reader io.Reader, kind string, emit func(Delta)) (Result, error) {
	var res Result
	var out strings.Builder
	appendText := func(s string) {
		if s != "" {
			out.WriteString(s)
			emit(Delta{s})
		}
	}
	// Claude ripete a blocchi interi il testo già arrivato a pezzi: confirmed è
	// la parte di out già confrontata con un blocco.
	confirmed := 0
	diverged := &engineMessage{code: Failure, detail: "il testo definitivo non corrisponde a quello ricevuto"}
	confirm := func(block string) bool {
		pending := out.String()[confirmed:]
		switch {
		case pending == "" && strings.HasSuffix(out.String(), block):
			return true // vuoto o ripetuto
		case strings.HasPrefix(block, pending):
			appendText(block[len(pending):])
			confirmed = out.Len()
			return true
		case strings.HasPrefix(pending, block):
			confirmed += len(block)
			return true
		}
		return false
	}
	// conclude confronta il risultato finale, che riporta tutto il testo o solo
	// l'ultimo blocco. Gli spazi ai margini non sono una differenza.
	conclude := func(final string) bool {
		text := out.String()
		switch {
		case strings.HasSuffix(strings.TrimSpace(text), strings.TrimSpace(final)):
			return true
		case strings.HasPrefix(final, text):
			appendText(final[len(text):])
			return true
		case confirmed < len(text) && strings.HasPrefix(final, text[confirmed:]):
			appendText(final[len(text)-confirmed:])
			return true
		}
		return false
	}
	var hints quotaHints
	decoder := json.NewDecoder(reader)
	// Gli avvisi di Codex, per esempio le riconnessioni, contano solo se il
	// turno non si conclude.
	var warning error
	done := false
	// Dopo l'evento finale non si legge oltre: un processo in sottofondo può
	// tenere aperta l'uscita.
	for !done {
		var ev event
		err := hints.decode(decoder, &ev)
		if err == io.EOF {
			break
		}
		if err != nil {
			res.Text = out.String()
			return res, Failure
		}
		if ev.Usage != nil {
			u := ev.Usage
			res.Usage = envelope.Usage{InputTokens: u.Input + u.Read + u.Created, OutputTokens: u.Output + u.Thinking}
		}
		for _, name := range []string{ev.Thread.Model, ev.Turn.Model, ev.ModelID, ev.Model} {
			if name != "" {
				res.Model = name
			}
		}
		if res.Model == "" && len(ev.ModelUsage) == 1 {
			for model := range ev.ModelUsage {
				res.Model = model
			}
		}
		if ev.Subtype == "api_retry" {
			continue // Claude riprova da solo: conta solo l'esito
		}
		if ev.IsError || ev.Type == "error" || ev.Type == "turn.failed" || strings.HasPrefix(ev.Subtype, "error") || len(ev.Error) > 0 && string(ev.Error) != "null" {
			res.Text = out.String()
			message := ev.Result
			if message == "" {
				_ = json.Unmarshal(ev.Message, &message)
			}
			if message == "" {
				// Claude mette il testo dell'errore in un normale messaggio.
				var msg struct{ Content []struct{ Text string } }
				if json.Unmarshal(ev.Message, &msg) == nil && len(msg.Content) > 0 {
					message = msg.Content[0].Text
				}
			}
			code := strings.Trim(string(ev.Code), "\"")
			if code == "" {
				code = ev.Subtype
			}
			if status := strconv.Itoa(ev.APIStatus); codeFor(status) != Failure {
				code = status
			}
			report := structuredError(ev.Error, code, message)
			if kind != Codex || ev.Type == "turn.failed" || ev.Type == "turn.completed" {
				if Classify(report) == Failure && Classify(warning) == Quota {
					report = warning
				}
				return res, hints.apply(report)
			}
			warning = report
		}
		switch kind {
		case Codex:
			if ev.Type == "item.completed" && ev.Item.Type == "agent_message" {
				appendText(ev.Item.Text)
			}
			if ev.Type == "turn.completed" {
				done = true
			}
		case Claude:
			if ev.Type == "stream_event" && ev.Event.Delta.Type == "text_delta" {
				appendText(ev.Event.Delta.Text)
			}
			if ev.Type == "assistant" {
				var msg struct {
					Model   string
					Content []struct{ Type, Text string }
				}
				if json.Unmarshal(ev.Message, &msg) == nil {
					if msg.Model != "" {
						res.Model = msg.Model
					}
					for _, part := range msg.Content {
						if part.Type == "text" && !confirm(part.Text) {
							res.Text = out.String()
							return res, diverged
						}
					}
				}
			}
			if ev.Type == "result" {
				if !conclude(ev.Result) {
					res.Text = out.String()
					return res, diverged
				}
				done = true
			}
		}
	}
	res.Text = out.String()
	if !done || out.Len() == 0 {
		if warning != nil {
			return res, hints.apply(warning)
		}
		return res, Failure
	}
	return res, nil
}
