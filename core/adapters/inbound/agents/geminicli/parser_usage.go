package geminicli

import "irrlicht/core/pkg/tailer"

// applyTokens reads Gemini's per-message token block and emits the latest-turn
// snapshot plus a deduped billable contribution.
func (p *Parser) applyTokens(id string, raw map[string]interface{}, ev *tailer.ParsedEvent) {
	tok, ok := raw["tokens"].(map[string]interface{})
	if !ok {
		return
	}
	input := intFromAny(tok["input"])
	output := intFromAny(tok["output"])
	cached := intFromAny(tok["cached"])
	total := intFromAny(tok["total"])

	// Latest-turn snapshot for context-utilization display.
	ev.Tokens = &tailer.TokenSnapshot{
		Input:     input,
		Output:    output,
		CacheRead: cached,
		Total:     total,
	}

	// Per-message billable usage. Gemini's `input` is inclusive of `cached`,
	// so bill the non-cached remainder as Input and the cached portion as
	// CacheRead to avoid double counting (same convention as the Codex mapping).
	billed := tailer.UsageBreakdown{
		Input:     max(int64(0), input-cached),
		Output:    output,
		CacheRead: cached,
	}

	// No id to dedup on — contribute the whole turn (each is unique).
	if id == "" {
		if billed.Input > 0 || billed.Output > 0 || billed.CacheRead > 0 {
			ev.Contribution = &tailer.PerTurnContribution{Model: ev.ModelName, Usage: billed}
		}
		return
	}

	// A streaming message is rewritten under one id; contribute only the
	// forward delta so re-emissions aren't billed twice.
	if p.committed == nil {
		p.committed = make(map[string]tailer.UsageBreakdown)
	}
	prev := p.committed[id]
	delta := tailer.UsageBreakdown{
		Input:     max(int64(0), billed.Input-prev.Input),
		Output:    max(int64(0), billed.Output-prev.Output),
		CacheRead: max(int64(0), billed.CacheRead-prev.CacheRead),
	}
	if delta.Input > 0 || delta.Output > 0 || delta.CacheRead > 0 {
		ev.Contribution = &tailer.PerTurnContribution{Model: ev.ModelName, Usage: delta}
		p.committed[id] = billed
	}
}

// intFromAny coerces a JSON number (decoded as float64) to int64.
func intFromAny(v interface{}) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}
