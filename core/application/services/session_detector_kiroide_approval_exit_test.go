package services_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/kiroide"
	"irrlicht/core/adapters/inbound/agents/kirov3"
	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
)

// approvalExitDeadline bounds the wait for the session to leave waiting after
// the interaction_resolved row is read. It sits below the #1366 waiting-exit
// dwell (session.waitingExitDwell, 6 s), so a transition the dwell held back
// cannot satisfy it, and far above the milliseconds the leading-edge pass
// takes, so a loaded runner does not fail it. The issue's 1 s target is
// measured live, not here.
const approvalExitDeadline = 3 * time.Second

// approvalExitSessionID names the replayed session; any sess_ id works,
// because the events are sent to the detector directly rather than through
// the kiro-ide watcher's path rule.
const approvalExitSessionID = "sess_approval-exit"

// TestSessionDetector_KiroIDE_AnsweredApprovalLeavesWaitingAtOnce is #2205's
// defect test. It drives the session detector — the real kirov3 parser in the
// real metrics adapter, and the #1366 state dwell production wires — with the
// rows of a REAL Kiro IDE approval session (kirov3test.ApprovalAccept and
// ApprovalDeny), in the order and grouping the live probe saw:
//
//   - the session is discovered with the rows through the wait on disk, and
//     reads waiting (the approval is pending);
//   - the interaction_resolved row is appended alone, and its activity event
//     is the session's first, so the detector processes it on the leading
//     edge, as it did live (#2205's probe: the event reached processActivity
//     1 ms after Kiro wrote the row).
//
// Before #2205 the resolution pass's verdict (working, transcript_activity)
// was held by the waiting→working dwell, and the turn_end pass then moved the
// session waiting→ready, which is not dwelled, so working was never shown.
// The test stops once working is published: the turn_end rows would only be
// coalesced into a pass 2 s later, and their ready verdict is pinned by
// TestClassifyState_KiroIDE_ToolApprovalWait.
func TestSessionDetector_KiroIDE_AnsweredApprovalLeavesWaitingAtOnce(t *testing.T) {
	for _, ending := range []string{kirov3test.ApprovalAccept, kirov3test.ApprovalDeny} {
		t.Run(ending, func(t *testing.T) {
			r := newApprovalReplay(t, ending)
			f := startApprovalExitDetector(t)

			resolved := r.rowThrough(t, "interaction_resolved")
			r.appendThrough(t, resolved-1)
			f.send(agent.EventNewSession, r)
			f.awaitState(t, rotationDeadline, session.StateWaiting, "the approval pending")

			r.appendThrough(t, resolved)
			sent := time.Now()
			f.send(agent.EventActivity, r)
			f.awaitState(t, approvalExitDeadline, session.StateWorking, "the interaction_resolved row read")
			t.Logf("left waiting %v after the resolution's activity event", time.Since(sent).Round(time.Millisecond))

			want := []string{session.StateWaiting, session.StateWorking}
			if got := f.states(); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("state transitions = %v, want %v", got, want)
			}
		})
	}
}

// approvalExitFixture is a session detector wired as startup_detector.go wires one for
// the kiro-ide adapter's transcript side: its parser in the real metrics
// adapter, events delivered through a mock watcher.
type approvalExitFixture struct {
	tw   *mockAgentWatcher
	repo *mockRepo
	rec  *mockRecorder
}

func startApprovalExitDetector(t *testing.T) *approvalExitFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // the metrics ledgers land under $HOME
	f := &approvalExitFixture{
		tw:   newMockAgentWatcher().withIdentity(agent.Identity{Name: kiroide.AdapterName}),
		repo: newMockRepo(),
		rec:  &mockRecorder{},
	}
	reg := []agent.Agent{kiroide.Agent()}
	det := services.NewSessionDetector([]inbound.Watcher{f.tw}, services.SessionDetectorDeps{
		PW: newMockProcessWatcher(), Repo: f.repo, Log: &mockLogger{}, Git: &mockGit{},
		Metrics: metrics.New(metrics.Registry{Parsers: agents.Parsers(reg)}),
		Version: "test",
	})
	det.SetRecorder(f.rec)
	runDetector(t, det)
	return f
}

func (f *approvalExitFixture) send(typ agent.EventType, r *approvalReplay) {
	f.tw.ch <- agent.Event{
		Type:           typ,
		SessionID:      approvalExitSessionID,
		TranscriptPath: filepath.Join(r.dir, kirov3.TranscriptFilename),
	}
}

// awaitState polls the stored session until it reads want, failing with the
// elapsed time and what was last stored when deadline passes first.
func (f *approvalExitFixture) awaitState(t *testing.T, deadline time.Duration, want, step string) {
	t.Helper()
	start := time.Now()
	var last *session.SessionState
	if !pollUntil(deadline, func() bool {
		s, err := f.repo.Load(approvalExitSessionID)
		if err != nil || s == nil {
			return false
		}
		last = s
		return s.State == want
	}) {
		t.Fatalf("%s: state never reached %q within %v (elapsed %v; last stored %s; transitions %v)",
			step, want, deadline, time.Since(start).Round(time.Millisecond), describeApprovalExit(last), f.states())
	}
}

// states is the session's recorded state transitions, in order.
func (f *approvalExitFixture) states() []string {
	var out []string
	for _, ev := range transitionsFor(f.rec, approvalExitSessionID) {
		out = append(out, ev.NewState)
	}
	return out
}

func describeApprovalExit(s *session.SessionState) string {
	if s == nil {
		return "nothing"
	}
	if s.Metrics == nil {
		return fmt.Sprintf("state %q, no metrics", s.State)
	}
	return fmt.Sprintf("state %q, last event %q, prompt open %v",
		s.State, s.Metrics.LastEventType, s.Metrics.TranscriptPermissionPending)
}
