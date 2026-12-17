// Package explain answers "why was session S in state X at time T?" from one
// --record run alone (#2222): the daemon's raw recording, for the transitions,
// and the decision trace beside it, for every pass between them — including
// the passes that published nothing, which the recording cannot show.
//
// It reads what the daemon decided and never re-derives a decision: in
// particular it does not re-run the #1366 waiting-exit dwell, which replay
// does not mirror either (cmd/replay/replay_sidecar.go).
package explain

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"irrlicht/core/domain/lifecycle"
)

// traceDirName mirrors core/adapters/outbound/recorder.TraceDirName, the
// subdirectory of the recordings directory the daemon writes traces into.
// Restated rather than imported: this tool reads the layout as data, and the
// adapter package is the daemon's, not a library.
const traceDirName = "trace"

// Paths names one recording and its decision trace.
type Paths struct {
	Recording string `json:"recording"`
	Trace     string `json:"trace"`
}

// Resolve finds the recording and its trace from any of the three things a
// caller is likely to hold: a recording-rig run directory (holding
// recordings/), a recordings directory, or the recording file itself. A
// directory with more than one recording is refused rather than guessed at,
// and a recording with no trace beside it is an error — explaining without
// the trace would print only the edges, which reads like an answer.
func Resolve(arg string) (Paths, error) {
	info, err := os.Stat(arg)
	if err != nil {
		return Paths{}, err
	}
	recording := arg
	if info.IsDir() {
		if recordings := filepath.Join(arg, "recordings"); isDir(recordings) {
			arg = recordings
		}
		found, err := filepath.Glob(filepath.Join(arg, "*.jsonl"))
		if err != nil {
			return Paths{}, err
		}
		switch len(found) {
		case 0:
			return Paths{}, fmt.Errorf("no recording (*.jsonl) in %s", arg)
		case 1:
			recording = found[0]
		default:
			return Paths{}, fmt.Errorf("%d recordings in %s; name one: %s", len(found), arg, strings.Join(found, ", "))
		}
	}
	trace := filepath.Join(filepath.Dir(recording), traceDirName, filepath.Base(recording))
	if _, err := os.Stat(trace); err != nil {
		return Paths{}, fmt.Errorf("no decision trace for %s at %s (a daemon without #2222's tracer, or not run with --record): %w",
			filepath.Base(recording), trace, err)
	}
	return Paths{Recording: recording, Trace: trace}, nil
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// LoadTrace reads a decision trace in file order, which is the order the daemon
// wrote it: several lines share a seq, and a bypass line precedes the line of
// the pass it happened in, so sorting would lose information. A line that
// does not parse is skipped and counted — the last one may be a partial write
// from a killed daemon — and reported in malformed.
func LoadTrace(path string) (lines []lifecycle.PassTrace, malformed int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		b := scanner.Bytes()
		if len(b) == 0 {
			continue
		}
		var l lifecycle.PassTrace
		if json.Unmarshal(b, &l) != nil {
			malformed++
			continue
		}
		lines = append(lines, l)
	}
	return lines, malformed, scanner.Err()
}

// Report is the decision history around T for one session.
type Report struct {
	SessionID string    `json:"session_id"`
	At        time.Time `json:"at"`
	Paths
	// LastTransition is the session's newest recorded state transition at or
	// before T; nil when it had none yet.
	LastTransition *lifecycle.Event `json:"last_transition,omitempty"`
	// Passes are the session's trace lines from LastTransition to T, in file
	// order. A line joins at the transition when its seq is at least the
	// transition's: the pass that published it reads the counter after
	// recording it.
	Passes []lifecycle.PassTrace `json:"passes"`
	// FirstAfter is the session's first trace line after T.
	FirstAfter *lifecycle.PassTrace `json:"first_after,omitempty"`
	// Malformed counts trace lines that could not be parsed.
	Malformed int `json:"malformed_trace_lines,omitempty"`
}

// ErrNoSession reports a session the run does not know, or knows only from
// one of the two files.
var ErrNoSession = errors.New("session not found")

// Explain builds the report for session at T. session may be a unique prefix
// of a session id. It fails when the trace has no line at all for the
// session: the recording may name it, but the decisions it is being asked
// about are exactly what is missing.
func Explain(events []lifecycle.Event, trace []lifecycle.PassTrace, session string, at time.Time) (Report, error) {
	sid, err := matchSession(events, trace, session)
	if err != nil {
		return Report{}, err
	}
	r := Report{SessionID: sid, At: at, Passes: []lifecycle.PassTrace{}}

	for i := range events {
		ev := events[i]
		if ev.SessionID == sid && ev.Kind == lifecycle.KindStateTransition && !ev.Timestamp.After(at) {
			r.LastTransition = &ev
		}
	}
	traced := false
	for i := range trace {
		l := trace[i]
		if l.SessionID != sid {
			continue
		}
		traced = true
		if l.Timestamp.After(at) {
			if r.FirstAfter == nil {
				r.FirstAfter = &l
			}
			continue
		}
		if r.LastTransition == nil || l.Seq >= r.LastTransition.Seq {
			r.Passes = append(r.Passes, l)
		}
	}
	if !traced {
		return Report{}, fmt.Errorf("%w: the decision trace has no line for %s", ErrNoSession, sid)
	}
	return r, nil
}

// matchSession resolves an exact id, or a prefix naming exactly one session.
func matchSession(events []lifecycle.Event, trace []lifecycle.PassTrace, arg string) (string, error) {
	ids := map[string]bool{}
	for _, ev := range events {
		ids[ev.SessionID] = true
	}
	for _, l := range trace {
		ids[l.SessionID] = true
	}
	if ids[arg] {
		return arg, nil
	}
	var matches []string
	for id := range ids {
		if id != "" && strings.HasPrefix(id, arg) {
			matches = append(matches, id)
		}
	}
	sort.Strings(matches)
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("%w: no session %q in the recording or the trace", ErrNoSession, arg)
	default:
		return "", fmt.Errorf("%w: %q names %d sessions: %s", ErrNoSession, arg, len(matches), strings.Join(matches, ", "))
	}
}
