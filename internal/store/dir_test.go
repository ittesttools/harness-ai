package store

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDefaultDir(t *testing.T) {
	t.Setenv("HARNESS_DATA", "")
	t.Setenv("HOME", "/casa")
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		base = "/casa/Library/Application Support" // non deve cambiare
	}
	if got, err := DefaultDir(); err != nil || got != filepath.Join(base, "harness") {
		t.Fatal(got, err)
	}
}
