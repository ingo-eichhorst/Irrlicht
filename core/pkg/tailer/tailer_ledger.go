package tailer

import (
	"maps"
	"time"
)

// GetLedgerState returns the durable accumulation state of the tailer so it
// can be persisted to disk and rehydrated after a daemon restart.
func (t *TranscriptTailer) GetLedgerState() LedgerState {
	s := LedgerState{
		SchemaVersion:               LedgerSchemaVersion,
		LastOffset:                  t.lastOffset,
		ResumeFingerprint:           t.resumeFingerprint,
		CumProviderCostUSD:          t.cumProviderCostUSD,
		ProviderCostSeen:            t.providerCostSeen,
		ModelName:                   t.metrics.ModelName,
		AgentVersion:                t.metrics.AgentVersion,
		LastEventType:               t.metrics.LastEventType,
		LastAssistantText:           t.lastAssistantText,
		PendingWaitingCue:           t.lastPendingWaitingCue,
		PendingBackgroundAgentCount: t.lastPendingBackgroundAgentCount,
	}
	if len(t.cumByModel) > 0 {
		// Direct assignment is safe: the caller JSON-marshals immediately
		// while holding the per-tailer lock, so TailAndProcess cannot run
		// concurrently and mutate the map during the marshal.
		s.CumByModel = t.cumByModel
	}
	if pp, ok := t.parser.(ParserStateProvider); ok {
		pl := pp.GetParserLedger()
		s.ParserState = &pl
	}
	if len(t.tasks) > 0 {
		s.Tasks = append([]Task(nil), t.tasks...)
	}
	s.TaskSeq = t.taskSeq
	if len(t.pendingTaskCreates) > 0 {
		ptc := make(map[string]string, len(t.pendingTaskCreates))
		maps.Copy(ptc, t.pendingTaskCreates)
		s.PendingTaskCreates = ptc
	}
	if len(t.openBackgroundProcs) > 0 {
		bp := make(map[string]string, len(t.openBackgroundProcs))
		maps.Copy(bp, t.openBackgroundProcs)
		s.BackgroundProcs = bp
	}
	if len(t.openBackgroundDeadlines) > 0 {
		bd := make(map[string]int64, len(t.openBackgroundDeadlines))
		for id, deadline := range t.openBackgroundDeadlines {
			bd[id] = deadline.Unix()
		}
		s.BackgroundDeadlines = bd
	}
	if len(t.pendingBashPolls) > 0 {
		pp := make(map[string]string, len(t.pendingBashPolls))
		maps.Copy(pp, t.pendingBashPolls)
		s.PendingBashPolls = pp
	}
	s.OpenBackgroundAgents = t.openBackgroundAgentIDs()
	s.BackgroundAgentLaunchedThisTurn = t.backgroundAgentLaunchedThisTurn
	s.TurnEndCountSeen = t.turnEndCountSeen
	// Estimate pointers are only ever reassigned (fresh allocations from
	// ScanTaskEstimate), never mutated in place, so direct assignment is
	// safe under the same marshal-while-locked guarantee as CumByModel.
	s.LastTaskEstimate = t.lastTaskEstimate
	s.FirstTaskEstimate = t.firstTaskEstimate
	s.LastTaskSummary = t.lastTaskSummary
	s.FirstUserText = t.firstUserText
	s.LastTaskQuestion = t.lastTaskQuestion
	// The sticky session-level failure, so a daemon restart keeps an errored
	// session red (#1815). Assigned unconditionally — including when it is nil,
	// which is how the clearing rule says "recovered" — under the same
	// reassigned-never-mutated argument as the estimate pointers above.
	s.SessionError = t.sessionError
	// The title with its kind (#2210), reassigned by applySessionTitle and
	// never mutated in place, like the estimate pointers above.
	s.SessionTitle = t.sessionTitle
	// A fresh copy, never a pointer at the live accumulator the next pass
	// mutates. Omitted until a message has been scored.
	if t.executionConfidence.Messages > 0 {
		acc := t.executionConfidence
		s.ExecutionConfidence = &acc
	}
	return s
}

// SetLedgerState rehydrates accumulation state from a previously persisted
// ledger. Must be called before the first TailAndProcess; a no-op if the
// tailer has already processed any lines.
func (t *TranscriptTailer) SetLedgerState(s LedgerState) {
	if t.lastOffset != 0 {
		return
	}
	t.lastOffset = s.LastOffset
	// Zero (a pre-#1104 ledger, which simply lacks the field) means "unknown",
	// so the first post-restart pass resumes at the offset as it always has and
	// re-anchors itself afterwards.
	t.resumeFingerprint = s.ResumeFingerprint
	t.restoreCumByModel(s.CumByModel)
	t.cumProviderCostUSD = s.CumProviderCostUSD
	t.providerCostSeen = s.providerCostSeen()
	if s.ModelName != "" {
		t.metrics.ModelName = s.ModelName
	}
	if s.AgentVersion != "" {
		t.metrics.AgentVersion = s.AgentVersion
	}
	// Restore the classification anchor: a resume-at-EOF pass processes no
	// events, and IsAgentDone needs the pre-restart event type to recognise
	// a finished turn (issue #649).
	if s.LastEventType != "" {
		t.metrics.LastEventType = s.LastEventType
	}
	// Restore the question text the same way: a resume-at-EOF pass would
	// otherwise leave it empty and IsWaitingForUserInput would mis-classify a
	// persisted `waiting` turn as `ready` (issue #705). Set both — t.metrics
	// directly so the value survives computeMetrics' empty-MessageHistory early
	// return on this resume-at-EOF pass (which skips the lastAssistantText
	// copy), and the private field so it stays the source of truth for the next
	// ledger write and for computeMetrics on later passes that carry new lines.
	if s.LastAssistantText != "" {
		t.lastAssistantText = s.LastAssistantText
		t.metrics.LastAssistantText = s.LastAssistantText
	}
	// Restore the full-text waiting-cue signal the same way (issue #1150) so a
	// resume-at-EOF pass keeps a beyond-tail cue/question session `waiting`.
	// surfaceSporadicMetrics republishes it onto t.metrics every pass (above
	// computeMetrics' empty-history early return), so only the private field
	// needs restoring — unlike LastAssistantText above, whose t.metrics copy
	// lives below that early return.
	t.lastPendingWaitingCue = s.PendingWaitingCue
	// Restore the background-agent hold: a resume-at-EOF pass reads no
	// turn_duration, so without this the #1037 guard goes inert on every
	// restart and the parent flips `ready` while agents are still running
	// (issue #1076). Only the private field needs setting — unlike
	// LastAssistantText above, surfaceSporadicMetrics copies it onto
	// t.metrics on every pass, above computeMetrics' empty-MessageHistory
	// early return.
	t.lastPendingBackgroundAgentCount = s.PendingBackgroundAgentCount
	t.restoreParserState(s.ParserState)
	if len(s.Tasks) > 0 {
		t.tasks = append([]Task(nil), s.Tasks...)
	}
	// Restore the provisional-ID counter from the persisted value, falling
	// back to len(Tasks) only for pre-#615 ledgers that didn't carry TaskSeq.
	// len(Tasks) alone understates the counter once completed batches have
	// been pruned, desyncing every later TaskCreate from Claude's monotonic
	// numbering (issue #615).
	t.taskSeq = max(s.TaskSeq, len(t.tasks))
	restoreStringMap(&t.pendingTaskCreates, s.PendingTaskCreates)
	restoreStringMap(&t.openBackgroundProcs, s.BackgroundProcs)
	t.restoreBackgroundDeadlines(s.BackgroundDeadlines)
	restoreStringMap(&t.pendingBashPolls, s.PendingBashPolls)
	// Only the private set: surfaceSporadicMetrics publishes it every pass,
	// above computeMetrics' empty-history early return (issue #2184).
	t.addOpenBackgroundAgents(s.OpenBackgroundAgents)
	t.backgroundAgentLaunchedThisTurn = s.BackgroundAgentLaunchedThisTurn
	t.turnEndCountSeen = s.TurnEndCountSeen
	t.lastTaskEstimate = s.LastTaskEstimate
	t.firstTaskEstimate = s.FirstTaskEstimate
	t.lastTaskSummary = s.LastTaskSummary
	t.firstUserText = s.FirstUserText
	t.lastTaskQuestion = s.LastTaskQuestion
	// Restore the sticky session-level failure so a resume-at-EOF pass keeps an
	// errored session in StateError instead of settling it green (#1815).
	//
	// Only the private field, deliberately — surfaceSporadicMetrics copies it
	// onto t.metrics on EVERY pass, above computeMetrics' empty-MessageHistory
	// early return, exactly as it does for lastPendingWaitingCue and
	// lastPendingBackgroundAgentCount above. LastAssistantText is the one field
	// here that also needs the t.metrics half, because its copy lives BELOW that
	// early return; writing t.metrics.SessionError here as well would add a
	// second writer to a slot surfaceSporadicMetrics already owns.
	t.sessionError = s.SessionError
	// Only the private field, for the same reason: surfaceSporadicMetrics
	// republishes the title every pass. Restoring the kind is what keeps a
	// custom title ahead of the next ai-title after a restart (#2210).
	t.sessionTitle = s.SessionTitle
	// Only the private field: surfaceSporadicMetrics republishes it onto
	// t.metrics every pass, above computeMetrics' empty-history early return,
	// exactly like lastPendingWaitingCue (issue #737).
	if s.ExecutionConfidence != nil {
		t.executionConfidence = *s.ExecutionConfidence
	}
}

// restoreCumByModel deep-copies a persisted per-model usage breakdown into
// the tailer's live map so it doesn't alias the caller's.
func (t *TranscriptTailer) restoreCumByModel(m map[string]*UsageBreakdown) {
	if len(m) == 0 {
		return
	}
	t.cumByModel = make(map[string]*UsageBreakdown, len(m))
	for k, v := range m {
		if v != nil {
			copied := *v
			t.cumByModel[k] = &copied
		}
	}
}

// restoreParserState hands a persisted parser ledger back to a stateful
// parser, if it implements ParserStateProvider.
func (t *TranscriptTailer) restoreParserState(ps *ParserLedger) {
	if ps == nil {
		return
	}
	if pp, ok := t.parser.(ParserStateProvider); ok {
		pp.SetParserLedger(*ps)
	}
}

// restoreBackgroundDeadlines rehydrates the clock-bound subset of
// openBackgroundProcs — Claude Code Monitor tasks — after restoreStringMap has
// already restored the process set itself; must be called after that
// restoration. Persisted deadlines round-trip as Unix seconds.
//
// A clock-bound entry from a ledger written before #1982, or from a restart
// that raced the deadline write, has no persisted deadline. Reading that
// absence as "already expired" would purge the entry on the very next
// restart and silently reinstate #1982's bug for a Monitor task that was
// still genuinely running — so it is instead seeded a fresh
// monitorPersistentHoldCeiling window from restore time, the same
// generous-by-default choice #1982's own persistent-Monitor ceiling makes.
//
// A restored entry is identified as clock-bound the same way
// computeBackgroundProcessMetrics's per-pass switch does: an empty output
// path AND a non-numeric id (an empty path with a numeric id is Gemini CLI's
// PID-only shape, never clock-bound). See issue #1982.
func (t *TranscriptTailer) restoreBackgroundDeadlines(persisted map[string]int64) {
	if len(t.openBackgroundProcs) == 0 {
		return
	}
	now := time.Now()
	for id, path := range t.openBackgroundProcs {
		if path != "" || isAllDigits(id) {
			continue
		}
		if sec, ok := persisted[id]; ok {
			t.openBackgroundDeadlines[id] = time.Unix(sec, 0)
			continue
		}
		t.openBackgroundDeadlines[id] = now.Add(monitorPersistentHoldCeiling)
	}
}

// restoreStringMap deep-copies src into a freshly allocated map assigned to
// *dst, leaving *dst untouched when src is empty. Shared by SetLedgerState's
// three identically-shaped string-to-string ledger maps.
func restoreStringMap(dst *map[string]string, src map[string]string) {
	if len(src) == 0 {
		return
	}
	*dst = make(map[string]string, len(src))
	maps.Copy(*dst, src)
}

// providerCostSeen reads LedgerState.ProviderCostSeen. A pre-#2061 ledger has
// no such field; for it, a positive provider cost is evidence enough that a
// provider-cost turn was counted.
func (s LedgerState) providerCostSeen() bool {
	return s.ProviderCostSeen || s.CumProviderCostUSD > 0
}
