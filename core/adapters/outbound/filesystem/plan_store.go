// plan_store.go persists the subscriptions the daemon knows (issue #2369): the
// monthly prices the user entered for each account, and the last quota reading
// counted for it.
package filesystem

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"irrlicht/core/domain/session"
)

// plansFileVersion is bumped if the on-disk shape ever changes.
const plansFileVersion = 1

type plansFile struct {
	Version int            `json:"version"`
	Plans   []session.Plan `json:"plans"`
}

// PlanStore persists the plans to <dir>/plans.json with atomic writes. Safe
// for concurrent use.
type PlanStore struct {
	mu   sync.Mutex
	path string
}

// NewPlanStore returns a store rooted at dir (the daemon data dir).
func NewPlanStore(dir string) *PlanStore {
	return &PlanStore{path: filepath.Join(dir, "plans.json")}
}

// Load reads the stored plans. A missing file is no plans, not an error.
func (s *PlanStore) Load() ([]session.Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f plansFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	return f.Plans, nil
}

// Save writes the plans atomically (0600: they name account ids and prices).
func (s *PlanStore) Save(plans []session.Plan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(plansFile{Version: plansFileVersion, Plans: plans}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, append(data, '\n'), 0o600)
}
