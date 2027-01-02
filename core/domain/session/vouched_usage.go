package session

import (
	"fmt"
	"strings"
)

// VouchedCost returns what a session has cost when its provenance vouches for the
// figure: nothing unpriced, and a table price only over a complete set of counted
// token types. Otherwise why says what stands against it, in words for a user;
// adapter is how they name the agent.
func VouchedCost(m *SessionMetrics, adapter string) (usd float64, why string) {
	cov := m.UsageCoverage
	fromTable := PricedFromTable(m.PricingSource)
	switch {
	case len(m.UnpricedModels) > 0:
		return 0, "no price known for " + describeModels(m.UnpricedModels)
	case fromTable && cov == nil:
		return 0, fmt.Sprintf("priced from token counts the %s adapter does not declare", adapter)
	case fromTable && !cov.ObservesAll():
		return 0, fmt.Sprintf("priced from only the token types the %s adapter reads", adapter)
	case m.PricingSource != "":
		return m.EstimatedCostUSD, ""
	case nothingCountedYet(m):
		// A declared adapter that has counted nothing yet: nothing to price.
		return 0, ""
	}
	return 0, "Irrlicht did not record how this cost was formed"
}

// VouchedTokens returns the sum of all token types when every one of them was
// counted.
func VouchedTokens(m *SessionMetrics) (int64, bool) {
	if m.UsageCoverage == nil || m.TokensUnobserved || !m.UsageCoverage.ObservesAll() {
		return 0, false
	}
	return countedTokens(m), true
}

// ExcludesSubagents reports whether m's adapter has established that a parent's
// counts exclude its children's usage.
func ExcludesSubagents(m *SessionMetrics) bool {
	return m != nil && m.UsageCoverage != nil && m.UsageCoverage.ExcludesSubagents
}

// nothingCountedYet reports a declared adapter whose session has neither a
// cost nor a counted token yet.
func nothingCountedYet(m *SessionMetrics) bool {
	return m.UsageCoverage != nil && !m.TokensUnobserved && m.EstimatedCostUSD == 0 && countedTokens(m) == 0
}

func countedTokens(m *SessionMetrics) int64 {
	return m.CumInputTokens + m.CumOutputTokens + m.CumCacheReadTokens + m.CumCacheCreationTokens
}

func describeModels(models []string) string {
	named := make([]string, len(models))
	for i, m := range models {
		if m == "" {
			m = "tokens with no model name"
		}
		named[i] = m
	}
	return strings.Join(named, ", ")
}
