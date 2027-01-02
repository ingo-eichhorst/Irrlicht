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

// TestReadingFits drives both reasons for a reading to leave a session, and the
// case of neither: an agent that reports nothing keeps what its producer wrote.
func TestReadingFits(t *testing.T) {
	zai := &RateLimitSnapshot{Provider: ProviderZai}
	copilot := copilotAllowance(RateLimitWindow{Measure: MeasureAICredits, LimitKind: LimitKindAllowance})
	on := func(provider string) *SessionMetrics { return &SessionMetrics{TranscriptProvider: provider} }
	for name, tc := range map[string]struct {
		snap *RateLimitSnapshot
		m    *SessionMetrics
		want bool
	}{
		"no reading":                              {nil, on(ProviderOther), true},
		"a session without metrics":               {zai, nil, true},
		"a transcript that names no provider":     {zai, on(""), true},
		"the provider the transcript names":       {zai, on(ProviderZai), true},
		"another provider":                        {zai, on(ProviderOpenAI), false},
		"a provider without a name here":          {zai, on(ProviderOther), false},
		"a reading that names no provider":        {&RateLimitSnapshot{}, on(ProviderZai), false},
		"Copilot without evidence of who paid":    {copilot, on(""), false},
		"Copilot on a session that Copilot bills": {copilot, &SessionMetrics{BillingArrangement: BillingArrangementPlanAllowance}, true},
	} {
		if got := ReadingFits(tc.snap, tc.m); got != tc.want {
			t.Errorf("%s: ReadingFits = %v, want %v", name, got, tc.want)
		}
	}
}

// A transcript pass that finds the session on another provider takes the reading
// away, with its forecast. A pass on the same provider keeps both.
func TestMergeMetrics_AReadingGoesWithItsProvider(t *testing.T) {
	eta := int64(1)
	old := &SessionMetrics{TranscriptProvider: ProviderZai, RateLimit: &RateLimitSnapshot{Provider: ProviderZai}, RateLimitForecastEta: &eta}
	for provider, kept := range map[string]bool{ProviderZai: true, ProviderOther: false, ProviderOpenAI: false} {
		m := MergeMetrics(&SessionMetrics{TranscriptProvider: provider}, old)
		if got := m.RateLimit != nil && m.RateLimitForecastEta != nil; got != kept {
			t.Errorf("moved to %s: reading kept = %v, want %v", provider, got, kept)
		}
		if m.TranscriptProvider != provider {
			t.Errorf("the merge lost the provider %s: %q", provider, m.TranscriptProvider)
		}
	}
}
