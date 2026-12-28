package claudecode

import (
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// extractClaudeCodeModel extracts model name and context window from a Claude Code event.
func extractClaudeCodeModel(raw map[string]interface{}) (string, int64) {
	modelName := modelNameFromDirectFields(raw)
	if modelName == "" {
		modelName = modelNameFromMessage(raw)
	}

	// Extended context detection.
	var contextWindow int64
	if strings.Contains(modelName, "[1m]") {
		contextWindow = 1000000
	}
	// context_management.context_window is the most accurate source, so it
	// overrides the [1m] guess when present.
	if cw := contextWindowFromMetadata(raw); cw > 0 {
		contextWindow = cw
	}

	if modelName != "" {
		modelName = tailer.NormalizeModelName(modelName)
	}
	return modelName, contextWindow
}

// modelNameFromDirectFields checks the top-level "model", "request.model",
// and "metadata.model" fields Claude Code uses for non-assistant events.
func modelNameFromDirectFields(raw map[string]interface{}) string {
	if model, ok := raw["model"].(string); ok {
		return model
	}
	if request, ok := raw["request"].(map[string]interface{}); ok {
		if model, ok := request["model"].(string); ok {
			return model
		}
	}
	if metadata, ok := raw["metadata"].(map[string]interface{}); ok {
		if model, ok := metadata["model"].(string); ok {
			return model
		}
	}
	return ""
}

// modelNameFromMessage checks message.model, the field assistant messages use.
func modelNameFromMessage(raw map[string]interface{}) string {
	message, ok := raw["message"].(map[string]interface{})
	if !ok {
		return ""
	}
	model, _ := message["model"].(string)
	return model
}

// contextWindowFromMetadata reads context_management.context_window, or 0
// when absent or non-positive.
func contextWindowFromMetadata(raw map[string]interface{}) int64 {
	cm, ok := raw["context_management"].(map[string]interface{})
	if !ok {
		return 0
	}
	cw, ok := cm["context_window"].(float64)
	if !ok || cw <= 0 {
		return 0
	}
	return int64(cw)
}

// findUsageMap returns the first usage block found in a Claude Code event.
// Claude Code places it at raw["usage"], raw["message"]["usage"], or
// raw["response"]["usage"] depending on event type.
func findUsageMap(raw map[string]interface{}) map[string]interface{} {
	if u, ok := raw["usage"].(map[string]interface{}); ok {
		return u
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if u, ok := msg["usage"].(map[string]interface{}); ok {
			return u
		}
	}
	if resp, ok := raw["response"].(map[string]interface{}); ok {
		if u, ok := resp["usage"].(map[string]interface{}); ok {
			return u
		}
	}
	return nil
}

// extractClaudeCodeTokens extracts token info from a Claude Code event.
// Used for context-utilization display (Tokens field on ParsedEvent).
//
// A turn that called a server-side tool (the advisor) carries several model
// iterations in usage.iterations, and its top-level usage sums the "message"
// iterations — reading that as the context size doubles it (#2052). The
// context is the last "message" iteration; without iterations the top-level
// usage is used as before.
func extractClaudeCodeTokens(raw map[string]interface{}) *tailer.TokenSnapshot {
	usage := findUsageMap(raw)
	if usage == nil {
		return nil
	}
	if msgs, _ := splitUsageIterations(usage); len(msgs) > 0 {
		return tailer.ExtractUsage(msgs[len(msgs)-1])
	}
	return tailer.ExtractUsage(usage)
}

// splitUsageIterations partitions usage.iterations into the "message"
// iterations (billed at the turn's own model) and the "advisor_message"
// iterations (billed at the model each one names). Iterations of any other
// type are dropped from both. Both results are nil when the array is absent.
func splitUsageIterations(usage map[string]interface{}) (msgs, advisors []map[string]interface{}) {
	iters, _ := usage["iterations"].([]interface{})
	for _, it := range iters {
		m, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		switch m["type"] {
		case "message":
			msgs = append(msgs, m)
		case "advisor_message":
			advisors = append(advisors, m)
		}
	}
	return msgs, advisors
}

// extractAnthropicContribution builds the turn's cost contribution from a
// Claude Code event. With usage.iterations present, Usage sums the "message"
// iterations, because the top-level nested cache_creation 5m/1h split covers
// only the first one (testdata/advisor-iterations.jsonl: top-level 1h=1553,
// flat 3081 = 1553+1528). Each "advisor_message" iteration becomes an Extra
// contribution at its own model, since the top-level usage omits it (#2052).
func extractAnthropicContribution(raw map[string]interface{}, model string) *tailer.PerTurnContribution {
	c := &tailer.PerTurnContribution{Model: model}
	usage := findUsageMap(raw)
	if usage == nil {
		return c
	}
	msgs, advisors := splitUsageIterations(usage)
	if len(msgs) == 0 {
		c.Usage = anthropicUsageBreakdown(usage)
	}
	for _, m := range msgs {
		c.Usage.Add(anthropicUsageBreakdown(m))
	}
	for _, a := range advisors {
		advModel, _ := a["model"].(string)
		c.Extra = append(c.Extra, tailer.PerTurnContribution{
			Model: tailer.NormalizeModelName(advModel),
			Usage: anthropicUsageBreakdown(a),
		})
	}
	return c
}

// anthropicUsageBreakdown builds a UsageBreakdown from one Anthropic usage map
// (top-level or a single iteration), including the nested 5m/1h cache-write
// sub-rates when present.
func anthropicUsageBreakdown(usage map[string]interface{}) tailer.UsageBreakdown {
	bd := tailer.UsageBreakdown{}
	if v, ok := usage["input_tokens"].(float64); ok {
		bd.Input = int64(v)
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		bd.Output = int64(v)
	}
	if v, ok := usage["cache_read_input_tokens"].(float64); ok {
		bd.CacheRead = int64(v)
	}

	// Anthropic ephemeral cache writes come in two formats:
	//   New: usage.cache_creation.ephemeral_5m_input_tokens / ephemeral_1h_input_tokens
	//   Old: usage.cache_creation_input_tokens (flat, treated as 5m)
	// The nested path wins when present; the flat fallback only fires when both
	// nested buckets are absent, so there is no double-counting.
	if cc, ok := usage["cache_creation"].(map[string]interface{}); ok {
		if v, ok := cc["ephemeral_5m_input_tokens"].(float64); ok {
			bd.CacheCreation5m = int64(v)
		}
		if v, ok := cc["ephemeral_1h_input_tokens"].(float64); ok {
			bd.CacheCreation1h = int64(v)
		}
	}
	if bd.CacheCreation5m == 0 && bd.CacheCreation1h == 0 {
		if v, ok := usage["cache_creation_input_tokens"].(float64); ok {
			bd.CacheCreation5m = int64(v)
		}
	}
	return bd
}

// usageCoverage declares what this parser counts (#2061).
//
// Token types: anthropicUsageBreakdown reads all four from the message's own
// usage block — input_tokens, output_tokens, cache_read_input_tokens, and the
// cache_creation.ephemeral_5m/1h_input_tokens pair (or its flat
// cache_creation_input_tokens fallback) as cache_write.
//
// Subagents: each subagent writes its own subagents/agent-*.jsonl transcript,
// a separate session. The parent transcript carries a finished Agent call's
// toolUseResult.usage summary, and the parent does not count it: that line has
// no requestId, which applyRequestIDContribution requires, and findUsageMap
// does not read toolUseResult. TestUsageCoverage_ParentIgnoresSubagentUsageSummary
// pins this on the 3-1_foreground-subagent recording (2026-09-06-23-53-54),
// whose line 26 carries such a summary.
func usageCoverage() *session.UsageCoverage {
	return &session.UsageCoverage{
		TokenTypes: []session.TokenType{
			session.TokenInput, session.TokenOutput, session.TokenCacheRead, session.TokenCacheWrite,
		},
		ExcludesSubagents: true,
	}
}
