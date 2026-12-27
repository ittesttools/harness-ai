package store

import (
	"slices"
	"strings"
)

func privateLabel(label string) bool { return strings.EqualFold(strings.TrimSpace(label), "private") }

// SetPrivate è l'unico modo per rendere nuovamente pubblico un file.
// Non crea versioni, non cambia il contenuto e sopravvive a Restore.
func (s *Store) SetPrivate(id string, private bool) error {
	res, err := s.db.Exec("UPDATE files SET private=? WHERE id=? AND EXISTS(SELECT 1 FROM states WHERE id=? AND until IS NULL)", private, id, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

func labelsForVersion(labels []string) ([]string, bool) {
	out := slices.Clone(labels)
	out = slices.DeleteFunc(out, privateLabel)
	if out == nil {
		out = []string{}
	}
	return out, len(out) != len(labels)
}
