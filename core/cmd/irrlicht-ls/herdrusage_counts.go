package main

import (
	"fmt"
	"strings"

	"irrlicht/core/domain/session"
)

// tokenFields ties each schema-1 token field to its token type and the
// SessionMetrics counter behind it.
var tokenFields = []struct {
	name  string
	typ   session.TokenType
	value func(*session.SessionMetrics) int64
	slot  func(*tokenCounts) **int64
}{
	{"input", session.TokenInput, func(m *session.SessionMetrics) int64 { return m.CumInputTokens }, func(t *tokenCounts) **int64 { return &t.Input }},
	{"output", session.TokenOutput, func(m *session.SessionMetrics) int64 { return m.CumOutputTokens }, func(t *tokenCounts) **int64 { return &t.Output }},
	{"cache_read", session.TokenCacheRead, func(m *session.SessionMetrics) int64 { return m.CumCacheReadTokens }, func(t *tokenCounts) **int64 { return &t.CacheRead }},
	{"cache_write", session.TokenCacheWrite, func(m *session.SessionMetrics) int64 { return m.CumCacheCreationTokens }, func(t *tokenCounts) **int64 { return &t.CacheWrite }},
}

// accountUsage maps one session's metrics to its token counts and cost,
// recording why each null is null in r.
func accountUsage(m *session.SessionMetrics, r nullReasons) (tokenCounts, usageCost) {
	if m == nil {
		for _, f := range tokenFields {
			r.into[r.prefix+tokensPath+f.name] = noUsageYet
		}
		r.into[r.prefix+costPath] = noUsageYet
		return tokenCounts{}, usageCost{}
	}
	return tokensOf(m, r), costOf(m, r)
}

// tokensOf prints a counted token type, and nulls one that the adapter does not
// declare, that it does not read in this session, or whose turns went uncounted.
func tokensOf(m *session.SessionMetrics, r nullReasons) tokenCounts {
	var tokens tokenCounts
	cov := m.UsageCoverage
	for _, f := range tokenFields {
		key := r.prefix + tokensPath + f.name
		switch {
		case cov == nil:
			r.into[key] = fmt.Sprintf("the %s adapter does not declare which token types it counts", r.adapter)
		case m.TokensUnobserved:
			r.into[key] = "some turns reported only a provider cost, and their tokens were not counted"
		case !cov.Observes(f.typ):
			r.into[key] = fmt.Sprintf("the usage Irrlicht reads of this %s session has no complete count of %s tokens", r.adapter, f.name)
		default:
			v := f.value(m)
			*f.slot(&tokens) = &v
		}
	}
	return tokens
}

// costOf prints the cost only when its provenance vouches for it: nothing
// unpriced, and a table price only over a complete set of counted token
// types. The cost's dotted path is r's prefix plus costPath.
func costOf(m *session.SessionMetrics, r nullReasons) usageCost {
	key := r.prefix + costPath
	if reason := unvouchedCost(m, r.adapter); reason != "" {
		r.into[key] = reason
		return usageCost{}
	}
	if m.PricingSource != "" {
		usd := m.EstimatedCostUSD
		return usageCost{USD: &usd, PricingSource: strPtr(m.PricingSource)}
	}
	if nothingCountedYet(m) {
		// A declared adapter that has counted nothing yet: nothing to price.
		zero := 0.0
		return usageCost{USD: &zero}
	}
	r.into[key] = "Irrlicht did not record how this cost was formed"
	return usageCost{}
}

// unvouchedCost is why m's recorded cost cannot be printed — an unpriced
// model, or a table price over token types the adapter does not declare or
// does not all read — or "" when nothing stands against it.
func unvouchedCost(m *session.SessionMetrics, adapter string) string {
	cov := m.UsageCoverage
	fromTable := session.PricedFromTable(m.PricingSource)
	switch {
	case len(m.UnpricedModels) > 0:
		return "no price known for " + describeModels(m.UnpricedModels)
	case fromTable && cov == nil:
		return fmt.Sprintf("priced from token counts the %s adapter does not declare", adapter)
	case fromTable && !cov.ObservesAll():
		return fmt.Sprintf("priced without a complete count of every token type of this %s session", adapter)
	}
	return ""
}

// nothingCountedYet reports a declared adapter whose session has neither a
// cost nor a counted token yet.
func nothingCountedYet(m *session.SessionMetrics) bool {
	return m.UsageCoverage != nil && !m.TokensUnobserved && m.EstimatedCostUSD == 0 && countedTokens(m) == 0
}

func countedTokens(m *session.SessionMetrics) int64 {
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
