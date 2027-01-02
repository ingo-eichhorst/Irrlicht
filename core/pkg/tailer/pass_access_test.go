package tailer

import (
	"testing"
	"time"

	"irrlicht/core/domain/access"
)

// accessStubParser reports one call and one decision per row, also for a skipped
// one.
type accessStubParser struct{}

func (accessStubParser) ParseLine(raw map[string]interface{}) *ParsedEvent {
	id, _ := raw["id"].(string)
	ev := &ParsedEvent{EventType: "assistant_message", Skip: raw["skip"] != nil, Timestamp: time.Unix(1_800_000_000, 0)}
	if id != "" {
		ev.AccessCalls = []access.Call{{ID: id, Tool: "Read"}}
		ev.AccessDecisions = []access.Decision{{ID: id}}
	}
	return ev
}

// A pass has the calls of its own rows, and says whether it began at the first
// one: only then does it show every call of the transcript (#2375).
func TestTailAndProcess_PassAccess(t *testing.T) {
	path := writeTranscriptLines(t, nil)
	tl := NewTranscriptTailer(path, accessStubParser{}, "stub")
	pass := func(rows ...permRow) *access.Pass {
		t.Helper()
		for _, r := range rows {
			appendTranscriptLine(t, path, r)
		}
		m, err := tl.TailAndProcess()
		if err != nil {
			t.Fatal(err)
		}
		return m.PassAccess
	}

	first := pass(permRow{"id": "a"}, permRow{"id": "b", "skip": "1"}, permRow{"x": "no call"})
	if first == nil || !first.FromStart || len(first.Calls) != 2 || len(first.Decisions) != 2 || first.Start.Unix() != 1_800_000_000 {
		t.Fatalf("first pass = %+v", first)
	}
	if second := pass(permRow{"id": "c"}); second == nil || second.FromStart || len(second.Calls) != 1 || second.Calls[0].ID != "c" {
		t.Errorf("second pass = %+v, want only its own call", second)
	}
	if third := pass(); third != nil {
		t.Errorf("a pass without rows = %+v, want nil", third)
	}
	if len(first.Calls) != 2 {
		t.Error("a later pass changed the first one")
	}

	resumed := NewTranscriptTailer(path, accessStubParser{}, "stub")
	resumed.SetLedgerState(tl.GetLedgerState())
	m, err := resumed.TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	if m.PassAccess != nil {
		t.Errorf("a tailer that resumes = %+v, want nil: it did not begin at the first row", m.PassAccess)
	}
}
