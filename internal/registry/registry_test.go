package registry

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"harness/internal/store"
)

func TestCatalog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, []byte(`{"engines":{"claude":{"path":"/bin/finto","timeout_seconds":11,"limits":{"daily_calls":2},"cost_per_call":0.2,"commercial_use":"yes","source":"documento di prova","note":"solo simulazione"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c["claude"].Timeout() != 11*time.Second || c["claude"].Cost.Amount != 0 || c["claude"].Limits.DailyCalls != 2 || c["claude"].Path != "/bin/finto" || c["qwen"].Timeout() != time.Hour || c["qwen"].OutputTokens != 32768 || c["codex"].OutputTokens != 4096 || c["codex"].Timeout() != 15*time.Minute || c["gemini"].CommercialUse != "unknown" {
		t.Fatal(c)
	}
	for _, test := range []struct{ purpose, kind, want string }{{"create", "code", "codex"}, {"analyze", "code", "claude"}, {"search", "text", "gemini"}, {"translate", "text", "qwen"}} {
		e, reason, err := c.Choose("", store.Project{}, test.purpose, test.kind, nil, nil, nil)
		if err != nil || e.ID != test.want || reason == "" {
			t.Fatal(e, reason, err)
		}
	}
	for _, raw := range []string{`{"engines":{"codex":{"local":true}}}`, `{"engines":{"codex":{"commercial_use":"yes"}}}`, `{"engines":{"mock":{"limits":{"daily_calls":-2}}}}`} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil {
			t.Fatal(raw)
		}
	}
}
