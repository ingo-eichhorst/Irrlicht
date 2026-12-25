package session

import "testing"

func copilotAllowance(windows ...RateLimitWindow) *RateLimitSnapshot {
	return &RateLimitSnapshot{Provider: ProviderGitHubCopilot, AttributionQuality: AttributionQualityConfirmed, Windows: windows}
}

// TestAllowanceCovers drives every axis AllowanceCovers fails closed on. The
// rows whose names tools/lib/copilot-quota-mutations_test.sh quotes are the
// targets of its mutations.
func TestAllowanceCovers(t *testing.T) {
	credits := RateLimitWindow{UsedPercent: 10, WindowMinutes: 44640, ResetsAt: 1798761600, Measure: MeasureAICredits, LimitKind: LimitKindAllowance}
	noUnit, throughput := credits, credits
	noUnit.Measure = ""
	throughput.LimitKind = LimitKindThroughput
	unconfirmed := copilotAllowance(credits)
	unconfirmed.AttributionQuality = AttributionQualityEstimated
	unnamed := copilotAllowance(credits)
	unnamed.Provider = ""

	charged := AllowanceUse{Provider: ProviderGitHubCopilot, Arrangement: BillingArrangementPlanAllowance}
	with := func(provider, arrangement string) AllowanceUse {
		return AllowanceUse{Provider: provider, Arrangement: arrangement}
	}
	cases := []struct {
		name string
		snap *RateLimitSnapshot
		use  AllowanceUse
		want bool
	}{
		{"a session the plan was charged for", copilotAllowance(credits), charged, true},
		{"the plan never covers a session on the user's own key", copilotAllowance(credits),
			with(ProviderGitHubCopilot, BillingArrangementBYOK), false},
		{"the plan never covers a session with no evidence of who paid", copilotAllowance(credits),
			with(ProviderGitHubCopilot, ""), false},
		{"prepaid credits are not a plan", copilotAllowance(credits),
			with(ProviderGitHubCopilot, BillingArrangementProviderCredits), false},
		{"another provider's plan", copilotAllowance(credits),
			with(ProviderOpenAI, BillingArrangementPlanAllowance), false},
		{"a window that names no unit", copilotAllowance(noUnit), charged, false},
		{"one window of two that names no unit", copilotAllowance(credits, noUnit), charged, false},
		{"a throughput limit is not an allowance", copilotAllowance(throughput), charged, false},
		{"a reading without a window", copilotAllowance(), charged, false},
		{"an unconfirmed reading", unconfirmed, charged, false},
		{"a reading that names no provider", unnamed, with("", BillingArrangementPlanAllowance), false},
		{"no reading", nil, charged, false},
	}
	for _, c := range cases {
		if got := AllowanceCovers(c.snap, c.use); got != c.want {
			t.Errorf("%s: AllowanceCovers = %v, want %v", c.name, got, c.want)
		}
	}
}
