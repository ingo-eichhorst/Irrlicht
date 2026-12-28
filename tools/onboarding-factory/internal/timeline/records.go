package timeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"

	"irrlicht/core/domain/lifecycle"
)

// --- daemon ------------------------------------------------------------------

func daemonEntry(line []byte) (Entry, lineResult) {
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

func decisionEntry(line []byte) (Entry, lineResult) {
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
	RecvMS    int64           `json:"recv_ms"`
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

func uiEntry(line []byte) (Entry, lineResult) {
	var l uiLine
	if json.Unmarshal(line, &l) != nil {
		return Entry{}, lineMalformed
	}
	if l.RecvMS <= 0 {
		return Entry{}, lineUntimed
	}
	e := Entry{TS: l.RecvMS}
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

// logLine is one daemon.log line that carries goLogPrefix's prefix.
type logLine struct {
	at          time.Time
	wholeSecond bool // the stamp has no fraction
	text        string
}

// parseLogLine reads the prefix in the zone the caller names, and reports
// false for a line that carries none or whose stamp is not a time.
func parseLogLine(line []byte, zone *time.Location) (logLine, bool) {
	m := goLogPrefix.FindSubmatch(line)
	if m == nil {
		return logLine{}, false
	}
	// time.Parse accepts a fraction after the seconds the layout
	// does not name, so one layout reads both shapes.
	ts, err := time.ParseInLocation("2006/01/02 15:04:05", string(m[1])+string(m[2]), zone)
	if err != nil {
		return logLine{}, false
	}
	return logLine{at: ts, wholeSecond: len(m[2]) == 0, text: string(m[3])}, true
}

// readLog reads daemon.log. A line without the prefix (a panic's stack, a
// continuation) is counted as untimed. The prefix carries no zone, so the
// stamps are read in the zone the caller names, and the header says which.
func (b *bundle) readLog(rel string) laneRead {
	files, failed := b.find(rel)
	lr := laneRead{sources: failed}
	for _, file := range files {
		var first time.Time
		wholeSeconds := false
		src := readSource(file, b.eachLine, func(_ int, line []byte) lineResult {
			l, ok := parseLogLine(line, b.logZone)
			if !ok {
				return lineUntimed
			}
			if first.IsZero() {
				first = l.at
			}
			wholeSeconds = wholeSeconds || l.wholeSecond
			lr.entries = append(lr.entries, Entry{TS: l.at.UnixMilli(), Lane: LaneLog, Source: file, Summary: l.text})
			return lineTimed
		})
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
	b.creditable = b.session != "" && b.drovesOneSession()
}

// drovesOneSession reports that session.uuids lists at most one id. A run
// that drove several sessions stages one transcript concatenating all of
// them, so its lines cannot be credited to the manifest's one session_uuid.
// A session.uuids that cannot be read credits no one: it may list several.
func (b *bundle) drovesOneSession() bool {
	n := 0
	err := b.eachLine("session.uuids", func(int, []byte) { n++ })
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return n <= 1
}

// untimedPatterns are the bundle files known to carry no per-line time.
var untimedPatterns = []struct{ pattern, note string }{
	{scenarioDir + "transcript.json", "Kiro metadata sidecar, not a transcript"},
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
		}
		for _, rel := range found {
			out = append(out, UntimedSource{Path: rel, Note: u.note})
		}
	}
	return out
}
