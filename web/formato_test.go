package web

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestFormatta(t *testing.T) {
	const jsc = "/System/Library/Frameworks/JavaScriptCore.framework/Versions/Current/Helpers/jsc"
	if _, err := os.Stat(jsc); err != nil {
		t.Skip("jsc assente")
	}
	// Letti anche qui: la cache dei test non vede i file aperti da jsc.
	for _, file := range []string{"app.js", "formato_test.js", "sessione_test.js"} {
		if _, err := os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"formato_test.js", "sessione_test.js"} {
		out, err := exec.CommandContext(t.Context(), jsc, file).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "fatto" {
			t.Errorf("%s %v\n%s", file, err, out)
		}
	}
}
