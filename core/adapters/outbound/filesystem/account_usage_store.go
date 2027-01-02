package filesystem

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"irrlicht/core/domain/session"
)

// accountUsageFileVersion is bumped if the on-disk shape ever changes.
const accountUsageFileVersion = 1

type accountUsageFile struct {
	Version  int                         `json:"version"`
	Accounts []session.SubscriptionUsage `json:"accounts"`
}

// AccountUsageStore persists the limit windows of each account, with the points
// of each session, to <dir>/account-usage.json (issue #2374). Its one caller,
// services.AccountUsageTracker, serializes the calls.
type AccountUsageStore struct{ path string }

// NewAccountUsageStore returns a store rooted at dir (the daemon data dir).
func NewAccountUsageStore(dir string) *AccountUsageStore {
	return &AccountUsageStore{path: filepath.Join(dir, "account-usage.json")}
}

// Load reads the stored accounts. A missing file is none, not an error.
func (s *AccountUsageStore) Load() ([]session.SubscriptionUsage, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f accountUsageFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if f.Version != accountUsageFileVersion {
		return nil, fmt.Errorf("%s has version %d, want %d", s.path, f.Version, accountUsageFileVersion)
	}
	return f.Accounts, nil
}

// Save writes the accounts atomically (0600: they name account ids).
func (s *AccountUsageStore) Save(accounts []session.SubscriptionUsage) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(accountUsageFile{Version: accountUsageFileVersion, Accounts: accounts})
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, append(data, '\n'), 0o600)
}
