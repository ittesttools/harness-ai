package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"harness/internal/adapter"
	"harness/internal/store"
)

func TestQuotaQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		ctx := t.Context()
		add := func(id string) store.Job {
			j, err := s.AddJob(store.Job{Project: store.DefaultProject, Engine: id, Lane: store.LaneLocal, Request: json.RawMessage("{}")})
			if err != nil {
				t.Fatal(err)
			}
			return j
		}
		first := add("mock")
		j, msg, err := s.NextJob(ctx, first.Lane)
		if err != nil || j.ID != first.ID {
			t.Fatal(j, err)
		}
		q := New(s, func(_ context.Context, j store.Job) (string, error) {
			return "", s.Exhaust("", j.Engine, time.Now(), time.Now().Add(time.Hour))
		}, Options{Attempts: 1})
		if err = q.run(ctx, j.Lane, j, msg); err != nil {
			t.Fatal(err)
		}
		second := add("mock")
		other := add("qwen")
		j, msg, err = s.NextJob(ctx, first.Lane)
		if err != nil || j.ID != other.ID {
			t.Fatal(j, err)
		}
		for _, id := range []string{first.ID, second.ID} {
			j, err = s.Job(id)
			if err != nil || j.Attempts != 0 || !strings.HasPrefix(j.Error, "in attesa di mock") {
				t.Fatal(j, err)
			}
		}
		if _, err = q.Cancel(second.ID); err != nil {
			t.Fatal(err)
		}
		if err = s.EndJob(other.ID, other.Lane, msg, store.JobDone, "", ""); err != nil {
			t.Fatal(err)
		}
		if err = s.RecoverJobs(); err != nil {
			t.Fatal(err)
		}
		if j, _, err = s.NextJob(ctx, first.Lane); err != nil || j.ID != "" {
			t.Fatal(j, err)
		}
		time.Sleep(time.Hour)
		if j, _, err = s.NextJob(ctx, first.Lane); err != nil || j.ID != first.ID || j.Attempts != 1 {
			t.Fatal(j, err)
		}
		// Il reset deve rendere visibili subito i messaggi, anche da un'altra connessione.
		early := add("qwen")
		if err = s.Exhaust("", early.Engine, time.Now(), time.Time{}); !errors.Is(err, adapter.Quota) {
			t.Fatal(err)
		}
		if j, _, err = s.NextJob(ctx, early.Lane); err != nil || j.ID != "" {
			t.Fatal(j, err)
		}
		otherStore, err := store.Open(s.Dir())
		if err != nil {
			t.Fatal(err)
		}
		defer otherStore.Close()
		if err = otherStore.ResetEngine(early.Engine); err != nil {
			t.Fatal(err)
		}
		if j, _, err = s.NextJob(ctx, early.Lane); err != nil || j.ID != early.ID || j.Attempts != 1 || j.Error != "" {
			t.Fatal(j, err)
		}
	})
}
