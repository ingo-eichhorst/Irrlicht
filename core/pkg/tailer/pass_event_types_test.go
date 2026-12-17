package tailer

import (
	"fmt"
	"slices"
	"testing"
)

// TestTailAndProcess_PassEventTypes pins what the --record decision trace
// (#2222) reports as a pass's parsed event types: the events THIS pass
// applied, in order, and nothing from an earlier pass — a pass that reads no
// new rows reports none. Past MaxPassEventTypes only the newest are kept,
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

	var many []permRow
	var want []string
	total := MaxPassEventTypes + 3
	for i := 0; i < total; i++ {
		id := fmt.Sprint(i)
		many = append(many, permRow{"t": "req", "id": id})
	}
	for i := 0; i < MaxPassEventTypes; i++ {
		want = append(want, "permission_requested")
	}
	pass("more rows than the cap", many, want, total)
}
