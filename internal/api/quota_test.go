package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
)

func TestQuotaAPI(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		reset := time.Now().UTC().Add(time.Hour)
		if err := f.s.Store.Exhaust("", "qwen", time.Now(), reset); !errors.Is(err, adapter.Quota) {
			t.Fatal(err)
		}
		var engines []map[string]any
		w := f.as(testToken, "GET", "/api/v1/engines", nil)
		if err := json.Unmarshal(w.Body.Bytes(), &engines); err != nil || len(engines) < 2 {
			t.Fatal(err)
		}
		stamp := reset.Format(time.RFC3339)
		if engines[0]["state"] != "exhausted" || engines[0]["reset_at"] != stamp || engines[1]["state"] != "available" {
			t.Fatal(engines)
		}
		m := f.call(429, "POST", "/v1/chat/completions", `{"model":"qwen","messages":[{"role":"user","content":"x"}]}`)
		if code(m) != "quota_exhausted" || at(m, "error", "reset_at") != stamp || !strings.Contains(at(m, "error", "message").(string), reset.Local().Format("15:04 del 02/01/2006")) {
			t.Fatal(m)
		}
	})
}
