// Package timeline merges one onboarding run bundle's evidence into a single
// time-sorted view (#2224), so "what did the driver, the agent, the daemon and
// the UI each do around T?" needs no hand-correlation.
//
// A run bundle is the copy of a run's staging dir that #2223's rig leaves
// outside the worktree. Each lane reads one kind of evidence from it:
//
//	driver      driver-steps.jsonl (and <adapter>/driver-steps.jsonl in a multi run)
//	screen      panes/<n>-<step>.txt, timed by the driver step that names it
//	transcript  the staged transcript (replaydata/agents/*/scenarios/*/, under one
//	            of replay.TranscriptNames) and its subagents/*.jsonl
//	daemon      recordings/*.jsonl, the daemon's lifecycle events
//	decision    recordings/trace/*.jsonl, #2222's per-pass decision trace
//	ui          ui-updates.jsonl, #2225's stamped websocket capture
//	log         daemon.log, the daemon's stdout and stderr
//
// Nothing a lane reads is left out silently. Every lane is reported as
// present, absent, untimed or unreadable, with each file it read and how many
// of its lines carried no time or did not parse. An entry's time is always its
// own source's stamp: a line with none is counted, never given a neighbour's
// time, and the known sources with no per-line time at all (a tmux pipe-pane
// stream, the driver's stderr) are listed by name and never interleaved. A
// bundle file that is neither a lane's source nor one of those known untimed
// files (the staged events.jsonl, which repeats recordings/, among them) is
// not listed.
package timeline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Lane names one kind of evidence.
type Lane string

// The lanes, declared in their fixed order.
const (
	LaneDriver     Lane = "driver"
	LaneScreen     Lane = "screen"
	LaneTranscript Lane = "transcript"
	LaneDaemon     Lane = "daemon"
	LaneDecision   Lane = "decision"
	LaneUI         Lane = "ui"
	LaneLog        Lane = "log"
)

// Lanes is the fixed lane order. The header lists the lanes in it, and entries
// with equal timestamps sort by it, so the output is deterministic. It follows
// a step's causal order: the driver acts (and the screen is captured just
// before), the agent writes its transcript, the daemon records the event and
// decides, the UI receives the update.
var Lanes = []Lane{LaneDriver, LaneScreen, LaneTranscript, LaneDaemon, LaneDecision, LaneUI, LaneLog}

// Status is how a lane stands in one bundle.
type Status string

// The lane statuses.
const (
	StatusPresent    Status = "present"
	StatusAbsent     Status = "absent (file not in bundle)"
	StatusUntimed    Status = "untimed"
	StatusUnreadable Status = "unreadable"
)

// Entry is one line of the merged view.
type Entry struct {
	TS      int64  `json:"ts_ms"`
	Time    string `json:"ts"`
	Lane    Lane   `json:"lane"`
	Session string `json:"session,omitempty"`
	Source  string `json:"source"`
	Summary string `json:"summary"`
}

// Source is one file a lane read, with what it yielded.
type Source struct {
	// Path is relative to the bundle, slash-separated.
	Path      string `json:"path"`
	Entries   int    `json:"entries"`
	Untimed   int    `json:"untimed"`
	Malformed int    `json:"malformed"`
	// UntimedFiles names the pane snapshots no timed driver step names (screen only).
	UntimedFiles []string `json:"untimed_files,omitempty"`
	Note         string   `json:"note,omitempty"`
	Error        string   `json:"error,omitempty"`
	// wholeFileUntimed marks a source whose format has no per-line time at
	// all (aider's .md transcript): the lane is untimed, not empty.
	wholeFileUntimed bool
}

// LaneReport is one lane's line in the header.
type LaneReport struct {
	Lane    Lane     `json:"lane"`
	Status  Status   `json:"status"`
	Entries int      `json:"entries"`
	Sources []Source `json:"sources,omitempty"`
	// LookedFor is what an absent lane was looked for as.
	LookedFor string `json:"looked_for,omitempty"`
}

// UntimedSource is a bundle file with no per-line time: listed, never
// interleaved.
type UntimedSource struct {
	Path  string `json:"path"`
	Note  string `json:"note"`
	Error string `json:"error,omitempty"`
}

// RunInfo is what the header says about the run, from run-manifest.json.
type RunInfo struct {
	Adapter  string `json:"adapter,omitempty"`
	Scenario string `json:"scenario,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	// Note replaces the fields when the manifest is missing or unreadable.
	Note string `json:"note,omitempty"`
}

// Filter narrows the printed entries. The header always describes the whole
// bundle.
type Filter struct {
	Session string `json:"session,omitempty"`
	From    *int64 `json:"from_ms,omitempty"`
	To      *int64 `json:"to_ms,omitempty"`
}

// Options configures Load.
type Options struct {
	// LogZone is the zone daemon.log's stamps are read in: Go's log prefix
	// carries none. nil means time.Local.
	LogZone *time.Location
	Filter  Filter
}

// Report is the merged view of one bundle.
type Report struct {
	Bundle         string          `json:"bundle"`
	Run            RunInfo         `json:"run"`
	Lanes          []LaneReport    `json:"lanes"`
	UntimedSources []UntimedSource `json:"untimed_sources"`
	Filter         Filter          `json:"filter"`
	Entries        []Entry         `json:"entries"`
}

// Unreadable reports whether any source could not be read. The view is then
// incomplete, and the header names the source.
func (r *Report) Unreadable() bool {
	for _, l := range r.Lanes {
		for _, s := range l.Sources {
			if s.Error != "" {
				return true
			}
		}
	}
	for _, u := range r.UntimedSources {
		if u.Error != "" {
			return true
		}
	}
	return false
}

// ErrNoLaneSource is returned for a directory in which every lane is absent.
var ErrNoLaneSource = errors.New("no lane source")

// ErrInvertedWindow is returned for a Filter whose From is later than its To:
// it can match nothing, and an empty view would read as "nothing happened".
var ErrInvertedWindow = errors.New("the window starts after it ends")

// Validate refuses a window that can match nothing.
func (f Filter) Validate() error {
	if f.From != nil && f.To != nil && *f.From > *f.To {
		return fmt.Errorf("%w: from %s, to %s", ErrInvertedWindow, FormatMS(*f.From), FormatMS(*f.To))
	}
	return nil
}

// Load reads the bundle at dir and returns its merged, sorted, filtered view.
func Load(dir string, opts Options) (*Report, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	if err := opts.Filter.Validate(); err != nil {
		return nil, err
	}
	zone := opts.LogZone
	if zone == nil {
		zone = time.Local
	}
	b := &bundle{root: dir, logZone: zone}
	b.steps = sync.OnceValues(b.readStepFiles)
	b.readManifest()

	r := &Report{Bundle: filepath.Base(dir), Run: b.run, Filter: opts.Filter}
	all := []Entry{} // never nil: the JSON view's entries is [], not null
	for _, lane := range Lanes {
		rep, entries := b.readLane(lane)
		r.Lanes = append(r.Lanes, rep)
		all = append(all, entries...)
	}
	if allAbsent(r.Lanes) {
		return nil, fmt.Errorf("%w in %s: is it a run bundle? Looked for %s", ErrNoLaneSource, dir, lookedFor(r.Lanes))
	}
	r.UntimedSources = b.untimedSources()

	sortEntries(all)
	if opts.Filter.Session != "" {
		id, err := resolveSession(all, opts.Filter.Session)
		if err != nil {
			return nil, err
		}
		r.Filter.Session = id
	}
	r.Entries = filterEntries(all, r.Filter)
	for i := range r.Entries {
		r.Entries[i].Time = FormatMS(r.Entries[i].TS)
	}
	return r, nil
}

func allAbsent(lanes []LaneReport) bool {
	for _, l := range lanes {
		if l.Status != StatusAbsent {
			return false
		}
	}
	return true
}

func lookedFor(lanes []LaneReport) string {
	var parts []string
	for _, l := range lanes {
		parts = append(parts, l.LookedFor)
	}
	return strings.Join(parts, ", ")
}

// sortEntries sorts by time, then by the fixed lane order. The sort is stable,
// so entries of one lane at one millisecond keep their file order. Entries are
// compared at the millisecond they print with, never finer: two lines that
// print the same time must not appear out of lane order.
func sortEntries(entries []Entry) {
	rank := make(map[Lane]int, len(Lanes))
	for i, l := range Lanes {
		rank[l] = i
	}
	slices.SortStableFunc(entries, func(a, b Entry) int {
		if a.TS != b.TS {
			if a.TS < b.TS {
				return -1
			}
			return 1
		}
		return rank[a.Lane] - rank[b.Lane]
	})
}

// resolveSession turns --session into one session id: an exact id, or a
// prefix of exactly one. An id no lane names, or a prefix of several, is an
// error rather than an empty view.
func resolveSession(entries []Entry, want string) (string, error) {
	seen := map[string]bool{}
	var matches []string
	for _, e := range entries {
		if e.Session == "" || seen[e.Session] {
			continue
		}
		seen[e.Session] = true
		if e.Session == want {
			return want, nil
		}
		if strings.HasPrefix(e.Session, want) {
			matches = append(matches, e.Session)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("session %q appears in no lane", want)
	case 1:
		return matches[0], nil
	default:
		slices.Sort(matches)
		return "", fmt.Errorf("session %q is ambiguous: %s", want, strings.Join(matches, ", "))
	}
}

// filterEntries keeps the entries inside the window (both bounds inclusive)
// and, under a session filter, that session's entries plus those that carry
// no session at all: driver steps, screens, log lines and session-less frames
// are the context the question asks about.
func filterEntries(entries []Entry, f Filter) []Entry {
	if f.Session == "" && f.From == nil && f.To == nil {
		return entries
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if f.Session != "" && e.Session != "" && e.Session != f.Session {
			continue
		}
		if f.From != nil && e.TS < *f.From {
			continue
		}
		if f.To != nil && e.TS > *f.To {
			continue
		}
		out = append(out, e)
	}
	return out
}

// FormatMS prints an epoch-millisecond time as RFC 3339 UTC with milliseconds.
func FormatMS(ms int64) string {
	return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}

// ParseStamp reads a --from/--to bound: epoch milliseconds, or RFC 3339.
func ParseStamp(s string) (int64, error) {
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		return ms, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, fmt.Errorf("%q is neither epoch milliseconds nor RFC 3339 (e.g. 2026-12-17T10:00:05Z)", s)
	}
	return t.UnixMilli(), nil
}
