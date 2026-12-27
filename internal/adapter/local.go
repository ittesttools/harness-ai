package adapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"harness/internal/envelope"
)

// openai parla con un server compatibile, su questo computer o nel cloud.
type openai struct {
	base   string // senza /v1
	name   string // modello dichiarato, vuoto = il primo del server
	secret func(context.Context) (string, error)
}

// Loopback dice se l'indirizzo porta a questo computer. Vale solo la forma
// numerica: un nome, localhost compreso, lo può spostare chi gestisce il DNS.
func Loopback(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback()
}

func (l openai) request(ctx context.Context, path string, body []byte) (io.ReadCloser, error) {
	local := Loopback(l.base)
	if !local && !strings.HasPrefix(l.base, "https://") {
		return nil, Unavailable
	}
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, l.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, Failure
	}
	req.Header.Set("Content-Type", "application/json")
	if l.secret != nil {
		key, err := l.secret(ctx)
		if err != nil {
			return nil, blocked("segreto del motore non leggibile, salvarlo con harness secrets set")
		}
		req.Header.Set("Authorization", "Bearer "+key)
	}
	tr := &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 0, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	if !local {
		tr.Proxy = http.ProxyFromEnvironment
	}
	client := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, Unavailable
	}
	if resp.StatusCode != 200 {
		defer resp.Body.Close()
		switch resp.StatusCode {
		case 401, 403:
			return nil, Auth
		case 429:
			return nil, &engineMessage{code: Quota, ResetAt: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
		case 408, 504:
			return nil, Timeout
		case 404, 502, 503:
			return nil, Unavailable
		}
		return nil, Failure
	}
	return resp.Body, nil
}
func (l openai) model(ctx context.Context) (string, error) {
	body, err := l.request(ctx, "/v1/models", nil)
	if err != nil {
		return "", err
	}
	defer body.Close()
	var m struct{ Data []struct{ ID string } }
	if json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&m) != nil || len(m.Data) == 0 || strings.TrimSpace(m.Data[0].ID) == "" {
		return "", Unavailable
	}
	return m.Data[0].ID, nil
}
func (l openai) generate(ctx context.Context, r Request, emit func(Delta)) (Result, error) {
	var res Result
	var err error
	model := l.name
	if model == "" {
		if model, err = l.model(ctx); err != nil {
			return res, err
		}
	}
	res.Model = model
	var content any = r.Prompt
	if len(r.Attachments) > 0 {
		if content, err = r.parts(func(media, data string) any {
			return map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + media + ";base64," + data}}
		}); err != nil {
			return res, err
		}
	}
	payload := map[string]any{"model": model, "messages": []any{map[string]any{"role": "user", "content": content}}, "stream": true, "stream_options": map[string]bool{"include_usage": true}}
	if r.MaxTokens > 0 {
		payload["max_tokens"] = r.MaxTokens
		res.MaxTokens = r.MaxTokens
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return res, Failure
	}
	body, err := l.request(ctx, "/v1/chat/completions", data)
	if err != nil {
		return res, err
	}
	defer body.Close()
	return stream(body, res, emit)
}
func stream(body io.Reader, res Result, emit func(Delta)) (Result, error) {
	reader := &io.LimitedReader{R: body, N: MaxOutput + 1}
	scan := bufio.NewScanner(reader)
	scan.Buffer(nil, MaxOutput+1)
	var text, frame strings.Builder
	done, finished, truncated := false, false, false
	consume := func() error {
		data := strings.TrimSpace(frame.String())
		frame.Reset()
		if data == "" {
			return nil
		}
		if data == "[DONE]" {
			done = true
			return nil
		}
		var chunk struct {
			Model   string
			Choices []struct {
				Delta  struct{ Content string }
				Finish string `json:"finish_reason"`
			}
			Usage *struct {
				Input  int64 `json:"prompt_tokens"`
				Output int64 `json:"completion_tokens"`
			}
			Error json.RawMessage
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			return Failure
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return structuredError(chunk.Error, "", "")
		}
		if chunk.Model != "" {
			res.Model = chunk.Model
		}
		if chunk.Usage != nil {
			res.Usage = envelope.Usage{InputTokens: chunk.Usage.Input, OutputTokens: chunk.Usage.Output}
		}
		if len(chunk.Choices) > 0 {
			c := chunk.Choices[0]
			if c.Finish != "" {
				finished = true
				truncated = c.Finish == "length"
			}
			if s := c.Delta.Content; s != "" {
				text.WriteString(s)
				emit(Delta{s})
			}
		}
		return nil
	}
	var err error
	for scan.Scan() {
		line := scan.Text()
		if line == "" {
			err = consume()
			if err != nil || done {
				break
			}
		} else if strings.HasPrefix(line, "data:") {
			frame.WriteString(strings.TrimPrefix(line, "data:"))
			frame.WriteByte('\n')
		}
	}
	if err == nil && !done {
		err = consume()
	}
	res.Text = text.String()
	if err != nil {
		return res, err
	}
	if truncated {
		return res, &engineMessage{code: Truncated, detail: "risposta interrotta al limite output_tokens del motore, aumentarlo in config.json"}
	}
	if reader.N <= 0 || scan.Err() != nil || (!done && !finished) || text.Len() == 0 {
		return res, Failure
	}
	return res, nil
}
