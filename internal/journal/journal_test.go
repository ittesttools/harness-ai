package journal

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func start(t *testing.T, dir string) {
	t.Helper()
	log.SetOutput(io.Discard)
	stop, err := Start(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
}

func TestJournal(t *testing.T) {
	dir := t.TempDir()
	start(t, dir)
	slog.Info("primo", "component", "prova", "engine", "mock", "job", "", "prompt", "riservato")
	log.Print("testo di libreria riservato")
	slog.Error("terzo", "component", "prova", "code", "timeout")
	raw, err := os.ReadFile(name(dir, 0))
	if err != nil || strings.Contains(string(raw), "riservato") || strings.Contains(string(raw), `"job"`) || !strings.Contains(string(raw), `"engine":"mock"`) {
		t.Fatal(string(raw), err)
	}
	info, err := os.Stat(name(dir, 0))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	// Una riga a metà non nasconde le altre.
	if err = os.WriteFile(name(dir, 0), append(raw, `{"time":"20`...), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := Read(dir, "", 2, time.Time{})
	if err != nil || len(list) != 2 || list[0].Event != "terzo" || list[0].Code != "timeout" {
		t.Fatal(list, err)
	}
	if list, err = Read(dir, "", 2, list[1].Time); err != nil || len(list) != 1 || list[0].Event != "primo" {
		t.Fatal(list, err)
	}
	if list, err = Read(dir, "error", 9, time.Time{}); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	// Senza la cartella le righe si perdono e il programma prosegue.
	if err = os.RemoveAll(filepath.Join(dir, "logs")); err != nil {
		t.Fatal(err)
	}
	slog.Info("perso")
	if _, err = os.Stat(filepath.Join(dir, "logs")); !os.IsNotExist(err) {
		t.Fatal("cartella ricreata", err)
	}
}

// Più scrittori sullo stesso registro, come processi diversi: cinque file, nessuna
// riga spezzata e le ultime sempre presenti.
func TestRotation(t *testing.T) {
	old := maxSize
	maxSize = 2000
	t.Cleanup(func() { maxSize = old })
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			j := &file{dir: dir}
			defer func() { j.f.Close() }()
			l := slog.New(slog.NewJSONHandler(j, &slog.HandlerOptions{ReplaceAttr: field}))
			for i := range 100 {
				l.Info(fmt.Sprintf("riga %d-%d", w, i))
			}
		})
	}
	wg.Wait()
	files, err := os.ReadDir(filepath.Join(dir, "logs"))
	if err != nil || len(files) != keep {
		t.Fatal(files, err)
	}
	lines := 0
	for i := range keep {
		raw, err := os.ReadFile(name(dir, i))
		if err != nil || int64(len(raw)) > maxSize+4*200 { // una riga in più per scrittore
			t.Fatal(i, len(raw), err)
		}
		lines += strings.Count(string(raw), "\n")
	}
	list, err := Read(dir, "", 10000, time.Time{})
	if err != nil || len(list) != lines {
		t.Fatal(len(list), lines, err)
	}
}

func TestJournalOmitsLibraryTextAndSkipsBusyRotation(t *testing.T) {
	var stderr bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&stderr)
	t.Cleanup(func() { log.SetOutput(previous) })
	dir := t.TempDir()
	stop, err := Start(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	log.Print("frase riservata della libreria")
	raw, err := os.ReadFile(name(dir, 0))
	if err != nil || strings.Contains(string(raw), "riservata") || stderr.Len() != 0 {
		t.Error(string(raw), stderr.String(), err)
	}
	old := maxSize
	maxSize = 1
	defer func() { maxSize = old }()
	locked, err := os.Open(name(dir, 0))
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Close()
	if err = syscall.Flock(int(locked.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		slog.Info("rotazione contesa")
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = syscall.Flock(int(locked.Fd()), syscall.LOCK_UN)
		<-done
		t.Fatal("il registro aspetta il lock")
	}
}
