// Package semantic trasforma testi in vettori con un servizio compatibile OpenAI,
// già acceso oppure avviato al bisogno.
package semantic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type Kind string

const (
	Query    Kind = "query"
	Document Kind = "document"
)

var (
	// Disabled: manca la voce semantic, si cerca solo a parole.
	Disabled = errors.New("ricerca per significato non configurata")
	// Unavailable: il servizio non risponde o non si avvia.
	Unavailable = errors.New("servizio dei vettori non disponibile")

	tooLong = errors.New("testo oltre la capacità del modello")
	broken  = errors.New("connessione non riuscita")
)

// Embedder produce vettori di lunghezza unitaria, nell'ordine dei testi.
// Vettori con ID diversi non sono confrontabili.
type Embedder interface {
	ID() string
	Embed(ctx context.Context, kind Kind, texts []string) ([][]float32, error)
	Close() error
}

// Config è la voce semantic di config.json: url, oppure server e model.
type Config struct {
	URL    string `json:"url,omitempty"`
	Server string `json:"server,omitempty"`
	// Model è il file GGUF; con url è il nome, facoltativo, del modello servito.
	Model          string `json:"model,omitempty"`
	QueryPrefix    string `json:"query_prefix,omitempty"`
	DocumentPrefix string `json:"document_prefix,omitempty"`
	Pooling        string `json:"pooling,omitempty"`      // last se manca
	IdleSeconds    int    `json:"idle_seconds,omitempty"` // 120 se manca
	Remote         bool   `json:"remote,omitempty"`
	// Somiglianze minime, fra 0 e 1, per la categoria automatica e per segnalare
	// una proposta come molto simile. Zero lascia quelle predefinite.
	CategoryThreshold float64 `json:"category_threshold,omitempty"`
	SimilarThreshold  float64 `json:"similar_threshold,omitempty"`
}

// Validate controlla la voce senza toccare disco e rete. La voce vuota è valida.
func (c Config) Validate() error {
	if c == (Config{}) {
		return nil
	}
	switch {
	case (c.URL == "") == (c.Server == ""):
		return errors.New("semantic: indicare url oppure server e model")
	case c.IdleSeconds < 0 || c.IdleSeconds > 86400:
		return errors.New("semantic: idle_seconds deve stare fra 0 e 86400")
	case !(c.CategoryThreshold >= 0 && c.CategoryThreshold <= 1 && c.SimilarThreshold >= 0 && c.SimilarThreshold <= 1):
		return errors.New("semantic: category_threshold e similar_threshold devono stare fra 0 e 1")
	case !slices.Contains([]string{"", "last", "mean", "cls"}, c.Pooling):
		return errors.New("semantic: pooling deve essere last, mean o cls")
	}
	if c.Server != "" {
		if !filepath.IsAbs(c.Server) || !filepath.IsAbs(c.Model) {
			return errors.New("semantic: server e model devono essere percorsi assoluti")
		}
		if c.Remote {
			return errors.New("semantic: remote vale solo con url")
		}
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("semantic: url non valido")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); !c.Remote && u.Hostname() != "localhost" && (err != nil || !ip.IsLoopback()) {
		return errors.New("semantic: url deve essere un indirizzo locale, salvo remote: true")
	}
	return nil
}

type client struct {
	cfg    Config
	id     string
	base   string
	http   *http.Client
	server *server // nil con url
	dim    atomic.Int64
}

// New non avvia nulla: il server parte alla prima richiesta.
func New(c Config) (Embedder, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if c == (Config{}) {
		return nil, Disabled
	}
	if c.Pooling == "" {
		c.Pooling = "last"
	}
	if c.IdleSeconds == 0 {
		c.IdleSeconds = 120
	}
	e := &client{cfg: c, http: newHTTP(c.Remote)}
	var model string
	if c.Server != "" {
		print, err := fingerprint(c.Model)
		if err != nil {
			return nil, fmt.Errorf("semantic: modello non leggibile: %w", err)
		}
		model = print
		e.server = newServer(c, print, e.http)
	} else {
		u, _ := url.Parse(c.URL)
		e.base = strings.TrimSuffix(strings.TrimRight(c.URL, "/"), "/v1")
		// Senza il nome del modello resta solo l'indirizzo, porta esclusa.
		if model = "nome:" + c.Model; c.Model == "" {
			model = "url:" + u.Hostname() + strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1")
		}
	}
	data, _ := json.Marshal([]string{"1", model, c.Pooling, c.QueryPrefix, c.DocumentPrefix})
	e.id = fmt.Sprintf("v1-%x", sha256.Sum256(data))[:35]
	return e, nil
}

// newHTTP non segue rinvii; senza remote rifiuta anche i nomi che portano altrove.
func newHTTP(remote bool) *http.Client {
	t := &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second}
	d := &net.Dialer{}
	if remote {
		t.Proxy = http.ProxyFromEnvironment
	} else {
		d.Control = func(_, address string, _ syscall.RawConn) error {
			if a, err := netip.ParseAddrPort(address); err != nil || !a.Addr().IsLoopback() {
				return errors.New("indirizzo non locale")
			}
			return nil
		}
	}
	t.DialContext = d.DialContext
	return &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (e *client) ID() string { return e.id }

// Remote dice se i testi escono da questo computer.
func (e *client) Remote() bool {
	u, err := url.Parse(e.cfg.URL)
	if !e.cfg.Remote || err != nil || u.Hostname() == "localhost" {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return err != nil || !ip.IsLoopback()
}

func (e *client) Close() error {
	defer e.http.CloseIdleConnections()
	if e.server != nil {
		return e.server.close()
	}
	return nil
}

func (e *client) Embed(ctx context.Context, kind Kind, texts []string) ([][]float32, error) {
	var prefix string
	switch kind {
	case Query:
		prefix = e.cfg.QueryPrefix
	case Document:
		prefix = e.cfg.DocumentPrefix
	default:
		return nil, fmt.Errorf("tipo di testo sconosciuto: %q", kind)
	}
	for i, text := range texts {
		if strings.TrimSpace(text) == "" {
			return nil, fmt.Errorf("testo %d vuoto", i)
		}
	}
	if len(texts) == 0 {
		return nil, nil
	}
	base := e.base
	var p *process
	if e.server != nil {
		var err error
		if p, err = e.server.acquire(ctx); err != nil {
			return nil, err
		}
		defer e.server.release()
		base = p.child.base
	}
	out := make([][]float32, 0, len(texts))
	for batch := range slices.Chunk(texts, 32) {
		vectors, err := e.batch(ctx, base, prefix, batch)
		if err != nil {
			if p != nil && errors.Is(err, broken) && p.child.exitsSoon(ctx) {
				return nil, p.child.failure("terminato durante la richiesta")
			}
			return nil, err
		}
		out = append(out, vectors...)
	}
	return out, nil
}

// batch isola i testi troppo lunghi e di ciascuno fa la media delle due metà.
func (e *client) batch(ctx context.Context, base, prefix string, texts []string) ([][]float32, error) {
	out, err := e.post(ctx, base, prefix, texts)
	if !errors.Is(err, tooLong) {
		return out, err
	}
	if len(texts) > 1 {
		for _, text := range texts {
			one, err := e.batch(ctx, base, prefix, []string{text})
			if err != nil {
				return nil, err
			}
			out = append(out, one...)
		}
		return out, nil
	}
	a, b := halve(texts[0])
	if a == "" || b == "" {
		return nil, err
	}
	if out, err = e.post(ctx, base, prefix, []string{a, b}); err != nil {
		return nil, err
	}
	sum := make([]float64, len(out[0]))
	for _, vector := range out {
		for i, v := range vector {
			sum[i] += float64(v)
		}
	}
	mean, err := normalize(sum)
	return [][]float32{mean}, err
}

func (e *client) post(ctx context.Context, base, prefix string, texts []string) ([][]float32, error) {
	input := make([]string, len(texts))
	for i, text := range texts {
		input[i] = prefix + text
	}
	request := map[string]any{"input": input, "encoding_format": "float"}
	if e.server == nil && e.cfg.Model != "" {
		request["model"] = e.cfg.Model
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.http.Do(req)
	if err != nil {
		return nil, unavailable(ctx, err)
	}
	defer res.Body.Close()
	limit := int64(1+len(texts)) << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, unavailable(ctx, err)
	}
	if res.StatusCode != http.StatusOK {
		return nil, statusError(res.StatusCode, data)
	}
	if int64(len(data)) > limit {
		return nil, errors.New("risposta dei vettori troppo grande")
	}
	return e.decode(data, len(texts))
}

func unavailable(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("vettori: richiesta interrotta: %w", ctx.Err())
	}
	return fmt.Errorf("%w: %w: %v", Unavailable, broken, err)
}

func statusError(code int, data []byte) error {
	text := strings.ToLower(string(data))
	if code == http.StatusRequestEntityTooLarge {
		return tooLong
	}
	if code == 400 || code == 422 || code == 500 {
		for _, s := range []string{"too large", "too long", "context size", "context length", "context_length", "maximum input length"} {
			if strings.Contains(text, s) {
				return tooLong
			}
		}
	}
	message := strings.ToValidUTF8(strings.TrimSpace(string(data[:min(len(data), 300)])), "")
	if code >= 500 || code == http.StatusTooManyRequests {
		return fmt.Errorf("%w: HTTP %d %s", Unavailable, code, message)
	}
	return fmt.Errorf("servizio dei vettori: HTTP %d %s", code, message)
}

func (e *client) decode(data []byte, count int) ([][]float32, error) {
	// Puntatori: llama-server scrive null al posto dei valori non finiti.
	var response struct {
		Data []struct {
			Index     *int       `json:"index"`
			Embedding []*float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("risposta dei vettori non valida: %w", err)
	}
	if len(response.Data) != count {
		return nil, fmt.Errorf("attesi %d vettori, ricevuti %d", count, len(response.Data))
	}
	out := make([][]float32, count)
	size := len(response.Data[0].Embedding)
	for _, item := range response.Data {
		if item.Index == nil || *item.Index < 0 || *item.Index >= count || out[*item.Index] != nil {
			return nil, errors.New("indici dei vettori non validi")
		}
		if len(item.Embedding) == 0 || len(item.Embedding) != size {
			return nil, errors.New("vettori vuoti o di dimensioni diverse")
		}
		values := make([]float64, size)
		for i, v := range item.Embedding {
			if v == nil {
				return nil, errors.New("vettore con valori non finiti")
			}
			values[i] = *v
		}
		vector, err := normalize(values)
		if err != nil {
			return nil, err
		}
		out[*item.Index] = vector
	}
	// Una dimensione nuova vuol dire che dietro lo stesso ID c'è un altro modello.
	if !e.dim.CompareAndSwap(0, int64(size)) && e.dim.Load() != int64(size) {
		return nil, fmt.Errorf("dimensione dei vettori cambiata da %d a %d", e.dim.Load(), size)
	}
	return out, nil
}

func normalize(values []float64) ([]float32, error) {
	var sum float64
	for _, v := range values {
		sum += v * v
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, errors.New("vettore nullo o con valori non finiti")
	}
	out := make([]float32, len(values))
	for i, v := range values {
		out[i] = float32(v / norm)
	}
	return out, nil
}

// fingerprint riassume dimensione e 64 campioni del file: leggerlo tutto a ogni
// avvio costerebbe troppo, e un modello diverso cambia l'intestazione o tutti i pesi.
func fingerprint(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", errors.New("non è un file di modello")
	}
	const samples, block = 64, 64 << 10
	hash := sha256.New()
	fmt.Fprintln(hash, info.Size())
	if info.Size() <= samples*block {
		_, err = io.Copy(hash, f)
	} else {
		for i := int64(0); i < samples && err == nil; i++ {
			_, err = io.Copy(hash, io.NewSectionReader(f, (info.Size()-block)*i/(samples-1), block))
		}
	}
	return fmt.Sprintf("file:%x", hash.Sum(nil)), err
}
