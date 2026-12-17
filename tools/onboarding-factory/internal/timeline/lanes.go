package timeline

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/application/replayengine"
	"irrlicht/core/domain/lifecycle"
)

// bundle is one run bundle being read.
type bundle struct {
	root    string
	logZone *time.Location
	run     RunInfo
	// session is the run's own session id, from run-manifest.json, when the
	// staged transcript can only be that session's (see transcriptSession).
	session  string
	sessions int
	// steps memoises readSteps: the driver and screen lanes read one file.
	steps *[2]laneRead
}

// laneRead is what one lane reader produced.
type laneRead struct {
	sources []Source
	entries []Entry
}

// readLane dispatches to the lane's reader and folds what it read into the
// lane's header line.
func (b *bundle) readLane(lane Lane) (LaneReport, []Entry) {
	var lr laneRead
	var looked string
	switch lane {
	case LaneDriver:
		looked = "driver-steps.jsonl"
		lr, _ = b.readSteps()
	case LaneScreen:
		looked = "panes/"
		_, lr = b.readSteps()
	case LaneTranscript:
		looked = "replaydata/agents/*/scenarios/*/transcript.*"
		lr = b.readTranscripts(looked)
	case LaneDaemon:
		looked = "recordings/*.jsonl"
		lr = b.readJSONL(looked, LaneDaemon, daemonEntry)
	case LaneDecision:
		looked = "recordings/trace/*.jsonl"
		lr = b.readJSONL(looked, LaneDecision, decisionEntry)
	case LaneUI:
		looked = "ui-updates.jsonl"
		lr = b.readJSONL(looked, LaneUI, uiEntry)
	case LaneLog:
		looked = "daemon.log"
		lr = b.readLog(looked)
	}
	return foldLane(lane, looked, lr), lr.entries
}

// foldLane derives a lane's status from its sources: present when it yielded
// any timed entry; else unreadable when a source failed; else untimed when a
// source held something with no time (an untimed line, a snapshot no step
// names, a format with no per-line time); else present with no entries when
// every source is empty (an irrlichd that wrote nothing to daemon.log, as the
// live check on 2026-12-17 saw); else absent.
func foldLane(lane Lane, looked string, lr laneRead) LaneReport {
	rep := LaneReport{Lane: lane, Sources: lr.sources, Entries: len(lr.entries)}
	failed, untimed := false, false
	for i, s := range lr.sources {
		failed = failed || s.Error != ""
		untimed = untimed || s.Untimed > 0 || s.Note != ""
		if s.Error == "" && s.Entries+s.Untimed+s.Malformed == 0 && s.Note == "" {
			rep.Sources[i].Note = "empty"
		}
	}
	switch {
	case len(lr.entries) > 0:
		rep.Status = StatusPresent
	case failed:
		rep.Status = StatusUnreadable
	case untimed:
		rep.Status = StatusUntimed
	case len(lr.sources) > 0:
		rep.Status = StatusPresent
	default:
		rep.Status = StatusAbsent
		rep.LookedFor = looked
	}
	return rep
}

// match expands a slash-separated glob under the bundle root, in sorted order,
// like filepath.Glob. Unlike filepath.Glob it reports a directory it could not
// read: Glob drops I/O errors, which would print an unreadable lane as absent.
func (b *bundle) match(pattern string) ([]string, error) {
	paths := []string{""}
	for _, seg := range strings.Split(pattern, "/") {
		var next []string
		for _, p := range paths {
			if !strings.ContainsAny(seg, "*?[") {
				next = append(next, path.Join(p, seg))
				continue
			}
			names, err := b.readDirNames(p)
			if err != nil {
				return nil, err
			}
			for _, name := range names {
				if ok, _ := path.Match(seg, name); ok {
					next = append(next, path.Join(p, name))
				}
			}
		}
		paths = next
	}
	var out []string
	for _, p := range paths {
		_, err := os.Stat(b.abs(p))
		if err == nil {
			out = append(out, p)
		} else if !errors.Is(err, fs.ErrNotExist) && !isNotDir(err) {
			return nil, err
		}
	}
	return out, nil
}

// readDirNames lists a bundle directory; a missing path, or one that is not a
// directory, has no names. It follows symlinks: a symlinked directory is read
// like any other, not reported absent.
func (b *bundle) readDirNames(rel string) ([]string, error) {
	info, err := os.Stat(b.abs(rel))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || isNotDir(err) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, nil
	}
	entries, err := os.ReadDir(b.abs(rel))
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

// isNotDir reports a path one of whose parents is a file (ENOTDIR), which
// "*/x" patterns produce for every top-level file.
func isNotDir(err error) bool { return errors.Is(err, syscall.ENOTDIR) }

func (b *bundle) abs(rel string) string { return filepath.Join(b.root, filepath.FromSlash(rel)) }

// eachLine calls fn with every non-blank line of a bundle file and its 1-based
// line number. Lines of any length are read whole: a websocket frame or a
// transcript line can exceed bufio.Scanner's default 64 KiB token.
func (b *bundle) eachLine(rel string, fn func(n int, line []byte)) error {
	f, err := os.Open(b.abs(rel))
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			fn(n, trimmed)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// lineResult is what a line parser makes of one line.
type lineResult int

const (
	lineTimed lineResult = iota
	lineUntimed
	lineMalformed
)

// readJSONL reads every file matching pattern, one entry per timed line.
func (b *bundle) readJSONL(pattern string, lane Lane, parse func(n int, line []byte) (Entry, lineResult)) laneRead {
	files, err := b.match(pattern)
	if err != nil {
		return laneRead{sources: []Source{{Path: pattern, Error: err.Error()}}}
	}
	var lr laneRead
	for _, rel := range files {
		src := Source{Path: rel}
		err := b.eachLine(rel, func(n int, line []byte) {
			e, res := parse(n, line)
			src.count(res)
			if res == lineTimed {
				e.Lane, e.Source = lane, rel
				lr.entries = append(lr.entries, e)
			}
		})
		if err != nil {
			src.Error = err.Error()
		}
		lr.sources = append(lr.sources, src)
	}
	return lr
}

func (s *Source) count(res lineResult) {
	switch res {
	case lineTimed:
		s.Entries++
	case lineUntimed:
		s.Untimed++
	case lineMalformed:
		s.Malformed++
	}
}

// --- driver and screen -----------------------------------------------------

// driverStep is one line of #2223's driver-steps.jsonl.
type driverStep struct {
	TSMS      *int64          `json:"ts_ms"`
	N         int             `json:"n"`
	Step      string          `json:"step"`
	Slot      json.RawMessage `json:"slot"`
	Pane      *string         `json:"pane"`
	PaneError string          `json:"pane_error"`
}

// readSteps reads driver-steps.jsonl (and <adapter>/driver-steps.jsonl in a
// multi run) once, into two lanes: the driver lane, one entry per step; and
// the screen lane, one entry per pane snapshot a timed step names, at that
// step's time (#2223 takes the snapshot just before it writes the step's
// line), plus every snapshot under panes/ that no step names, as untimed.
func (b *bundle) readSteps() (driver, screen laneRead) {
	if b.steps == nil {
		d, s := b.readStepFiles()
		b.steps = &[2]laneRead{d, s}
	}
	return b.steps[0], b.steps[1]
}

func (b *bundle) readStepFiles() (laneRead, laneRead) {
	var files []string
	for _, pattern := range []string{"driver-steps.jsonl", "*/driver-steps.jsonl"} {
		found, err := b.match(pattern)
		if err != nil {
			failed := laneRead{sources: []Source{{Path: pattern, Error: err.Error()}}}
			return failed, failed
		}
		files = append(files, found...)
	}
	var driver, panes laneRead
	paneSrc := map[string]*Source{} // keyed by the panes dir, e.g. "panes/"
	var paneDirs []string
	named := map[string]bool{}
	for _, rel := range files {
		src := Source{Path: rel}
		prefix := ""
		if dir := path.Dir(rel); dir != "." {
			prefix = dir + ": "
		}
		err := b.eachLine(rel, func(n int, line []byte) {
			var st driverStep
			if json.Unmarshal(line, &st) != nil {
				src.Malformed++
				return
			}
			if st.TSMS == nil || *st.TSMS <= 0 {
				src.Untimed++
				return
			}
			src.Entries++
			driver.entries = append(driver.entries, Entry{
				TS: *st.TSMS, Lane: LaneDriver, Source: rel, Summary: prefix + stepSummary(st),
			})
			if st.Pane == nil || *st.Pane == "" {
				return
			}
			pane := path.Join(path.Dir(rel), *st.Pane)
			named[pane] = true
			dir := path.Dir(pane) + "/"
			if paneSrc[dir] == nil {
				paneSrc[dir] = &Source{Path: dir}
				paneDirs = append(paneDirs, dir)
			}
			paneSrc[dir].Entries++
			panes.entries = append(panes.entries, Entry{
				TS: *st.TSMS, Lane: LaneScreen, Source: pane, Summary: pane + ": " + b.lastScreenLine(pane),
			})
		})
		if err != nil {
			src.Error = err.Error()
		}
		driver.sources = append(driver.sources, src)
	}
	for _, pattern := range []string{"panes/*", "*/panes/*"} {
		found, err := b.match(pattern)
		if err != nil {
			panes.sources = append(panes.sources, Source{Path: pattern, Error: err.Error()})
			continue
		}
		for _, pane := range found {
			if named[pane] {
				continue
			}
			dir := path.Dir(pane) + "/"
			if paneSrc[dir] == nil {
				paneSrc[dir] = &Source{Path: dir}
				paneDirs = append(paneDirs, dir)
			}
			paneSrc[dir].Untimed++
			paneSrc[dir].UntimedFiles = append(paneSrc[dir].UntimedFiles, pane)
		}
	}
	for _, dir := range paneDirs {
		panes.sources = append(panes.sources, *paneSrc[dir])
	}
	return driver, panes
}

func stepSummary(st driverStep) string {
	s := fmt.Sprintf("step %d %s", st.N, st.Step)
	if slot := strings.Trim(string(st.Slot), `"`); slot != "" && slot != "null" {
		s += ", slot " + slot
	}
	if st.PaneError != "" {
		s += ", pane_error: " + st.PaneError
	}
	return s
}

// lastScreenLine is the last non-blank line of a pane snapshot: where a
// prompt, a spinner or a dialog's last line sits.
func (b *bundle) lastScreenLine(rel string) string {
	data, err := os.ReadFile(b.abs(rel))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "(snapshot missing from bundle)"
		}
		return "(snapshot unreadable: " + err.Error() + ")"
	}
	lines := strings.Split(string(data), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return "(blank screen)"
}

// --- transcript --------------------------------------------------------------

// readTranscripts reads the staged transcripts. JSONL transcripts (plain or
// zstd) are timed line by line with replay's own extractor; a line it finds no
// time in is counted as untimed, never back-filled from its neighbours the
// way replay's fillMissingTimestamps does. Other formats (.md, .json) have no
// per-line time and are reported untimed as a whole.
func (b *bundle) readTranscripts(pattern string) laneRead {
	files, err := b.match(pattern)
	if err != nil {
		return laneRead{sources: []Source{{Path: pattern, Error: err.Error()}}}
	}
	session := ""
	if len(files) == 1 && b.sessions <= 1 {
		session = b.session
	}
	var lr laneRead
	for _, rel := range files {
		src := Source{Path: rel}
		if !strings.HasSuffix(rel, ".jsonl") && !strings.HasSuffix(rel, ".jsonl.zstd") {
			src.Note = "no per-line timestamps (" + path.Ext(rel) + ")"
			lr.sources = append(lr.sources, src)
			continue
		}
		n := 0
		err := replayengine.ScanTranscriptLines(b.abs(rel), func(line []byte) error {
			n++
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				return nil
			}
			if !json.Valid(line) {
				src.Malformed++
				return nil
			}
			ts := replayengine.ParseEventTimestamp(line)
			if ts.IsZero() {
				src.Untimed++
				return nil
			}
			src.Entries++
			lr.entries = append(lr.entries, Entry{
				TS: ts.UnixMilli(), Lane: LaneTranscript, Session: session, Source: rel,
				Summary: fmt.Sprintf("line %d%s", n, transcriptType(line)),
			})
			return nil
		})
		if err != nil {
			src.Error = err.Error()
		}
		lr.sources = append(lr.sources, src)
	}
	return lr
}

// transcriptType is a line's own type field, the one most transcript shapes
// carry under one of these names.
func transcriptType(line []byte) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(line, &fields) != nil {
		return ""
	}
	for _, key := range []string{"type", "kind", "role", "event"} {
		var v string
		if json.Unmarshal(fields[key], &v) == nil && v != "" {
			return ": " + v
		}
	}
	return ""
}

// --- daemon ------------------------------------------------------------------

func daemonEntry(_ int, line []byte) (Entry, lineResult) {
	var ev lifecycle.Event
	if json.Unmarshal(line, &ev) != nil {
		return Entry{}, lineMalformed
	}
	if ev.Timestamp.IsZero() {
		return Entry{}, lineUntimed
	}
	s := string(ev.Kind)
	if ev.Kind == lifecycle.KindStateTransition {
		s += " " + arrow(ev.PrevState, ev.NewState)
	}
	if ev.PID != 0 {
		s += fmt.Sprintf(" pid %d", ev.PID)
	}
	if ev.ParentSessionID != "" {
		s += " parent " + ev.ParentSessionID
	}
	if ev.HookName != "" {
		s += " hook " + ev.HookName
	}
	if ev.Reason != "" {
		s += " (" + ev.Reason + ")"
	}
	return Entry{TS: ev.Timestamp.UnixMilli(), Session: ev.SessionID, Summary: s}, lineTimed
}

func arrow(from, to string) string {
	if from == "" {
		return "→ " + to
	}
	return from + " → " + to
}

// --- decision ----------------------------------------------------------------

// passTrace is the part of #2222's lifecycle.PassTrace line the timeline
// prints. It is declared here rather than imported, so this reader does not
// depend on that PR having merged.
type passTrace struct {
	TS        time.Time `json:"ts"`
	SessionID string    `json:"session_id"`
	Pass      string    `json:"pass"`
	Debounce  string    `json:"debounce"`
	Skip      string    `json:"skip"`
	PrevState string    `json:"prev_state"`
	Verdict   *struct {
		State string `json:"state"`
		Rule  string `json:"rule"`
		Tier  string `json:"tier"`
	} `json:"verdict"`
	Dwell *struct {
		Admitted    bool  `json:"admitted"`
		Held        bool  `json:"held"`
		RemainingMS int64 `json:"remaining_ms"`
	} `json:"dwell"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

func decisionEntry(_ int, line []byte) (Entry, lineResult) {
	var p passTrace
	if json.Unmarshal(line, &p) != nil {
		return Entry{}, lineMalformed
	}
	if p.TS.IsZero() {
		return Entry{}, lineUntimed
	}
	return Entry{TS: p.TS.UnixMilli(), Session: p.SessionID, Summary: passSummary(p)}, lineTimed
}

func passSummary(p passTrace) string {
	if strings.HasPrefix(p.Pass, "bypass:") {
		s := p.Pass + " " + arrow(p.PrevState, p.State)
		if p.Reason != "" {
			s += " (" + p.Reason + ")"
		}
		return s
	}
	name := p.Pass
	if p.Debounce != "" {
		name += "/" + p.Debounce
	}
	if p.Skip != "" {
		return name + " skipped: " + p.Skip
	}
	s := name
	if v := p.Verdict; v != nil {
		s += " verdict " + v.State
		if why := joinNonEmpty(v.Rule, v.Tier); why != "" {
			s += " [" + why + "]"
		}
	}
	if d := p.Dwell; d != nil {
		switch {
		case d.Admitted:
			s += ", dwell admitted"
		case d.Held:
			s += fmt.Sprintf(", dwell held %dms", d.RemainingMS)
		default:
			s += ", dwell not admitted"
		}
	}
	return s + " → " + p.State
}

func joinNonEmpty(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, ", ")
}

// --- ui ----------------------------------------------------------------------

// uiLine is one line of #2225's capture: {"recv_ms":…,"frame":…}, or
// {"recv_ms":…,"frame_text":"…"} for a frame that was not JSON.
type uiLine struct {
	RecvMS    *int64          `json:"recv_ms"`
	Frame     json.RawMessage `json:"frame"`
	FrameText *string         `json:"frame_text"`
}

// uiFrame is the part of an outbound.PushMessage the timeline prints.
type uiFrame struct {
	Type      string `json:"type"`
	Seq       uint64 `json:"seq"`
	SessionID string `json:"session_id"`
	Session   *struct {
		SessionID string `json:"session_id"`
		State     string `json:"state"`
	} `json:"session"`
}

func uiEntry(_ int, line []byte) (Entry, lineResult) {
	var l uiLine
	if json.Unmarshal(line, &l) != nil {
		return Entry{}, lineMalformed
	}
	if l.RecvMS == nil || *l.RecvMS <= 0 {
		return Entry{}, lineUntimed
	}
	e := Entry{TS: *l.RecvMS}
	switch {
	case l.FrameText != nil:
		e.Summary = "non-JSON frame: " + *l.FrameText
	case len(l.Frame) > 0:
		var f uiFrame
		if json.Unmarshal(l.Frame, &f) != nil {
			return Entry{}, lineMalformed
		}
		e.Summary = f.Type
		e.Session = f.SessionID
		if f.Session != nil {
			e.Session = f.Session.SessionID
			if f.Session.State != "" {
				e.Summary += " " + f.Session.State
			}
		}
		if f.Seq > 0 {
			e.Summary += fmt.Sprintf(", seq %d", f.Seq)
		}
	default:
		return Entry{}, lineMalformed
	}
	return e, lineTimed
}

// --- log ---------------------------------------------------------------------

// goLogPrefix is the prefix Go's log package writes. irrlichd's lines reach
// daemon.log through log.Printf, and the daemon never calls log.SetFlags (grep
// of core/ on 2026-12-17), so the prefix is the default Ldate|Ltime: local
// time, no zone, whole seconds. The fraction is accepted in case
// Lmicroseconds is ever set. Read from the code, not from a real line: the
// live check on 2026-12-17 left an empty daemon.log for a one-turn run.
var goLogPrefix = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2})(\.\d{1,9})? (.*)$`)

// readLog reads daemon.log. A line without the prefix (a panic's stack, a
// continuation) is counted as untimed. The prefix carries no zone, so the
// stamps are read in the zone the caller names, and the header says which.
func (b *bundle) readLog(rel string) laneRead {
	files, err := b.match(rel)
	if err != nil {
		return laneRead{sources: []Source{{Path: rel, Error: err.Error()}}}
	}
	var lr laneRead
	for _, file := range files {
		src := Source{Path: file}
		var first time.Time
		wholeSeconds := false
		err := b.eachLine(file, func(_ int, line []byte) {
			m := goLogPrefix.FindSubmatch(line)
			if m == nil {
				src.Untimed++
				return
			}
			ts, perr := time.ParseInLocation("2006/01/02 15:04:05"+fractionLayout(len(m[2])), string(m[1])+string(m[2]), b.logZone)
			if perr != nil {
				src.Untimed++
				return
			}
			if first.IsZero() {
				first = ts
			}
			wholeSeconds = wholeSeconds || len(m[2]) == 0
			src.Entries++
			lr.entries = append(lr.entries, Entry{TS: ts.UnixMilli(), Lane: LaneLog, Source: file, Summary: string(m[3])})
		})
		if err != nil {
			src.Error = err.Error()
		}
		if src.Entries > 0 {
			src.Note = "stamps carry no zone: read as " + zoneName(b.logZone, first)
			if wholeSeconds {
				src.Note += ", 1 s resolution"
			}
		}
		lr.sources = append(lr.sources, src)
	}
	return lr
}

// fractionLayout is the layout for a fraction of n characters, dot included.
func fractionLayout(n int) string {
	if n == 0 {
		return ""
	}
	return "." + strings.Repeat("0", n-1)
}

func zoneName(zone *time.Location, at time.Time) string {
	if zone == time.UTC {
		return "UTC"
	}
	return fmt.Sprintf("%s (UTC%s)", zone, at.Format("-07:00"))
}

// --- manifest and untimed sources --------------------------------------------

// readManifest reads run-manifest.json's identity fields, and the session the
// staged transcript belongs to.
func (b *bundle) readManifest() {
	data, err := os.ReadFile(b.abs("run-manifest.json"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			b.run.Note = "no run-manifest.json"
		} else {
			b.run.Note = "run-manifest.json unreadable: " + err.Error()
		}
		return
	}
	var m struct {
		Adapter      string   `json:"adapter"`
		CrossAdapter []string `json:"cross_adapter"`
		Scenario     string   `json:"scenario"`
		Verdict      string   `json:"verdict"`
		SessionUUID  string   `json:"session_uuid"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		b.run.Note = "run-manifest.json does not parse"
		return
	}
	b.run = RunInfo{Adapter: m.Adapter, Scenario: m.Scenario, Verdict: m.Verdict}
	if b.run.Adapter == "" {
		b.run.Adapter = strings.Join(m.CrossAdapter, "+")
	}
	b.session = m.SessionUUID
	b.sessions = b.countSessions()
}

// countSessions is how many ids session.uuids lists. A run that drove several
// sessions stages one transcript concatenating all of them, so its lines
// cannot be credited to the manifest's one session_uuid.
func (b *bundle) countSessions() int {
	n := 0
	_ = b.eachLine("session.uuids", func(int, []byte) { n++ })
	return n
}

// untimedPatterns are the bundle files known to carry no per-line time.
var untimedPatterns = []struct{ pattern, note string }{
	{"driver.log", "driver stderr, no per-line time"},
	{"*/driver.log", "driver stderr, no per-line time"},
	{"driver.log.stdout*", "tmux pipe-pane stream, no per-line time"},
	{"*/driver.log.stdout*", "tmux pipe-pane stream, no per-line time"},
	{"session_updates*.jsonl", "websocket frames with no receive time"},
}

func (b *bundle) untimedSources() []UntimedSource {
	out := []UntimedSource{}
	for _, u := range untimedPatterns {
		found, err := b.match(u.pattern)
		if err != nil {
			out = append(out, UntimedSource{Path: u.pattern, Note: u.note, Error: err.Error()})
			continue
		}
		for _, rel := range found {
			out = append(out, UntimedSource{Path: rel, Note: u.note})
		}
	}
	return out
}
