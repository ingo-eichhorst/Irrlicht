package session

import "testing"

// The session title (issue #2210) must reach the live path through
// newMergedMetrics' allowlist — the #1256 trap, where a field correct in the
// parser and in replay was dropped on the merge. It is copied verbatim, empty
// included: the tailer republishes its sticky title every pass and owns the
// one rule that clears it (an in-place rewrite), so a carry-forward here would
// resurrect a title the tailer dropped, and only on the live path.
func TestMergeMetrics_SessionTitle(t *testing.T) {
	if got := MergeMetrics(&SessionMetrics{SessionTitle: "Fix the build"}, &SessionMetrics{}).SessionTitle; got != "Fix the build" {
		t.Errorf("SessionTitle = %q after merging a pass that carries it; newMergedMetrics drops the field", got)
	}
	if got := MergeMetrics(&SessionMetrics{}, &SessionMetrics{SessionTitle: "Fix the build"}).SessionTitle; got != "" {
		t.Errorf("SessionTitle = %q after a pass that reports none, want empty — the tailer cleared it", got)
	}
	if got := MergeMetrics(&SessionMetrics{SessionTitle: "Ship it"}, &SessionMetrics{SessionTitle: "Fix the build"}).SessionTitle; got != "Ship it" {
		t.Errorf("SessionTitle = %q, want this pass's title to replace the previous one", got)
	}
}
