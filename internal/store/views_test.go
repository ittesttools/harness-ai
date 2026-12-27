package store

import (
	"errors"
	"testing"
)

func TestRestoreUnknownRevision(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, rev := range []int64{-1, 1, 999} {
		if _, err := s.Restore(rev); !errors.Is(err, ErrNotFound) {
			t.Errorf("revisione %d: %v", rev, err)
		}
	}
	if rev, err := s.Revision(); err != nil || rev != 0 {
		t.Fatal("un ripristino rifiutato ha creato una revisione", rev, err)
	}
}
