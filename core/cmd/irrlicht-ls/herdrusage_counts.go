package main

import (
	"fmt"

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

// tokensOf prints a counted token type, and nulls one the adapter does not
// declare, does not read, or whose turns went uncounted.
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
			r.into[key] = fmt.Sprintf("the %s adapter does not read %s tokens from the agent's usage record", r.adapter, f.name)
		default:
			v := f.value(m)
			*f.slot(&tokens) = &v
		}
	}
	return tokens
}

// costOf prints the cost only when its provenance vouches for it. The cost's
// dotted path is r's prefix plus costPath.
func costOf(m *session.SessionMetrics, r nullReasons) usageCost {
	usd, why := session.VouchedCost(m, r.adapter)
	if why != "" {
		r.into[r.prefix+costPath] = why
		return usageCost{}
	}
	return usageCost{USD: &usd, PricingSource: strPtr(m.PricingSource)}
}
