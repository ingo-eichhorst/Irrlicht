package services_test

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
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

// awaitTraceLine polls the sink until a line for sid satisfies match, and
// fails with the elapsed time and the session's lines otherwise.
func awaitTraceLine(t *testing.T, sink *traceSink, sid, want string, match func(lifecycle.PassTrace) bool) lifecycle.PassTrace {
	t.Helper()
	start := time.Now()
	var found lifecycle.PassTrace
	if !pollUntil(3*time.Second, func() bool {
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

// startTracedDetector runs a detector whose metrics provider returns m for
// every pass, over a repo seeded with one session in state, with both the
// recorder and the decision tracer wired as setupRecording wires them.
func startTracedDetector(t *testing.T, sid, state string, m func() *session.SessionMetrics) (*mockAgentWatcher, *traceSink, *mockRecorder) {
	t.Helper()
	path := "/home/.claude/projects/-Users-test/" + sid + ".jsonl"
	repo := newMockRepo()
	repo.states[sid] = &session.SessionState{
		SessionID:      sid,
		Adapter:        "claude-code",
		State:          state,
		TranscriptPath: path,
		FirstSeen:      time.Now().Unix(),
		UpdatedAt:      time.Now().Unix(),
	}
	deps := defaultSessionDetectorDeps(newMockProcessWatcher(), repo, nil)
	deps.Metrics = &funcMetrics{fn: func(_, _ string) (*session.SessionMetrics, error) { return m(), nil }}
	tw := newMockAgentWatcher()
	det := services.NewSessionDetector([]inbound.Watcher{tw}, deps)
	rec, sink := &mockRecorder{}, &traceSink{}
	det.SetRecorder(rec)
	det.SetDecisionTracer(sink)
	runDetector(t, det)
	tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: sid, ProjectDir: "-Users-test", TranscriptPath: path}
	return tw, sink, rec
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
	if got.PassAt == nil || got.VerdictAt == nil || got.Debounce != "immediate" {
		t.Errorf("hops: pass_at=%v verdict_at=%v debounce=%q, want both stamps and an immediate pass",
			got.PassAt, got.VerdictAt, got.Debounce)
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

// refreshOnce runs one synchronous refresh-tick pass over a detector seeded
// with one working session whose transcript now reads turn-done, and returns
// what was recorded. tracer may be nil. Nothing runs in the background: Run is
// never started, and the session carries a PID so the pass spawns no
// discovery goroutine that could record out of order.
func refreshOnce(t *testing.T, tracer *traceSink) []lifecycle.Event {
	t.Helper()
	const sid = "trace-lock"
	repo := newMockRepo()
	repo.states[sid] = &session.SessionState{
		SessionID:      sid,
		Adapter:        "claude-code",
		State:          session.StateWorking,
		PID:            os.Getpid(),
		TranscriptPath: "/home/.claude/projects/-Users-test/" + sid + ".jsonl",
		FirstSeen:      time.Now().Add(-time.Minute).Unix(),
		UpdatedAt:      time.Now().Add(-time.Minute).Unix(),
	}
	deps := defaultSessionDetectorDeps(newMockProcessWatcher(), repo, nil)
	deps.Metrics = &funcMetrics{fn: func(_, _ string) (*session.SessionMetrics, error) {
		return &session.SessionMetrics{LastEventType: "turn_done"}, nil
	}}
	det := services.NewSessionDetector([]inbound.Watcher{newMockAgentWatcher()}, deps)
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

// TestDecisionTrace_LeavesTheRecordingUnchanged is a LOCK, green by
// construction: the trace reads the recorder's sequence counter and never
// advances it, so a --record run's events.jsonl is the same with and without
// it — seq numbering included, which a trace that took its own seq numbers
// would break while every Kind and reason still matched. It also pins the
// join the shared counter exists for: the pass line carries the seq of the
// transition that pass published.
func TestDecisionTrace_LeavesTheRecordingUnchanged(t *testing.T) {
	untraced := refreshOnce(t, nil)
	sink := &traceSink{}
	traced := refreshOnce(t, sink)

	if !reflect.DeepEqual(untraced, traced) {
		t.Fatalf("tracing changed the recording:\n without: %+v\n with:    %+v", untraced, traced)
	}
	var transition *lifecycle.Event
	for i := range traced {
		if traced[i].Kind == lifecycle.KindStateTransition {
			transition = &traced[i]
		}
	}
	if transition == nil || transition.NewState != session.StateReady {
		t.Fatalf("precondition: the refresh pass must publish working → ready, recorded %+v", traced)
	}
	lines := sink.snapshot()
	if len(lines) != 1 {
		t.Fatalf("one pass must leave exactly one line, got %d:%s", len(lines), describeTrace(lines, "trace-lock"))
	}
	got := lines[0]
	if got.Pass != lifecycle.PassRefreshTick || got.Seq != transition.Seq || got.Dwell == nil || !got.Dwell.Admitted || got.State != session.StateReady {
		t.Errorf("line = pass %q seq %d dwell %+v state %q, want a refresh-tick pass at seq %d that admitted ready",
			got.Pass, got.Seq, got.Dwell, got.State, transition.Seq)
	}
}
