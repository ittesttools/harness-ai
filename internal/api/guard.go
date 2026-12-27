package api

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

const contentPolicy = "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

// hostAllowed ferma il DNS rebinding: conta solo il nome esatto con la porta.
func hostAllowed(host string, port int) bool {
	p := ":" + strconv.Itoa(port)
	return host == "127.0.0.1"+p || host == "localhost"+p || host == "[::1]"+p
}

// originAllowed ammette l'assenza di Origin: la CLI e gli agenti non la inviano.
func originAllowed(origin string, port int) bool {
	if origin == "" {
		return true
	}
	host, ok := strings.CutPrefix(origin, "http://")
	return ok && hostAllowed(host, port)
}

// Guard ammette solo richieste nate da questo computer e dalle pagine del server.
func Guard(port int, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if !hostAllowed(r.Host, port) || !originAllowed(r.Header.Get("Origin"), port) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			h.Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":{"code":"forbidden","message":"richiesta non ammessa"}}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// bearer legge token, sessione o codice dall'intestazione, l'unico posto ammesso.
func bearer(r *http.Request) string {
	scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if value = strings.TrimSpace(value); value != "" && strings.EqualFold(scheme, "Bearer") {
		return value
	}
	return ""
}

// cleanName rende un nome adatto a Content-Disposition.
func cleanName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.Map(func(r rune) rune {
		// I segni di direzione possono mascherare l'estensione vera del file.
		if r == '"' || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, name)
	if runes := []rune(name); len(runes) > 120 {
		name = string(runes[:120])
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}
