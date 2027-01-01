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
	"hash/fnv"
	"io/fs"
	"math"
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
	// quotaRepeatSeconds is how often an unchanged value gets another row. It is
	// what tells "still 40%" from "nobody looked".
	quotaRepeatSeconds = 3600
)

// quotaRow is one line of the log: one reading of one subscription.
type quotaRow struct {
	TS       int64  `json:"ts"`
	Provider string `json:"provider"`
	// AccountRef is the confirmed account, empty when none was confirmed. Such
	// readings can come from more than one account.
	AccountRef string `json:"account_ref,omitempty"`
	// QuotaScope and QuotaID name the part of the plan the reading is about:
	// session.QuotaScopeModelGroup or session.QuotaScopeLimit. Empty for a
	// reading of the whole plan.
	QuotaScope string `json:"quota_scope,omitempty"`
	QuotaID    string `json:"quota_id,omitempty"`
	Product    string `json:"product,omitempty"`
	PlanType   string `json:"plan_type,omitempty"`
	// Windows are the allowance windows as they were reported.
	Windows []session.RateLimitWindow `json:"windows"`
	// FilledIn marks a reading taken from an old session file.
	FilledIn bool `json:"filled_in,omitempty"`
}

// quotaRowOf is the row for s. ok is false for a reading that says nothing new
// about a subscription: one that is only repeated because the last poll failed,
// one without a confirmed provider, and one without an allowance window, such as
// a prepaid balance.
func quotaRowOf(s *session.RateLimitSnapshot) (row quotaRow, ok bool) {
	if s == nil || s.RetrievalFailure != "" || s.Provider == "" || s.AttributionQuality != session.AttributionQualityConfirmed {
		return quotaRow{}, false
	}
	row = quotaRow{
		TS: s.SampledAt, Provider: s.Provider, AccountRef: s.ConfirmedAccountRef,
		Product: s.Product, PlanType: s.PlanType,
	}
	// Any other scope goes with an id that changes at each start of the daemon.
	if s.QuotaScope == session.QuotaScopeModelGroup || s.QuotaScope == session.QuotaScopeLimit {
		row.QuotaScope, row.QuotaID = s.QuotaScope, s.QuotaID
	}
	for i := range s.Windows {
		if s.Windows[i].IsSubscriptionAllowance() {
			row.Windows = append(row.Windows, s.Windows[i])
		}
	}
	return row, len(row.Windows) > 0
}

// subscription is what r is a reading of.
func (r quotaRow) subscription() string {
	return strings.Join([]string{r.Provider, r.AccountRef, r.QuotaScope, r.QuotaID}, "\x00")
}

// fileName is the file of r's subscription. Two subscriptions may share one,
// because the name replaces characters: the rows say whose they are.
func (r quotaRow) fileName() string {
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

// value identifies what r reports, apart from when. Providers send
// 14.000000000000002 for 14 and a reset time that moves by seconds, so a tenth
// of a percent and a minute are the smallest changes. The percentage is rounded
// down: 99.96 must not pass for 100.
//
// The product is left out. It comes from the account's login, and a session goes
// on reporting the same reading without it once somebody else is logged in.
func (r quotaRow) value() uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%q", r.PlanType)
	for _, w := range r.Windows {
		fmt.Fprintf(h, " %d %.0f %d %q %q", w.WindowMinutes, math.Floor(w.UsedPercent*10), w.ResetsAt/60, w.Measure, w.LimitKind)
	}
	return h.Sum64()
}

// quotaSeen is the time of the last row per subscription and value. It holds
// every value and not only the last one: an idle session goes on reporting an
// old one, in turn with the sessions that have the current one.
type quotaSeen map[quotaKey]int64

type quotaKey struct {
	subscription string
	value        uint64
}

func (r quotaRow) key() quotaKey { return quotaKey{r.subscription(), r.value()} }

// note remembers r as stored.
func (q quotaSeen) note(r quotaRow) { q[r.key()] = max(q[r.key()], r.TS) }

// isNews reports whether r says more than the rows stored: a value that has
// none, or one whose last row is from an earlier hour.
func (q quotaSeen) isNews(r quotaRow) bool {
	last, stored := q[r.key()]
	return !stored || r.TS/quotaRepeatSeconds > last/quotaRepeatSeconds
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
	errs := []error{l.loadState(now, len(files) > 0)}
	oldest := now.AddDate(0, 0, -keepDays).Unix()
	for _, path := range files {
		err := pruneJSONLFile(path, func(line []byte) bool {
			var r quotaRow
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
	row, ok := quotaRowOf(s)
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
	f, err := os.OpenFile(filepath.Join(l.dir, row.fileName()), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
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
	var rows []quotaRow
	err := read(func(s *session.RateLimitSnapshot) {
		if row, ok := quotaRowOf(s); ok && row.TS < since {
			row.AccountRef, row.FilledIn = "", true
			rows = append(rows, row)
		}
	})
	if err != nil {
		return 0, err
	}
	// The files come in any order.
	slices.SortFunc(rows, func(a, b quotaRow) int { return cmp.Compare(a.TS, b.TS) })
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
