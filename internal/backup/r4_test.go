package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"harness/internal/backup"
	"harness/internal/skills"
	"harness/internal/store"
)

// Chi elimina durante un backup toglierebbe i contenuti citati dall'istantanea.
func TestPurgeWaitsForBackup(t *testing.T) {
	b := newBench(t)
	refused := false
	b.cfg.Password = func(context.Context) (string, error) {
		if _, err := b.s.Purge(time.Now(), []string{"x"}); errors.Is(err, store.ErrMaintenance) {
			refused = true
		}
		return password, nil
	}
	b.create()
	if !refused {
		t.Fatal("eliminazione ammessa durante la copia")
	}
	release, err := b.s.Maintenance()
	check(t, err)
	if _, err = b.cfg.Create(t.Context(), b.s); !errors.Is(err, store.ErrMaintenance) {
		t.Fatal(err)
	}
	release()
	b.create()
}

func TestStaleLock(t *testing.T) {
	b := newBench(t)
	id := b.create()
	cmd := exec.Command(b.cfg.Restic, "backup", "--stdin", "--tag", "altro")
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+b.cfg.Repo, "RESTIC_PASSWORD="+password, "RESTIC_CACHE_DIR="+filepath.Join(b.root, "cache"))
	in, err := cmd.StdinPipe()
	check(t, err)
	defer in.Close()
	check(t, cmd.Start())
	for range 1000 {
		if left, _ := os.ReadDir(filepath.Join(b.cfg.Repo, "locks")); len(left) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	check(t, cmd.Process.Kill())
	cmd.Wait()
	if left, _ := os.ReadDir(filepath.Join(b.cfg.Repo, "locks")); len(left) == 0 {
		t.Fatal("il lucchetto abbandonato manca: la prova non dice nulla")
	}
	check(t, b.cfg.Verify(t.Context(), id))
}

func addSkill(t *testing.T, data, name string) string {
	t.Helper()
	dir := filepath.Join(data, "skills", name)
	check(t, os.MkdirAll(dir, 0o700))
	path := filepath.Join(dir, skills.FileName)
	check(t, os.WriteFile(path, []byte("---\nname: "+name+"\ndescription: x\n---\ntesto"), 0o600))
	return path
}

func TestSkillNames(t *testing.T) {
	b := newBench(t)
	addSkill(t, b.s.Dir(), "blobs")
	path := addSkill(t, b.s.Dir(), "legata")
	check(t, os.Rename(path, path+".vero"))
	check(t, os.Symlink(skills.FileName+".vero", path))
	id := b.create()
	check(t, b.cfg.Verify(t.Context(), id))
	dest := filepath.Join(b.root, "nuova")
	check(t, b.cfg.Restore(t.Context(), id, dest))
	if list, err := skills.List(filepath.Join(dest, "skills")); err != nil || len(list) != 2 || list[0].Error+list[1].Error != "" {
		t.Fatal(list, err)
	}
}

// Il ripristino serve proprio quando il repository ha un danno altrove.
func TestRestoreBesideDamage(t *testing.T) {
	b := newBench(t)
	first := b.create()
	before := map[string]bool{}
	packs := func(fn func(string)) {
		check(t, filepath.WalkDir(filepath.Join(b.cfg.Repo, "data"), func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				fn(p)
			}
			return err
		}))
	}
	packs(func(p string) { before[p] = true })
	archive(t, b.s)
	second := b.create()
	n := 0
	packs(func(p string) {
		if !before[p] {
			n++
			raw, err := os.ReadFile(p)
			check(t, err)
			check(t, os.Chmod(p, 0o600))
			for i := range raw {
				raw[i] ^= 0xff
			}
			check(t, os.WriteFile(p, raw, 0o600))
		}
	})
	if n == 0 {
		t.Fatal("nessun pack nuovo")
	}
	check(t, b.cfg.Restore(t.Context(), first, filepath.Join(b.root, "sana")))
	bad := filepath.Join(b.root, "guasta")
	if err := b.cfg.Restore(t.Context(), second, bad); err == nil {
		t.Fatal("copia danneggiata accettata")
	}
	if _, err := os.Lstat(bad); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("resta una cartella parziale", err)
	}
	if err := b.cfg.Verify(t.Context(), first); err == nil {
		t.Fatal("la prova deve segnalare il danno")
	}
}

// Un lavoro confermato allora non deve ripartire verso il cloud.
func TestRestoreClosesJobs(t *testing.T) {
	b := newBench(t)
	j, err := b.s.AddJob(store.Job{Project: store.DefaultProject, Lane: store.LaneCloud, Request: json.RawMessage(`{"n":1}`)})
	check(t, err)
	id := b.create()
	dest := filepath.Join(b.root, "nuova")
	check(t, b.cfg.Restore(t.Context(), id, dest))
	s := openStore(t, dest)
	check(t, s.RecoverJobs())
	if got, err := s.Job(j.ID); err != nil || got.Status != store.JobCancelled {
		t.Fatal(got, err)
	}
	if got, err := b.s.Job(j.ID); err != nil || got.Status != store.JobQueued {
		t.Fatal("toccato l'archivio in uso", got, err)
	}
}

// lockAs scrive nel repository un lucchetto con il numero di processo indicato,
// come dopo un riavvio che lo ha assegnato a un altro programma.
func lockAs(t *testing.T, b *bench, pid int) {
	t.Helper()
	script := filepath.Join(b.root, "restic-finto")
	host, err := os.Hostname()
	check(t, err)
	check(t, os.WriteFile(script, []byte(`#!/bin/sh
case "$1 $2" in
"list locks") echo abc; exit 0;;
"cat lock") printf '{"time":"%s","hostname":"%s","pid":%s}' '`+time.Now().Format(time.RFC3339Nano)+`' '`+host+`' `+strconv.Itoa(pid)+`; exit 0;;
"unlock "*) touch "$0.unlock"; exit 0;;
esac
exit 11
`), 0o700))
	b.cfg.Restic = script
}

// restic unlock manderebbe un segnale di chiusura a un programma estraneo.
func TestUnlockSparesOthers(t *testing.T) {
	b := newBench(t)
	id := b.create()
	check(t, b.cfg.Verify(t.Context(), id))
	real := b.cfg
	other := exec.Command("/bin/sleep", "60")
	check(t, other.Start())
	defer other.Process.Kill()
	lockAs(t, b, other.Process.Pid)
	if err := b.cfg.Verify(t.Context(), id); !errors.Is(err, backup.ErrLocked) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(b.cfg.Restic + ".unlock"); err == nil {
		t.Fatal("unlock eseguito con un programma estraneo")
	}
	// Una prova non avvenuta non cambia l'esito della precedente.
	if !verified(t, real, id) {
		t.Fatal("copia sana segnata come non riuscita")
	}
	other.Process.Kill()
	other.Wait()
	b.cfg.Verify(t.Context(), id)
	if _, err := os.Lstat(b.cfg.Restic + ".unlock"); err != nil {
		t.Fatal("unlock mancato con il processo finito")
	}
	wrong := real
	wrong.Password = func(context.Context) (string, error) { return "sbagliata", nil }
	if _, err := wrong.List(t.Context()); !errors.Is(err, backup.ErrPassword) {
		t.Fatal(err)
	}
}
