package copilot

import (
	"sort"

	"irrlicht/core/pkg/tailer"
)

// drainPendingContribution attaches one queued per-model contribution to this
// event. Draining on EVERY event (not just metrics ones) is what keeps the
// queue short: a checkpoint is always followed by more transcript activity, so
// surplus deltas land within a line or two rather than waiting for the next
// checkpoint. Metrics events are skipped by the parser but the tailer still
// applies their token metadata, so a drained contribution counts either way.
func (p *Parser) drainPendingContribution(ev *tailer.ParsedEvent) {
	if ev.Contribution != nil || len(p.pendingContributions) == 0 {
		return
	}
	ev.Contribution = &p.pendingContributions[0]
	p.pendingContributions = p.pendingContributions[1:]
}

// parseUsage reads Copilot's own cumulative usage block, carried on
// session.usage_checkpoint (mid-session) and session.shutdown (final):
//
//	"modelMetrics": {"gpt-5-mini": {"usage": {"inputTokens":14078,
//	  "outputTokens":156, "cacheReadTokens":0, "cacheWriteTokens":0}, …}},
//	"currentTokens": 15144
//
// Cost is derived from these tokens through the shared capacity price map, per
// the maintainer decision on #1256: general token pricing, the same as every
// other adapter. Copilot's own billing units (totalNanoAiu — AI credits — and
// the legacy totalPremiumRequests) are deliberately NOT turned into dollars
// here; reconstructing vendor billing from a multiplier is what that decision
// ruled out. billing.go reads totalNanoAiu for a different question: whether
// Copilot charged the session at all (#2011).
//
// The event is Skip=true: a usage checkpoint is bookkeeping, not agent
// activity, and a shutdown that flipped a finished session back to `working`
// would be plainly wrong. The tailer applies token metadata from skipped
// events, so the numbers still land.
//
// IMPORTANT — the two events carry DIFFERENT payloads. Verified live on CLI
// 1.0.77 by driving an interactive session and reading what actually landed:
//
//	session.usage_checkpoint → data keys are only
//	                           modelCacheState, totalNanoAiu, totalPremiumRequests
//	session.shutdown         → adds modelMetrics, tokenDetails, currentTokens
//
// So a checkpoint carries AI credits but NO token counts at all, and the
// cumulative block exists only at shutdown. Reading modelMetrics alone
// therefore leaves a live session showing no tokens and no cost for its entire
// lifetime — which is exactly what happened before this was checked against a
// running session rather than against a finished transcript's final line.
//
// Live token accounting instead comes from per-message
// assistant.message.outputTokens (see queueOutputIncrement). Input tokens have
// no live signal, so they land in one delta at shutdown; the shared high-water
// mark in lastUsage is what stops that final delta from re-counting the output
// already contributed per message.
func (p *Parser) parseUsage(data map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	if total := num(data, "currentTokens"); total > 0 {
		ev.Tokens = &tailer.TokenSnapshot{Total: total}
	}
	if model := str(data, "currentModel"); model != "" {
		p.model = model
		ev.ModelName = tailer.NormalizeModelName(model)
	}
	metrics, _ := data["modelMetrics"].(map[string]any)
	for _, model := range sortedKeys(metrics) {
		entry, ok := metrics[model].(map[string]any)
		if !ok {
			continue
		}
		usage, ok := entry["usage"].(map[string]any)
		if !ok {
			continue
		}
		p.queueContribution(model, tailer.UsageBreakdown{
			Input:     num(usage, "inputTokens"),
			Output:    num(usage, "outputTokens"),
			CacheRead: num(usage, "cacheReadTokens"),
			// Copilot reports one cache-write figure with no TTL split;
			// CacheCreation5m is the field the price map falls back through
			// for a provider that doesn't distinguish 5m from 1h.
			CacheCreation5m: num(usage, "cacheWriteTokens"),
		})
	}
}

// queueOutputIncrement contributes one assistant message's output tokens.
//
// Unlike modelMetrics this is an INCREMENT, not a cumulative total, so it is
// added straight onto the model's high-water mark. Sharing that mark with
// queueContribution is what makes the two paths compose: by the time
// session.shutdown reports the cumulative total, the output half has already
// been contributed message by message, so its delta is ~zero and only the
// input tokens land — no double counting, and live cost that stops being a
// flat zero.
func (p *Parser) queueOutputIncrement(model string, out int64) {
	if model == "" || out <= 0 {
		return
	}
	if p.lastUsage == nil {
		p.lastUsage = make(map[string]tailer.UsageBreakdown)
	}
	u := p.lastUsage[model]
	u.Output += out
	p.lastUsage[model] = u
	p.pendingContributions = append(p.pendingContributions, tailer.PerTurnContribution{
		Model: tailer.NormalizeModelName(model),
		Usage: tailer.UsageBreakdown{Output: out},
	})
}

// queueContribution records a model's cumulative usage as a delta against what
// has already been contributed, and queues it if anything actually moved.
// Negative deltas (a counter that went backwards, which a session reset or an
// in-place transcript rewrite could produce) clamp to zero rather than
// subtracting from the session total.
func (p *Parser) queueContribution(model string, cum tailer.UsageBreakdown) {
	if p.lastUsage == nil {
		p.lastUsage = make(map[string]tailer.UsageBreakdown)
	}
	prev := p.lastUsage[model]
	delta := tailer.UsageBreakdown{
		Input:           nonNegative(cum.Input - prev.Input),
		Output:          nonNegative(cum.Output - prev.Output),
		CacheRead:       nonNegative(cum.CacheRead - prev.CacheRead),
		CacheCreation5m: nonNegative(cum.CacheCreation5m - prev.CacheCreation5m),
	}
	if delta == (tailer.UsageBreakdown{}) {
		return
	}
	p.lastUsage[model] = cum
	p.pendingContributions = append(p.pendingContributions, tailer.PerTurnContribution{
		Model: tailer.NormalizeModelName(model),
		Usage: delta,
	})
}

// sortedKeys returns a map's keys in a stable order, so the queue of per-model
// contributions is deterministic across runs — replay goldens are compared
// byte-for-byte and Go's map iteration order is not stable.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// num reads a JSON number field as int64, returning 0 when absent or not a
// number (encoding/json decodes every number into float64).
func num(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	f, _ := m[key].(float64)
	return int64(f)
}

// nonNegative clamps a computed delta to zero.
func nonNegative(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
