package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"harness/internal/envelope"
)

// ErrToken non distingue i casi: chi prova un valore non deve sapere se è esistito.
var ErrToken = errors.New("token non valido")

var (
	tokenScopes     = []string{"read", "run", "curate", "admin", "cloud"}
	tokenInterfaces = []string{"cli", "web", "desktop", "mobile", "voice", "ide", "agent"}
)

// Token descrive un accesso. Il valore si vede solo alla creazione.
type Token struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	CreatedAt string   `json:"created_at"`
	ExpiresAt string   `json:"expires_at,omitempty"`
	RevokedAt string   `json:"revoked_at,omitempty"`
	Scopes    []string `json:"scopes"`
	Projects  []string `json:"projects"` // vuoto = tutti
	Interface string   `json:"interface"`
}

// Can dice se l'ambito è concesso. L'uso del cloud va sempre dato in modo esplicito.
func (t Token) Can(scope string) bool {
	if slices.Contains(t.Scopes, scope) {
		return true
	}
	return slices.Contains([]string{"read", "run", "curate"}, scope) && slices.Contains(t.Scopes, "admin")
}

func (t Token) Sees(project string) bool {
	return len(t.Projects) == 0 || slices.Contains(t.Projects, project)
}

const tokenColumns = "SELECT id,name,created_at,coalesce(expires_at,''),coalesce(revoked_at,''),scopes,projects,interface FROM tokens"

func scanToken(row scanner) (Token, error) {
	var t Token
	var scopes, projects string
	err := row.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.ExpiresAt, &t.RevokedAt, &scopes, &projects, &t.Interface)
	if err != nil {
		return Token{}, err
	}
	// Un elenco illeggibile non deve diventare "tutti i progetti".
	if json.Unmarshal([]byte(scopes), &t.Scopes) != nil || json.Unmarshal([]byte(projects), &t.Projects) != nil || t.Scopes == nil || t.Projects == nil {
		return Token{}, fmt.Errorf("token %s: %w", t.ID, ErrCorrupt)
	}
	return t, nil
}

// AddToken crea un token e ne restituisce il valore, che non si potrà più rileggere.
func (s *Store) AddToken(name string, scopes, projects []string, face string, expires time.Time) (Token, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return Token{}, "", errors.New("nome del token obbligatorio, massimo 100 caratteri")
	}
	if len(scopes) == 0 {
		return Token{}, "", errors.New("serve almeno un ambito")
	}
	for i, scope := range scopes {
		if !slices.Contains(tokenScopes, scope) {
			return Token{}, "", fmt.Errorf("ambito sconosciuto: %q", scope)
		}
		if slices.Contains(scopes[:i], scope) {
			return Token{}, "", fmt.Errorf("ambito ripetuto: %q", scope)
		}
	}
	if !slices.Contains(tokenInterfaces, face) {
		return Token{}, "", fmt.Errorf("interfaccia sconosciuta: %q", face)
	}
	for _, id := range projects {
		// Project("") è il progetto predefinito: qui un ID vuoto è un errore.
		if id == "" {
			return Token{}, "", errors.New("progetto senza ID")
		}
		if _, err := s.Project(id); err != nil {
			return Token{}, "", fmt.Errorf("progetto %q: %w", id, err)
		}
	}
	at := time.Now()
	t := Token{
		ID: envelope.NewID("tk"), Name: name, CreatedAt: at.UTC().Format(time.RFC3339Nano), Interface: face,
		Scopes: slices.Clone(scopes), Projects: append([]string{}, projects...),
	}
	if !expires.IsZero() {
		if !expires.After(at) {
			return Token{}, "", errors.New("scadenza già passata")
		}
		t.ExpiresAt = expires.UTC().Format(time.RFC3339Nano)
	}
	rawScopes, err := json.Marshal(t.Scopes)
	if err != nil {
		return Token{}, "", err
	}
	rawProjects, err := json.Marshal(t.Projects)
	if err != nil {
		return Token{}, "", err
	}
	var secret [32]byte
	rand.Read(secret[:]) // non restituisce mai errori: se manca il caso, il processo termina
	value := "hrn_" + base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(value))
	_, err = s.db.Exec("INSERT INTO tokens(id,name,digest,created_at,expires_at,scopes,projects,interface) VALUES(?,?,?,?,nullif(?,''),?,?,?)",
		t.ID, t.Name, digest[:], t.CreatedAt, t.ExpiresAt, string(rawScopes), string(rawProjects), t.Interface)
	if err != nil {
		return Token{}, "", err
	}
	return t, value, nil
}

// Tokens elenca tutti i token, anche scaduti e revocati, dal più recente.
func (s *Store) Tokens() ([]Token, error) {
	// Gli ID sono ordinati nel tempo; created_at come testo non lo è del tutto.
	rows, err := s.db.Query(tokenColumns + " ORDER BY id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) RevokeToken(id string) error {
	return s.write(func(tx *sql.Tx) error {
		var revoked bool
		if err := tx.QueryRow("SELECT revoked_at IS NOT NULL FROM tokens WHERE id=?", id).Scan(&revoked); err != nil {
			return fmt.Errorf("token %q: %w", id, err)
		}
		if revoked {
			return fmt.Errorf("token %q già revocato", id)
		}
		_, err := tx.Exec("UPDATE tokens SET revoked_at=? WHERE id=?", now(), id)
		return err
	})
}

// CheckToken riconosce un token valido dal suo valore.
func (s *Store) CheckToken(value string) (Token, error) {
	digest := sha256.Sum256([]byte(value))
	return validToken(s.db.QueryRow(tokenColumns+" WHERE digest=?", digest[:]))
}

// CheckTokenID ricontrolla un lavoro senza conservarvi il segreto.
func (s *Store) CheckTokenID(id string) (Token, error) {
	return validToken(s.db.QueryRow(tokenColumns+" WHERE id=?", id))
}

func validToken(row scanner) (Token, error) {
	t, err := scanToken(row)
	if errors.Is(err, ErrNotFound) {
		return Token{}, ErrToken
	}
	if err != nil {
		return Token{}, err
	}
	if t.RevokedAt != "" {
		return Token{}, ErrToken
	}
	if t.ExpiresAt != "" {
		end, err := time.Parse(time.RFC3339Nano, t.ExpiresAt)
		if err != nil || !time.Now().Before(end) {
			return Token{}, ErrToken
		}
	}
	return t, nil
}
