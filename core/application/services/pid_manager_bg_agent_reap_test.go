package services_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// TestCheckPIDLiveness_BackgroundAgentChildQuietPastStaleAge covers the second
// reap path of issue #2184: reapStaleChild deletes a non-ready child whose
// transcript is older than orphanTranscriptAge (2 minutes). The quiet gaps in
// the issue ran 184–288s, so a child the orphan promotion spares would still be
// deleted here.
//
// The first two rows are red-first: on the base the child is deleted with
// "child transcript stale — liveness sweep". The second row is the launching
// turn, before Claude Code has reported a count for it
// (session.SessionMetrics.backgroundAgentsMayRun). The rest are locks. The
// exemption covers only the stale-mtime branch for an identified background
// agent, so a foreground child, a zero count after the turn ended, a deleted
// transcript and a ready child are all still reaped. Every row's parent has
// the one open launch "bg".
func TestCheckPIDLiveness_BackgroundAgentChildQuietPastStaleAge(t *testing.T) {
	cases := []struct {
		name          string
		parentCount   int
		parentMidTurn bool
		agentID       string
		childState    string
		deleteFile    bool
		wantKept      bool
		why           string
	}{
		{
			name: "open background agent, count pending", parentCount: 1,
			agentID: "bg", childState: session.StateWorking, wantKept: true,
			why: "an open background agent counted pending is running, however long its transcript is quiet",
		},
		{
			name: "open background agent, launching turn still running", parentCount: 0, parentMidTurn: true,
			agentID: "bg", childState: session.StateWorking, wantKept: true,
			why: "the count is reported only at turn end, so a zero count mid-turn does not cover this turn's launches",
		},
		{
			name: "foreground child while the launching turn is still running", parentCount: 0, parentMidTurn: true,
			agentID: "fg", childState: session.StateWorking,
			why: "a mid-turn parent spares only its open background agents",
		},
		{
			name: "foreground child not in the open set", parentCount: 1,
			agentID: "fg", childState: session.StateWorking,
			why: "a child that is not an open background agent keeps the 2-minute stale reap",
		},
		{
			name: "background agent with count zero", parentCount: 0,
			agentID: "bg", childState: session.StateWorking,
			why: "the exemption ends when the turn ends with Claude Code counting no agents pending",
		},
		{
			name: "background agent whose transcript was deleted", parentCount: 1,
			agentID: "bg", childState: session.StateWorking, deleteFile: true,
			why: "a deleted transcript is reaped whatever the parent says",
		},
		{
			name: "ready background agent", parentCount: 1,
			agentID: "bg", childState: session.StateReady,
			why: "a ready child is reaped whatever the parent says",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			parentTranscript := filepath.Join(tmp, "parent.jsonl")
			writeTranscript(t, parentTranscript, time.Now())
			subagents := filepath.Join(tmp, "parent", "subagents")
			if err := os.MkdirAll(subagents, 0o755); err != nil {
				t.Fatal(err)
			}
			childTranscript := filepath.Join(subagents, "agent-"+tc.agentID+".jsonl")
			if !tc.deleteFile {
				writeTranscript(t, childTranscript, time.Now().Add(-3*time.Minute))
			}

			parentLast := "turn_done"
			if tc.parentMidTurn {
				parentLast = "user" // a tool_result: the turn is still running
			}
			repo := newMockRepo()
			repo.states["parent"] = &session.SessionState{
				SessionID: "parent", Adapter: "claude-code", State: session.StateWorking,
				TranscriptPath: parentTranscript, UpdatedAt: time.Now().Unix(),
				Metrics: &session.SessionMetrics{
					LastEventType:               parentLast,
					PendingBackgroundAgentCount: tc.parentCount,
					OpenBackgroundAgentIDs:      []string{"bg"},
				},
			}
			childID := "agent-" + tc.agentID
			repo.states[childID] = &session.SessionState{
				SessionID: childID, Adapter: "claude-code", State: tc.childState,
				ParentSessionID: "parent", TranscriptPath: childTranscript,
				FirstSeen: time.Now().Add(-10 * time.Minute).Unix(), UpdatedAt: time.Now().Unix(),
				Metrics: &session.SessionMetrics{LastEventType: "assistant_streaming"},
			}

			newPIDManagerForTest(repo).CheckPIDLiveness()

			kept := repo.states[childID] != nil
			if tc.wantKept && !kept {
				t.Errorf("%s was reaped by the liveness sweep, want kept — %s", childID, tc.why)
			}
			if !tc.wantKept && kept {
				t.Errorf("%s survived the liveness sweep, want reaped — %s", childID, tc.why)
			}
			if repo.states["parent"] == nil {
				t.Error("the parent must survive the child sweep")
			}
		})
	}
}
