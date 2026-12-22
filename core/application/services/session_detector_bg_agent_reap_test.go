package services_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/inbound"
	"irrlicht/core/ports/outbound"
)

// Issue #2184: a running background subagent was promoted to ready by
// finishOrphanedChildren after 90s of transcript silence (a long model call
// writes nothing until the response lands), then deleted by the liveness
// sweep and re-created when it wrote again. These tests drive the parent's
// activity pass, the path that promotes. Their liveness-sweep counterparts are
// in pid_manager_bg_agent_reap_test.go.
//
// Every "the child was not promoted" assertion waits first for a line the
// detector logs after the promotion decision: holdParentForActiveChildren logs
// bgReapHoldMsg only after finishOrphanedChildren has returned. Asserting on
// a fixed sleep instead could read the child before the pass reached it.

const bgReapHoldMsg = "holding parent working — active children still running"

// bgReapQuiet is longer than SubagentQuietWindow (90s) and shorter than the
// liveness sweep's 2-minute stale age, so only the orphan promotion is in play.
const bgReapQuiet = 100 * time.Second

type bgReapRig struct {
	tw   *mockAgentWatcher
	repo *mockRepo
	log  *mockLogger
	rec  *mockRecorder
	dir  string
}

// startBgReapDetector runs a detector with a logger and recorder the test
// holds, and returns once the detector reports it is listening, so that the
// startup seed pass never sees the sessions the test saves afterwards.
func startBgReapDetector(t *testing.T, metrics outbound.MetricsCollector) *bgReapRig {
	t.Helper()
	r := &bgReapRig{tw: newMockAgentWatcher(), repo: newMockRepo(), log: &mockLogger{}, rec: &mockRecorder{}, dir: t.TempDir()}
	det := services.NewSessionDetector([]inbound.Watcher{r.tw}, services.SessionDetectorDeps{
		PW:      newMockProcessWatcher(),
		Repo:    r.repo,
		Log:     r.log,
		Git:     &mockGit{},
		Metrics: metrics,
		Version: "test",
	})
	det.SetRecorder(r.rec)
	runDetector(t, det)
	if !waitForLogMessage(r.log, seedFromDiskStartedMsg, 2*time.Second) {
		t.Fatalf("detector never logged %q", seedFromDiskStartedMsg)
	}
	return r
}

// saveParent saves a top-level working session whose transcript exists, and
// returns that transcript's path.
func (r *bgReapRig) saveParent(t *testing.T, id string, m *session.SessionMetrics) string {
	t.Helper()
	path := filepath.Join(r.dir, id+".jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	r.repo.Save(&session.SessionState{
		SessionID: id, State: session.StateWorking, TranscriptPath: path,
		FirstSeen: now, UpdatedAt: now, EventCount: 10, Metrics: m,
	})
	return path
}

// saveChild saves a working child of parentID at Claude Code's subagent path,
// <parent>/subagents/agent-<agentID>.jsonl, with no open tool call and a
// transcript last written `quiet` ago. Returns the child's session id.
func (r *bgReapRig) saveChild(t *testing.T, parentID, agentID string, quiet time.Duration) string {
	t.Helper()
	dir := filepath.Join(r.dir, parentID, "subagents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent-"+agentID+".jsonl")
	writeTranscript(t, path, time.Now().Add(-quiet))
	id := "agent-" + agentID
	now := time.Now().Unix()
	r.repo.Save(&session.SessionState{
		SessionID: id, State: session.StateWorking, ParentSessionID: parentID, TranscriptPath: path,
		FirstSeen: now, UpdatedAt: now, EventCount: 5,
		Metrics: &session.SessionMetrics{LastEventType: "assistant_streaming", HasOpenToolCall: false},
	})
	return id
}

func (r *bgReapRig) parentActivity(id, path string) {
	r.tw.ch <- agent.Event{Type: agent.EventActivity, SessionID: id, ProjectDir: "-Users-test", TranscriptPath: path}
}

func (r *bgReapRig) awaitHold(t *testing.T) {
	t.Helper()
	if !waitForLogMessage(r.log, bgReapHoldMsg, 2*time.Second) {
		t.Fatalf("parent pass never logged %q; logged: %v", bgReapHoldMsg, r.log.infoSnapshot())
	}
}

func (r *bgReapRig) assertStillWorking(t *testing.T, childID, why string) {
	t.Helper()
	if n := readyTransitions(r.rec, childID); n != 0 {
		t.Errorf("%s was promoted to ready %d time(s) — %s", childID, n, why)
	}
	child, _ := r.repo.Load(childID)
	if child == nil {
		t.Errorf("%s was deleted, want it present and working — %s", childID, why)
	} else if child.State != session.StateWorking {
		t.Errorf("%s is %s, want working — %s", childID, child.State, why)
	}
}

// TestSessionDetector_BackgroundAgentChild_NotOrphanPromotedWhileOpen is the
// red-first test for the promotion path. The parent's turn is done, Claude
// Code counts one background agent pending, and that agent's launch is open.
// Its transcript has been quiet for 100s on a model call. On the base the
// child is promoted.
func TestSessionDetector_BackgroundAgentChild_NotOrphanPromotedWhileOpen(t *testing.T) {
	r := startBgReapDetector(t, &mockMetrics{})
	parentPath := r.saveParent(t, "parent-2184a", &session.SessionMetrics{
		LastEventType:               "turn_done",
		PendingBackgroundAgentCount: 1,
		OpenBackgroundAgentIDs:      []string{"bg2184a"},
	})
	child := r.saveChild(t, "parent-2184a", "bg2184a", bgReapQuiet)

	r.parentActivity("parent-2184a", parentPath)
	r.awaitHold(t)
	r.assertStillWorking(t, child, "a background agent whose launch is open and counted pending is running, not orphaned")
}

// TestSessionDetector_BackgroundAgentChild_ExemptOnTheSamePassTheCountArrives
// is the same case with the signal arriving in the parent's own pass: the
// repository still holds the parent with no count and no open set, and the
// metrics collector returns both. That is the pass on which turn_duration
// first reports the count, and a child can already be past the quiet window
// then. The exemption has to read the metrics the pass just computed. Reading
// the parent back from the repository would see the stale copy and promote.
// Red on the base, like the test above.
func TestSessionDetector_BackgroundAgentChild_ExemptOnTheSamePassTheCountArrives(t *testing.T) {
	var parentPath string
	metrics := &funcMetrics{fn: func(path, _ string) (*session.SessionMetrics, error) {
		if path != parentPath {
			return nil, nil
		}
		return &session.SessionMetrics{
			LastEventType:               "turn_done",
			PendingBackgroundAgentCount: 1,
			OpenBackgroundAgentIDs:      []string{"bg2184b"},
		}, nil
	}}
	r := startBgReapDetector(t, metrics)
	parentPath = r.saveParent(t, "parent-2184b", &session.SessionMetrics{LastEventType: "assistant_streaming"})
	child := r.saveChild(t, "parent-2184b", "bg2184b", bgReapQuiet)

	r.parentActivity("parent-2184b", parentPath)
	r.awaitHold(t)
	r.assertStillWorking(t, child, "the pass's own metrics name it an open background agent")
}

// TestSessionDetector_BackgroundAgentChild_ExemptWhenTheTurnEndsBeforeItsCount
// is the end of the launching turn. Claude Code writes the turn's final reply,
// runs its Stop hooks, and only then writes turn_duration with the count. A
// pass in between sees a parent whose turn is done (here through the final
// assistant line; the Stop hook's own pass sees HookTurnDone) and a count that
// is still the previous turn's 0. The launch arrived in this turn, so that 0
// does not cover it. Red at adbe7391e, whose bound was the parent's turn state:
// the child is promoted, so the parent is never held.
func TestSessionDetector_BackgroundAgentChild_ExemptWhenTheTurnEndsBeforeItsCount(t *testing.T) {
	r := startBgReapDetector(t, &mockMetrics{})
	parentPath := r.saveParent(t, "parent-2184e", &session.SessionMetrics{
		LastEventType:                   "assistant",
		BackgroundAgentLaunchedThisTurn: true,
		OpenBackgroundAgentIDs:          []string{"bg2184e"},
	})
	child := r.saveChild(t, "parent-2184e", "bg2184e", bgReapQuiet)

	r.parentActivity("parent-2184e", parentPath)
	r.awaitHold(t)
	r.assertStillWorking(t, child, "a launch from this turn is not covered by a count Claude Code has not reported yet")
}

// Lock: a child whose agent id is not in the open set is a foreground
// subagent, and keeps today's 90s promotion even while the parent counts
// background agents pending. A gate on the count alone would exempt it.
func TestSessionDetector_ForegroundChild_StillOrphanPromotedWhileOthersPending(t *testing.T) {
	r := startBgReapDetector(t, &mockMetrics{})
	parentPath := r.saveParent(t, "parent-2184c", &session.SessionMetrics{
		LastEventType:               "turn_done",
		PendingBackgroundAgentCount: 1,
		OpenBackgroundAgentIDs:      []string{"bg2184c"},
	})
	fg := r.saveChild(t, "parent-2184c", "fg2184c", bgReapQuiet)

	r.parentActivity("parent-2184c", parentPath)
	r.awaitHold(t)
	if readyTransitions(r.rec, fg) == 0 {
		t.Errorf("%s was not promoted; a foreground child quiet past SubagentQuietWindow must still be", fg)
	}
}

// Lock: once Claude Code's count is 0 the exemption ends, even with the launch
// still open (a completion the parser never saw), and the child is promoted.
func TestSessionDetector_BackgroundAgentChild_PromotedOnceCountIsZero(t *testing.T) {
	r := startBgReapDetector(t, &mockMetrics{})
	parentPath := r.saveParent(t, "parent-2184d", &session.SessionMetrics{
		LastEventType:          "turn_done",
		OpenBackgroundAgentIDs: []string{"bg2184d"},
	})
	child := r.saveChild(t, "parent-2184d", "bg2184d", bgReapQuiet)

	r.parentActivity("parent-2184d", parentPath)
	waitForReadyTransition(t, r.rec, "parent-2184d")
	if readyTransitions(r.rec, child) == 0 {
		t.Errorf("%s was not promoted; with no pending count the exemption must not hold it", child)
	}
}
