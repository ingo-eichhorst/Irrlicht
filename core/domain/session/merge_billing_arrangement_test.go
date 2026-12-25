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

// TestMergeMetrics_ACopilotReadingGoesWithItsEvidence: the pass that reads a
// change to the user's own model is the one that saves the session and its cost
// row, so the plan must not outlive it until the next sweep.
func TestMergeMetrics_ACopilotReadingGoesWithItsEvidence(t *testing.T) {
	eta := int64(1)
	old := func(snap *RateLimitSnapshot) *SessionMetrics {
		return &SessionMetrics{BillingArrangement: BillingArrangementPlanAllowance, RateLimit: snap, RateLimitForecastEta: &eta}
	}
	copilot := copilotAllowance(RateLimitWindow{UsedPercent: 25, Measure: MeasureAICredits})
	charged := &SessionMetrics{BillingArrangement: BillingArrangementPlanAllowance}

	if got := MergeMetrics(charged, old(copilot)); got.RateLimit != copilot || got.RateLimitForecastEta != &eta {
		t.Errorf("a session Copilot still charges lost its reading: %+v", got.RateLimit)
	}
	if got := MergeMetrics(&SessionMetrics{}, old(copilot)); got.RateLimit != nil || got.RateLimitForecastEta != nil {
		t.Errorf("the Copilot plan stayed on a session without evidence: %+v, forecast %v", got.RateLimit, got.RateLimitForecastEta)
	}
	codex := &RateLimitSnapshot{Provider: "openai", Windows: []RateLimitWindow{{UsedPercent: 25}}}
	if got := MergeMetrics(&SessionMetrics{}, old(codex)); got.RateLimit != codex || got.RateLimitForecastEta != &eta {
		t.Errorf("another provider's reading was dropped: %+v", got.RateLimit)
	}
}
