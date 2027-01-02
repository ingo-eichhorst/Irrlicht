// allowance_coverage.go is issue #2011's binding rule for a plan allowance:
// which session's spend a windowed quota may be presented as covering. It is
// balance_coverage.go's rule for the other kind of reading, and rules only too.
//
// GitHub Copilot is why a windowed quota needs one. The Copilot CLI bills its
// requests to the user's Copilot plan, or to the user's own model key, and one
// session can do both. The plan's allowance describes only the first.
package session

// AllowanceUse describes one use of a provider that a plan allowance might
// cover. Both fields are evidence about the USE, not about the allowance.
type AllowanceUse struct {
	// Provider is the confirmed billing provider of the use.
	Provider string
	// Arrangement is one of the BillingArrangement* constants, or "" when it
	// was not established.
	Arrangement string
}

// AllowanceCovers reports whether the plan allowance in snap may be presented
// as covering use. It FAILS CLOSED on every axis:
//
//   - snap must be a confirmed observation for a named provider, and use must
//     be billed by that provider;
//   - use must be drawn from the plan: BillingArrangementBYOK and an
//     unestablished arrangement both fail;
//   - snap must hold at least one window, and every window must be a plan
//     allowance that names the unit it is counted in. A percentage of an
//     unnamed unit invites the comparison #2011 §1.4 warns of.
//
// Its callers are the Copilot sweep
// (core/application/services/copilotaccountsweep.go) and ReadingFits. The
// mutations in
// tools/lib/copilot-quota-mutations_test.sh remove the arrangement rule for a
// user's own key, then for a session without evidence, then the unit rule, and
// require TestAllowanceCovers to go red each time.
func AllowanceCovers(snap *RateLimitSnapshot, use AllowanceUse) bool {
	if snap == nil || snap.AttributionQuality != AttributionQualityConfirmed || snap.Provider == "" {
		return false
	}
	if use.Provider != snap.Provider || use.Arrangement != BillingArrangementPlanAllowance {
		return false
	}
	for i := range snap.Windows {
		if !snap.Windows[i].IsSubscriptionAllowance() || snap.Windows[i].Measure == "" {
			return false
		}
	}
	return len(snap.Windows) > 0
}

// ReadingFits reports whether snap may be on a session whose transcript
// established what m says; a nil m says nothing. A session can change both while
// it runs:
//
//   - its provider. A reading fits only the provider that the transcript names,
//     when it names one (TranscriptProvider, issue #2396);
//   - who pays. A Copilot reading fits only while AllowanceCovers holds. Every
//     other provider's reading fits: its producer decides where it goes.
//
// MergeMetrics asks it before it carries a reading over a transcript pass,
// SessionDetector.SetProviderRateLimit before it saves one, the metrics adapter
// before it puts a transcript's own reading on a session, and InheritRateLimits
// before it shares one.
func ReadingFits(snap *RateLimitSnapshot, m *SessionMetrics) bool {
	if snap == nil {
		return true
	}
	var arrangement string
	if m != nil {
		arrangement = m.BillingArrangement
		if m.TranscriptProvider != "" && m.TranscriptProvider != snap.Provider {
			return false
		}
	}
	if snap.Provider != ProviderGitHubCopilot {
		return true
	}
	return AllowanceCovers(snap, AllowanceUse{Provider: ProviderGitHubCopilot, Arrangement: arrangement})
}
