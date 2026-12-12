package tailer

import (
	"slices"
	"strings"
	"time"

	"irrlicht/core/pkg/capacity"
)

// Returns true when this pass retired a standing session error — see
// clearSessionErrorOnRecovery's return value, which this just relays.
// applySkippedEvent is the one caller that uses it (a Skip=true pass that
// only clears an error carries no other substantive signal of its own); the
// other caller, processParsedEvent, discards it because a non-skipped event
// is already substantive by definition.
func (t *TranscriptTailer) applyMetadata(parsed *ParsedEvent) bool {
	t.applyModelMetadata(parsed)
	t.applyTokenSnapshot(parsed.Tokens)
	t.accumulateTokens(parsed)
	if parsed.CWD != "" {
		t.lastCWD = parsed.CWD
	}
	if parsed.PermissionMode != "" {
		t.metrics.PermissionMode = parsed.PermissionMode
	}
	if parsed.RateLimit != nil {
		t.ingestRateLimit(parsed.RateLimit)
	}
	if parsed.PendingBackgroundAgentCount != nil {
		t.lastPendingBackgroundAgentCount = *parsed.PendingBackgroundAgentCount
	}
	t.applyBackgroundAgentDeltas(parsed)
	return t.applySessionError(parsed)
}

// applyBackgroundAgentDeltas opens a background Agent launch and closes it when
// its completion arrives (issue #2184).
//
// It runs from applyMetadata for the reason applySessionError does: the launch
// is a tool_result (a non-skipped event) while both closing shapes below are
// Skip=true in the claudecode parser (handleTaskNotification and
// handleAttachmentEvent set it), and applyMetadata is the one step both of
// scanParsedLine's paths run. Calling it from processParsedEvent alone would
// open every launch and close none.
//
// Two producers close an entry, because Claude Code reports a completion in
// two shapes. A task-notification user line yields a SubagentCompletion
// whatever its status, plus a TerminatedBackgroundTaskIDs entry when the
// status is terminal. A queued_command attachment yields only the latter:
// replaydata's claudecode regression 13-full-lifecycle-continue-8a525d27 ends
// agent a0ecfa598b8d3e4cb that way and no other. On the factory host on
// 2026-12-12 every task-notification line naming an async-launched agent
// carried a terminal status (108 completed, 12 failed; a one-off scan, not
// committed), so the SubagentCompletion close only decides the outcome for a
// line with no status, which that scan found only for non-agent tasks. An id
// that is not open (a Bash or Monitor task's) is a no-op. Launches are applied
// before completions, so an event carrying both ends with the agent closed.
func (t *TranscriptTailer) applyBackgroundAgentDeltas(parsed *ParsedEvent) {
	for _, id := range parsed.BackgroundAgentLaunches {
		if id != "" {
			t.openBackgroundAgents[id] = struct{}{}
		}
	}
	for _, c := range parsed.SubagentCompletions {
		delete(t.openBackgroundAgents, c.AgentID)
	}
	for _, id := range parsed.TerminatedBackgroundTaskIDs {
		delete(t.openBackgroundAgents, id)
	}
}

// openBackgroundAgentIDs returns the open background-agent launches sorted, or
// nil when there are none, so a published or persisted value never depends on
// map iteration order.
func (t *TranscriptTailer) openBackgroundAgentIDs() []string {
	if len(t.openBackgroundAgents) == 0 {
		return nil
	}
	ids := make([]string, 0, len(t.openBackgroundAgents))
	for id := range t.openBackgroundAgents {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// applySessionError maintains the sticky session-level error (issue #1798):
// it records a failure the parser reported on this event, and clears a
// standing one once the session recovers.
//
// IT LIVES IN applyMetadata ON PURPOSE, and that is the single most important
// line in this function. scanParsedLine routes an event down one of two
// mutually exclusive paths — applySkippedEvent for Skip=true, processParsedEvent
// otherwise — and applyMetadata is the ONLY thing both of them call. Folding
// this into processParsedEvent alone would work for whichever adapters happen
// to route their error as an ordinary event, silently drop the rest, and pass
// every test written against an adapter that worked — the exact shape of the
// TranscriptPermissionPending defect (#1256), which was correct in the parser,
// correct under replay, and dropped on the only path that mattered.
//
// WHICH SIDE OF THE FORK AN ERROR LANDS ON IS AN ADAPTER-LOCAL CHOICE, and it
// has already moved once. Both of #1799's producers ship Skip=true —
// claudecode's `system`/`api_error` falls through handleSystemEvent's catch-all,
// and copilot's `session.error` is skipped so it cannot become the session's
// LastEventType and flip is_agent_done false for a turn that really ended. That
// is a routing decision each adapter makes on its own grounds and may revisit;
// this placement is what makes the fold independent of it. (Both paths stay
// exercised regardless — see TestSessionError_RecordedOnBothRoutingPaths, which
// runs one transcript twice with Skip toggled.)
//
// Note the consequence for the skipped side: applySkippedEvent must also report
// the pass as substantive, or the detector's #329 short-circuit drops it. It
// does so by using this function's own return value (relayed through
// applyMetadata) rather than re-deriving the same verdict independently — see
// clearSessionErrorOnRecovery's return value.
//
// Ordering within the event is deliberate: a parser reporting BOTH a failure
// and a turn boundary on one event is reporting a turn that ended in failure,
// so the error is recorded after the clear and survives.
//
// Returns whether this event retired a standing error — see
// clearSessionErrorOnRecovery.
func (t *TranscriptTailer) applySessionError(parsed *ParsedEvent) bool {
	cleared := t.clearSessionErrorOnRecovery(parsed)
	if parsed.SessionError != nil {
		t.sessionError = parsed.SessionError
	}
	return cleared
}

// clearSessionErrorOnRecovery implements the settled clearing rule from #1796:
// THE NEXT SUCCESSFUL TURN CLEARS THE ERROR, and nothing else does. There is
// no minimum hold and no timeout.
//
// Three events count as that next successful turn — the original two halves
// of "error→working when the next turn starts, error→ready on turn_done",
// plus a third #1858 added for the one shape neither of those can see:
//
//   - a turn boundary (EventType "turn_done") — the retry case. The session
//     sat red for the whole retry window; the turn then completed, so the
//     failure is over and the session settles to ready. This is what makes
//     provider-overloaded-retry end green rather than staying red forever.
//   - a genuine user message — the next turn starting. A user who types again
//     has moved on; holding the previous turn's failure against the new one
//     would pin a terminal error red for the rest of the session, since a
//     give-up produces no turn boundary of its own to clear it.
//   - an agent-initiated resume (ParsedEvent.IsAgentResume) — the SAME "next
//     turn starting" fact as the line above, for when the adapter's own
//     agent writes that opening prompt instead of the user typing it.
//     claudecode's auto-continuation (sent once a usage limit resets) and
//     the wrapper it uses to resume a stalled subagent are both isMeta:true
//     and short-circuited by handleUserEvent before ClearToolNames is ever
//     raised, so StartsNewUserTurn is false for the very event that starts
//     the recovery turn (#1858). See IsAgentResume and ClearedByAgentResume.
//
// A TOOL RESULT IS NOT A RECOVERY. That is what StartsNewUserTurn encodes —
// see it for why a bare ClearToolNames check would clear the error on the next
// tool round-trip, i.e. within about a second.
//
// A TURN BOUNDARY ONLY COUNTS FOR A RETRYING ERROR (#1799), AND AN AGENT
// RESUME ONLY COUNTS FOR A TERMINAL ONE (#1858) — deliberately opposite
// phases, not one merged check. Which phases each retires is
// ClearedByTurnBoundary's and ClearedByAgentResume's decision respectively,
// not this function's — the Stop hook applies the identical
// ClearedByTurnBoundary rule through IngestTurnBoundary, and the two must not
// be able to drift. See those predicates for why each phase is included or
// excluded; in particular ClearedByAgentResume for why a resume-shaped event
// is not also given an early exit against a RETRYING error, which keeps its
// existing single exit through the turn-boundary bullet above.
//
// It is not hypothetical. In the committed 2-14_turn-aborted-by-error
// recording, claudecode writes `system`/`turn_duration` on the line IMMEDIATELY
// after the "API Error: …" epilogue, and both land in the same read pass — so
// without the distinction the failure was cleared inside the very pass that
// recorded it, and the session never went red at all. (Not a flicker: the
// tailer emits one snapshot per pass, so there is no intra-pass state for
// anything to observe.) Reproduce the ordering with:
//
//	jq -c '{t:.type, sub:.subtype, apiErr:.isApiErrorMessage}' \
//	  replaydata/agents/claudecode/scenarios/2-14_turn-aborted-by-error/recordings/*/transcript.jsonl
//
// RETURNS WHETHER IT ACTUALLY CLEARED THE ERROR (#1858 review finding). A
// clear on a Skip=true pass changes what STATE the session is in exactly the
// same way a session error ARRIVING on one does (applySkippedEvent's
// `parsed.SessionError != nil` block, next to its caller) — so it must mark
// that pass substantive or the detector's #329 short-circuit sits on the
// stale state until whatever transcript activity happens to follow next. An
// earlier version of this method had no return value, and applySkippedEvent
// independently RE-DERIVED "is this event about to clear a terminal error" by
// reading parsed.IsAgentResume and t.sessionError.ClearedByAgentResume()
// itself, one line before calling into this method through applyMetadata —
// the same two-field check written out twice, required to stay in lockstep
// by comment rather than by the compiler. Returning the verdict directly
// removes the second copy: the mutating call is the only place that knows
// whether it mutated.
func (t *TranscriptTailer) clearSessionErrorOnRecovery(parsed *ParsedEvent) bool {
	if t.sessionError == nil {
		return false
	}
	if parsed.StartsNewUserTurn() {
		t.sessionError = nil
		return true
	}
	if parsed.IsAgentResume && t.sessionError.ClearedByAgentResume() {
		t.sessionError = nil
		return true
	}
	if parsed.EventType == "turn_done" && t.sessionError.ClearedByTurnBoundary() {
		t.sessionError = nil
		return true
	}
	return false
}

// IngestTurnBoundary records that a turn ended, delivered out of band rather
// than read off the transcript — today the Stop hook, via
// SessionDetector.HandleStopHook (#1799). Broken out so an HTTP handler can
// update a session without driving the parser, exactly as IngestRateLimit is.
//
// IT APPLIES THE SAME CLEARING RULE AS THE TRANSCRIPT ARM, through the same
// predicate (ClearedByTurnBoundary). A Stop hook and the `turn_done` line it
// races describe ONE event, so a rule that differed between them would be
// decided by which arrived first — and the daemon has no control over that.
// #1799's first draft cleared unconditionally here and erased the terminal
// failures the transcript arm had just been taught to keep, through the other
// channel, on the same turn boundary, in the same change.
//
// WHY IT IS NEEDED AT ALL. The classifier's session_error rule is guarded on
// !HookTurnDone, but SignalTurnDone is consume-once, so HookTurnDone is true for
// exactly the one classify pass that consumed the hold — a ONE-PASS
// SUPPRESSION, not a clear. Without an equivalent clear in the tailer, a
// recoverable error suppressed on the hook's pass reappears on the next one:
// the spurious error → ready → error pair #1798 recorded and deferred to the
// first producer.
//
// WHAT IT IS NOT: a latch. HandleStopHook runs before the classify pass that
// tails the transcript, so on the common ordering this fires while the tailer
// has not yet read the error line — and the error recorded a moment later must
// stand, because this boundary describes the turn BEFORE it. The one-pass
// suppression is handled where it happens, in classifyAgentDone; see there.
//
// The caller (the metrics adapter) holds the per-tailer lock, mirroring
// IngestRateLimit.
func (t *TranscriptTailer) IngestTurnBoundary() {
	if t.sessionError.ClearedByTurnBoundary() {
		t.sessionError = nil
	}
}

// IngestRateLimit accepts an externally-sourced snapshot (the Claude Code
// statusline hook receiver calls this with each POST payload). Identical to
// the parser-driven path that runs inside applyMetadata; broken out so the
// HTTP handler can update a session without driving the parser.
func (t *TranscriptTailer) IngestRateLimit(snap *RateLimitSnapshot) {
	if snap == nil {
		return
	}
	t.ingestRateLimit(snap)
}

// ingestRateLimit updates the latest snapshot and appends to the rolling
// history when the reading has actually changed. Sample-on-change is critical
// for Claude Code's statusline path where the hook fires on every assistant
// message regardless of whether the rate-limit counters moved — a naive
// every-tick append would dilute the slope with zero-delta noise (issue #309).
//
// When a window's ResetsAt changes (the window rolled over and used_percent
// snapped back to zero), the pre-rollover slope no longer applies to the new
// window — the history is reset so the next forecast rebuilds from clean
// post-rollover samples. A brief "no forecast yet" gap is preferable to a
// nonsense projection that mixes two distinct windows.
func (t *TranscriptTailer) ingestRateLimit(snap *RateLimitSnapshot) {
	t.rateLimit = snap
	if t.rateLimitRolledOver(snap) {
		t.rateLimitHistory = nil
	}
	if t.rateLimitChanged(snap) {
		t.rateLimitHistory = append(t.rateLimitHistory, *snap)
		if len(t.rateLimitHistory) > rateLimitHistoryCap {
			t.rateLimitHistory = t.rateLimitHistory[len(t.rateLimitHistory)-rateLimitHistoryCap:]
		}
	}
}

// rateLimitChanged returns true when snap differs materially from the most
// recent history entry. Comparison is on (UsedPercent, WindowMinutes,
// ResetsAt) for every window — anything else (plan_type, credits) doesn't
// affect the forecast.
func (t *TranscriptTailer) rateLimitChanged(snap *RateLimitSnapshot) bool {
	if len(t.rateLimitHistory) == 0 {
		return true
	}
	prev := t.rateLimitHistory[len(t.rateLimitHistory)-1]
	if len(prev.Windows) != len(snap.Windows) {
		return true
	}
	for i := range prev.Windows {
		pw := prev.Windows[i]
		nw := snap.Windows[i]
		if pw.UsedPercent != nw.UsedPercent || pw.WindowMinutes != nw.WindowMinutes || pw.ResetsAt != nw.ResetsAt {
			return true
		}
	}
	return false
}

// rateLimitRolledOver returns true when any window's ResetsAt has advanced
// since the most recent history entry — the signal that the provider rolled
// over to a fresh quota window and previous slope data is stale.
func (t *TranscriptTailer) rateLimitRolledOver(snap *RateLimitSnapshot) bool {
	if len(t.rateLimitHistory) == 0 {
		return false
	}
	prev := t.rateLimitHistory[len(t.rateLimitHistory)-1]
	for i := range snap.Windows {
		if i >= len(prev.Windows) {
			break
		}
		if snap.Windows[i].ResetsAt > prev.Windows[i].ResetsAt {
			return true
		}
	}
	return false
}

// applyModelMetadata records the model name (with the [1m] extended-context
// suffix triggering a 1M context-window override) and an adapter-supplied
// context-window override.
func (t *TranscriptTailer) applyModelMetadata(parsed *ParsedEvent) {
	if parsed.ModelName != "" {
		if strings.Contains(parsed.ModelName, "[1m]") {
			t.contextWindowOverride = 1000000
		}
		t.metrics.ModelName = NormalizeModelName(parsed.ModelName)
	}
	if parsed.ContextWindow > 0 {
		t.contextWindowOverride = parsed.ContextWindow
	}
	if parsed.ContextUtilizationPct > 0 {
		t.reportedContextPct = parsed.ContextUtilizationPct
	}
	// AgentVersion is sticky: the transcript exposes it once (header line), so
	// keep the first non-empty value rather than letting later events blank it.
	if parsed.AgentVersion != "" && t.metrics.AgentVersion == "" {
		t.metrics.AgentVersion = parsed.AgentVersion
	}
}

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
	t.publishCostProvenance(prov)
}

// computeMetrics calculates messages per minute and elapsed time
func (t *TranscriptTailer) computeMetrics() {
	// One wall-clock read for the whole pass — computeBackgroundProcessMetrics
	// (via purgeExpiredBackgroundDeadlines) and the elapsed/recent-event-count
	// computation below it both need "now", and a pass with an open Monitor
	// task used to read it twice.
	currentTime := time.Now()

	// Cumulative cost/token aggregation must run regardless of whether any new
	// events were processed this pass — the tailer may have been rehydrated from
	// a ledger with a non-zero cumByModel and then polled with no new transcript
	// content (e.g., immediately after daemon restart before the agent produces
	// more output). Skipping this would return CumInputTokens=0 in that window.
	t.computeCumulativeTokens()

	// The sporadic markers (rate-limit, task estimate/summary/question) and
	// background-process bookkeeping all share the same "must run even on an
	// empty pass" property and live above the early-return guard below, so an
	// idle session still surfaces its last-known values.
	t.surfaceSporadicMetrics()
	t.computeBackgroundProcessMetrics(currentTime)

	if len(t.metrics.MessageHistory) == 0 {
		t.metrics.MessagesPerMinute = 0
		t.metrics.ElapsedSeconds = 0
		t.metrics.TotalEventCount = 0
		t.metrics.RecentEventCount = 0
		t.metrics.RecentEventWindowStart = time.Time{}
		return
	}

	latestTime := t.metrics.LastMessageAt
	if latestTime.IsZero() {
		latestTime = currentTime
	}

	if !t.metrics.SessionStartAt.IsZero() {
		t.metrics.ElapsedSeconds = int64(latestTime.Sub(t.metrics.SessionStartAt).Seconds())
	}

	t.metrics.TotalEventCount = int64(len(t.metrics.MessageHistory))
	t.computeRecentEventCount(currentTime)
	t.computeOpenToolCallMetrics()

	t.metrics.LastWasUserInterrupt = t.lastWasUserInterrupt
	t.metrics.LastWasToolDenial = t.lastWasToolDenial
	t.metrics.LastCWD = t.lastCWD
	t.metrics.LastAssistantText = t.lastAssistantText

	t.computeTaskSnapshotMetrics()

	// Token snapshot (latest turn — for context utilization display).
	t.metrics.InputTokens = t.inputTokens
	t.metrics.OutputTokens = t.outputTokens
	t.metrics.CacheReadTokens = t.cacheReadTokens
	t.metrics.CacheCreationTokens = t.cacheCreationTokens

	t.computeMessagesPerMinute(latestTime)
}

// surfaceSporadicMetrics copies onto t.metrics the fields that are populated
// out of band — a rate-limit snapshot from Claude Code's statusline hook, or
// task-estimate/summary/question markers — rather than derived from
// MessageHistory. Runs unconditionally so an idle session still surfaces its
// last-known values instead of flickering back to "no data yet" (issues
// #558, #738, #759).
func (t *TranscriptTailer) surfaceSporadicMetrics() {
	t.metrics.RateLimit = t.rateLimit
	if len(t.rateLimitHistory) > 0 {
		t.metrics.RateLimitHistory = append([]RateLimitSnapshot(nil), t.rateLimitHistory...)
	} else {
		t.metrics.RateLimitHistory = nil
	}

	t.metrics.TaskEstimate = t.lastTaskEstimate
	t.metrics.TaskEstimateBase = t.firstTaskEstimate

	t.metrics.TaskSummary = t.lastTaskSummary
	t.metrics.FirstUserText = t.firstUserText

	t.metrics.TaskQuestion = t.lastTaskQuestion
	t.metrics.PendingWaitingCue = t.lastPendingWaitingCue
	t.metrics.ExecutionConfidence = t.executionConfidence
	t.metrics.AwaySummary = t.lastAwaySummary
	t.metrics.PendingBackgroundAgentCount = t.lastPendingBackgroundAgentCount
	// Here rather than in computeMetrics for the same reason as the count
	// above: a pass that resumes a restored ledger at EOF reads no lines, and
	// computeMetrics returns early on it (issue #2184).
	t.metrics.OpenBackgroundAgentIDs = t.openBackgroundAgentIDs()

	// Surfaced HERE rather than in computeMetrics, and that placement is the
	// behaviour: computeMetrics returns early on a pass that read no new
	// transcript bytes, so an errored session polled while idle — which is
	// every poll between the failure and the user noticing it — would surface
	// a nil error and flip straight back out of StateError. This function runs
	// unconditionally, which is why the sporadic fields above live in it too.
	//
	// Copied verbatim rather than merged: the sticky field IS the current
	// verdict, including when it is nil because the clearing rule just fired.
	t.metrics.SessionError = t.sessionError
}

// purgeExpiredBackgroundDeadlines drops every clock-bound entry (a Claude
// Code Monitor task) whose deadline has passed from both openBackgroundProcs
// and openBackgroundDeadlines — the timeoutMs/ceiling release path from
// #1982's design ("release on the first of three events"), the other two
// being the terminal <task-notification> and an explicit
// KillShell/BashOutput termination, both handled unchanged in
// applyBackgroundProcessDeltas since #445. Runs every pass, including an
// empty one, for the same reason computeBackgroundProcessMetrics itself does:
// a restart must not resurrect an entry whose deadline elapsed while the
// daemon was down.
//
// now is the caller's single wall-clock read for the whole pass (computeMetrics'
// currentTime) rather than a fresh time.Now() here, so a pass with an open
// Monitor task doesn't read the clock twice. This path is live-only, like the
// lsof probe it stands beside: no fixture in replaydata carries a Monitor
// launch (triage's own `git grep -l "Monitor started" -- replaydata` returned
// nothing), so BackgroundProcessClockBound — and the HasLiveBackgroundProcess
// it feeds via applyBackgroundLiveness — is never exercised under replay,
// matching HasLiveBackgroundProcess's existing live-only contract.
func (t *TranscriptTailer) purgeExpiredBackgroundDeadlines(now time.Time) {
	if len(t.openBackgroundDeadlines) == 0 {
		return
	}
	for id, deadline := range t.openBackgroundDeadlines {
		if !now.Before(deadline) {
			delete(t.openBackgroundDeadlines, id)
			delete(t.openBackgroundProcs, id)
		}
	}
}

// computeBackgroundProcessMetrics surfaces background-process bookkeeping.
// Runs even on an empty pass: the open set can be rehydrated from the ledger
// after a daemon restart and must surface before any new transcript line
// arrives, so a still-running background process keeps holding the session
// `working`. See issue #445. now is threaded from computeMetrics' single
// per-pass wall-clock read; see purgeExpiredBackgroundDeadlines.
func (t *TranscriptTailer) computeBackgroundProcessMetrics(now time.Time) {
	t.purgeExpiredBackgroundDeadlines(now)
	t.metrics.BackgroundProcessCount = len(t.openBackgroundProcs)
	// BackgroundProcessClockBound is true while at least one open entry has
	// no probe path (a live Monitor task) — the daemon's applyBackgroundLiveness
	// reads this to assert liveness synchronously instead of spawning an
	// lsof/PID probe goroutine that has nothing to check. See issue #1982.
	t.metrics.BackgroundProcessClockBound = len(t.openBackgroundDeadlines) > 0
	if len(t.openBackgroundProcs) == 0 {
		t.metrics.BackgroundProcessOutputs = nil
		t.metrics.BackgroundProcessPIDs = nil
		return
	}
	outs := make([]string, 0, len(t.openBackgroundProcs))
	var pids []string
	for id, p := range t.openBackgroundProcs {
		switch {
		case p != "":
			// Adapter wrote an output file (Claude Code) — probed via lsof.
			outs = append(outs, p)
		case isAllDigits(id):
			// Adapter reports only a PID (Gemini CLI) — probed by signalling
			// the PID directly. See issue #661.
			pids = append(pids, id)
		}
	}
	slices.Sort(outs)
	slices.Sort(pids)
	t.metrics.BackgroundProcessOutputs = outs
	t.metrics.BackgroundProcessPIDs = pids
}

// computeRecentEventCount sets RecentEventWindowStart/RecentEventCount to the
// last five minutes (or since session start, whichever is later).
func (t *TranscriptTailer) computeRecentEventCount(currentTime time.Time) {
	fiveMinutesAgo := currentTime.Add(-5 * time.Minute)
	windowStart := fiveMinutesAgo
	if t.metrics.SessionStartAt.After(fiveMinutesAgo) {
		windowStart = t.metrics.SessionStartAt
	}
	t.metrics.RecentEventWindowStart = windowStart

	recentEventCount := int64(0)
	for _, msg := range t.metrics.MessageHistory {
		if msg.Timestamp.After(windowStart) || msg.Timestamp.Equal(windowStart) {
			recentEventCount++
		}
	}
	t.metrics.RecentEventCount = recentEventCount
}

// computeOpenToolCallMetrics derives the open-tool-call fields directly from
// the id-keyed map — the only source of truth. See the openToolCalls field
// comment for history (#102, #114, #117).
func (t *TranscriptTailer) computeOpenToolCallMetrics() {
	openCalls := len(t.openToolCalls)
	t.metrics.OpenToolCallCount = openCalls
	t.metrics.HasOpenToolCall = openCalls > 0
	names := make([]string, 0, openCalls)
	for _, name := range t.openToolCalls {
		names = append(names, name)
	}
	t.metrics.LastOpenToolNames = names
	t.metrics.TranscriptPermissionPending = len(t.openPermissions) > 0
}

// computeTaskSnapshotMetrics mirrors the running task list onto metrics,
// using a non-nil empty slice (not nil) once tasks have existed this session
// so MergeMetrics reads "no tasks" rather than "no data yet" and resurrects a
// stale pre-prune list in the session record forever. See issue #615.
func (t *TranscriptTailer) computeTaskSnapshotMetrics() {
	switch {
	case len(t.tasks) > 0:
		t.metrics.Tasks = append([]Task(nil), t.tasks...)
	case t.taskSeq > 0:
		t.metrics.Tasks = []Task{}
	default:
		t.metrics.Tasks = nil
	}
}

// computeMessagesPerMinute applies the sliding window for messages-per-minute
// (trimming MessageHistory to the window as a side effect) given the current
// pass's latest message time.
func (t *TranscriptTailer) computeMessagesPerMinute(latestTime time.Time) {
	legacyWindowStart := latestTime.Add(-t.windowSize)
	messageCount := 0
	filteredHistory := make([]MessageEvent, 0, len(t.metrics.MessageHistory))
	for _, msg := range t.metrics.MessageHistory {
		if msg.Timestamp.After(legacyWindowStart) || msg.Timestamp.Equal(legacyWindowStart) {
			filteredHistory = append(filteredHistory, msg)
			messageCount++
		}
	}
	t.metrics.MessageHistory = filteredHistory

	if messageCount == 0 {
		t.metrics.MessagesPerMinute = 0
		return
	}
	if len(filteredHistory) <= 1 {
		t.metrics.MessagesPerMinute = float64(messageCount) / t.windowSize.Minutes()
		return
	}
	timeSpan := latestTime.Sub(filteredHistory[0].Timestamp)
	if timeSpan > 0 {
		t.metrics.MessagesPerMinute = float64(messageCount) / timeSpan.Minutes()
	} else {
		t.metrics.MessagesPerMinute = float64(messageCount)
	}
}

// isAllDigits reports whether s is a non-empty run of ASCII digits — the shape
// of a PID-keyed open background process (Gemini CLI), as opposed to an
// alphanumeric background shell id (Claude Code). See issue #661.
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// computeContextUtilization calculates context utilization percentage and pressure level.
//
// Note on ContextWindowUnknown: we deliberately do NOT clear the flag in the
// early-return path. A pre-tokens pass would otherwise transiently set it to
// false on every TailAndProcess call, producing flicker between
// `unknown=true` (after computation) and `unknown=false` (before). The flag
// is only set or cleared in branches that actually computed a window, so the
// last "real" answer is sticky. MergeMetrics also prefers the older true
// value over a fresh false (defense in depth).
// ComputeContextUtilization calculates context utilization metrics from model
// name, total tokens, capacity manager, and an optional context window override.
func ComputeContextUtilization(modelName string, totalTokens int64, capacityMgr *capacity.CapacityManager, contextWindowOverride int64) (contextWindow int64, utilization float64, pressure string, unknown bool) {
	if totalTokens == 0 || modelName == "" {
		return 0, 0.0, "unknown", false
	}

	var effectiveContextWindow int64

	if contextWindowOverride > 0 {
		effectiveContextWindow = contextWindowOverride
	}

	if effectiveContextWindow <= 0 && capacityMgr != nil {
		effectiveContextWindow = capacityMgr.GetModelCapacity(modelName).ContextWindow
	}

	if effectiveContextWindow <= 0 {
		return 0, 0, "unknown", true
	}

	utilizationPercentage := (float64(totalTokens) / float64(effectiveContextWindow)) * 100

	return effectiveContextWindow, utilizationPercentage, pressureLevelFor(utilizationPercentage), false
}

func (t *TranscriptTailer) computeContextUtilization() {
	// An agent that reports its fill only as a percentage (Kiro V3, #513)
	// has no tokens and no window to divide; its own figure is the answer.
	// The window stays unset rather than invented, and ContextWindowUnknown
	// is left alone, as the early return below does.
	if t.metrics.TotalTokens == 0 && t.reportedContextPct > 0 {
		t.metrics.ContextUtilization = t.reportedContextPct
		t.metrics.PressureLevel = pressureLevelFor(t.reportedContextPct)
		return
	}
	if t.metrics.TotalTokens == 0 || t.metrics.ModelName == "" {
		t.metrics.ContextUtilization = 0.0
		t.metrics.PressureLevel = "unknown"
		return
	}
	window, utilPct, pressure, unknown := ComputeContextUtilization(
		t.metrics.ModelName, t.metrics.TotalTokens, t.capacityMgr, t.contextWindowOverride,
	)
	t.metrics.ContextWindow = window
	t.metrics.ContextUtilization = utilPct
	t.metrics.PressureLevel = pressure
	t.metrics.ContextWindowUnknown = unknown
}
