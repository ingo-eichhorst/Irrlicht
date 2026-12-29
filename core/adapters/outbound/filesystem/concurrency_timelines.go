package filesystem

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// stateChange is one (timestamp, state) point in a session's reconstructed
// state timeline.
type stateChange struct {
	ts    int64
	state string // any session.CanonicalStates() value
}

// sessionTimeline accumulates one session's state transitions and project label
// while recordings are scanned. transitions are appended in scan order and
// sorted by ts before use; lastEventTS bounds a session that is still active at
// the end of the recording (no process_exited / transcript_removed) so it isn't
// counted as alive forever.
type sessionTimeline struct {
	project     string
	lastEventTS int64
	transitions []stateChange
}

// interval is a half-open [enter, exit) span during which a session is active
// (working or waiting). A session contributes +1 to concurrency over it.
type interval struct {
	enter int64
	exit  int64
}

// concurrencyActive reports whether a state counts toward concurrency: an agent
// is "concurrent" while working or waiting, and stops once it goes ready
// (process exited / cancelled / transcript removed) — #751 read literally,
// back when those three were the whole vocabulary.
//
// `error` is NOT active, and that is a settled decision rather than an
// oversight of #1798's fourth state (events.md; #1801). Nothing clears a
// session error until the next successful turn, so an errored session counted
// here would inflate the concurrency metric for the whole rest of its life —
// the failure mode is permanent, not transient.
//
// This is one half of a partition whose other half is
// session.SessionState.HasWorkInFlight ("is more work coming?"), where an
// errored-but-retrying session DOES count. The two cannot be one function and
// this one cannot read the error detail even if it wanted to: it is handed a
// bare state string off a persisted timeline that carries no SessionError at
// all. Read HasWorkInFlight's doc before merging them.
func concurrencyActive(state string) bool {
	return state == session.StateWorking || state == session.StateWaiting
}

// stateInterval is a half-open [enter, exit) span together with the specific
// working/waiting state active during it — the per-state generalization of
// interval, which only tracks "active" (working or waiting, merged).
type stateInterval struct {
	enter, exit int64
	state       string // a concurrencyActive state: session.StateWorking | session.StateWaiting
}

// stateReconstruction rebuilds a session's full timeline: working/waiting
// spans as durations (stateInterval, tagged by which of the two states was
// active) and every transition into a NON-duration state as an instantaneous
// timestamp — ready has no duration to be concurrent in, so "how many agents
// went ready in bucket X" (issue #981) is a transition count, not a
// concurrency count.
//
// #1801 puts `error` on the transition-count side with ready, and the split is
// concurrencyActive rather than a second list, deliberately. An errored
// session is settled as NOT active (events.md; nothing clears an error until
// the next successful turn, so a dwell would inflate both the concurrency
// series and `current` for the rest of the session's life). Once it is not
// active it has no interval to contribute, and a transition count — "how many
// sessions went red in bucket X" — is the only honest thing left to record.
// Deriving the two sides from one predicate also means they cannot disagree:
// a state seeded as a duration but routed as an instant, or vice versa, would
// be a nil-map write rather than a wrong number.
//
// A session still working/waiting at its last
// recorded event (no terminator) is bounded at that last event — "last known
// alive" — so a daemon that died mid-session doesn't leave it counted as alive
// forever; same rule the merged reconstruction (activeIntervals) always used.
// (lastEventTS >= last.ts always, since every transition is itself an event.)
// That bound is a synthetic sentinel, not a real transition — it must be read for
// interval-closing but excluded from readyAt, or every session still active
// "now" would spuriously count as having gone ready this instant.
//
// When lastEventTS == last.ts — the transition is itself the session's last
// recorded event, with no later heartbeat to push the bound forward — the
// synthetic bound is nudged one second past it instead of landing exactly on
// it. Without the nudge the closing interval is zero-width and the loop below
// (which requires next.ts > cur.ts) drops it entirely: a session whose only
// event is a single still-active transition would vanish from both
// AgentsSeries and StateSeries despite clearly having been active at that
// instant (issue #983). A one-second floor is the same granularity every
// timestamp here already uses (ev.Timestamp.Unix()).
func (tl *sessionTimeline) stateReconstruction() (ivs []stateInterval, instantAt map[string][]int64) {
	if len(tl.transitions) == 0 {
		return nil, nil
	}
	tr := append([]stateChange(nil), tl.transitions...)
	sort.SliceStable(tr, func(i, j int) bool { return tr[i].ts < tr[j].ts })

	for _, c := range tr {
		if concurrencyActive(c.state) {
			continue
		}
		if instantAt == nil {
			instantAt = map[string][]int64{}
		}
		instantAt[c.state] = append(instantAt[c.state], c.ts)
	}

	if last := tr[len(tr)-1]; concurrencyActive(last.state) {
		tr = append(tr, stateChange{max(tl.lastEventTS, last.ts+1), session.StateReady})
	}
	for i := 0; i < len(tr)-1; i++ {
		cur, next := tr[i], tr[i+1]
		if !concurrencyActive(cur.state) {
			continue
		}
		if next.ts > cur.ts {
			ivs = append(ivs, stateInterval{cur.ts, next.ts, cur.state})
		}
	}
	return ivs, instantAt
}

// activeIntervals reports the merged working-or-waiting spans a session was
// concurrently "active" for — the view AgentsSeries needs, which doesn't
// distinguish which of the two states was active. Built on
// stateReconstruction so the merged and per-state views can never drift
// apart: sweepIntervals already treats abutting intervals (one state's exit
// landing exactly on the next state's enter) as continuous rather than a gap
// (see its doc comment), so splitting the merged span into per-state
// sub-intervals here doesn't change AgentsSeries' peak/average/bucket output.
func (tl *sessionTimeline) activeIntervals() []interval {
	ivs, _ := tl.stateReconstruction()
	out := make([]interval, 0, len(ivs))
	for _, iv := range ivs {
		out = append(out, interval{iv.enter, iv.exit})
	}
	return out
}

// loadTimelines scans every recording file once and groups events by session
// into reconstructed state timelines. The project label is sourced from
// whichever of a session's events carry a CWD ("last non-empty wins").
func (t *ConcurrencyTracker) loadTimelines() (map[string]*sessionTimeline, error) {
	timelines := map[string]*sessionTimeline{}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return timelines, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(t.dir, e.Name())
		if err := scanRecordingFile(path, func(ev lifecycle.Event) {
			t.recordTimelineEvent(timelines, ev)
		}); err != nil {
			return nil, err
		}
	}
	return timelines, nil
}

// recordTimelineEvent folds one recording event into the session timeline it
// belongs to (creating the timeline on first sight), updating lastEventTS,
// the project label ("last non-empty wins"), and appending a state
// transition when the event is a canonical state change or a terminator
// (process exit / transcript removal, both treated as going ready — a
// terminated session is ready even if no state_transition to ready was
// recorded for it).
func (t *ConcurrencyTracker) recordTimelineEvent(timelines map[string]*sessionTimeline, ev lifecycle.Event) {
	tl := timelines[ev.SessionID]
	if tl == nil {
		tl = &sessionTimeline{}
		timelines[ev.SessionID] = tl
	}
	ts := ev.Timestamp.Unix()
	if ts > tl.lastEventTS {
		tl.lastEventTS = ts
	}
	if p := t.resolveProject(ev.CWD); p != "" {
		tl.project = p
	}
	switch ev.Kind {
	case lifecycle.KindStateTransition:
		if session.IsCanonicalState(ev.NewState) {
			tl.transitions = append(tl.transitions, stateChange{ts, ev.NewState})
		}
	case lifecycle.KindProcessExited, lifecycle.KindTranscriptRemoved:
		tl.transitions = append(tl.transitions, stateChange{ts, session.StateReady})
	}
}

// scanRecordingFile streams one recording file, invoking perEvent for each
// parsed lifecycle event. A missing file and malformed lines are skipped — a
// partial file shouldn't fail the whole query. Same skip policy as scanCostFile,
// but with an 8 MB max line like the replay reader (loadAllLifecycleEvents):
// recordings interleave every session, so lines and files run larger than the
// per-project cost files.
func scanRecordingFile(path string, perEvent func(lifecycle.Event)) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev lifecycle.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		perEvent(ev)
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil
}
