package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultBase è l'indirizzo locale di harness.
	DefaultBase = "http://127.0.0.1:7788"
	// MaxResponse è il tetto (9 MiB) su ogni risposta e su ogni riga SSE.
	MaxResponse = 9 << 20
	apiPrefix   = "/api/v1"
)

var (
	idPattern  = regexp.MustCompile(`^[a-z]{2}_[0-9a-f-]{36}$`)
	runPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
)

// Client parla con l'API HTTP locale di harness: token, ambiti, progetti e
// consenso al cloud sono applicati lì. Qui nessuna regola di accesso è duplicata.
type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
}

// apiError è l'errore dell'API: Error() restituisce solo il message.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string { return e.Message }

// New valida la Base (solo http locale, senza percorso, utente o query) e
// costruisce il client HTTP senza rinvii e senza proxy.
func New(base, token string) (*Client, error) {
	if strings.TrimSpace(base) == "" {
		base = DefaultBase
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, errors.New("indirizzo del server di harness non valido")
	}
	if u.Scheme != "http" {
		return nil, errors.New("il server di harness va raggiunto con http")
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
	default:
		return nil, errors.New("il server di harness deve essere locale")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("l'indirizzo del server di harness non ammette percorsi")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("indirizzo del server di harness non valido")
	}
	return &Client{
		Base:  strings.TrimRight(u.String(), "/"),
		Token: token,
		HTTP: &http.Client{
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: (&net.Dialer{
					Timeout:   10 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// checkID verifica gli identificativi nel formato xx_<36 caratteri>.
func checkID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("identificativo non valido")
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte, extra map[string]string, limit int64) (*http.Response, error) {
	if limit <= 0 {
		limit = MaxResponse
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rdr)
	if err != nil {
		return nil, errors.New("richiesta al server di harness non valida")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	// I tentativi con chiave li contiamo noi, senza riprese del trasporto.
	if req.Header.Get("Idempotency-Key") != "" {
		req.GetBody = nil
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if strings.Contains(err.Error(), "connection refused") {
			return nil, errRefused
		}
		return nil, errors.New("chiamata al server di harness non riuscita")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
		resp.Body.Close()
		return nil, decodeError(resp.StatusCode, data)
	}
	return resp, nil
}

func decodeError(status int, data []byte) error {
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &payload) == nil && payload.Error.Message != "" {
		return &apiError{Status: status, Code: payload.Error.Code, Message: payload.Error.Message}
	}
	return &apiError{Status: status, Code: "http_error", Message: fmt.Sprintf("il server di harness ha risposto con stato %d", status)}
}

// call esegue una chiamata JSON su path, relativo a /api/v1.
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	return c.callWithHeaders(ctx, method, path, body, out, nil)
}

func (c *Client) callWithHeaders(ctx context.Context, method, path string, body, out any, headers map[string]string) error {
	var data []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return errors.New("corpo della richiesta non valido")
		}
		data = b
	}
	resp, err := c.request(ctx, method, apiPrefix+path, data, headers, MaxResponse)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponse))
	if err != nil {
		return errors.New("risposta del server di harness non leggibile")
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("risposta del server di harness non valida")
	}
	return nil
}

// raw legge fino a limit byte di risposta.
func (c *Client) raw(ctx context.Context, path string, limit int64) ([]byte, error) {
	resp, err := c.request(ctx, http.MethodGet, apiPrefix+path, nil, nil, limit)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// stream è un lettore SSE minimo: una sola ripresa con Last-Event-ID se la
// connessione cade a metà. on restituisce done=true per chiudere il flusso.
func (c *Client) stream(ctx context.Context, path string, on func(kind string, data []byte) (bool, error)) error {
	lastID := ""
	for attempt := 0; ; attempt++ {
		extra := map[string]string{"Accept": "text/event-stream"}
		if lastID != "" {
			extra["Last-Event-ID"] = lastID
		}
		resp, err := c.request(ctx, http.MethodGet, apiPrefix+path, nil, extra, MaxResponse)
		if err != nil {
			return err
		}
		id, dropped, rerr := readSSE(resp.Body, lastID, on)
		resp.Body.Close()
		if rerr != nil {
			return rerr
		}
		if id != "" {
			lastID = id
		}
		if !dropped {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt > 0 || lastID == "" {
			return errors.New("flusso di eventi interrotto dal server di harness")
		}
	}
}

func readSSE(r io.Reader, lastID string, on func(kind string, data []byte) (bool, error)) (string, bool, error) {
	br := bufio.NewReader(io.LimitReader(r, MaxResponse))
	var kind string
	var data []byte
	var id string
	haveData := false
	for {
		line, err := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if haveData {
				done, err := on(kind, data)
				if err != nil {
					return lastID, false, err
				}
				if done {
					return lastID, false, nil
				}
			}
			if id != "" {
				lastID = id
			}
			kind, data, id, haveData = "", nil, "", false
		case strings.HasPrefix(line, ":"):
			// commento: ignorato
		case strings.HasPrefix(line, "event:"):
			kind = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			v := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if haveData {
				data = append(data, '\n')
			}
			data = append(data, v...)
			haveData = true
		case strings.HasPrefix(line, "id:"):
			id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		}
		if err != nil {
			return lastID, true, nil // connessione chiusa o caduta a metà
		}
	}
}

// RunResult è l'esito di una corsa.
type RunResult struct {
	Text          string `json:"text"`
	Engine        string `json:"engine"`
	ExchangeID    string `json:"exchange_id"`
	TransactionID string `json:"transaction_id"`
}

// errRefused: nessuno in ascolto, quindi la richiesta non è mai partita.
var errRefused = errors.New("Il server di harness non è attivo: avvialo con `harness serve`")

var errUnknown = errors.New("collegamento perso con harness: esito ignoto. Prima di ripetere, controllare con search_memory se la risposta è stata conservata")

func (c *Client) start(ctx context.Context, path string, body map[string]any) (string, error) {
	headers := map[string]string{"Idempotency-Key": rand.Text()}
	for i := range 2 {
		var out struct {
			RunID string `json:"run_id"`
		}
		err := c.callWithHeaders(ctx, http.MethodPost, path, body, &out, headers)
		if err == nil && runPattern.MatchString(out.RunID) {
			return out.RunID, nil
		}
		var ae *apiError
		if errors.As(err, &ae) || i == 0 && errors.Is(err, errRefused) {
			return "", err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return "", errUnknown
}

// run avvia una corsa su path (/runs o /exchanges/{id}/rerun), ripete una volta
// senza consenso cloud se l'API lo chiede, poi segue gli eventi.
func (c *Client) run(ctx context.Context, path string, body map[string]any) (RunResult, error) {
	var res RunResult
	var text strings.Builder
	if body == nil {
		body = map[string]any{}
	}
	body["allow_cloud"] = true
	runID, err := c.start(ctx, path, body)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden && ae.Code == "cloud_consent_required" {
		body["allow_cloud"] = false
		runID, err = c.start(ctx, path, body)
	}
	if err != nil {
		return res, err
	}

	abandon := func() error {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return c.call(cctx, http.MethodPost, "/runs/"+runID+"/cancel", map[string]any{}, nil)
	}
	ended := false
	stop, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-ctx.Done():
			// Vale anche per la scadenza: nessuno aspetta più la risposta.
			_ = abandon()
		case <-stop:
		}
	}()

	serr := c.stream(ctx, "/runs/"+runID+"/events", func(kind string, data []byte) (bool, error) {
		switch kind {
		case "TEXT_MESSAGE_START":
			text.Reset()
		case "TEXT_MESSAGE_CONTENT":
			var ev struct {
				Delta string `json:"delta"`
			}
			if json.Unmarshal(data, &ev) == nil {
				text.WriteString(ev.Delta)
			}
		case "CUSTOM":
			var ev struct {
				Name  string `json:"name"`
				Value struct {
					Execution struct {
						Engine string `json:"engine"`
					} `json:"execution"`
					Identity struct {
						ExchangeID    string `json:"exchange_id"`
						TransactionID string `json:"transaction_id"`
					} `json:"identity"`
				} `json:"value"`
			}
			if json.Unmarshal(data, &ev) == nil && ev.Name == "envelope" {
				res.Engine = ev.Value.Execution.Engine
				res.ExchangeID = ev.Value.Identity.ExchangeID
				res.TransactionID = ev.Value.Identity.TransactionID
			}
		case "RUN_FINISHED":
			ended = true
			return true, nil
		case "RUN_ERROR":
			ended = true
			var ev struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(data, &ev) == nil && ev.Message != "" {
				return false, errors.New(ev.Message)
			}
			return false, errors.New("esecuzione interrotta dal server di harness")
		}
		return false, nil
	})

	res.Text = text.String()
	close(stop)
	<-finished
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if serr != nil && !ended {
		_ = abandon()
		return res, errUnknown
	}
	return res, serr
}
