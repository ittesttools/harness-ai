package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"harness/internal/envelope"
)

func validHash(h string) bool {
	if len(h) != 64 || strings.ToLower(h) != h {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}
func (s *Store) blobPath(h string) string { return filepath.Join(s.dir, "blobs", h[:2], h) }
func (s *Store) checkBlob(h string, size int64) error {
	if !validHash(h) {
		return ErrCorrupt
	}
	f, err := os.Open(s.blobPath(h))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	defer f.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(sum.Sum(nil)) != h {
		return fmt.Errorf("%w: blob %s", ErrCorrupt, h)
	}
	return nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (s *Store) install(path string, file *File) error {
	in, err := os.Open(path)
	if err != nil {
		return err
	}
	defer in.Close()
	root := filepath.Join(s.dir, "blobs")
	tmp, err := os.CreateTemp(root, ".blob-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	sum := sha256.New()
	file.Size, err = io.Copy(io.MultiWriter(tmp, sum), in)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	file.SHA256 = hex.EncodeToString(sum.Sum(nil))
	dest := s.blobPath(file.SHA256)
	if _, err = os.Stat(dest); err == nil {
		if verify := s.checkBlob(file.SHA256, file.Size); verify == nil {
			if err = syncDir(filepath.Dir(dest)); err != nil {
				return err
			}
			return syncDir(root)
		}
		// Il temporaneo è già integro e sincronizzato. Rename sostituisce la copia guasta.
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(dest)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), dest); err != nil {
		return err
	}
	if err = syncDir(dir); err != nil {
		return err
	}
	return syncDir(root)
}

func (s *Store) readBlob(h string) ([]byte, error) {
	if !validHash(h) {
		return nil, ErrCorrupt
	}
	data, err := os.ReadFile(s.blobPath(h))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != h {
		return nil, fmt.Errorf("%w: blob %s", ErrCorrupt, h)
	}
	return data, nil
}

// Sotto lo stesso lock del commit, anche dopo un'installazione parziale.
// Una versione storica può condividere il blob con quella fallita.
func (s *Store) removeUnused(files []File) error {
	var out error
	for _, f := range files {
		if !validHash(f.SHA256) || !persistent(f.Level) {
			continue
		}
		used, err := s.blobUsed(f.SHA256)
		if err == nil && !used {
			err = os.Remove(s.blobPath(f.SHA256))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		out = errors.Join(out, err)
	}
	return out
}

func (s *Store) blobUsed(h string) (bool, error) {
	var used bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM file_versions WHERE sha256=?)", h).Scan(&used)
	return used, err
}

// GC considera anche le versioni storiche, comprese quelle scartate.
func (s *Store) GC() (int, error) {
	count := 0
	err := s.exclusive(func() error {
		root := filepath.Join(s.dir, "blobs")
		return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() {
				return nil
			}
			h := d.Name()
			if validHash(h) && path == s.blobPath(h) {
				if used, err := s.blobUsed(h); err != nil || used {
					return err
				}
			} else if filepath.Dir(path) != root || !strings.HasPrefix(h, ".blob-") {
				return nil
			}
			if err = os.Remove(path); err != nil {
				return err
			}
			count++
			return nil
		})
	})
	return count, err
}

func (s *Store) Verify() error {
	return s.exclusive(func() error {
		var result string
		if err := s.db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
			return err
		}
		if result != "ok" {
			return fmt.Errorf("%w: %s", ErrCorrupt, result)
		}
		var broken bool
		if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&broken); err != nil {
			return err
		}
		if broken {
			return fmt.Errorf("%w: chiave esterna", ErrCorrupt)
		}
		for _, table := range []string{"exchange_fts", "file_fts"} {
			if _, err := s.db.Exec("INSERT INTO " + table + "(" + table + ") VALUES('integrity-check')"); err != nil {
				return errors.Join(ErrCorrupt, err)
			}
		}
		rows, err := s.db.Query("SELECT envelope FROM exchanges")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				return err
			}
			if err = envelope.Validate(raw); err != nil {
				return errors.Join(ErrCorrupt, err)
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		rows, err = s.db.Query("SELECT DISTINCT sha256,size FROM file_versions")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h string
			var size int64
			if err = rows.Scan(&h, &size); err != nil {
				return err
			}
			if err = s.checkBlob(h, size); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}
