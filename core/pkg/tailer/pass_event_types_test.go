package tailer

import (
	"fmt"
	"slices"
	"testing"

	"irrlicht/core/domain/session"
)

// TestTailAndProcess_PassEventTypes pins what the --record decision trace
// (#2222) reports as a pass's parsed event types: the events THIS pass
// applied, in order, and nothing from an earlier pass — a pass that reads no
// new rows reports none. Past session.MaxPassEventTypes only the newest are kept,
// and the count still says how many there were.
func TestTailAndProcess_PassEventTypes(t *testing.T) {
	path := writeTranscriptLines(t, nil)
	tl := NewTranscriptTailer(path, permissionStubParser{}, "stub")

	pass := func(step string, rows []permRow, wantTypes []string, wantCount int) {
		t.Helper()
		for _, r := range rows {
			appendTranscriptLine(t, path, r)
		}
		m, err := tl.TailAndProcess()
		if err != nil {
			t.Fatalf("%s: TailAndProcess: %v", step, err)
		}
		if !slices.Equal(m.PassEventTypes, wantTypes) || m.PassEventCount != wantCount {
			t.Errorf("%s: types %v count %d, want %v count %d", step, m.PassEventTypes, m.PassEventCount, wantTypes, wantCount)
		}
	}

	pass("two rows", []permRow{{"t": "req", "id": "a"}, {"t": "res", "id": "a"}},
		[]string{"permission_requested", "permission_completed"}, 2)
	pass("one more row", []permRow{{"t": "say"}}, []string{"assistant_message"}, 1)
	pass("no new rows", nil, nil, 0)

	// Twice the cap and then some, so the in-place compaction runs too. The
	// oldest rows are of another type, so keeping the oldest instead of the
	// newest shows.
	var many []permRow
	var want []string
	total := 2*session.MaxPassEventTypes + 3
	for i := 0; i < total; i++ {
		row := permRow{"t": "req", "id": fmt.Sprint(i)}
		if i < total-session.MaxPassEventTypes {
			row = permRow{"t": "say"}
		}
		many = append(many, row)
	}
	for i := 0; i < session.MaxPassEventTypes; i++ {
		want = append(want, "permission_requested")
	}
	pass("more rows than the cap", many, want, total)
}

// TestNotePassEventType_CostsAmortisedConstantTime (#2222 review): the list is
// kept on every tailer pass, traced or not, so a pass over a long transcript
// must not copy it once per event past the cap. Before the fix this was one
// 64-slot copy per event (≈10,000 allocations here).
func TestNotePassEventType_CostsAmortisedConstantTime(t *testing.T) {
	tl := &TranscriptTailer{metrics: &SessionMetrics{}}
	allocs := testing.AllocsPerRun(5, func() {
		tl.metrics.PassEventTypes, tl.metrics.PassEventCount = nil, 0
		for i := 0; i < 10_000; i++ {
			tl.notePassEventType("assistant_message")
		}
	})
	if allocs > 50 {
		t.Errorf("noting 10,000 event types made %.0f allocations, want a handful (amortised O(1) per event)", allocs)
	}
}
