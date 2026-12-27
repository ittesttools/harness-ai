package registry

import (
	"encoding/json"
	"strings"
	"testing"

	"harness/internal/notice"
)

func TestNotices(t *testing.T) {
	for raw, want := range map[string][2]bool{ // job, quota
		`{}`: {true, true}, `{"notifications":null}`: {true, true}, `{"notifications":true}`: {true, true},
		`{"notifications":false}`: {}, `{"notifications":[]}`: {}, `{"notifications":["quota"]}`: {false, true},
	} {
		x, err := ParseSettings([]byte(raw))
		// Il backup riscrive la configurazione: deve restare la stessa.
		for range 2 {
			if err != nil || x.Notifications.Wants(notice.Job) != want[0] || x.Notifications.Wants(notice.Quota) != want[1] {
				t.Fatal(raw, err)
			}
			var again []byte
			if again, err = json.Marshal(x); err == nil {
				x, err = ParseSettings(again)
			}
		}
	}
	for _, raw := range []string{`{"notifications":["altro"]}`, `{"notifications":1}`, `{"notifications":{}}`} {
		if _, err := ParseSettings([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

// Un segreto in chiaro ferma sia il server sia i comandi, senza comparire.
func TestVaultSettings(t *testing.T) {
	for raw, ok := range map[string]bool{
		`{"vault":{"type":"command","get":["bws","{ref}"],"env":{"T":"keychain:bws"}}}`: true,
		`{"vault":{"type":"command","get":["bws","{ref}"],"env":{"T":"CHIARO"}}}`:       false,
	} {
		_, one := ParseSettings([]byte(raw))
		_, _, two := load([]byte(raw), "")
		for _, err := range []error{one, two} {
			if (err == nil) != ok || err != nil && strings.Contains(err.Error(), "CHIARO") {
				t.Fatal(raw, err)
			}
		}
	}
}
