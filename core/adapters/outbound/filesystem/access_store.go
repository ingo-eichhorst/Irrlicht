package filesystem

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"irrlicht/core/domain/access"
)

// AccessStore implements outbound.AccessStore (#2375): one JSON file per session
// in a folder that only this user can open.
type AccessStore struct{ dir string }

// NewAccessStore keeps its files in the folder "access" of Irrlicht's data
// folder.
func NewAccessStore(dataDir string) *AccessStore {
	return &AccessStore{dir: filepath.Join(dataDir, "access")}
}

// file is named after a hash of the id, because an id can hold any character.
func (s *AccessStore) file(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:16])+".json")
}

// Load implements outbound.AccessStore.
func (s *AccessStore) Load(sessionID string) (*access.Record, error) {
	rec, err := readAccessRecord(s.file(sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return rec, err
}

func readAccessRecord(path string) (*access.Record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rec access.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	if rec.Version != access.RecordVersion || rec.SessionID == "" {
		return nil, fmt.Errorf("%s: version %d, want %d", filepath.Base(path), rec.Version, access.RecordVersion)
	}
	return &rec, nil
}

// Save implements outbound.AccessStore.
func (s *AccessStore) Save(rec *access.Record) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	path := s.file(rec.SessionID)
	if err := writeFileAtomic(path, data, 0o600); err != nil {
		return err
	}
	// Expire goes by this time. Writing a record again must not make it younger.
	return os.Chtimes(path, time.Time{}, rec.LastUse())
}

// All implements outbound.AccessStore.
func (s *AccessStore) All() ([]*access.Record, error) {
	paths, err := filepath.Glob(filepath.Join(s.dir, "*.json"))
	errs := []error{err}
	var all []*access.Record
	for _, p := range paths {
		rec, err := readAccessRecord(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		all = append(all, rec)
	}
	return all, errors.Join(errs...)
}

// DeleteAll implements outbound.AccessStore.
func (s *AccessStore) DeleteAll() error { return os.RemoveAll(s.dir) }

// Expire implements outbound.AccessStore. It looks at every file in the folder,
// so one that a crash left half written goes too.
func (s *AccessStore) Expire(before time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	errs := []error{err}
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && info.ModTime().Before(before) {
			err = os.Remove(filepath.Join(s.dir, e.Name()))
		}
		if !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
