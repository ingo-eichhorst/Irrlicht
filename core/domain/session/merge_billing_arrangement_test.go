package session

import "testing"

// TestMergeMetrics_BillingArrangementIsTheFreshPassesOwn (issue #2011):
// newMergedMetrics zeroes any field its literal omits, and evidence that is
// gone must not come back from the pass before.
func TestMergeMetrics_BillingArrangementIsTheFreshPassesOwn(t *testing.T) {
	shown := &SessionMetrics{BillingArrangement: BillingArrangementPlanAllowance}
	if got := MergeMetrics(shown, &SessionMetrics{}).BillingArrangement; got != BillingArrangementPlanAllowance {
		t.Errorf("BillingArrangement = %q after a merge, missing from newMergedMetrics' allowlist", got)
	}
	if got := MergeMetrics(&SessionMetrics{}, shown).BillingArrangement; got != "" {
		t.Errorf("BillingArrangement = %q, carried over from the pass before a model change", got)
	}
}
