package services_test

import (
	"testing"

	"irrlicht/core/domain/session"
)

// Issue #2334: a few seconds after a session's first turn Vibe 3 can write one
// more record, which only sets the session's title. It is the first record of
// the next journal segment, where the detector's reader knows nothing of the
// turn that just ended. These tests write the 2-11 recording's own one.

// endTurnByHook runs the recording's first turn to its end: the hook, with the
// answer as Vibe's receiver hands it on, then the turn's last records and the
// empty next segment. It returns once the turn-end window has closed.
func (q *queuedFixture) endTurnByHook(answer string, waiting bool) {
	q.t.Helper()
	q.reachTheHook()
	q.det.HandleStopHook(vibeFixtureID, q.segment(queuedSeg1), answer, waiting)
	q.addTail()
	q.awaitWindowPass()
}

// addTitleRecord writes the title record and returns the session as the pass
// that read it stored it.
func (q *queuedFixture) addTitleRecord() *session.SessionState {
	q.t.Helper()
	q.add(queuedSeg28, 28, 28)
	return q.awaitStored("a pass over the title record", func(s *session.SessionState) bool {
		return s.TranscriptPath == q.segment(queuedSeg28) && s.LastTranscriptSize == q.size(queuedSeg28)
	})
}

// usage is what a title record repeats about the session's use so far. The
// merge keeps an old value where the record brings none, so comparing it before
// and after finds a wrong or a doubled value, not a missing one; the parser's
// tests cover that (TestTitleRecord_InEveryRecording).
type usage struct {
	total, context int64
	model          string
}

func usageOf(s *session.SessionState) usage {
	return usage{vibeSessionTotal(s), s.Metrics.TotalTokens, s.Metrics.ModelName}
}

// Red-first (#2334): the title record leaves a question open, and the session
// keeps showing it. Seen red on origin/main (83e996743): waiting → ready at the
// title record, and no question text.
func TestVibeTitleRecord_QuestionStaysWaiting(t *testing.T) {
	q := newRecordedTurn(t, titleRecording, 28)
	question := q.endOnQuestion()
	q.start()
	q.endTurnByHook(question, true)
	before := q.load()

	after := q.addTitleRecord()
	q.requireStates(session.StateWaiting)
	if after.State != session.StateWaiting || after.Metrics.LastAssistantText != question {
		t.Errorf("after the title record: %s, text %q; want waiting and %q",
			describeVibe(after), after.Metrics.LastAssistantText, question)
	}
	if got, want := usageOf(after), usageOf(before); got != want || want.total == 0 || want.model == "" {
		t.Errorf("usage after the title record = %+v, want the turn end's %+v", got, want)
	}
}

// Red-first (#2334): the title record starts no working state after a plain
// answer. Seen red on origin/main (83e996743): ready → working → ready.
func TestVibeTitleRecord_PlainAnswerStaysReady(t *testing.T) {
	q := newRecordedTurn(t, titleRecording, 28)
	q.start()
	q.endTurnByHook("done", false)

	q.addTitleRecord()
	q.requireStates(session.StateReady)
}

// Red-first (#2334): a daemon that starts while the question is open, on the
// segment that holds only the title record, keeps it too. The question's own
// segment is not read again. Seen red on origin/main (83e996743): ready, and no
// question text.
func TestVibeTitleRecord_QuestionSurvivesADaemonRestart(t *testing.T) {
	const question = "Which file should I change?"
	q := newRecordedTurn(t, titleRecording, 28)
	q.write(queuedSeg28, q.records[27])
	q.seed(session.StateWaiting, queuedSeg28, &session.SessionMetrics{LastEventType: "turn_done", LastAssistantText: question})
	q.start()

	s := q.load()
	if vibeSessionTotal(s) == 0 {
		t.Fatal("the startup re-evaluation has not read the title record, so this shows nothing")
	}
	if s.State != session.StateWaiting || s.Metrics.LastAssistantText != question {
		t.Errorf("after the restart: %s, text %q; want waiting and %q", describeVibe(s), s.Metrics.LastAssistantText, question)
	}
}

// Without hooks the turn's last records wait out the 2 s window, and the title
// record can arrive before it closes. The pass that closes it then reads the
// title record and nothing else, and still has to end the turn.
func TestVibeTitleRecord_InTheTurnEndsOwnWindow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		question bool
		want     string
	}{
		// Passes on origin/main, and failed on a first version of the fix that
		// skipped the record in every state: the session stayed working.
		{"lock: a plain answer", false, session.StateReady},
		// Seen red on origin/main (83e996743): ready.
		{"red-first: a question", true, session.StateWaiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newRecordedTurn(t, titleRecording, 28)
			if tc.question {
				q.endOnQuestion()
			}
			q.start()
			q.reachTheHook()
			q.addTail()
			q.add(queuedSeg28, 28, 28)
			q.awaitWindowPass()
			q.requireStates(tc.want)
		})
	}
}

// Without a hook, a turn can end in a segment that no pass was ever on: the
// journal rolls in the middle of the turn and again at its end, both inside one
// debounce window. The detector then goes from the first segment to the one with
// the title record. On origin/main (83e996743) that record stood in for the turn
// end, and lost the question; with the record skipped and nothing else, the
// session stayed working.
func TestVibeTitleRecord_TurnEndedInASegmentBetween(t *testing.T) {
	const between = "0000000000000021"
	for name, want := range map[string]string{"a plain answer": session.StateReady, "a question": session.StateWaiting} {
		t.Run(name, func(t *testing.T) {
			q := newRecordedTurn(t, titleRecording, 28)
			if want == session.StateWaiting {
				q.endOnQuestion()
			}
			q.start()
			q.add(queuedSeg1, 1, 20)
			q.barrier()
			q.write(between)
			q.add(between, 21, 27)
			q.write(queuedSeg28)
			q.barrier()
			q.add(queuedSeg28, 28, 28)
			q.awaitWindowPass()
			q.requireStates(want)
		})
	}
}
