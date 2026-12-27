package adapter

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Formati della documentazione di Claude Code.
func TestClaudeQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		clock := now.Add(3 * time.Hour).Local().Format("3:04pm")
		event := func(status string, d time.Duration) string {
			return fmt.Sprintf(`{"type":"rate_limit_event","rate_limit_info":{"status":%q,"resetsAt":%d}}`+"\n", status, now.Add(d).Unix())
		}
		result := `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"%s"}`
		for _, x := range []struct {
			data string
			want time.Duration
		}{
			{`{"type":"assistant","message":{"content":[{"type":"text","text":"You've hit your session limit · resets ` + clock + `"}]},"error":"rate_limit"}`, 3 * time.Hour},
			{fmt.Sprintf(result, "You've hit your weekly limit · resets "+clock), 3 * time.Hour},
			{`{"type":"result","is_error":true,"result":"You've hit your Opus limit · resets ` + clock + `"}`, 3 * time.Hour},
			{event("allowed", 6*24*time.Hour) + event("rejected", time.Hour) + fmt.Sprintf(result, "Request rejected (429)"), time.Hour},
		} {
			_, err := decodeCLI(strings.NewReader(x.data), "claude", func(Delta) {})
			if !errors.Is(err, Quota) || !ResetAt(err).Equal(now.Add(x.want)) {
				t.Fatal(x.data, err, ResetAt(err))
			}
		}
		// Un nuovo tentativo di Claude non è un esaurimento.
		ok := `{"type":"system","subtype":"api_retry","error":"rate_limit"}
{"type":"result","subtype":"success","result":"ciao"}`
		if res, err := decodeCLI(strings.NewReader(ok), "claude", func(Delta) {}); err != nil || res.Text != "ciao" {
			t.Fatal(res, err)
		}
	})
}

func TestTextReset(t *testing.T) {
	at := func(d, h, m, s int) time.Time {
		return time.Date(2026, 12, d, h, m, s, 0, time.FixedZone("locale", 3600))
	}
	for _, x := range []struct {
		text      string
		now, want time.Time
	}{
		{"try again at 5:36 PM", at(27, 17, 36, 10), at(27, 17, 37, 10)},
		{"try again at 11:59 PM", at(28, 0, 1, 0), at(28, 0, 2, 0)},
		{"try again at 5:36 PM", at(27, 18, 0, 0), at(28, 17, 36, 0)},
		{"resets 5pm", at(27, 16, 0, 0), at(27, 17, 0, 0)},
		{"resets Mon 12:00am", at(27, 16, 0, 0), at(28, 0, 0, 0)}, // il 27 è domenica
		{"resets Sun 3:00pm", at(27, 16, 0, 0), at(27, 15, 0, 0).AddDate(0, 0, 7)},
	} {
		if got := textReset(x.text, x.now); !got.Equal(x.want) {
			t.Fatal(x.text, x.now, got)
		}
	}
}

func TestRetryAfterHTTP(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("la sandbox vieta l'ascolto su loopback")
	} else if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(429)
	}))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	_, err = openai{base: "http://" + l.Addr().String()}.generate(t.Context(), Request{Prompt: "x"}, func(Delta) {})
	if d := time.Until(ResetAt(err)); !errors.Is(err, Quota) || d < 590*time.Second || d > 600*time.Second {
		t.Fatal(err, d)
	}
}

func TestGeminiReset(t *testing.T) {
	want := time.Now().Add(time.Hour).Truncate(time.Second)
	data := fmt.Sprintf(`{"event":"error","error":{"code":429,"resets_at":%d}}`, want.Unix())
	if _, err := decodeGemini(strings.NewReader(data), func(Delta) {}); !errors.Is(err, Quota) || !ResetAt(err).Equal(want) {
		t.Fatal(err, ResetAt(err))
	}
}
