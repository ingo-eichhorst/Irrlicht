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
// The first row is red-first: on the base the child is deleted with "child
// transcript stale — liveness sweep". The rest are locks. The exemption covers
// only the stale-mtime branch for an identified background agent, so a
// foreground child, a zero count, a deleted transcript and a ready child are
// all still reaped.
func TestCheckPIDLiveness_BackgroundAgentChildQuietPastStaleAge(t *testing.T) {
	cases := []struct {
		name          string
		parentCount   int
		parentOpen    []string
		agentID       string
		childState    string
		deleteFile    bool
		wantKept      bool
		wantKeptWhy   string
		wantReapedWhy string
	}{
		{
			name: "open background agent, count pending", parentCount: 1, parentOpen: []string{"bg"},
			agentID: "bg", childState: session.StateWorking, wantKept: true,
			wantKeptWhy: "an open background agent counted pending is running, however long its transcript is quiet",
		},
		{
			name: "foreground child not in the open set", parentCount: 1, parentOpen: []string{"bg"},
			agentID: "fg", childState: session.StateWorking,
			wantReapedWhy: "a child that is not an open background agent keeps the 2-minute stale reap",
		},
		{
			name: "background agent with count zero", parentCount: 0, parentOpen: []string{"bg"},
			agentID: "bg", childState: session.StateWorking,
			wantReapedWhy: "the exemption ends when Claude Code counts no agents pending",
		},
		{
			name: "background agent whose transcript was deleted", parentCount: 1, parentOpen: []string{"bg"},
			agentID: "bg", childState: session.StateWorking, deleteFile: true,
			wantReapedWhy: "a deleted transcript is reaped whatever the parent says",
		},
		{
			name: "ready background agent", parentCount: 1, parentOpen: []string{"bg"},
			agentID: "bg", childState: session.StateReady,
			wantReapedWhy: "a ready child is reaped whatever the parent says",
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

			repo := newMockRepo()
			repo.states["parent"] = &session.SessionState{
				SessionID: "parent", Adapter: "claude-code", State: session.StateWorking,
				TranscriptPath: parentTranscript, UpdatedAt: time.Now().Unix(),
				Metrics: &session.SessionMetrics{
					LastEventType:               "turn_done",
					PendingBackgroundAgentCount: tc.parentCount,
					OpenBackgroundAgentIDs:      tc.parentOpen,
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
				t.Errorf("%s was reaped by the liveness sweep, want kept — %s", childID, tc.wantKeptWhy)
			}
			if !tc.wantKept && kept {
				t.Errorf("%s survived the liveness sweep, want reaped — %s", childID, tc.wantReapedWhy)
			}
			if repo.states["parent"] == nil {
				t.Error("the parent must survive the child sweep")
			}
		})
	}
}
