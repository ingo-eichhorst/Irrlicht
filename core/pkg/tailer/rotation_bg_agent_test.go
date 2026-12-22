package tailer

import (
	"os"
	"slices"
	"testing"
)

// agentLaunchParser opens a background-agent launch for each
// {"agent_launch":"<id>"} line, the shape the claudecode parser produces for an
// async_launched Agent result, so the rotation reset can be tested without a
// real adapter. No line ever closes one.
type agentLaunchParser struct{}

// ParseLine also reads turn ends: {"turn_end":N} carries a pending count of N,
// like Claude Code's turn_duration, and {"turn_end":"no_count"} carries none,
// like stop_hook_summary.
func (p *agentLaunchParser) ParseLine(raw map[string]interface{}) *ParsedEvent {
	if id, ok := raw["agent_launch"].(string); ok {
		return &ParsedEvent{EventType: "user", BackgroundAgentLaunches: []string{id}}
	}
	switch end := raw["turn_end"].(type) {
	case float64:
		n := int(end)
		return &ParsedEvent{EventType: "turn_done", PendingBackgroundAgentCount: &n}
	case string:
		return &ParsedEvent{EventType: "turn_done"}
	}
	return &ParsedEvent{Skip: true}
}

// A rotated transcript is a different file: the background agents the previous
// one launched must not stay open into it, or a quiet child with a matching id
// would keep its reap exemption on the strength of a launch no longer on disk
// (issue #2184).
func TestResetAccumulatorsForRotation_ClearsOpenBackgroundAgents(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"agent_launch": "aaaa1111"},
		{"agent_launch": "bbbb2222"},
	})
	tl := NewTranscriptTailer(path, &agentLaunchParser{}, "test-adapter")
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("first TailAndProcess: %v", err)
	}
	if !slices.Equal(m.OpenBackgroundAgentIDs, []string{"aaaa1111", "bbbb2222"}) {
		t.Fatalf("pre-rotation OpenBackgroundAgentIDs = %v, want [aaaa1111 bbbb2222] (test setup)", m.OpenBackgroundAgentIDs)
	}

	if err := os.WriteFile(path, []byte(`{"agent_launch":"cccc3333"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err = tl.TailAndProcess()
	if err != nil {
		t.Fatalf("second (rotated) TailAndProcess: %v", err)
	}
	if !slices.Equal(m.OpenBackgroundAgentIDs, []string{"cccc3333"}) {
		t.Errorf("post-rotation OpenBackgroundAgentIDs = %v, want [cccc3333]; the previous file's launches leaked", m.OpenBackgroundAgentIDs)
	}

	// A second rotation, to a file with no launch at all: the previous file's
	// launched-this-turn mark must not survive either.
	if err := os.WriteFile(path, []byte(`{"noop":1}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err = tl.TailAndProcess()
	if err != nil {
		t.Fatalf("third (rotated) TailAndProcess: %v", err)
	}
	if len(m.OpenBackgroundAgentIDs) != 0 || m.BackgroundAgentLaunchedThisTurn {
		t.Errorf("after rotating to a file with no launch: open = %v, launched this turn = %v; want none, false (the previous file's mark leaked)",
			m.OpenBackgroundAgentIDs, m.BackgroundAgentLaunchedThisTurn)
	}
}

// Whether a transcript reports counts is learned from that file. After a
// rotation the new contents have shown no count yet, so a turn end without one
// clears the mark again, as in any transcript before its first count. A latch
// kept from the previous file would make the mark wait for a count the new
// file may never write (issue #2184).
func TestResetAccumulatorsForRotation_ForgetsTurnEndCounts(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"turn_end": float64(0)},
		{"agent_launch": "aaaa1111"},
		{"turn_end": "no_count"},
	})
	tl := NewTranscriptTailer(path, &agentLaunchParser{}, "test-adapter")
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("first TailAndProcess: %v", err)
	}
	if !m.BackgroundAgentLaunchedThisTurn {
		t.Fatal("setup: a count-less turn end cleared the mark after a count was seen; want it kept")
	}

	if err := os.WriteFile(path, []byte(`{"agent_launch":"bbbb2222"}`+"\n"+`{"turn_end":"no_count"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err = tl.TailAndProcess()
	if err != nil {
		t.Fatalf("second (rotated) TailAndProcess: %v", err)
	}
	if m.BackgroundAgentLaunchedThisTurn {
		t.Error("after rotating to a file with no count, a count-less turn end left the mark set: the previous file's count latch leaked")
	}
}
