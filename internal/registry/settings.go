package registry

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"harness/internal/notice"
	"harness/internal/secrets"
	"harness/internal/semantic"
)

// Settings è tutto ciò che config.json può contenere. Motori e regole restano
// grezzi: li controlla Parse.
type Settings struct {
	Semantic      semantic.Config            `json:"semantic,omitzero"`
	Ingest        IngestSettings             `json:"ingest,omitzero"`
	Engines       map[string]json.RawMessage `json:"engines,omitempty"`
	Routes        []json.RawMessage          `json:"routes,omitempty"`
	Notifications *Notices                   `json:"notifications,omitempty"`
	CloudJobs     int                        `json:"cloud_jobs,omitempty"`
	Backup        BackupSettings             `json:"backup,omitzero"`
	Vault         secrets.Config             `json:"vault,omitzero"`
}

// Notices sono gli avvisi voluti: true e false valgono per tutti, come prima, un
// elenco per i soli eventi nominati.
type Notices struct {
	all    bool
	events []string
}

func (n *Notices) UnmarshalJSON(raw []byte) error {
	*n = Notices{}
	if json.Unmarshal(raw, &n.all) == nil {
		return nil
	}
	if err := json.Unmarshal(raw, &n.events); err != nil {
		return err
	}
	if slices.ContainsFunc(n.events, func(e string) bool { return !slices.Contains(notice.Events, e) }) {
		return errors.New("evento sconosciuto")
	}
	return nil
}
func (n Notices) MarshalJSON() ([]byte, error) {
	if n.events != nil {
		return json.Marshal(n.events)
	}
	return json.Marshal(n.all)
}

// Wants vale anche senza configurazione: tutti gli avvisi.
func (n *Notices) Wants(event string) bool {
	return n == nil || n.all || slices.Contains(n.events, event)
}

type BackupSettings struct {
	Restic string `json:"restic,omitempty"`
	Repo   string `json:"repo,omitempty"`
}

// Parse applica a un config.json tutti i controlli dell'avvio, senza contattare
// i motori.
func Parse(raw []byte) (Settings, error) {
	x, err := ParseSettings(raw)
	if err == nil {
		_, _, err = load(raw, "")
	}
	return x, err
}

// ParseSettings controlla solo la parte che riguarda il server.
func ParseSettings(raw []byte) (Settings, error) {
	var x Settings
	if json.Unmarshal(raw, &x) != nil || x.CloudJobs < 0 || x.CloudJobs > 8 {
		return Settings{}, errors.New("config.json non valido: controllare notifications (true, false o un elenco fra " + strings.Join(notice.Events, ", ") + "), cloud_jobs (massimo 8) e backup")
	}
	if err := x.Semantic.Validate(); err != nil {
		return Settings{}, err
	}
	if err := x.Vault.Validate(); err != nil {
		return Settings{}, err
	}
	return x, nil
}

type IngestSettings struct {
	Enabled bool              `json:"enabled,omitempty"`
	Folders map[string]string `json:"folders,omitempty"`
	Roots   map[string]string `json:"roots,omitempty"`
}
