package session

import (
	"encoding/json"
	"slices"
	"testing"
)

// TestSessionMetrics_OpenBackgroundAgentIDsSurviveJSON pins the field's JSON
// tag (issue #2184). The production repository hands out JSON round-tripped
// copies, and the exemption's readers find the parent through them; with a
// `json:"-"` tag the field would arrive empty there while the services tests'
// struct-copying mockRepo kept it. tools/lib/bg-subagent-reap-mutations_test.sh
// sets the tag to "-" and requires this test to go red.
func TestSessionMetrics_OpenBackgroundAgentIDsSurviveJSON(t *testing.T) {
	in := &SessionState{SessionID: "p", Metrics: &SessionMetrics{
		PendingBackgroundAgentCount:     2,
		OpenBackgroundAgentIDs:          []string{"aaaa1111", "bbbb2222"},
		BackgroundAgentLaunchedThisTurn: true,
	}}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out SessionState
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Metrics == nil || !slices.Equal(out.Metrics.OpenBackgroundAgentIDs, []string{"aaaa1111", "bbbb2222"}) {
		t.Errorf("after a JSON round-trip OpenBackgroundAgentIDs = %v, want [aaaa1111 bbbb2222]; JSON was %s",
			out.Metrics, data)
	}
	if out.Metrics == nil || !out.Metrics.BackgroundAgentLaunchedThisTurn {
		t.Errorf("after a JSON round-trip BackgroundAgentLaunchedThisTurn is lost; JSON was %s", data)
	}
}

// MergeMetrics copies the set verbatim from the fresh pass, like the pending
// count: an empty set is a real "none open" verdict and must not be replaced by
// the previous pass's entries.
func TestMergeMetrics_OpenBackgroundAgentIDsCopiedVerbatim(t *testing.T) {
	old := &SessionMetrics{OpenBackgroundAgentIDs: []string{"aaaa1111"}}
	if got := MergeMetrics(&SessionMetrics{OpenBackgroundAgentIDs: []string{"bbbb2222"}}, old).OpenBackgroundAgentIDs; !slices.Equal(got, []string{"bbbb2222"}) {
		t.Errorf("merged = %v, want the new pass's [bbbb2222]", got)
	}
	if got := MergeMetrics(&SessionMetrics{}, old).OpenBackgroundAgentIDs; len(got) != 0 {
		t.Errorf("merged = %v, want none: the new pass closed every launch", got)
	}
	if !MergeMetrics(&SessionMetrics{BackgroundAgentLaunchedThisTurn: true}, &SessionMetrics{}).BackgroundAgentLaunchedThisTurn {
		t.Error("merged BackgroundAgentLaunchedThisTurn = false, want the new pass's true")
	}
	if MergeMetrics(&SessionMetrics{}, &SessionMetrics{BackgroundAgentLaunchedThisTurn: true}).BackgroundAgentLaunchedThisTurn {
		t.Error("merged BackgroundAgentLaunchedThisTurn = true, want the new pass's false: a turn end cleared it")
	}
}

func TestAwaitsBackgroundAgent(t *testing.T) {
	const child = "/home/.claude/projects/-p/parent/subagents/agent-a400b.jsonl"
	awaiting := &SessionMetrics{LastEventType: "turn_done", PendingBackgroundAgentCount: 1, OpenBackgroundAgentIDs: []string{"a134c", "a400b"}}
	// Between the turn's final reply and turn_duration: done, count still 0.
	thisTurn := &SessionMetrics{LastEventType: "assistant", BackgroundAgentLaunchedThisTurn: true, OpenBackgroundAgentIDs: []string{"a400b"}}
	cases := []struct {
		name string
		m    *SessionMetrics
		path string
		want bool
	}{
		{"open launch, count pending", awaiting, child, true},
		{"basename match below a nested subagents directory", awaiting, "/p/parent/subagents/workflows/wf_1/agent-a400b.jsonl", true},
		{"id not in the open set", awaiting, "/p/parent/subagents/agent-a757d.jsonl", false},
		{"count zero after the turn ended", &SessionMetrics{LastEventType: "turn_done", OpenBackgroundAgentIDs: []string{"a400b"}}, child, false},
		{"launched this turn, count not yet reported", thisTurn, child, true},
		{"launched this turn, id not in the open set", thisTurn, "/p/parent/subagents/agent-a757d.jsonl", false},
		{"launch from an earlier turn while the next turn runs", &SessionMetrics{LastEventType: "user", OpenBackgroundAgentIDs: []string{"a400b"}}, child, false},
		{"no open set", &SessionMetrics{LastEventType: "turn_done", PendingBackgroundAgentCount: 1}, child, false},
		{"no open set, launched this turn", &SessionMetrics{BackgroundAgentLaunchedThisTurn: true}, child, false},
		{"nil metrics", nil, child, false},
		{"not an agent transcript", awaiting, "/p/parent/subagents/a400b.jsonl", false},
		{"id is only a prefix of the basename", awaiting, "/p/parent/subagents/agent-a400bX.jsonl", false},
		{"wrong extension", awaiting, "/p/parent/subagents/agent-a400b.json", false},
		{"empty path", awaiting, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.m.AwaitsBackgroundAgent(tc.path); got != tc.want {
				t.Errorf("AwaitsBackgroundAgent(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}
