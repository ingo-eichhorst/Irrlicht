package services_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents/vibe"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// Issue #2334: a turn-end hook moves a session out of working while the 2 s
// debounce window of the turn it ended is still open. That window used to hold
// back whatever came next: the turn's own last records and the start of the
// next turn.
//
// The records are Vibe 3.2.9's own, from two committed recordings whose first
// turn has the same 27 records: one tool call and a one-word answer. In 2-10 a
// message queued during the turn starts the next one 51 ms after the hook. In
// 2-11 the only record after the turn sets the session's title.
const (
	queuedMessageRecording = "../../../replaydata/agents/mistral-vibe-v3/scenarios/2-10_mid-turn-message-queued/recordings/2026-12-25-00-43-12_irrlichd-0.6.11+8bcb342/transcript.jsonl"
	titleRecording         = "../../../replaydata/agents/mistral-vibe-v3/scenarios/2-11_auto-classified-permission/recordings/2026-12-25-00-40-06_irrlichd-0.6.11+8bcb342/transcript.jsonl"
)

const (
	queuedSeg1  vibeSegment = "0000000000000001" // records 1..27, the first turn
	queuedSeg28 vibeSegment = "0000000000000028" // records 28.., the queued turn or the title record

	// turnEndDeadline is how long after a record its state may take to show.
	// The issue asks for 0.5 s, which the live runs in the PR measure. Here it
	// only has to tell a pass that ran on its own from one that waited for the
	// 2 s window, on a host that may be busy.
	turnEndDeadline = 1500 * time.Millisecond
)

// queuedFixture is a Vibe session in the middle of the recording's first turn:
// records 1..17 are on disk, the session is working, and no window is open.
type queuedFixture struct {
	*vibeFixture
	trace   *traceSink
	records []string // records[i] has sequence number i+1
}

func newQueuedFixture(t *testing.T) *queuedFixture {
	t.Helper()
	q := newRecordedTurn(t, queuedMessageRecording, 36)
	q.start()
	return q
}

// newRecordedTurn lays out a recording of at least want records as queuedFixture
// describes, without starting the detector.
func newRecordedTurn(t *testing.T, recording string, want int) *queuedFixture {
	t.Helper()
	raw, err := os.ReadFile(recording)
	if err != nil {
		t.Fatal(err)
	}
	records := strings.SplitAfter(string(raw), "\n")
	q := &queuedFixture{vibeFixture: newVibeFixture(t), trace: &traceSink{}, records: records[:len(records)-1]}
	if len(q.records) < want {
		t.Fatalf("the recording holds %d records, want at least %d", len(q.records), want)
	}
	q.tracer = q.trace
	// The daemon's own store: UserTurns and PendingWaitingCue do not survive it.
	q.repo.viaJSON = true
	q.write(queuedSeg1, q.records[:17]...)
	q.seed(session.StateWorking, queuedSeg1, nil)
	return q
}

// add appends records first..last to segment seg, each with the activity event
// its write produces.
func (q *queuedFixture) add(seg vibeSegment, first, last int) {
	q.t.Helper()
	for _, r := range q.records[first-1 : last] {
		appendTranscriptLine(q.t, q.segment(seg), r)
		q.send(agent.EventActivity, seg)
	}
}

// reachTheHook writes the turn's last records before the hook. They open the
// window while the session is working, as in the recording.
func (q *queuedFixture) reachTheHook() {
	q.t.Helper()
	q.add(queuedSeg1, 18, 22)
	q.barrier()
	if got := q.load().State; got != session.StateWorking {
		q.t.Fatalf("before the hook: state = %q, want working", got)
	}
}

// addTail writes what Vibe adds to the finished turn after its hook returns:
// the hook's own record, which still says the turn is running, then the answer
// and the idle status, then the empty next segment. The barriers make the
// detector handle the first record's event before the rest is on disk.
func (q *queuedFixture) addTail() {
	q.t.Helper()
	q.add(queuedSeg1, 23, 23)
	q.barrier()
	q.add(queuedSeg1, 24, 27)
	q.barrier()
	q.rotate(queuedSeg28, "")
}

// endOnQuestion makes the first turn's answer a question.
func (q *queuedFixture) endOnQuestion() string {
	q.t.Helper()
	const answer, question = `"text":"done","type":"text"`, "Which file should I change?"
	last := &q.records[26-1]
	if n := strings.Count(*last, answer); n != 1 {
		q.t.Fatalf("record 26 holds the answer %d times, want once", n)
	}
	*last = strings.Replace(*last, answer, `"text":"`+question+`","type":"text"`, 1)
	return question
}

// awaitWithin fails unless the session reaches want within turnEndDeadline of
// since.
func (q *queuedFixture) awaitWithin(since time.Time, want, after string) {
	q.t.Helper()
	left := time.Until(since.Add(turnEndDeadline))
	if !pollUntil(left, func() bool { return q.load().State == want }) {
		q.t.Fatalf("%v after %s: %s, want %s; transitions %v",
			time.Since(since).Round(time.Millisecond), after, describeVibe(q.load()), want, q.states())
	}
}

// awaitWindowPass waits for the pass the window's end brings. Each test here
// opens one window, before the hook, so there is one such pass.
func (q *queuedFixture) awaitWindowPass() {
	q.t.Helper()
	awaitTraceLine(q.t, q.trace, vibeFixtureID, "the window's own pass", func(l lifecycle.PassTrace) bool {
		return l.Pass == lifecycle.PassDebounced
	})
}

func (q *queuedFixture) requireStates(want ...string) {
	q.t.Helper()
	if got := q.states(); !reflect.DeepEqual(got, want) {
		q.t.Errorf("state transitions = %v, want %v", got, want)
	}
}

// Red-first (#2334): the queued turn shows working while its first records are
// being written, not 2 s after its last one. The writes keep the recording's
// distance from the hook: the finished turn's tail at +16 ms, the queued turn's
// first burst at +51 ms and its second at +988 ms. Seen red on 02329b6df.
func TestHookTurnEnd_QueuedTurnShowsWorking(t *testing.T) {
	q := newQueuedFixture(t)
	q.reachTheHook()

	q.det.HandleStopHook(vibeFixtureID, q.segment(queuedSeg1), "", false)
	q.awaitState(session.StateReady)
	hook := time.Now()

	time.Sleep(time.Until(hook.Add(16 * time.Millisecond)))
	q.add(queuedSeg1, 23, 27)
	q.write(queuedSeg28)
	q.send(agent.EventNewSession, queuedSeg28)
	time.Sleep(time.Until(hook.Add(51 * time.Millisecond)))
	began := time.Now()
	q.add(queuedSeg28, 28, 32)
	time.Sleep(time.Until(hook.Add(988 * time.Millisecond)))
	q.add(queuedSeg28, 33, 36)

	q.awaitWithin(began, session.StateWorking, "the queued turn's first record")
	q.requireStates(session.StateReady, session.StateWorking)
}

// Red-first (#2334): a hook that carries no answer text ends the turn, and the
// question arrives with the records after it. The session shows waiting soon
// after those records, not 2 s later. The short ready in between stays: at the
// hook nothing the detector was given says the turn ended on a question. Seen
// red on 02329b6df.
func TestHookTurnEnd_QuestionInTheTailShowsWaiting(t *testing.T) {
	q := newQueuedFixture(t)
	q.endOnQuestion()
	q.reachTheHook()

	q.det.HandleStopHook(vibeFixtureID, q.segment(queuedSeg1), "", false)
	q.awaitState(session.StateReady)
	wrote := time.Now()
	q.addTail()

	q.awaitWithin(wrote, session.StateWaiting, "the question's record")
	q.requireStates(session.StateReady, session.StateWaiting)
}

// Red-first (#2334): Vibe 3's hook body carries the answer, so a turn that
// ends on a question goes from working to waiting at the hook, with no ready in
// between, through Vibe's own receiver. The finished turn's last records keep
// it waiting; TestVibeTitleRecord_QuestionStaysWaiting has the title record
// that can follow. Seen red on 02329b6df: working → ready → waiting.
func TestHookTurnEnd_VibeQuestionGoesStraightToWaiting(t *testing.T) {
	q := newQueuedFixture(t)
	question := q.endOnQuestion()
	q.reachTheHook()

	t.Setenv("VIBE_HOME", q.vibeHome)
	body, err := json.Marshal(map[string]string{
		"hook_event_name": "post_agent",
		"session_id":      vibeFixtureID,
		"transcript_path": filepath.Dir(q.journal),
		"response_text":   question,
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	vibe.NewHookHandler(q.det, nil, &mockLogger{}).ServeHTTP(rec,
		httptest.NewRequest(http.MethodPost, vibe.HookEndpointPath, strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("hook receiver answered %d: %s", rec.Code, rec.Body)
	}
	q.awaitStored("the turn end", func(s *session.SessionState) bool { return s.State != session.StateWorking })

	q.addTail()
	q.awaitWindowPass()
	q.requireStates(session.StateWaiting)
}

// Red-first (#2334): an agent that starts the next turn right after the hook
// and writes without a pause shows working too. The writes after the first do
// not move the end of the window. Seen red on 02329b6df.
func TestHookTurnEnd_SteadyWritesDoNotPostponeTheNextTurn(t *testing.T) {
	f := newHookTailFixture(t, session.SessionMetrics{LastEventType: "user_message", UserTurns: 1})
	f.activity("the write that opens the window", false, false)
	f.set(session.SessionMetrics{LastEventType: "turn_done", UserTurns: 1})
	f.stopHook()

	f.set(session.SessionMetrics{LastEventType: "user_message", UserTurns: 2})
	start := time.Now()
	for f.state() != session.StateWorking && time.Since(start) < turnEndDeadline {
		f.tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: hookTailSID, TranscriptPath: hookTailPath}
		time.Sleep(50 * time.Millisecond)
	}
	f.requireState(session.StateWorking, "after steady writes")
}

// Lock, not a defect test (#2120): it passes before #2334 too. The records Vibe
// adds after its hook start no working state, although the first of them still
// says the turn is running and the detector handles that one's event before the
// others are written.
func TestHookTurnEnd_FinishedTurnsTailStaysReady(t *testing.T) {
	q := newQueuedFixture(t)
	q.reachTheHook()

	q.det.HandleStopHook(vibeFixtureID, q.segment(queuedSeg1), "", false)
	q.awaitState(session.StateReady)
	q.addTail()
	q.awaitWindowPass()
	q.requireStates(session.StateReady)
}

// Lock, not a defect test (#2233): it passes before #2334 too. A session that
// is working after a hook keeps the rule for working sessions, so each write
// extends the window and an unfinished reply that reads as a finished turn is
// not published until the agent pauses. That holds when the turn-end hook
// itself left the session working, and when a later hook put it back to working
// before the next record.
func TestHookTurnEnd_WorkingSessionKeepsExtendingTheWindow(t *testing.T) {
	busy := session.SessionMetrics{LastEventType: "user_message", UserTurns: 1}
	done := session.SessionMetrics{LastEventType: "turn_done", UserTurns: 1}
	doneInBackground := done
	doneInBackground.BackgroundProcessCount = 1
	doneInBackground.BackgroundProcessClockBound = true // alive without a probe

	for _, tc := range []struct {
		name string
		hook func(f *hookTailFixture)
	}{
		{"the turn-end hook left it working", func(f *hookTailFixture) {
			f.set(doneInBackground)
			f.pass("the Stop hook's pass", func() { f.det.HandleStopHook(hookTailSID, hookTailPath, "Done.", false) })
		}},
		{"a later hook put it back to working", func(f *hookTailFixture) {
			f.set(done)
			f.stopHook()
			f.set(busy)
			f.pass("the next turn's hook", func() {
				f.det.HandlePermissionHook(hookTailSID, hookTailPath, session.HookPostToolUse)
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			untilTheWritesKeepUp(t, func() bool {
				f := newHookTailFixture(t, busy)
				opened := time.Now()
				f.activity("the write that opens the window", false, false)
				tc.hook(f)
				f.requireState(session.StateWorking, "after the hook")

				f.set(done)
				keptUp := f.writeSteadily(opened, func() string {
					if got := f.state(); got != session.StateWorking {
						return fmt.Sprintf("during steady writes: state = %q, want %q", got, session.StateWorking)
					}
					return ""
				})
				if !keptUp {
					return false
				}
				// The pause closes the window. Without this the writes above
				// would also pass on a detector that never reads the transcript
				// again.
				f.await("ready after the writes stopped", func() bool { return f.state() == session.StateReady })
				return true
			})
		})
	}
}

// Lock, not a defect test (#2334): it passes on 02329b6df too. Only a turn-end
// hook shortens the window. After a hook that says the turn is waiting for an
// approval, no pass runs while the agent keeps writing, as before.
func TestHookTurnEnd_OtherHooksLeaveTheWindowAlone(t *testing.T) {
	untilTheWritesKeepUp(t, func() bool {
		f := newHookTailFixture(t, session.SessionMetrics{LastEventType: "user_message", UserTurns: 1})
		opened := time.Now()
		f.activity("the write that opens the window", false, false)
		f.pass("the approval hook's pass", func() {
			f.det.HandlePermissionHook(hookTailSID, hookTailPath, session.HookPermissionRequest)
		})
		f.requireState(session.StateWaiting, "after the approval hook")

		passes := f.repo.savesCount()
		keptUp := f.writeSteadily(opened, func() string {
			if got := f.repo.savesCount(); got != passes {
				return fmt.Sprintf("a pass ran during steady writes (%d saves, want %d)", got, passes)
			}
			return ""
		})
		if !keptUp {
			return false
		}
		f.await("the pass after the writes stopped", func() bool { return f.repo.savesCount() > passes })
		return true
	})
}

// maxWriteGap is how far apart two writes may be for writeSteadily to judge
// anything: the 2 s window has then not closed on its own.
const maxWriteGap = 1500 * time.Millisecond

// writeSteadily sends a write every 100 ms for 1.2 s, well past
// turnEndSettleWindow and short of the 2 s window, and fails the test on the
// first complaint. It reports false, and judges nothing, once a reading was
// taken more than maxWriteGap after the write before: the host was too loaded,
// and the window may have closed on its own. opened is when the window opened.
func (f *hookTailFixture) writeSteadily(opened time.Time, complaint func() string) bool {
	f.t.Helper()
	last := opened
	for start := time.Now(); time.Since(start) < 1200*time.Millisecond; time.Sleep(100 * time.Millisecond) {
		sent := time.Now()
		f.tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: hookTailSID, TranscriptPath: hookTailPath}
		wrong := complaint()
		if time.Since(last) > maxWriteGap {
			return false
		}
		if wrong != "" {
			f.t.Fatal(wrong)
		}
		last = sent
	}
	return true
}

// untilTheWritesKeepUp runs scenario, each time on a session of its own, until
// one run was fast enough to judge (writeSteadily). A host that never manages
// one fails the test: a skip shows only under -v, so the lock would be off
// without anyone knowing.
func untilTheWritesKeepUp(t *testing.T, scenario func() bool) {
	t.Helper()
	start := time.Now()
	for runs := 1; !scenario(); runs++ {
		if elapsed := time.Since(start); elapsed > 30*time.Second {
			t.Fatalf("host too loaded: in each of %d runs over %v some write came more than %v after the one before", runs, elapsed, maxWriteGap)
		}
	}
}
