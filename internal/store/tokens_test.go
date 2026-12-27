package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func openTokens(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestTokens(t *testing.T) {
	t.Parallel()
	s := openTokens(t)
	if list, err := s.Tokens(); err != nil || list == nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	first, value, err := s.AddToken(" Telefono ", []string{"read", "run"}, []string{DefaultProject}, "mobile", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	secret, ok := strings.CutPrefix(value, "hrn_")
	if raw, err := base64.RawURLEncoding.DecodeString(secret); !ok || err != nil || len(raw) != 32 {
		t.Fatal("formato del valore", err)
	}
	if first.Name != "Telefono" || !strings.HasPrefix(first.ID, "tk_") || first.ExpiresAt == "" {
		t.Fatal(first)
	}
	second, other, err := s.AddToken("Agente", []string{"read"}, nil, "agent", time.Time{})
	if err != nil || other == value {
		t.Fatal(err)
	}
	got, err := s.CheckToken(value)
	if err != nil || got.ID != first.ID || !slices.Equal(got.Scopes, first.Scopes) || !slices.Equal(got.Projects, first.Projects) || got.Interface != "mobile" {
		t.Fatal(got, err)
	}
	list, err := s.Tokens()
	if err != nil || len(list) != 2 || list[0].ID != second.ID || list[1].ID != first.ID {
		t.Fatal(list, err)
	}
	raw, err := json.Marshal(list)
	if err != nil || strings.Contains(string(raw), "digest") || !strings.Contains(string(raw), `"projects":[]`) || strings.Contains(string(raw), "revoked_at") {
		t.Fatal(string(raw), err)
	}
	// Nell'archivio c'è solo l'impronta.
	var digest []byte
	if err = s.db.QueryRow("SELECT digest FROM tokens WHERE id=?", first.ID).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	if want := sha256.Sum256([]byte(value)); !bytes.Equal(digest, want[:]) {
		t.Fatal("impronta diversa")
	}
	if err = s.RevokeToken(first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckToken(value); err != ErrToken {
		t.Fatal("token revocato accettato", err)
	}
	if _, err = s.CheckToken(other); err != nil {
		t.Fatal("revoca estesa a un altro token", err)
	}
	if err = s.RevokeToken(first.ID); err == nil {
		t.Fatal("seconda revoca accettata")
	}
	if err = s.RevokeToken("tk_assente"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "hrn_", value + "x", first.ID} {
		if _, err = s.CheckToken(bad); err != ErrToken {
			t.Fatal(bad, err)
		}
	}
	// Scadenza raggiunta e progetti illeggibili: nessun accesso.
	if _, err = s.db.Exec("UPDATE tokens SET expires_at=? WHERE id=?", now(), second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckToken(other); err != ErrToken {
		t.Fatal("token scaduto accettato", err)
	}
	if _, err = s.db.Exec("UPDATE tokens SET expires_at=NULL,projects='null' WHERE id=?", second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckToken(other); !errors.Is(err, ErrCorrupt) {
		t.Fatal("progetti illeggibili accettati", err)
	}
}

func TestAddTokenInvalid(t *testing.T) {
	t.Parallel()
	s := openTokens(t)
	read := []string{"read"}
	for name, c := range map[string]struct {
		name             string
		scopes, projects []string
		face             string
		expires          time.Time
	}{
		"nome vuoto":          {" ", read, nil, "cli", time.Time{}},
		"nome lungo":          {strings.Repeat("è", 101), read, nil, "cli", time.Time{}},
		"nessun ambito":       {"a", nil, nil, "cli", time.Time{}},
		"ambito sconosciuto":  {"a", []string{"write"}, nil, "cli", time.Time{}},
		"ambito ripetuto":     {"a", []string{"read", "run", "read"}, nil, "cli", time.Time{}},
		"interfaccia":         {"a", read, nil, "fax", time.Time{}},
		"interfaccia vuota":   {"a", read, nil, "", time.Time{}},
		"progetto assente":    {"a", read, []string{"pr_assente"}, "cli", time.Time{}},
		"progetto senza ID":   {"a", read, []string{""}, "cli", time.Time{}},
		"scadenza già finita": {"a", read, nil, "cli", time.Now().Add(-time.Second)},
	} {
		if _, value, err := s.AddToken(c.name, c.scopes, c.projects, c.face, c.expires); err == nil || value != "" {
			t.Error(name, "accettato")
		}
	}
	if list, err := s.Tokens(); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	if _, _, err := s.AddToken(strings.Repeat("è", 100), read, nil, "cli", time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestTokenCan(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		scopes string
		can    string
	}{
		{"read", "read"},
		{"run", "run"},
		{"cloud", "cloud"},
		{"admin", "read run curate admin"},
		{"admin cloud", "read run curate admin cloud"},
		{"", ""},
	} {
		token := Token{Scopes: strings.Fields(c.scopes)}
		for _, scope := range append([]string{"", "altro"}, tokenScopes...) {
			if want := slices.Contains(strings.Fields(c.can), scope); token.Can(scope) != want {
				t.Errorf("%q può %q: atteso %v", c.scopes, scope, want)
			}
		}
	}
	if !(Token{}).Sees("pr_a") || !(Token{Projects: []string{"pr_a"}}).Sees("pr_a") || (Token{Projects: []string{"pr_a"}}).Sees("pr_b") {
		t.Fatal("progetti visibili")
	}
}
