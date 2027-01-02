package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"irrlicht/core/pkg/atomicfile"
	"irrlicht/core/ports/outbound"
)

// historySwitchFilename is the basename of the file that keeps the switch,
// under the daemon's data dir.
const historySwitchFilename = "relay-history.json"

// envRelayHistory turns sharing on or off for a daemon without the app.
const envRelayHistory = "IRRLICHT_RELAY_HISTORY"

// historySwitchFile is the shape of the file.
type historySwitchFile struct {
	Share *bool `json:"share"`
}

// HistorySwitch says whether a daemon that publishes to a relay also sends its
// history (#2385). It is on unless somebody turned it off. A choice made with
// Set is kept in a file, so that it also holds after a restart.
type HistorySwitch struct {
	path   string
	logger outbound.Logger
	// locked: IRRLICHT_RELAY_HISTORY turned it off, and Set cannot turn it on.
	// The app sends its own switch, which is on by default, to any daemon it
	// finds running.
	locked bool

	mu sync.Mutex
	on bool
}

// LoadHistorySwitch reads the switch: IRRLICHT_RELAY_HISTORY if it is set, else
// the choice kept in dir, else on. A value that cannot be read means off, and
// the log says so: whoever wrote it meant something, and history that was sent
// cannot be taken back. logger may be nil.
func LoadHistorySwitch(dir string, logger outbound.Logger) *HistorySwitch {
	s := &HistorySwitch{path: filepath.Join(dir, historySwitchFilename), logger: logger}
	if v := strings.TrimSpace(os.Getenv(envRelayHistory)); v != "" {
		on, err := strconv.ParseBool(v)
		if err != nil {
			s.logError(fmt.Sprintf("%s=%q is neither 1 nor 0: history is not shared", envRelayHistory, v))
		}
		s.on = err == nil && on
		s.locked = !s.on
		return s
	}
	on, err := readHistorySwitch(s.path)
	if err != nil {
		s.logError(fmt.Sprintf("cannot read the history switch: history is not shared: %v", err))
	}
	s.on = err == nil && on
	return s
}

// readHistorySwitch returns the choice kept at path, which is on when there is
// no such file.
func readHistorySwitch(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var f historySwitchFile
	if err := json.Unmarshal(data, &f); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if f.Share == nil {
		return false, fmt.Errorf("%s: no value for \"share\"", path)
	}
	return *f.Share, nil
}

// On reports whether history is shared.
func (s *HistorySwitch) On() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on
}

// Set turns sharing on or off and keeps the choice. When it cannot be kept, it
// still holds until the daemon ends, and the log says so.
func (s *HistorySwitch) Set(on bool) {
	if on && s.locked {
		s.logError(envRelayHistory + " turned sharing the history off: a request to turn it on is not followed")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.on = on
	if kept, err := readHistorySwitch(s.path); err == nil && kept == on {
		return
	}
	data, err := json.Marshal(historySwitchFile{Share: &on})
	if err == nil {
		err = atomicfile.WriteFile(s.path, data)
	}
	if err != nil {
		s.logError(fmt.Sprintf("the history switch is %t only until the daemon ends: %v", on, err))
	}
}

func (s *HistorySwitch) logError(msg string) {
	if s.logger != nil {
		s.logger.LogError("relay-publish", "", msg)
	}
}
