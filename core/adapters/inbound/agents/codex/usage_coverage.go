package codex

import (
	"slices"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// cacheWriteField is the count of input tokens written to the cache. It is part
// of input_tokens, like cached_input_tokens: a test in Codex itself has an input
// of 100 with 40 read and 60 written (codex-rs/codex-api/src/sse/responses.rs,
// parses_cache_write_token_usage, read on 2027-01-02).
const cacheWriteField = "cache_write_input_tokens"

// usageCoverage declares what this parser counts (#2061).
//
// Token types: extractOpenAIUsageBreakdown reads input_tokens, output_tokens,
// cached_input_tokens and cache_write_input_tokens from total_token_usage. A
// session file without the last one has a smaller coverage of its own
// (Parser.UsageCoverage).
//
// Subagents: each one writes a session file of its own, and neither file holds
// the other's tokens. Checked on 2027-01-02 with local session files of parents
// and of subagents: the total in each is the sum of its own turns, and every
// subagent's starts at 0.
func usageCoverage() *session.UsageCoverage {
	return &session.UsageCoverage{TokenTypes: session.TokenTypes(), ExcludesSubagents: true}
}

// noteGaps takes in the usage one line carries: last is its snapshot of a turn,
// sum its total for the session. Both are nil for a line without one.
func (p *Parser) noteGaps(raw map[string]interface{}, last *tailer.TokenSnapshot, sum *tailer.UsageBreakdown) {
	switch {
	case sum != nil:
		p.gaps.CacheWrites = p.gaps.CacheWrites || sum.Total() > 0 && !hasCacheWriteCount(raw)
	case last != nil:
		p.gaps.Totals = true
	}
}

// hasCacheWriteCount reports whether the line's total_token_usage says how many
// tokens were written to the cache.
func hasCacheWriteCount(raw map[string]interface{}) bool {
	payload, _ := raw["payload"].(map[string]interface{})
	info, _ := payload["info"].(map[string]interface{})
	usage, _ := info["total_token_usage"].(map[string]interface{})
	_, ok := usage[cacheWriteField].(float64)
	return ok
}

// UsageCoverage implements agent.UsageCoverer: usageCoverage without the token
// types this session's file did not count. An input count without its cache
// writes can hold them, so it cannot be vouched for either.
func (p *Parser) UsageCoverage() *session.UsageCoverage {
	cov := usageCoverage()
	switch {
	case p.gaps.Totals:
		cov.TokenTypes = nil
	case p.gaps.CacheWrites:
		cov.TokenTypes = slices.DeleteFunc(cov.TokenTypes, func(t session.TokenType) bool {
			return t == session.TokenCacheWrite || t == session.TokenInput
		})
	}
	return cov
}
