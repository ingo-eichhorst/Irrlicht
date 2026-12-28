package services_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// Issue #2187: an adapter whose session transcript continues in newer sibling
// files (Vibe 3.x rolls journal/<seq>.jsonl at every turn end and mid-turn, creating
// <seq+1> before it unlinks <seq>) declares FilesUnderRoot.CurrentTranscript.
// The detector then follows the newest segment and treats the old segment's
// Remove as a rotation, not as the end of the session.
//
// The adapter here is synthetic, so these tests pin the services contract on
// its own; mistral-vibe is the first adapter to declare the resolver, and
// session_detector_vibe_unified_test.go drives it over a real capture (#2188).

const (
	segmentedAdapter = "segmented-fixture"
	// rotationDeadline bounds every wait on the detector's event loop.
	rotationDeadline = 5 * time.Second
)

// newestSegment is the synthetic adapter's CurrentTranscript: a session's
// segments are <session>/journal/<n>.jsonl, and the current one is the highest
// n still on disk. It reads the directory, never the removed path itself, so
// it answers for a segment that no longer exists.
func newestSegment(path string) string {
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.jsonl"))
	if err != nil {
		return ""
	}
	best, bestN := "", -1
	for _, m := range matches {
		n, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(m), ".jsonl"))
		if err == nil && n > bestN {
			best, bestN = m, n
		}
	}
	return best
}

// segmentFixture is one synthetic session laid out as rolling segments.
type segmentFixture struct {
	t    *testing.T
	root string // the session directory; segments live in <root>/journal
	id   string
	pid  int
	tw   *mockAgentWatcher
	repo *mockRepo
	rec  *mockRecorder
	// tracer, when set before start, is wired as the decision tracer (#2222).
	tracer outbound.DecisionTracer
	// noDeletedCooldown, when set before start, lets a deleted session's ID
	// come back at once instead of after the deletion cooldown.
	noDeletedCooldown bool
	// det is the detector start runs.
	det *services.SessionDetector
	// barriers counts barrier calls, so each one mints a session of its own.
	barriers int
}

func newSegmentFixture(t *testing.T, id string) *segmentFixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), id)
	journal := filepath.Join(root, "journal")
	if err := os.MkdirAll(journal, 0o755); err != nil {
		t.Fatal(err)
	}
	return &segmentFixture{
		t: t, root: root, id: id, pid: os.Getpid(),
		tw:   newMockAgentWatcher().withIdentity(agent.Identity{Name: segmentedAdapter}),
		repo: newMockRepo(),
		rec:  &mockRecorder{},
	}
}

// segment returns the path of segment n.
func (f *segmentFixture) segment(n int) string {
	return filepath.Join(f.root, "journal", strconv.Itoa(n)+".jsonl")
}

// write lays segment n down with the given content.
func (f *segmentFixture) write(n int, content string) string {
	f.t.Helper()
	p := f.segment(n)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return p
}

// unlink removes segment n from disk.
func (f *segmentFixture) unlink(n int) {
	f.t.Helper()
	if err := os.Remove(f.segment(n)); err != nil {
		f.t.Fatal(err)
	}
}

// seed stores the session in state on segment n, bound to a live PID.
func (f *segmentFixture) seed(state string, n int) {
	now := time.Now().Unix()
	f.repo.states[f.id] = &session.SessionState{
		SessionID: f.id, Adapter: segmentedAdapter, State: state, CWD: f.root,
		PID: f.pid, TranscriptPath: f.segment(n), FirstSeen: now - 10, UpdatedAt: now,
	}
}

// start runs a detector wired as startup_detector.go wires one, with resolvers as the
// CurrentTranscripts map (nil = no adapter opted in), and stops it when the
// test ends.
func (f *segmentFixture) start(metrics outbound.MetricsCollector, resolvers map[string]agent.CurrentTranscriptFunc) {
	f.t.Helper()
	if metrics == nil {
		metrics = &mockMetrics{}
	}
	det := services.NewSessionDetector([]inbound.Watcher{f.tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: f.repo, Log: &mockLogger{}, Git: &mockGit{},
		Metrics: metrics, Version: "test",
		CurrentTranscripts: resolvers,
	})
	det.SetRecorder(f.rec)
	if f.tracer != nil {
		det.SetDecisionTracer(f.tracer)
	}
	if f.noDeletedCooldown {
		det.SetDeletedCooldown(0)
	}
	f.det = det
	runDetector(f.t, det)
}

// optedIn is the CurrentTranscripts map of a daemon whose segmented adapter
// declares newestSegment.
func optedIn() map[string]agent.CurrentTranscriptFunc {
	return map[string]agent.CurrentTranscriptFunc{segmentedAdapter: newestSegment}
}

func (f *segmentFixture) send(typ agent.EventType, path string) {
	f.tw.ch <- agent.Event{Type: typ, SessionID: f.id, TranscriptPath: path}
}

// barrier returns once every event sent before it has been handled. One
// drainWatcher goroutine forwards this watcher's events in order and Run
// handles them one at a time, so a session minted by a LATER event existing
// means the earlier ones are done — observed, not slept on. Each call mints a
// session of its own (#2259): with one ID per fixture, a second call would
// find the first call's session already stored and return at once, since
// pollUntil checks before it waits, without its own event having been handled.
func (f *segmentFixture) barrier() {
	f.t.Helper()
	f.barriers++
	sid := fmt.Sprintf("barrier-%d-%s", f.barriers, f.id)
	dir := filepath.Join(filepath.Dir(f.root), sid, "journal")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	p := filepath.Join(dir, "0.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.tw.ch <- agent.Event{Type: agent.EventNewSession, SessionID: sid, TranscriptPath: p}
	start := time.Now()
	if !pollUntil(rotationDeadline, func() bool {
		_, err := f.repo.Load(sid)
		return err == nil
	}) {
		f.t.Fatalf("after %v the barrier session was never created, so nothing shows the earlier events were handled",
			time.Since(start).Round(time.Millisecond))
	}
}

// load returns the stored session, failing when it is gone.
func (f *segmentFixture) load() *session.SessionState {
	f.t.Helper()
	s, err := f.repo.Load(f.id)
	if err != nil {
		f.t.Fatalf("session %s disappeared: %v", f.id, err)
	}
	return s
}

// recorded returns the lifecycle events of kind recorded for the fixture's
// session, narrowed to those with reason when reason is not empty.
func (f *segmentFixture) recorded(kind lifecycle.Kind, reason string) []lifecycle.Event {
	var out []lifecycle.Event
	for _, ev := range f.rec.snapshot() {
		if ev.SessionID != f.id || ev.Kind != kind {
			continue
		}
		if reason == "" || ev.Reason == reason {
			out = append(out, ev)
		}
	}
	return out
}

// removalTransitions returns the "transcript removed" transitions recorded for
// the fixture's session.
func (f *segmentFixture) removalTransitions() []lifecycle.Event {
	return f.recorded(lifecycle.KindStateTransition, "transcript removed")
}

// awaitState polls until the session is in want, failing with the elapsed
// time otherwise.
func (f *segmentFixture) awaitState(want string) {
	f.t.Helper()
	f.awaitStored(fmt.Sprintf("want %q", want), func(s *session.SessionState) bool { return s.State == want })
}

// Red-first (#2187): a segment rotation is not the end of the session. Vibe
// creates the next segment before it unlinks the old one, so the watcher
// usually delivers the Create first; the "remove only" row drops the Create to
// show the guard reads the disk rather than relying on that order. A session
// that is working or waiting at the rotation keeps its state and its PID and
// ends up on the newest segment, with no "transcript removed" transition.
func TestSessionDetector_SegmentRotation_KeepsSessionAndFollows(t *testing.T) {
	for _, tc := range []struct {
		state      string
		withCreate bool
	}{
		{session.StateWorking, true},
		{session.StateWorking, false},
		{session.StateWaiting, true},
		{session.StateWaiting, false},
	} {
		name := tc.state + "/remove only"
		if tc.withCreate {
			name = tc.state + "/create then remove"
		}
		t.Run(name, func(t *testing.T) {
			f := newSegmentFixture(t, "rot-"+strings.ReplaceAll(name, " ", "-"))
			f.write(1, "{}\n")
			f.seed(tc.state, 1)
			f.start(nil, optedIn())

			next := f.write(2, "")
			if tc.withCreate {
				f.send(agent.EventNewSession, next)
			}
			f.unlink(1)
			f.send(agent.EventRemoved, f.segment(1))
			f.barrier()

			f.assertContinuedOn(tc.state, next)
		})
	}
}

// assertContinuedOn checks that the session survived a rotation: still in
// state, on its PID, on segment next, with neither a "transcript removed"
// transition nor a transcript_removed event recorded. A recording is replayed
// and read by tools that take transcript_removed as the session's end, so a
// rotation must not record one.
func (f *segmentFixture) assertContinuedOn(state, next string) {
	f.t.Helper()
	s := f.load()
	if s.State != state {
		f.t.Errorf("state after rotation = %q, want %q kept", s.State, state)
	}
	if s.PID != f.pid {
		f.t.Errorf("PID after rotation = %d, want %d kept", s.PID, f.pid)
	}
	if s.TranscriptPath != next {
		f.t.Errorf("transcript after rotation = %q, want the newest segment %q", s.TranscriptPath, next)
	}
	if got := f.removalTransitions(); len(got) != 0 {
		f.t.Errorf("rotation recorded %d \"transcript removed\" transition(s), want none: %+v", len(got), got)
	}
	if got := f.recorded(lifecycle.KindTranscriptRemoved, ""); len(got) != 0 {
		f.t.Errorf("rotation recorded %d transcript_removed event(s), want none: %+v", len(got), got)
	}
}

// Red-first (#2187): the follow rule on its own, with nothing removed. A create
// or an activity event from the newest segment re-points the session even
// though the adapter declares no release probe — the resolver, not
// ReleasedPID, opts it in.
func TestSessionDetector_SegmentRotation_NewerSegmentEventFollows(t *testing.T) {
	for _, typ := range []agent.EventType{agent.EventNewSession, agent.EventActivity} {
		t.Run(string(typ), func(t *testing.T) {
			f := newSegmentFixture(t, "follow-"+string(typ))
			f.write(1, "{}\n")
			f.seed(session.StateReady, 1)
			f.start(nil, optedIn())

			next := f.write(2, "{}\n")
			f.send(typ, next)
			f.barrier()

			if got := f.load().TranscriptPath; got != next {
				t.Fatalf("transcript = %q after an event from the newest segment, want %q", got, next)
			}
		})
	}
}

// Lock (#2187): a late event from an older segment never moves the session
// back, even when that file's mtime is newer — the resolver decides which
// segment is current, not the clock. Green on main, where no follow happens
// for an adapter without a release probe at all.
func TestSessionDetector_SegmentRotation_OlderSegmentEventDoesNotMoveBack(t *testing.T) {
	for _, typ := range []agent.EventType{agent.EventNewSession, agent.EventActivity} {
		t.Run(string(typ), func(t *testing.T) {
			f := newSegmentFixture(t, "back-"+string(typ))
			now := time.Now()
			older, current := f.segment(1), f.segment(2)
			writeTranscript(t, older, now)
			writeTranscript(t, current, now.Add(-time.Minute))
			f.seed(session.StateReady, 2)
			f.start(nil, optedIn())

			f.send(typ, older)
			f.barrier()

			if got := f.load().TranscriptPath; got != current {
				t.Fatalf("transcript = %q after a late event from segment 1, want it kept at %q", got, current)
			}
		})
	}
}

// Lock (#2187): a real end still ends. Removing the session directory leaves
// the resolver nothing to name, so the Remove forces ready with reason
// "transcript removed" exactly as it does today.
func TestSessionDetector_SegmentRotation_LastSegmentRemovedEndsSession(t *testing.T) {
	f := newSegmentFixture(t, "end")
	f.write(1, "{}\n")
	f.seed(session.StateWorking, 1)
	f.start(nil, optedIn())

	if err := os.RemoveAll(f.root); err != nil {
		t.Fatal(err)
	}
	f.send(agent.EventRemoved, f.segment(1))
	f.awaitState(session.StateReady)

	if got := f.removalTransitions(); len(got) != 1 {
		t.Fatalf("recorded %d \"transcript removed\" transition(s), want 1", len(got))
	}
	if got := f.recorded(lifecycle.KindTranscriptRemoved, ""); len(got) != 1 {
		t.Fatalf("recorded %d transcript_removed event(s), want 1", len(got))
	}
}

// Lock (#2187): a real end still ends when two segments are on disk at once,
// which is what Vibe 3.1.5 keeps (measured in #2188's capture). Removing the
// session directory then delivers one Remove per segment — assumed from
// fsnotify's behaviour, not verified here — in either order. The first Remove
// still has a segment to name, so it re-points the session (backwards, in the
// "newer first" order); the second has none, and ends the session with exactly
// one "transcript removed" transition and one transcript_removed event.
func TestSessionDetector_SegmentRotation_TwoSegmentDirectoryRemovalEndsSession(t *testing.T) {
	for _, tc := range []struct {
		name          string
		seededOn      int // the segment the session is on
		first, second int // the order the segments are removed in
	}{
		{"older first", 1, 1, 2},
		{"newer first", 2, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSegmentFixture(t, "twoseg-"+strings.ReplaceAll(tc.name, " ", "-"))
			f.write(1, "{}\n")
			f.write(2, "{}\n")
			f.seed(session.StateWorking, tc.seededOn)
			f.start(nil, optedIn())

			f.unlink(tc.first)
			f.send(agent.EventRemoved, f.segment(tc.first))
			f.barrier()
			f.assertContinuedOn(session.StateWorking, f.segment(tc.second))

			f.unlink(tc.second)
			f.send(agent.EventRemoved, f.segment(tc.second))
			f.awaitState(session.StateReady)

			if got := f.removalTransitions(); len(got) != 1 {
				t.Errorf("recorded %d \"transcript removed\" transition(s), want 1", len(got))
			}
			if got := f.recorded(lifecycle.KindTranscriptRemoved, ""); len(got) != 1 {
				t.Errorf("recorded %d transcript_removed event(s), want 1", len(got))
			}
		})
	}
}

// Lock (#2187): an adapter that declares no resolver keeps today's rule even
// with a newer sibling on disk — its Remove forces ready.
func TestSessionDetector_SegmentRotation_NonOptedAdapterRemoveEndsSession(t *testing.T) {
	f := newSegmentFixture(t, "nonopt")
	f.write(1, "{}\n")
	f.seed(session.StateWorking, 1)
	f.start(nil, nil)

	f.write(2, "")
	f.unlink(1)
	f.send(agent.EventRemoved, f.segment(1))
	f.awaitState(session.StateReady)

	if got := f.removalTransitions(); len(got) != 1 {
		t.Fatalf("recorded %d \"transcript removed\" transition(s), want 1", len(got))
	}
	if got := f.load().TranscriptPath; got != f.segment(1) {
		t.Fatalf("transcript = %q, want it left at the removed segment %q", got, f.segment(1))
	}
}

// --- measurements with the real metrics adapter -----------------------------

// segmentLineParser is the synthetic adapter's transcript format: a line
// {"in":N,"out":M} is one assistant step with that usage, and {"done":true}
// ends the turn. Each segment holds only the lines written while it was
// current — the append-only continuation CurrentTranscript describes.
type segmentLineParser struct{}

func (segmentLineParser) ParseLine(raw map[string]interface{}) *tailer.ParsedEvent {
	if done, _ := raw["done"].(bool); done {
		return &tailer.ParsedEvent{EventType: "turn_done"}
	}
	in, _ := raw["in"].(float64)
	out, _ := raw["out"].(float64)
	return &tailer.ParsedEvent{
		EventType: "assistant_message",
		ModelName: "segment-model",
		Contribution: &tailer.PerTurnContribution{
			Model: "segment-model",
			Usage: tailer.UsageBreakdown{Input: int64(in), Output: int64(out)},
		},
	}
}

// realSegmentMetrics is the production metrics adapter with the synthetic
// parser registered under the synthetic adapter's name. Its ledgers land under
// $HOME, so HOME is pointed at a temp dir first: PruneEntry deletes ledger
// files, and a test must never reach the developer's real ledger directory.
func realSegmentMetrics(t *testing.T) *metrics.Adapter {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	return metrics.New(metrics.Registry{Parsers: map[string]agents.ParserFactory{
		segmentedAdapter: func() tailer.TranscriptParser { return segmentLineParser{} },
	}})
}

// append adds content to segment n.
func (f *segmentFixture) append(n int, content string) {
	f.t.Helper()
	appendTranscriptLine(f.t, f.segment(n), content)
}

// awaitStored polls the stored session until cond holds, failing with what
// and the elapsed time otherwise.
func (f *segmentFixture) awaitStored(what string, cond func(*session.SessionState) bool) *session.SessionState {
	f.t.Helper()
	start := time.Now()
	var s *session.SessionState
	if !pollUntil(rotationDeadline, func() bool {
		got, err := f.repo.Load(f.id)
		if err != nil {
			return false
		}
		s = got
		return cond(s)
	}) {
		f.t.Fatalf("after %v: %s never held (last stored: %+v)", time.Since(start).Round(time.Millisecond), what, s)
	}
	return s
}

// readFirstStep sends segment 1's activity event and returns once that
// event's own pass has run, failing unless the stored cumulative input is
// then want (#2259). Run's startup re-evaluation (seedReevaluateOne) reads
// segment 1 and saves its usage before Run's event loop handles any event, so
// the stored usage alone does not show the event was handled: with the send
// removed, an await on it still returned. A test that went on to append to
// segment 1 could then have the append read by that still-queued pass instead
// of by the rotation it exercises — seen with a 200 ms sleep added after
// seedFromDisk, where the pass that read the turn end was this event's
// immediate activity pass. The barrier is what shows the event was handled.
func (f *segmentFixture) readFirstStep(want int64) {
	f.t.Helper()
	f.send(agent.EventActivity, f.segment(1))
	f.barrier()
	if got := cumInput(f.load()); got != want {
		f.t.Fatalf("cumulative input once segment 1's activity event was handled = %d, want %d", got, want)
	}
}

func cumInput(s *session.SessionState) int64 {
	if s.Metrics == nil {
		return 0
	}
	return s.Metrics.CumInputTokens
}

// Measurement (#2187 phase 2): what the cumulative counters read across one
// rotation, with segment 1 carrying X=100 input tokens and segment 2 Y=7. The
// issue asked whether they double-count. They do not, and the four outcomes
// are told apart here: X carried, Y alone, X+Y summed, or 2X doubled.
//
// Measured: X is kept through the rotation itself, while the new segment has
// no usage yet, and the first pass that reads segment 2's usage replaces it
// with Y. The tailer is per path and MergeMetrics copies a non-zero
// cumulative count verbatim (session.MergeMetrics, carryCount), so after a
// switch the counters are whatever the CURRENT segment's tailer reports. The
// synthetic segments here carry only their own usage, so Y is an undercount
// of the session — which is why agent.CurrentTranscriptFunc's contract
// requires a declaring adapter's parser to report session totals from each
// segment on its own. This test pins the mechanism that contract describes,
// so a change to either is deliberate.
func TestSessionDetector_SegmentRotation_CumulativeTokensFollowTheCurrentSegment(t *testing.T) {
	const x, y = 100, 7
	f := newSegmentFixture(t, "cum")
	f.write(1, fmt.Sprintf("{\"in\":%d,\"out\":10}\n", x))
	f.seed(session.StateWorking, 1)
	f.start(realSegmentMetrics(t), optedIn())

	f.readFirstStep(x)

	next := f.write(2, "")
	f.send(agent.EventNewSession, next)
	f.unlink(1)
	f.send(agent.EventRemoved, f.segment(1))
	f.barrier()
	if got := cumInput(f.load()); got != x {
		t.Fatalf("cumulative input across the rotation = %d, want %d kept while segment 2 has no usage", got, x)
	}

	line := fmt.Sprintf("{\"in\":%d,\"out\":3}\n", y)
	f.append(2, line)
	f.send(agent.EventActivity, next)
	s := f.awaitStored("a pass read segment 2's content", func(s *session.SessionState) bool {
		return s.LastTranscriptSize == int64(len(line))
	})
	switch got := cumInput(s); got {
	case y:
		// The measured outcome — see the doc comment.
	case x:
		t.Fatalf("cumulative input = %d: X carried, segment 2's usage never counted", got)
	case x + y:
		t.Fatalf("cumulative input = %d: X+Y summed across segments — the mechanism this test pins changed", got)
	case 2 * x:
		t.Fatalf("cumulative input = %d: 2X, a double count", got)
	default:
		t.Fatalf("cumulative input = %d, none of X=%d, Y=%d, X+Y, 2X", got, x, y)
	}
}

// Measurement (#2187): the end of a turn written to the old segment just
// before the rotation is not lost when the daemon handles the new segment's
// Create while the old segment is still on disk. The turn-end write's own
// event can still be coalesced in the debounce window when the rotation
// arrives; here it is delivered only after the rotation, so the one pass that
// could read the turn end runs after the Create has moved the session. That
// makes the outcome independent of how long the debounce window has left —
// an earlier version sent the event inside the window and went green without
// the drain on a slow CI runner, where the window had already closed. The
// barrier before the unlink is the Create-first ordering. When the agent
// unlinks first, the old segment's unread tail is gone from disk before
// anything can read it, and no ordering of the daemon's own work recovers it.
func TestSessionDetector_SegmentRotation_OldSegmentTailIsRead(t *testing.T) {
	f := newSegmentFixture(t, "tail")
	f.write(1, "{\"in\":100,\"out\":10}\n")
	f.seed(session.StateWorking, 1)
	f.start(realSegmentMetrics(t), optedIn())

	f.readFirstStep(100)

	f.append(1, "{\"done\":true}\n") // its event is not delivered yet
	next := f.write(2, "")
	f.send(agent.EventNewSession, next)
	f.barrier()
	f.unlink(1)
	f.send(agent.EventRemoved, f.segment(1))
	f.send(agent.EventActivity, f.segment(1)) // the turn-end write's late event

	f.awaitState(session.StateReady)
}

// Measurement (#2187): a re-point does not read as new activity. A ready
// session that rotates onto an empty segment, and then sees an event from the
// empty new segment or a late one from the unlinked old segment, stays ready
// without a forced ready→working bounce.
func TestSessionDetector_SegmentRotation_NoBounceAfterRotation(t *testing.T) {
	for _, tc := range []struct {
		late    string
		segment int // the segment the late event names
	}{
		{"empty new segment", 2},
		{"unlinked old segment", 1},
	} {
		t.Run(tc.late, func(t *testing.T) {
			f := newSegmentFixture(t, "bounce-"+strings.ReplaceAll(tc.late, " ", "-"))
			content := "{\"in\":100,\"out\":10}\n{\"done\":true}\n"
			f.write(1, content)
			f.seed(session.StateReady, 1)
			stored := f.repo.states[f.id]
			stored.LastTranscriptSize = int64(len(content))
			stored.Metrics = &session.SessionMetrics{LastEventType: "turn_done"}
			f.start(nil, optedIn())

			next := f.write(2, "")
			f.send(agent.EventNewSession, next)
			f.unlink(1)
			f.send(agent.EventRemoved, f.segment(1))
			f.send(agent.EventActivity, f.segment(tc.segment))
			f.barrier()

			if got := f.recorded(lifecycle.KindStateTransition, services.ForceReadyToWorkingReason); len(got) != 0 {
				t.Fatalf("an event from the %s bounced the ready session: %+v", tc.late, got)
			}
			if got := f.load().State; got != session.StateReady {
				t.Fatalf("state = %q, want ready kept", got)
			}
		})
	}
}

// Measurement (#2187): a pass over a segment the agent has created but not
// yet written leaves the session's metrics alone. A fresh tailer on a
// zero-byte file returns zero-valued metrics, not nil, and MergeMetrics copies
// the per-pass fields — LastEventType among them — verbatim, so before the
// rule this test pins, such a pass erased the event the session's state was
// classified from. Both places that read a session's current segment are
// covered: the startup re-evaluation, and an activity pass. A finished turn is
// kept a second way since #2334 (SessionMetrics.KeepFinishedTurn), so only a
// running one shows the rule gone.
func TestSessionDetector_SegmentRotation_UnwrittenSegmentKeepsMetrics(t *testing.T) {
	for _, tc := range []struct{ path, state, lastEvent string }{
		{"startup", session.StateReady, "turn_done"},
		{"activity", session.StateReady, "turn_done"},
		{"startup", session.StateWorking, "assistant_message"},
		{"activity", session.StateWorking, "assistant_message"},
	} {
		path := tc.path
		t.Run(path+" "+tc.state, func(t *testing.T) {
			f := newSegmentFixture(t, "unwritten-"+path+"-"+tc.state)
			next := f.write(2, "")
			f.seed(tc.state, 2)
			f.repo.states[f.id].Metrics = &session.SessionMetrics{LastEventType: tc.lastEvent, CumInputTokens: 100}
			f.start(realSegmentMetrics(t), optedIn())

			if path == "activity" {
				f.send(agent.EventActivity, next)
			}
			f.barrier()

			m := f.load().Metrics
			if m == nil {
				t.Fatal("metrics after a pass over the unwritten segment = nil, want them kept")
			}
			if m.LastEventType != tc.lastEvent {
				t.Errorf("LastEventType after a pass over the unwritten segment = %q, want %s kept", m.LastEventType, tc.lastEvent)
			}
			if m.CumInputTokens != 100 {
				t.Errorf("CumInputTokens after a pass over the unwritten segment = %d, want 100 kept", m.CumInputTokens)
			}
		})
	}
}
