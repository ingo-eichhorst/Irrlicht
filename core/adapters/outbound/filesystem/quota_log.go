// quota_log.go keeps the quota readings of every subscription (issue #2378):
// how full each limit window was, and when that was seen. The providers report
// only the current value, so a reading that is not kept is gone.
//
// The log says what was reported. Which readings belong to one window is for
// its reader to decide.
package filesystem

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/session"
)

const (
	// QuotaDirName is the log's directory, next to costDirName.
	QuotaDirName = "quota"
	quotaFileExt = ".jsonl"
	// quotaStateFile has another extension than the readings, so that a walk
	// over them passes it by.
	quotaStateFile = "state.json"
	// codexPastFile holds what FillInCodexPast wrote, apart from the live
	// readings: it is written in one piece or not at all.
	codexPastFile = "openai_filled-in" + quotaFileExt
)

// quotaFileName is the file of r's subscription. Two subscriptions may share one,
// because the name replaces characters: the rows say whose they are.
func quotaFileName(r session.QuotaReading) string {
	account := r.AccountRef
	if account == "" {
		account = "unconfirmed"
	}
	name := r.Provider + "_" + account
	if r.QuotaID != "" {
		name += "_" + r.QuotaID
	}
	return projectKey(name) + quotaFileExt
}

// quotaSeen is the hour of the last row per subscription and value. It holds
// every value and not only the last one: an idle session goes on reporting an
// old one, in turn with the sessions that have the current one.
type quotaSeen map[quotaKey]int64

type quotaKey struct {
	subscription string
	value        uint64
}

func quotaKeyOf(r session.QuotaReading) quotaKey { return quotaKey{r.Subscription(), r.Value()} }

// note remembers r as stored.
func (q quotaSeen) note(r session.QuotaReading) { q[quotaKeyOf(r)] = max(q[quotaKeyOf(r)], r.Hour()) }

// isNews reports whether r says more than the rows stored: a value that has
// none, or one whose last row is from an earlier hour.
func (q quotaSeen) isNews(r session.QuotaReading) bool {
	last, stored := q[quotaKeyOf(r)]
	return !stored || r.Hour() > last
}

// quotaState is what the log has to know beside its rows.
type quotaState struct {
	// Since is when the log began. Live readings are from then on, filled-in
	// ones from before, so that no reading can be in both.
	Since int64 `json:"since"`
	// CodexPastDone says that FillInCodexPast has run.
	CodexPastDone bool `json:"codex_past_done,omitempty"`
}

// QuotaLog is the append-only log of quota readings, one JSONL file per
// subscription. Safe for concurrent use.
type QuotaLog struct {
	dir string

	mu    sync.Mutex
	state quotaState
	seen  quotaSeen
}

// DefaultQuotaDir is the log's directory in the user's Application Support
// directory.
func DefaultQuotaDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, appSupportDir, QuotaDirName), nil
}

// OpenQuotaLog opens the log in dir, or begins it at now, and drops the rows
// older than keepDays. It returns a log that stores readings also with an error
// about one of its files, and nil only when dir cannot be used at all.
func OpenQuotaLog(dir string, keepDays int, now time.Time) (*QuotaLog, error) {
	l := &QuotaLog{dir: dir, seen: quotaSeen{}}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create quota dir: %w", err)
	}
	files, err := quotaLogFiles(dir)
	if err != nil {
		return nil, err
	}
	errs := []error{l.loadState(now, len(files) > 0)}
	oldest := now.AddDate(0, 0, -keepDays).Unix()
	for _, path := range files {
		err := pruneJSONLFile(path, func(line []byte) bool {
			var r session.QuotaReading
			if json.Unmarshal(line, &r) != nil || r.TS < oldest {
				return false
			}
			if !r.FilledIn {
				l.seen.note(r)
			}
			return true
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("prune quota log: %w", err))
		}
	}
	return l, errors.Join(errs...)
}

// quotaLogFiles lists the files in dir that hold readings.
func quotaLogFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list quota dir: %w", err)
	}
	var files []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), quotaFileExt) {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files, nil
}

// loadState reads the state, or writes the first one. In place of one that is
// damaged, or missing although there are rows, the log begins again at now and
// the past of Codex counts as filled in: the rows stay, and none of them can be
// added a second time.
func (l *QuotaLog) loadState(now time.Time, hasRows bool) error {
	data, err := os.ReadFile(l.statePath())
	if err == nil && json.Unmarshal(data, &l.state) == nil && l.state.Since > 0 {
		return nil
	}
	first := errors.Is(err, fs.ErrNotExist) && !hasRows
	l.state = quotaState{Since: now.Unix(), CodexPastDone: !first}
	return l.saveState()
}

// saveState writes the state to the disk. With an error the state holds until
// the log is opened again.
func (l *QuotaLog) saveState() error {
	data, err := json.Marshal(l.state)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(l.statePath(), append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write quota state: %w", err)
	}
	return nil
}

func (l *QuotaLog) statePath() string { return filepath.Join(l.dir, quotaStateFile) }

// Since is when the log began.
func (l *QuotaLog) Since() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Unix(l.state.Since, 0)
}

// Record stores s when it says something new. A reading without an allowance
// window and one from before the log began are left out.
func (l *QuotaLog) Record(s *session.RateLimitSnapshot) error {
	row, ok := session.QuotaReadingOf(s)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if row.TS < l.state.Since || !l.seen.isNews(row) {
		return nil
	}
	line, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("marshal quota reading: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(l.dir, quotaFileName(row)), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open quota log: %w", err)
	}
	_, err = f.Write(append(line, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("append quota reading: %w", err)
	}
	l.seen.note(row)
	return nil
}

// Readings returns every stored reading, oldest first. It does not wait for
// Record: a line that is being written is either there or not.
func (l *QuotaLog) Readings() ([]session.QuotaReading, error) {
	files, err := quotaLogFiles(l.dir)
	if err != nil {
		return nil, err
	}
	var readings []session.QuotaReading
	for _, path := range files {
		err := scanJSONLFile(path, func(r session.QuotaReading) { readings = append(readings, r) })
		if err != nil {
			return nil, fmt.Errorf("read quota log: %w", err)
		}
	}
	sortQuotaReadings(readings)
	return readings, nil
}

func sortQuotaReadings(readings []session.QuotaReading) {
	slices.SortStableFunc(readings, func(a, b session.QuotaReading) int { return cmp.Compare(a.TS, b.TS) })
}

// CodexPastDone reports whether FillInCodexPast has run.
func (l *QuotaLog) CodexPastDone() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state.CodexPastDone
}

// FillInCodexPast stores the readings that read finds in the session files, as
// far as they are from before the log began, and returns how many rows that made.
// It does so once: after a success it adds nothing, and a failed read stores
// nothing. The files name no account, so neither do the rows.
func (l *QuotaLog) FillInCodexPast(read func(found func(*session.RateLimitSnapshot)) error) (int, error) {
	if l.CodexPastDone() {
		return 0, nil
	}
	since := l.Since().Unix()
	var rows []session.QuotaReading
	err := read(func(s *session.RateLimitSnapshot) {
		if row, ok := session.QuotaReadingOf(s); ok && row.TS < since {
			row.AccountRef, row.FilledIn = "", true
			rows = append(rows, row)
		}
	})
	if err != nil {
		return 0, err
	}
	// The files come in any order.
	sortQuotaReadings(rows)
	seen, stored := quotaSeen{}, 0
	var data []byte
	for _, r := range rows {
		if !seen.isNews(r) {
			continue
		}
		seen.note(r)
		line, err := json.Marshal(r)
		if err != nil {
			return 0, fmt.Errorf("marshal quota reading: %w", err)
		}
		data = append(append(data, line...), '\n')
		stored++
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if stored > 0 {
		if err := writeFileAtomic(filepath.Join(l.dir, codexPastFile), data, 0o600); err != nil {
			return 0, fmt.Errorf("write the past of Codex: %w", err)
		}
	}
	l.state.CodexPastDone = true
	return stored, l.saveState()
}
