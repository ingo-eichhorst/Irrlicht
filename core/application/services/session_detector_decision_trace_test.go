package services_test

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// traceSink is an in-memory outbound.DecisionTracer.
type traceSink struct {
	mu    sync.Mutex
	lines []lifecycle.PassTrace
}

func (s *traceSink) Trace(l lifecycle.PassTrace) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, l)
}

func (s *traceSink) Close() error { return nil }

func (s *traceSink) snapshot() []lifecycle.PassTrace {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]lifecycle.PassTrace(nil), s.lines...)
}

// describeTrace renders a session's trace lines for a failure message.
func describeTrace(lines []lifecycle.PassTrace, sid string) string {
	var b strings.Builder
	for _, l := range lines {
		if l.SessionID != sid {
			continue
		}
		fmt.Fprintf(&b, "\n  pass=%s prev=%s state=%s skip=%q", l.Pass, l.PrevState, l.State, l.Skip)
		if l.Verdict != nil {
			fmt.Fprintf(&b, " verdict=%+v", *l.Verdict)
		}
		if l.Dwell != nil {
			fmt.Fprintf(&b, " dwell=%+v", *l.Dwell)
		}
	}
	if b.Len() == 0 {
		return " (none)"
	}
	return b.String()
}

// traceDeadline bounds awaitTraceLine. A line from a debounced pass arrives
// about 2 s after its event (the debounce window), so the bound leaves a
// loaded runner room past that; a passing test returns as soon as it sees the
// line.
const traceDeadline = 10 * time.Second

// awaitTraceLine polls the sink until a line for sid satisfies match, and
// fails with the elapsed time and the session's lines otherwise.
func awaitTraceLine(t *testing.T, sink *traceSink, sid, want string, match func(lifecycle.PassTrace) bool) lifecycle.PassTrace {
	t.Helper()
	start := time.Now()
	var found lifecycle.PassTrace
	if !pollUntil(traceDeadline, func() bool {
		for _, l := range sink.snapshot() {
			if l.SessionID == sid && match(l) {
				found = l
				return true
			}
		}
		return false
	}) {
		t.Fatalf("after %v no trace line for %s was %s; lines:%s",
			time.Since(start).Round(time.Millisecond), sid, want, describeTrace(sink.snapshot(), sid))
	}
	return found
}

// tracedObservedAt is the watcher's emit stamp on the event
// startTracedDetector sends, so a test can follow it to the trace line.
var tracedObservedAt = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

// tracedPath is the transcript path of startTracedDetector's session.
func tracedPath(sid string) string { return "/home/.claude/projects/-Users-test/" + sid + ".jsonl" }

// tracedEvent is an activity event for startTracedDetector's session, stamped
// observedAt by the watcher.
func tracedEvent(sid string, observedAt time.Time) agent.Event {
	return agent.Event{Type: agent.EventActivity, SessionID: sid, ProjectDir: "-Users-test", TranscriptPath: tracedPath(sid), ObservedAt: observedAt}
}

// startTracedDetector runs a detector whose metrics provider returns m for
// every pass, over a repo seeded with one session in state, with both the
// recorder and the decision tracer wired as setupRecording wires them, and
// sends one activity event stamped tracedObservedAt. The watcher it returns
// sends the session's later events.
func startTracedDetector(t *testing.T, sid, state string, m func() *session.SessionMetrics) (*services.SessionDetector, *traceSink, *mockAgentWatcher) {
	t.Helper()
	repo := newMockRepo()
	repo.states[sid] = &session.SessionState{
		SessionID:      sid,
		Adapter:        "claude-code",
		State:          state,
		TranscriptPath: tracedPath(sid),
		FirstSeen:      time.Now().Unix(),
		UpdatedAt:      time.Now().Unix(),
	}
	tw := newMockAgentWatcher()
	det := newDetectorWithMetrics(tw, newMockProcessWatcher(), repo,
		&funcMetrics{fn: func(_, _ string) (*session.SessionMetrics, error) { return m(), nil }})
	rec, sink := &mockRecorder{}, &traceSink{}
	det.SetRecorder(rec)
	det.SetDecisionTracer(sink)
	runDetector(t, det)
	tw.ch <- tracedEvent(sid, tracedObservedAt)
	return det, sink, tw
}

// TestDecisionTrace_AHeldWaitingExitLeavesALine is #2222's defect test: a pass
// whose verdict the #1366 waiting-exit dwell holds back publishes nothing, so
// before the trace it left no record anywhere — PR #2206 had to add temporary
// logs to see `admitted=false dwellPending=true`. The trace must carry that
// pass: its verdict, the dwell's refusal with time left on the clock, and the
// state the session stayed in.
//
// The shape is #2206's: a session at waiting, and an activity event whose
// transcript reads working (an open, non-blocking tool call).
func TestDecisionTrace_AHeldWaitingExitLeavesALine(t *testing.T) {
	const sid = "trace-held"
	_, sink, _ := startTracedDetector(t, sid, session.StateWaiting, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "assistant", HasOpenToolCall: true, LastOpenToolNames: []string{"Bash"}}
	})

	got := awaitTraceLine(t, sink, sid, "a held activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity && l.Dwell != nil && l.Dwell.Held
	})
	if got.Dwell.Admitted || got.Dwell.RemainingMS <= 0 {
		t.Errorf("dwell = %+v, want admitted=false with time remaining", *got.Dwell)
	}
	if got.Verdict == nil || got.Verdict.State != session.StateWorking || got.Verdict.Authoritative {
		t.Errorf("verdict = %+v, want a non-authoritative working verdict", got.Verdict)
	}
	if got.PrevState != session.StateWaiting || got.State != session.StateWaiting || got.Candidate != session.StateWorking {
		t.Errorf("prev=%q candidate=%q state=%q, want waiting → (working held) → waiting",
			got.PrevState, got.Candidate, got.State)
	}
	if got.PassAt == nil || got.VerdictAt == nil || got.Debounce != lifecycle.DebounceImmediate {
		t.Errorf("hops: pass_at=%v verdict_at=%v debounce=%q, want both stamps and an immediate pass",
			got.PassAt, got.VerdictAt, got.Debounce)
	}
	if got.ObservedAt == nil || !got.ObservedAt.Equal(tracedObservedAt) || got.ActivityAt == nil {
		t.Errorf("hops: observed_at=%v activity_at=%v, want the event's own stamp %v and the moment onActivity took it",
			got.ObservedAt, got.ActivityAt, tracedObservedAt)
	}
}

// TestDecisionTrace_ANonSubstantivePassIsASkip: #2222 asks for a pass that
// read only non-substantive lines (issue #329's away_summary recap) to be
// recorded with its reason and no verdict, so a reader never takes it for a
// decision.
func TestDecisionTrace_ANonSubstantivePassIsASkip(t *testing.T) {
	const sid = "trace-skip"
	_, sink, _ := startTracedDetector(t, sid, session.StateWorking, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "assistant", NoSubstantiveActivity: true}
	})

	got := awaitTraceLine(t, sink, sid, "the activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity
	})
	if got.Skip != lifecycle.SkipNoSubstantiveActivity || got.Verdict != nil || got.Dwell != nil || got.Candidate != "" {
		t.Errorf("skip=%q verdict=%+v dwell=%+v candidate=%q, want a %q skip with no decision",
			got.Skip, got.Verdict, got.Dwell, got.Candidate, lifecycle.SkipNoSubstantiveActivity)
	}
}

// TestDecisionTrace_AHookPassIsNamedHook: a hook's synthetic reclassify is a
// pass of its own kind, told apart from a coalesced fswatcher pass that runs on
// the same channel, and it carries no watcher stamp because no file event
// started it.
func TestDecisionTrace_AHookPassIsNamedHook(t *testing.T) {
	const sid = "trace-hook"
	det, sink, _ := startTracedDetector(t, sid, session.StateWorking, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "assistant"}
	})
	awaitTraceLine(t, sink, sid, "the first activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity
	})

	det.HandlePermissionHook(sid, tracedPath(sid), session.HookPreToolUse)
	got := awaitTraceLine(t, sink, sid, "a hook pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassHook
	})
	if got.ObservedAt != nil || got.ActivityAt != nil || got.Debounce != "" || got.Verdict == nil {
		t.Errorf("observed_at=%v activity_at=%v debounce=%q verdict=%+v, want a classified pass with no watcher hops",
			got.ObservedAt, got.ActivityAt, got.Debounce, got.Verdict)
	}
}

// TestDecisionTrace_ACoalescedEventRunsADebouncedPass (#2222 review): an event
// inside the session's debounce window is coalesced, and its pass runs later
// off the Run loop's channel. The line says so: a debounced pass, still
// carrying the watcher's stamp, with no onActivity hop and no debounce value,
// because onActivity did not run it.
func TestDecisionTrace_ACoalescedEventRunsADebouncedPass(t *testing.T) {
	const sid = "trace-coalesced"
	_, sink, tw := startTracedDetector(t, sid, session.StateWorking, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "assistant"}
	})
	awaitTraceLine(t, sink, sid, "the first activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity
	})

	coalescedAt := tracedObservedAt.Add(time.Second)
	tw.ch <- tracedEvent(sid, coalescedAt)
	got := awaitTraceLine(t, sink, sid, "a debounced pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassDebounced
	})
	if got.ObservedAt == nil || !got.ObservedAt.Equal(coalescedAt) || got.ActivityAt != nil || got.Debounce != "" || got.Verdict == nil {
		t.Errorf("observed_at=%v activity_at=%v debounce=%q verdict=%+v, want a classified pass stamped %v with no onActivity hop",
			got.ObservedAt, got.ActivityAt, got.Debounce, got.Verdict, coalescedAt)
	}
}

// TestDecisionTrace_ATerminalEventSkipsTheDebounce (#2222 review): a
// turn-ending event inside the debounce window does not wait for it; its
// activity pass runs at once and its line names the terminal debounce.
func TestDecisionTrace_ATerminalEventSkipsTheDebounce(t *testing.T) {
	const sid = "trace-terminal"
	_, sink, tw := startTracedDetector(t, sid, session.StateWorking, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "assistant"}
	})
	awaitTraceLine(t, sink, sid, "the first activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity
	})

	ev := tracedEvent(sid, tracedObservedAt.Add(time.Second))
	ev.Terminal = true
	tw.ch <- ev
	got := awaitTraceLine(t, sink, sid, "a terminal activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity && l.Debounce == lifecycle.DebounceTerminal
	})
	if got.ActivityAt == nil || got.Verdict == nil {
		t.Errorf("activity_at=%v verdict=%+v, want a classified pass with its onActivity hop", got.ActivityAt, got.Verdict)
	}
}

// TestDecisionTrace_AnEventForADeletedSessionIsASkip (#2222 review): a late
// transcript write for a session torn down moments ago re-creates nothing
// (the deletion cooldown), and its line records the skip and its reason, with
// no decision.
func TestDecisionTrace_AnEventForADeletedSessionIsASkip(t *testing.T) {
	const sid = "trace-deleted"
	det, sink, tw := startTracedDetector(t, sid, session.StateWorking, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "assistant"}
	})
	awaitTraceLine(t, sink, sid, "the first activity pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassActivity
	})

	det.HandleProcessExit(0, sid, "test: process exited")
	tw.ch <- tracedEvent(sid, tracedObservedAt.Add(time.Second))
	got := awaitTraceLine(t, sink, sid, "a session_deleted skip", func(l lifecycle.PassTrace) bool {
		return l.Skip == lifecycle.SkipSessionDeleted
	})
	if got.Verdict != nil || got.Dwell != nil || got.Candidate != "" {
		t.Errorf("verdict=%+v dwell=%+v candidate=%q, want a skip with no decision", got.Verdict, got.Dwell, got.Candidate)
	}
}

// TestDecisionTrace_ASeedReevaluationNamesItsSite (#2222 review): a session
// persisted as working whose transcript now reads turn-done is corrected when
// the daemon starts (seedReevaluateOne). That records no lifecycle event, so
// its bypass line is the only record of the change.
func TestDecisionTrace_ASeedReevaluationNamesItsSite(t *testing.T) {
	const sid = "trace-seed"
	_, sink, _ := startTracedDetector(t, sid, session.StateWorking, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "turn_done"}
	})

	got := awaitTraceLine(t, sink, sid, "a seed-reeval bypass line", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.BypassPrefix+"seed-reeval"
	})
	if got.PrevState != session.StateWorking || got.State != session.StateReady || got.Reason == "" {
		t.Errorf("prev=%q state=%q reason=%q, want working → ready with the classifier's reason",
			got.PrevState, got.State, got.Reason)
	}
}

// TestDecisionTrace_ARotationListsTheOldSegmentsTail (#2222 review): following a
// rolling transcript onto a newer segment reads the old segment's unread tail
// (switchSegment, #2187), and the turn end found there decides a classify
// pass, so a line must list it. The rows reach the switch each way a pass can
// otherwise lose it:
//   - create first: the Create is handled outside any pass
//     (backfillExistingSession), so the next pass is the first to see it;
//   - activity on the new segment: the pass switches itself
//     (followRolledTranscript), and the new segment is unwritten;
//   - activity on a written new segment: the same, but the pass then reads the
//     new segment too, which replaces the metrics' list;
//   - create first, then a second rotation: what the Create read is still
//     unlisted when the next pass switches again, which replaces it.
func TestDecisionTrace_ARotationListsTheOldSegmentsTail(t *testing.T) {
	const step = "{\"in\":7,\"out\":3}\n" // an assistant_message
	for _, tc := range []struct {
		name string
		// rotate moves the session off segment 1, whose unread tail is the turn
		// end, and runs at least one pass.
		rotate func(f *segmentFixture)
		// alsoListed is another event type the line listing the turn end must
		// list; empty when the pass reads nothing else and the verdict is ready.
		alsoListed string
	}{
		{"create first", func(f *segmentFixture) {
			next := f.write(2, "")
			f.send(agent.EventNewSession, next)
			f.barrier()
			f.send(agent.EventActivity, next)
		}, ""},
		{"activity on the new segment", func(f *segmentFixture) {
			f.send(agent.EventActivity, f.write(2, ""))
		}, ""},
		{"activity on a written new segment", func(f *segmentFixture) {
			f.send(agent.EventActivity, f.write(2, step))
		}, "assistant_message"},
		{"create first, then a second rotation", func(f *segmentFixture) {
			f.send(agent.EventNewSession, f.write(2, ""))
			f.barrier()
			f.append(2, step)
			f.send(agent.EventActivity, f.write(3, ""))
		}, "assistant_message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &traceSink{}
			f := newSegmentFixture(t, "trace-rot-"+strings.ReplaceAll(tc.name, " ", "-"))
			f.tracer = sink
			// The event types a switch outside any pass read cross a
			// Save/Load before the next pass, and production's Load decodes
			// JSON, where they are not kept.
			f.repo.viaJSON = true
			f.write(1, "{\"in\":100,\"out\":10}\n")
			f.seed(session.StateWorking, 1)
			f.start(realSegmentMetrics(t), optedIn())

			f.send(agent.EventActivity, f.segment(1))
			f.awaitStored("segment 1's first step is read", func(s *session.SessionState) bool { return cumInput(s) == 100 })

			f.append(1, "{\"done\":true}\n") // its own event is never delivered
			tc.rotate(f)

			got := awaitTraceLine(t, sink, f.id, "a line listing the turn end", func(l lifecycle.PassTrace) bool {
				return slices.Contains(l.EventTypes, "turn_done")
			})
			switch {
			case tc.alsoListed != "":
				if !slices.Contains(got.EventTypes, tc.alsoListed) || got.EventCount < 2 {
					t.Errorf("event_types=%v event_count=%d, want the turn end and the new segment's %s on one line",
						got.EventTypes, got.EventCount, tc.alsoListed)
				}
			case got.Verdict == nil || got.Verdict.State != session.StateReady:
				t.Errorf("verdict=%+v, want the ready verdict the turn end decided", got.Verdict)
			}
		})
	}
}

// TestDecisionTrace_ARecycledSessionIDListsNoneOfItsPredecessorsReads (#2222
// delta review): a segment switch outside any pass leaves what it read for
// the session's next pass line. A session torn down before that pass leaves
// it behind, and a later session with the same ID must not list it.
func TestDecisionTrace_ARecycledSessionIDListsNoneOfItsPredecessorsReads(t *testing.T) {
	const step = "{\"in\":7,\"out\":3}\n" // an assistant_message
	sink := &traceSink{}
	f := newSegmentFixture(t, "trace-recycled")
	f.tracer = sink
	f.noDeletedCooldown = true // the ID may come back at once
	f.repo.viaJSON = true
	f.write(1, "{\"in\":100,\"out\":10}\n")
	f.seed(session.StateWorking, 1)
	f.start(realSegmentMetrics(t), optedIn())

	f.send(agent.EventActivity, f.segment(1))
	f.awaitStored("segment 1's first step is read", func(s *session.SessionState) bool { return cumInput(s) == 100 })

	// The Create is handled outside any pass: the switch reads segment 1's
	// turn end and keeps it for the next pass line.
	f.append(1, "{\"done\":true}\n")
	f.send(agent.EventNewSession, f.write(2, ""))
	f.barrier()
	for _, l := range sink.snapshot() {
		if l.SessionID == f.id && slices.Contains(l.EventTypes, "turn_done") {
			t.Fatalf("precondition: the turn end must still be unlisted when the session goes, but its %s line lists it", l.Pass)
		}
	}

	f.det.HandleProcessExit(0, f.id, "test: process exited")
	exited := len(sink.snapshot())

	// The same ID comes back on segment 2, whose only event is a step, and
	// runs a classified pass.
	f.append(2, step)
	f.send(agent.EventNewSession, f.segment(2))
	f.awaitStored("the ID comes back", func(*session.SessionState) bool { return true })
	f.append(2, step)
	f.send(agent.EventActivity, f.segment(2))

	var got lifecycle.PassTrace
	start := time.Now()
	if !pollUntil(traceDeadline, func() bool {
		for _, l := range sink.snapshot()[exited:] {
			if l.SessionID == f.id && l.Verdict != nil {
				got = l
				return true
			}
		}
		return false
	}) {
		t.Fatalf("after %v the recycled session ran no classified pass:%s", time.Since(start).Round(time.Millisecond), describeTrace(sink.snapshot()[exited:], f.id))
	}
	if slices.Contains(got.EventTypes, "turn_done") {
		t.Errorf("the recycled session's first pass lists %v, the torn-down session's turn end among them", got.EventTypes)
	}
}

// TestDecisionTrace_AForceReadyBounceNamesItsSite is #2222's second defect
// test: a transition authored outside the classify pass must leave a line that
// names where it came from. The force-bounce (forceReadyToWorkingIfActive) is
// the commonest such site — a ready session with fresh activity is moved to
// working before the classifier ever runs.
func TestDecisionTrace_AForceReadyBounceNamesItsSite(t *testing.T) {
	const sid = "trace-force"
	_, sink, _ := startTracedDetector(t, sid, session.StateReady, func() *session.SessionMetrics {
		return &session.SessionMetrics{LastEventType: "turn_done"}
	})

	got := awaitTraceLine(t, sink, sid, "the force-ready bypass", func(l lifecycle.PassTrace) bool {
		return strings.HasPrefix(l.Pass, lifecycle.BypassPrefix)
	})
	if got.Pass != lifecycle.BypassPrefix+"force-ready" {
		t.Errorf("pass = %q, want %q", got.Pass, lifecycle.BypassPrefix+"force-ready")
	}
	if got.PrevState != session.StateReady || got.State != session.StateWorking || got.Reason != services.ForceReadyToWorkingReason {
		t.Errorf("prev=%q state=%q reason=%q, want ready → working for %q",
			got.PrevState, got.State, got.Reason, services.ForceReadyToWorkingReason)
	}

	// The same pass then classifies, and its line's prev_state is the state the
	// dwell judged the verdict against: working, as the bypass left it, not
	// the ready the pass found. Found by #2222's live check, where the line
	// read "ready … admitted → ready", a transition that cannot happen.
	pass := awaitTraceLine(t, sink, sid, "the classified pass after the bounce", func(l lifecycle.PassTrace) bool {
		return l.Verdict != nil
	})
	if pass.PrevState != session.StateWorking || pass.Seq < got.Seq {
		t.Errorf("classified line prev_state=%q seq=%d, want working (what the dwell judged against) at seq ≥ %d",
			pass.PrevState, pass.Seq, got.Seq)
	}
}

// lockSessions are the sessions refreshOnce seeds. Two, so that one session's
// pass line is written before the other's transition is recorded: a trace
// that advanced the recorder's counter would then renumber that transition.
var lockSessions = []string{"trace-lock-a", "trace-lock-b"}

// refreshOnce runs one synchronous refresh tick over a detector seeded with
// lockSessions, each working with a transcript that now reads turn-done, and
// returns what was recorded, in record order, with timestamps zeroed. tracer
// may be nil. Nothing runs in the background: Run is never started, and each
// session carries a PID so the pass spawns no discovery goroutine that could
// record out of order.
func refreshOnce(t *testing.T, tracer *traceSink) []lifecycle.Event {
	t.Helper()
	repo := newMockRepo()
	for _, sid := range lockSessions {
		repo.states[sid] = &session.SessionState{
			SessionID:      sid,
			Adapter:        "claude-code",
			State:          session.StateWorking,
			PID:            os.Getpid(),
			TranscriptPath: tracedPath(sid),
			FirstSeen:      time.Now().Add(-time.Minute).Unix(),
			UpdatedAt:      time.Now().Add(-time.Minute).Unix(),
		}
	}
	det := newDetectorWithMetrics(newMockAgentWatcher(), newMockProcessWatcher(), repo,
		&funcMetrics{fn: func(_, _ string) (*session.SessionMetrics, error) {
			return &session.SessionMetrics{LastEventType: "turn_done"}, nil
		}})
	rec := &mockRecorder{}
	det.SetRecorder(rec)
	if tracer != nil {
		det.SetDecisionTracer(tracer)
	}
	det.RunStaleSessionRefreshForTest()
	events := rec.snapshot()
	for i := range events {
		events[i].Timestamp = time.Time{}
	}
	return events
}

// seqsAndBySession splits a recording into its seq numbers, in record order,
// and each session's events with the seq zeroed. The repo lists sessions in
// map order, so which session goes first differs from run to run; the
// numbering and each session's own events do not.
func seqsAndBySession(events []lifecycle.Event) ([]int64, map[string][]lifecycle.Event) {
	var seqs []int64
	by := map[string][]lifecycle.Event{}
	for _, ev := range events {
		seqs = append(seqs, ev.Seq)
		ev.Seq = 0
		by[ev.SessionID] = append(by[ev.SessionID], ev)
	}
	return seqs, by
}

// TestDecisionTrace_LeavesTheRecordingUnchanged is a LOCK, green by
// construction: the trace reads the recorder's sequence counter and never
// advances it, so a --record run's events.jsonl is the same with and without
// it. That includes its numbering, which runs 1..N with no gap: a trace that
// took a seq of its own would leave a gap after every line, while every Kind
// and reason still matched. tools/lib/decision-trace-mutations_test.sh row 2
// makes the trace advance the counter and requires this test's "tracing
// changed the recording" failure.
//
// It also pins the join the shared counter exists for: each pass line carries
// the seq of the transition that pass published.
func TestDecisionTrace_LeavesTheRecordingUnchanged(t *testing.T) {
	untracedSeqs, untraced := seqsAndBySession(refreshOnce(t, nil))
	sink := &traceSink{}
	recorded := refreshOnce(t, sink)
	tracedSeqs, traced := seqsAndBySession(recorded)

	// The untraced run numbers 1..N by construction, so equal numbering is
	// numbering with no gap.
	if !slices.Equal(tracedSeqs, untracedSeqs) {
		t.Fatalf("tracing changed the recording's numbering: %v with the tracer, %v without; want 1..%d with no gap",
			tracedSeqs, untracedSeqs, len(untracedSeqs))
	}
	if !reflect.DeepEqual(untraced, traced) {
		t.Fatalf("tracing changed the recording:\n without: %+v\n with:    %+v", untraced, traced)
	}

	lines := sink.snapshot()
	if len(lines) != len(lockSessions) {
		t.Fatalf("each pass must leave exactly one line, got %d:%s%s", len(lines),
			describeTrace(lines, lockSessions[0]), describeTrace(lines, lockSessions[1]))
	}
	for _, line := range lines {
		var transition *lifecycle.Event
		for i := range recorded {
			if recorded[i].SessionID == line.SessionID && recorded[i].Kind == lifecycle.KindStateTransition {
				transition = &recorded[i]
			}
		}
		if transition == nil || transition.NewState != session.StateReady {
			t.Fatalf("precondition: the refresh pass must publish working → ready for %s, recorded %+v", line.SessionID, recorded)
		}
		if line.Pass != lifecycle.PassRefreshTick || line.Seq != transition.Seq || line.Dwell == nil || !line.Dwell.Admitted || line.State != session.StateReady {
			t.Errorf("%s line = pass %q seq %d dwell %+v state %q, want a refresh-tick pass at seq %d that admitted ready",
				line.SessionID, line.Pass, line.Seq, line.Dwell, line.State, transition.Seq)
		}
	}
}
