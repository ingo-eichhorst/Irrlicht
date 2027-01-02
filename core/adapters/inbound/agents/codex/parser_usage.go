package codex

import "irrlicht/core/pkg/tailer"

// applyCumulativeContribution emits a PerTurnContribution when cumulative
// usage advances (monotonic delta relative to p.cursor), and advances the
// cursor to the new cumulative total. No-op when cumBreakdown is nil (event
// carried no total_token_usage) or the delta is zero.
func (p *Parser) applyCumulativeContribution(cumBreakdown *tailer.UsageBreakdown, ev *tailer.ParsedEvent) {
	if cumBreakdown == nil {
		return
	}
	// Split the growth of the whole prompt (net input, cache reads and cache
	// writes) rather than diffing each bucket. A cursor persisted before
	// cached_input_tokens was read (#2233) holds the whole prompt in Input and 0
	// in CacheRead; bucket diffs against it would drop new input and count old
	// cached tokens again. The same goes for cache writes (#2374).
	prompt := max(0, promptTokens(*cumBreakdown)-promptTokens(p.cursor))
	cached := min(prompt, max(0, cumBreakdown.CacheRead-p.cursor.CacheRead))
	written := min(prompt-cached, max(0, cumBreakdown.CacheCreation5m-p.cursor.CacheCreation5m))
	delta := tailer.UsageBreakdown{
		Input:           prompt - cached - written,
		Output:          max(0, cumBreakdown.Output-p.cursor.Output),
		CacheRead:       cached,
		CacheCreation5m: written,
	}
	if delta.Total() > 0 {
		ev.Contribution = &tailer.PerTurnContribution{
			Model: ev.ModelName,
			Usage: delta,
		}
		p.cursor = *cumBreakdown
	}
	ev.CumulativeTokens = ev.Tokens
}

// promptTokens is the whole input of u: Codex's input_tokens.
func promptTokens(u tailer.UsageBreakdown) int64 {
	return u.Input + u.CacheRead + u.CacheCreation5m
}

// extractCodexMetadata extracts model, context window, and token info from Codex events.
// Returns (modelName, contextWindow, lastTurnTokens, cumulativeBreakdown).
// lastTurnTokens = last_token_usage (for context utilization display);
// cumulativeBreakdown = total_token_usage as UsageBreakdown (for cost delta calculation).
func extractCodexMetadata(raw map[string]interface{}) (string, int64, *tailer.TokenSnapshot, *tailer.UsageBreakdown) {
	var modelName string
	var contextWindow int64
	var tokens *tailer.TokenSnapshot
	var cumBreakdown *tailer.UsageBreakdown

	// Direct model field.
	if model, ok := raw["model"].(string); ok && model != "" {
		modelName = tailer.NormalizeModelName(model)
	}

	// Payload-wrapped events (event_msg, response_item, etc.).
	if payload, ok := raw["payload"].(map[string]interface{}); ok {
		pModel, pContextWindow, pTokens, pCumBreakdown := extractCodexPayloadMetadata(payload)
		if pModel != "" {
			modelName = pModel
		}
		if pContextWindow > 0 {
			contextWindow = pContextWindow
		}
		tokens = pTokens
		cumBreakdown = pCumBreakdown
	}

	// Message-level usage (Codex responses API format).
	if usage, ok := raw["usage"].(map[string]interface{}); ok {
		tokens = tailer.ExtractUsage(usage)
	}

	return modelName, contextWindow, tokens, cumBreakdown
}

// extractCodexPayloadMetadata extracts model/context-window/token info from a
// payload-wrapped event's "payload" object (event_msg, response_item, etc.).
// Split out of extractCodexMetadata (go:S3776) since the payload shape nests
// several independent lookups.
func extractCodexPayloadMetadata(payload map[string]interface{}) (modelName string, contextWindow int64, tokens *tailer.TokenSnapshot, cumBreakdown *tailer.UsageBreakdown) {
	if model, ok := payload["model"].(string); ok && model != "" {
		modelName = tailer.NormalizeModelName(model)
	}
	// Token info from payload.info.
	// IMPORTANT: codex emits two usage blocks on every token_count event:
	//   - total_token_usage: cumulative running total across all turns in
	//     the session (sum of input+output for every turn). This grows
	//     unbounded and quickly exceeds the model context window.
	//   - last_token_usage: per-turn snapshot. last_token_usage.input_tokens
	//     is the prompt size for the most recent turn = current context
	//     window usage. This matches the per-turn semantics Claude Code's
	//     parser already produces.
	// We use last_token_usage for context utilization (stays in [0, 100%])
	// and total_token_usage for cumulative cost calculation.
	if info, ok := payload["info"].(map[string]interface{}); ok {
		tokens, contextWindow, cumBreakdown = extractCodexInfoMetadata(info)
	}
	// model_context_window directly on payload (task_started).
	if cw, ok := payload["model_context_window"].(float64); ok && cw > 0 {
		contextWindow = int64(cw)
	}
	// Direct usage on payload.
	if tokens == nil {
		if usage, ok := payload["usage"].(map[string]interface{}); ok {
			tokens = tailer.ExtractUsage(usage)
		}
	}
	return modelName, contextWindow, tokens, cumBreakdown
}

// extractCodexInfoMetadata extracts token/context-window info from a
// payload.info object. Split out of extractCodexPayloadMetadata (go:S3776).
func extractCodexInfoMetadata(info map[string]interface{}) (tokens *tailer.TokenSnapshot, contextWindow int64, cumBreakdown *tailer.UsageBreakdown) {
	if usage, ok := info["last_token_usage"].(map[string]interface{}); ok {
		tokens = tailer.ExtractUsage(usage)
	}
	if usage, ok := info["total_token_usage"].(map[string]interface{}); ok {
		cumBreakdown = extractOpenAIUsageBreakdown(usage)
	}
	if cw, ok := info["model_context_window"].(float64); ok && cw > 0 {
		contextWindow = int64(cw)
	}
	return tokens, contextWindow, cumBreakdown
}

// GetParserLedger implements tailer.ParserStateProvider. Saves the cumulative
// total_token_usage cursor so per-turn deltas are computed correctly after
// restart, and what was not counted up to it.
func (p *Parser) GetParserLedger() tailer.ParserLedger {
	return tailer.ParserLedger{CumCursor: &p.cursor, UsageGaps: &p.gaps}
}

// SetParserLedger implements tailer.ParserStateProvider. Restores the cursor
// so the first delta after restart is relative to the last committed total.
func (p *Parser) SetParserLedger(l tailer.ParserLedger) {
	if l.CumCursor != nil {
		p.cursor = *l.CumCursor
	}
	if l.UsageGaps != nil {
		p.gaps = *l.UsageGaps
	} else {
		// From before the gaps were kept: nobody looked for cache writes then.
		p.gaps = tailer.UsageGaps{CacheWrites: p.cursor.Total() > 0}
	}
}

// extractOpenAIUsageBreakdown parses an OpenAI-style usage map into a UsageBreakdown,
// including the cached share of the input for accurate cache-hit pricing and the
// share written to the cache, which has a price of its own.
func extractOpenAIUsageBreakdown(usage map[string]interface{}) *tailer.UsageBreakdown {
	bd := &tailer.UsageBreakdown{}
	hasData := false

	if v, ok := usage["input_tokens"].(float64); ok {
		bd.Input = int64(v)
		hasData = true
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		bd.Output = int64(v)
		hasData = true
	}

	// Codex rollouts write a flat cached_input_tokens beside input_tokens. The
	// raw OpenAI Responses API nests the same count in input_tokens_details.
	applyCodexCachedTokens(bd, usage["cached_input_tokens"])
	if details, ok := usage["input_tokens_details"].(map[string]interface{}); ok && bd.CacheRead == 0 {
		applyCodexCachedTokens(bd, details["cached_tokens"])
	}
	// Fallback for older Codex format.
	if bd.CacheRead == 0 {
		if details, ok := usage["prompt_tokens_details"].(map[string]interface{}); ok {
			if v, ok := details["cached_tokens"].(float64); ok {
				bd.CacheRead = int64(v)
			}
		}
	}

	if !hasData {
		return nil
	}
	if v, ok := usage[cacheWriteField].(float64); ok && v > 0 {
		bd.CacheCreation5m = min(int64(v), bd.Input)
		bd.Input -= bd.CacheCreation5m
	}
	return bd
}

// applyCodexCachedTokens sets bd.CacheRead from a cached-token count and
// deducts it from bd.Input to avoid double-counting (cached tokens are
// already included in input_tokens by OpenAI). Split out of
// extractOpenAIUsageBreakdown (go:S3776).
func applyCodexCachedTokens(bd *tailer.UsageBreakdown, count interface{}) {
	v, ok := count.(float64)
	if !ok || v <= 0 {
		return
	}
	bd.CacheRead = int64(v)
	bd.Input -= bd.CacheRead
	if bd.Input < 0 {
		bd.Input = 0
	}
}
