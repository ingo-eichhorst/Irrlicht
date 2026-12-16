package session

import "testing"

// The session title (issue #2210) must reach the live path through
// newMergedMetrics' allowlist — the #1256 trap, where a field correct in the
// parser and in replay was dropped on the merge — and survive a pass that
// carries none (a ledger written before the field, or a metrics path that
// does not read titles).
func TestMergeMetrics_SessionTitle(t *testing.T) {
	if got := MergeMetrics(&SessionMetrics{SessionTitle: "Fix the build"}, &SessionMetrics{}).SessionTitle; got != "Fix the build" {
		t.Errorf("SessionTitle = %q after merging a pass that carries it; newMergedMetrics drops the field", got)
	}
	if got := MergeMetrics(&SessionMetrics{}, &SessionMetrics{SessionTitle: "Fix the build"}).SessionTitle; got != "Fix the build" {
		t.Errorf("SessionTitle = %q after a pass without a title, want the previous title carried forward", got)
	}
	if got := MergeMetrics(&SessionMetrics{SessionTitle: "Ship it"}, &SessionMetrics{SessionTitle: "Fix the build"}).SessionTitle; got != "Ship it" {
		t.Errorf("SessionTitle = %q, want this pass's title to replace the previous one", got)
	}
}
