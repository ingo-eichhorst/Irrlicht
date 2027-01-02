package tailer

import "irrlicht/core/pkg/capacity"

// applyTokenSnapshot updates the latest-turn snapshot fields used for
// context utilization. Cumulative accumulation is handled separately.
func (t *TranscriptTailer) applyTokenSnapshot(tokens *TokenSnapshot) {
	if tokens == nil {
		return
	}
	if tokens.Total > 0 {
		t.metrics.TotalTokens = tokens.Total
	}
	if tokens.Input > 0 || tokens.Output > 0 {
		t.inputTokens = tokens.Input
		t.outputTokens = tokens.Output
		t.cacheReadTokens = tokens.CacheRead
		t.cacheCreationTokens = tokens.CacheCreation
	}
}

// accumulateTokens dispatches to the appropriate cumulative-token path.
// In priority order: new per-turn contribution > Codex cumulative-total >
// Claude Code requestID dedup > Pi-style direct add.
func (t *TranscriptTailer) accumulateTokens(parsed *ParsedEvent) {
	switch {
	case parsed.Contribution != nil:
		t.applyContribution(parsed.Contribution)
	case parsed.CumulativeTokens != nil:
		t.advanceCumulativeTotal(parsed.CumulativeTokens)
	case parsed.Tokens != nil && parsed.RequestID != "":
		t.rollForwardRequestID(parsed.RequestID, parsed.Tokens)
	case parsed.Tokens != nil && (parsed.Tokens.Input > 0 || parsed.Tokens.Output > 0):
		t.addTokenDelta(parsed.Tokens)
	}
}

// applyContribution handles the new Phase-2+ path where the adapter already
// deduped and handed us a finalized per-turn contribution. Provider-reported
// USD cost wins; otherwise we accumulate tokens into the per-model breakdown.
//
// When the contribution carries no Model (codex token_count events split the
// model name onto a separate turn_context event), fall back to the session's
// current ModelName from applyModelMetadata so the delta still lands under
// a priced bucket instead of cumByModel[""].
func (t *TranscriptTailer) applyContribution(c *PerTurnContribution) {
	for i := range c.Extra {
		t.applyContribution(&c.Extra[i])
	}
	if c.ProviderCostUSD != nil {
		t.cumProviderCostUSD += *c.ProviderCostUSD
		// The early return below drops this turn's tokens; record that, so
		// the Cum*Tokens totals are never read as complete (#2061).
		t.providerCostSeen = true
		return
	}
	model := c.Model
	if model == "" {
		model = t.metrics.ModelName
	}
	if model == "" && c.Usage.Input == 0 && c.Usage.Output == 0 {
		return
	}
	bd := t.cumByModel[model]
	if bd == nil {
		bd = &UsageBreakdown{}
		t.cumByModel[model] = bd
	}
	bd.Add(c.Usage)
}

// advanceCumulativeTotal is the Codex-style path: each bucket only moves
// forward, ensuring we never regress on a late out-of-order event.
func (t *TranscriptTailer) advanceCumulativeTotal(ct *TokenSnapshot) {
	if ct.Input > t.cumInputTokens {
		t.cumInputTokens = ct.Input
	}
	if ct.Output > t.cumOutputTokens {
		t.cumOutputTokens = ct.Output
	}
	if ct.CacheRead > t.cumCacheReadTokens {
		t.cumCacheReadTokens = ct.CacheRead
	}
	if ct.CacheCreation > t.cumCacheCreationTokens {
		t.cumCacheCreationTokens = ct.CacheCreation
	}
	t.pendingSnapshot = nil
}

// rollForwardRequestID is the Claude Code legacy path: when the requestID
// changes, flush the previous turn's pending snapshot into cum totals before
// replacing it with the fresh one.
func (t *TranscriptTailer) rollForwardRequestID(reqID string, tokens *TokenSnapshot) {
	if reqID != t.lastRequestID && t.lastRequestID != "" && t.pendingSnapshot != nil {
		t.addTokenDelta(t.pendingSnapshot)
	}
	t.pendingSnapshot = tokens
	t.lastRequestID = reqID
}

// addTokenDelta adds one snapshot into the cum-by-bucket counters. Shared
// by the Pi direct-add and Claude Code pending-flush paths.
func (t *TranscriptTailer) addTokenDelta(u *TokenSnapshot) {
	t.cumInputTokens += u.Input
	t.cumOutputTokens += u.Output
	t.cumCacheReadTokens += u.CacheRead
	t.cumCacheCreationTokens += u.CacheCreation
}

// addMessageEvent adds a new message event and maintains sliding window.
// Tool call counting is NOT done here — it's handled from ParsedEvent deltas
// in TailAndProcess to avoid double-counting.
func (t *TranscriptTailer) addMessageEvent(event MessageEvent) {
	t.metrics.MessageHistory = append(t.metrics.MessageHistory, event)
	t.metrics.LastMessageAt = event.Timestamp
	t.metrics.LastEventType = event.EventType

	if t.metrics.SessionStartAt.IsZero() || event.Timestamp.Before(t.metrics.SessionStartAt) {
		t.metrics.SessionStartAt = event.Timestamp
	}
}

// computeCumulativeTokens aggregates per-model token counts and estimated cost.
// It must run on every TailAndProcess pass — even when no new events were
// processed — so that ledger-rehydrated state is reflected immediately.
//
// A pending contribution also selects the priced path, so a session's first
// turn is priced from it — Extra included — before anything is committed
// (#2052). Otherwise the legacy path prices ev.Tokens, which for a Claude Code
// advisor turn is only the last message iteration.
func (t *TranscriptTailer) computeCumulativeTokens() {
	var pending *PerTurnContribution
	if pc, ok := t.parser.(pendingContributor); ok {
		pending = pc.PendingContribution()
	}
	if len(t.cumByModel) > 0 || t.cumProviderCostUSD > 0 || pending != nil {
		t.computeCumulativeTokensPriced(pending)
		return
	}
	t.computeCumulativeTokensLegacy()
}

// computeCumulativeTokensPriced is the new path: price per-model, sum
// provider-reported costs. pending is the stateful parser's in-progress turn
// (Claude Code), or nil; its Extra entries are priced at their own models.
func (t *TranscriptTailer) computeCumulativeTokensPriced(pending *PerTurnContribution) {
	var totalInput, totalOutput, totalCacheRead, totalCacheCreate int64
	var pricedCost, co2Grams float64
	var co2Tier capacity.CO2Tier
	var prov costProvenance
	accumulate := func(model string, bd UsageBreakdown) {
		totalInput += bd.Input
		totalOutput += bd.Output
		totalCacheRead += bd.CacheRead
		totalCacheCreate += bd.CacheCreation5m + bd.CacheCreation1h
		priced := false
		if t.capacityMgr != nil && model != "" {
			cost, ok := t.capacityMgr.PricedCostFromBreakdown(capacity.TokenBreakdown{
				Model:         model,
				Input:         bd.Input,
				Output:        bd.Output,
				CacheRead:     bd.CacheRead,
				CacheCreate5m: bd.CacheCreation5m,
				CacheCreate1h: bd.CacheCreation1h,
			})
			pricedCost += cost
			priced = ok
		}
		prov.bucket(model, bd.Total(), priced)
		t.noteUnpricedCacheWrites(&prov, model, bd.CacheCreation5m+bd.CacheCreation1h)
		grams, tier := capacity.EstimateCO2Grams(model, bd.Total())
		co2Grams += grams
		co2Tier = capacity.WeakerCO2Tier(co2Tier, tier)
	}
	for modelName, bd := range t.cumByModel {
		accumulate(modelName, *bd)
	}
	if pending != nil {
		accumulate(pending.Model, pending.Usage)
		for _, x := range pending.Extra {
			accumulate(x.Model, x.Usage)
		}
	}
	t.metrics.CumInputTokens = totalInput
	t.metrics.CumOutputTokens = totalOutput
	t.metrics.CumCacheReadTokens = totalCacheRead
	t.metrics.CumCacheCreationTokens = totalCacheCreate
	t.metrics.EstimatedCostUSD = pricedCost + t.cumProviderCostUSD
	t.metrics.EstimatedCO2Grams = co2Grams
	t.metrics.CO2Tier = string(co2Tier)
	t.publishCostProvenance(prov)
}

// computeCumulativeTokensLegacy is the legacy path: scalar accumulators
// (testParser and pre-Contribution adapters).
func (t *TranscriptTailer) computeCumulativeTokensLegacy() {
	effectiveCumInput := t.cumInputTokens
	effectiveCumOutput := t.cumOutputTokens
	effectiveCumCacheRead := t.cumCacheReadTokens
	effectiveCumCacheCreate := t.cumCacheCreationTokens
	if t.pendingSnapshot != nil {
		effectiveCumInput += t.pendingSnapshot.Input
		effectiveCumOutput += t.pendingSnapshot.Output
		effectiveCumCacheRead += t.pendingSnapshot.CacheRead
		effectiveCumCacheCreate += t.pendingSnapshot.CacheCreation
	}
	t.metrics.CumInputTokens = effectiveCumInput
	t.metrics.CumOutputTokens = effectiveCumOutput
	t.metrics.CumCacheReadTokens = effectiveCumCacheRead
	t.metrics.CumCacheCreationTokens = effectiveCumCacheCreate

	var prov costProvenance
	priced := false
	if t.metrics.ModelName != "" {
		if t.capacityMgr != nil {
			t.metrics.EstimatedCostUSD, priced = t.capacityMgr.PricedCostUSD(capacity.Tokens{
				Model:         t.metrics.ModelName,
				Input:         effectiveCumInput,
				Output:        effectiveCumOutput,
				CacheRead:     effectiveCumCacheRead,
				CacheCreation: effectiveCumCacheCreate,
			})
		}
		grams, tier := capacity.EstimateCO2Grams(t.metrics.ModelName,
			effectiveCumInput+effectiveCumOutput+effectiveCumCacheRead+effectiveCumCacheCreate)
		t.metrics.EstimatedCO2Grams = grams
		t.metrics.CO2Tier = string(tier)
	}
	prov.bucket(t.metrics.ModelName,
		effectiveCumInput+effectiveCumOutput+effectiveCumCacheRead+effectiveCumCacheCreate, priced)
	t.noteUnpricedCacheWrites(&prov, t.metrics.ModelName, effectiveCumCacheCreate)
	t.publishCostProvenance(prov)
}
