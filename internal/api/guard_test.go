package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAllowed(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]bool{
		"127.0.0.1:8080": true, "localhost:8080": true, "[::1]:8080": true,
		"": false, "localhost": false, "localhost:80": false, "localhost:80800": false, "127.0.0.1:8081": false,
		"::1:8080": false, "evil.example:8080": false, "localhost.evil.example:8080": false,
		"127.0.0.1:8080.evil.example": false, "x@localhost:8080": false, "0.0.0.0:8080": false,
	} {
		if hostAllowed(host, 8080) != want {
			t.Errorf("host %q: atteso %v", host, want)
		}
		if host != "" && originAllowed("http://"+host, 8080) != want {
			t.Errorf("origine http://%s: attesa %v", host, want)
		}
	}
	for origin, want := range map[string]bool{
		"": true, "null": false, "http://": false, "https://localhost:8080": false,
		"localhost:8080": false, "http://localhost:8080/": false, "HTTP://localhost:8080": false,
	} {
		if originAllowed(origin, 8080) != want {
			t.Errorf("origine %q: attesa %v", origin, want)
		}
	}
}

func TestGuard(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		host, origin, site string
		status             int
	}{
		"senza origine":    {"localhost:8080", "", "", 204},
		"stessa pagina":    {"127.0.0.1:8080", "http://127.0.0.1:8080", "same-origin", 204},
		"indirizzo a mano": {"127.0.0.1:8080", "", "none", 204},
		"host estraneo":    {"evil.example:8080", "", "", 403},
		"origine estranea": {"localhost:8080", "https://evil.example", "", 403},
		"origine null":     {"localhost:8080", "null", "", 403},
		"altro sito":       {"localhost:8080", "", "cross-site", 403},
	} {
		called := false
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(204)
		})
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		w := httptest.NewRecorder()
		Guard(8080, next).ServeHTTP(w, r)
		if w.Code != c.status || called != (c.status == 204) {
			t.Errorf("%s: stato %d, passata %v", name, w.Code, called)
		}
		if c.status == 403 && (w.Body.String() != `{"error":{"code":"forbidden","message":"richiesta non ammessa"}}` || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json")) {
			t.Errorf("%s: corpo %q", name, w.Body)
		}
		for key, want := range map[string]string{
			"Content-Security-Policy":      "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
			"X-Content-Type-Options":       "nosniff",
			"Referrer-Policy":              "no-referrer",
			"Cross-Origin-Resource-Policy": "same-origin",
		} {
			if got := w.Header().Get(key); got != want {
				t.Errorf("%s: %s = %q", name, key, got)
			}
		}
	}
}

func TestBearer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ header, cookie, want string }{
		{"Bearer abc", "", "abc"},
		{"bEARER abc", "altro", "abc"},
		{"", "abc", ""},
		{"Basic eA==", "abc", ""},
		{"Basic eA==", "", ""},
		{"Bearer", "", ""},
		{"Bearerabc", "", ""},
		{"", "", ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		if c.header != "" {
			r.Header.Set("Authorization", c.header)
		}
		if c.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "harness_session", Value: c.cookie})
		}
		if got := bearer(r); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestCleanName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"relazione è.pdf":        "relazione è.pdf",
		"../../etc/passwd":       "passwd",
		`C:\Utenti\nota.txt`:     "nota.txt",
		"a\r\nX-Falso: 1\".txt":  "aX-Falso: 1.txt",
		"nota\u202efdp.exe":      "notafdp.exe",
		"":                       "file",
		"cartella/":              "file",
		".":                      "file",
		"..":                     "file",
		".\x00\".":               "file",
		" \t ":                   "file",
		strings.Repeat("è", 200): strings.Repeat("è", 120),
	} {
		if got := cleanName(name); got != want {
			t.Errorf("%q: %q, atteso %q", name, got, want)
		}
	}
}
