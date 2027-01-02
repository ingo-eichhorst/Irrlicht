package session

// MaxPassEventTypes bounds PassEventTypes, in the tailer that fills it and on
// the decision-trace line that collects it, so the first pass over a long
// transcript — every line of it is new — cannot write one enormous trace
// line. The newest are kept: they are the ones the pass's verdict reads.
const MaxPassEventTypes = 64

// MergeMetrics merges new metrics with old, preserving old values when new are zero/empty.
func MergeMetrics(newM, oldM *SessionMetrics) *SessionMetrics {
	if newM == nil {
		return oldM
	}
	if oldM == nil {
		return newM
	}
	merged := newMergedMetrics(newM)
	carryForwardScalarFields(merged, oldM)
	carryForwardCumulativeCounters(merged, oldM)
	carryForwardOverlayState(merged, oldM)
	carryForwardModelLimits(merged, oldM)
	return merged
}

// carryForwardModelLimits keeps the limits that are for the model the session has
// after this pass, so a limit is gone in the pass that sees another model. It reads
// merged.ModelName, so it runs after carryForwardScalarFields.
func carryForwardModelLimits(merged, oldM *SessionMetrics) {
	for _, l := range oldM.ModelLimits {
		if l.IsFor(merged.ModelName) {
			merged.ModelLimits = append(merged.ModelLimits, l)
		}
	}
}

// newMergedMetrics copies the fields a fresh tailer pass always recomputes
// verbatim from newM. Fields not listed here are deliberately left at their
// zero value: LastCWD, PermissionPending, HookTurnDone, IdlePromptPending,
// SawUserBlockingToolClosedThisPass, OpenToolStalled and CompactInProgress are
// per-pass overlay/transient signals that the detector (re-)sets fresh after
// each merge, so carrying stale values here would be a bug, not a convenience.
func newMergedMetrics(newM *SessionMetrics) *SessionMetrics {
	return &SessionMetrics{
		ElapsedSeconds:       newM.ElapsedSeconds,
		TotalTokens:          newM.TotalTokens,
		ModelName:            newM.ModelName,
		AgentVersion:         newM.AgentVersion,
		ContextWindow:        newM.ContextWindow,
		ContextUtilization:   newM.ContextUtilization,
		PressureLevel:        newM.PressureLevel,
		ContextWindowUnknown: newM.ContextWindowUnknown,
		HasOpenToolCall:      newM.HasOpenToolCall,
		OpenToolCallCount:    newM.OpenToolCallCount,
		OpenSubagents:        newM.OpenSubagents,
		// Recomputed every pass, and "" is a real verdict (the evidence is gone
		// after a model change), so it is copied verbatim too (#2011).
		BillingArrangement: newM.BillingArrangement,
		TranscriptProvider: newM.TranscriptProvider,
		// PendingBackgroundAgentCount is already sticky one layer down (the
		// tailer carries the last-observed value across passes with no fresh
		// turn_duration event), and 0 is a legitimate, must-not-be-overridden
		// "none pending" verdict — so it's copied verbatim, like
		// BackgroundProcessCount, with no zero-carry-forward here.
		PendingBackgroundAgentCount: newM.PendingBackgroundAgentCount,
		// Sticky in the tailer like the count above, and an empty set is a
		// real "none open" verdict, so it is copied verbatim too (#2184).
		OpenBackgroundAgentIDs: newM.OpenBackgroundAgentIDs,
		// Recomputed by the tailer every pass, and false is a real verdict.
		BackgroundAgentLaunchedThisTurn: newM.BackgroundAgentLaunchedThisTurn,
		// Background-process fields are recomputed from the transcript every
		// pass (count + output paths + PIDs) — copy the new values verbatim.
		// HasLiveBackgroundProcess is set by the detector's probe *after* this
		// merge, so newM always carries its zero value here.
		BackgroundProcessCount:      newM.BackgroundProcessCount,
		BackgroundProcessOutputs:    newM.BackgroundProcessOutputs,
		BackgroundProcessPIDs:       newM.BackgroundProcessPIDs,
		BackgroundProcessClockBound: newM.BackgroundProcessClockBound,
		HasLiveBackgroundProcess:    newM.HasLiveBackgroundProcess,
		LastEventType:               newM.LastEventType,
		LastOpenToolNames:           newM.LastOpenToolNames,
		LastWasUserInterrupt:        newM.LastWasUserInterrupt,
		LastWasToolDenial:           newM.LastWasToolDenial,
		EstimatedCostUSD:            newM.EstimatedCostUSD,
		EstimatedCO2Grams:           newM.EstimatedCO2Grams,
		CO2Tier:                     newM.CO2Tier,
		LastAssistantText:           newM.LastAssistantText,
		LastTextAsks:                newM.LastTextAsks,
		TaskSummary:                 newM.TaskSummary,
		IntentHeadline:              newM.IntentHeadline,
		QuestionHeadline:            newM.QuestionHeadline,
		PendingQuestionMarker:       newM.PendingQuestionMarker,
		PendingWaitingCue:           newM.PendingWaitingCue,
		// Recomputed from the transcript every pass (the tailer derives it
		// from unmatched permission request ids), so it is copied verbatim —
		// and MUST be copied at all: this allowlist silently drops any field
		// it omits, and omitting this one meant the transcript-tier permission
		// rule could never fire live. Replay carries the field through its own
		// converter, so the parser, classifier and replay-fixture suites were
		// all green while live behaviour was broken (#1256).
		TranscriptPermissionPending: newM.TranscriptPermissionPending,
		PermissionMode:              newM.PermissionMode,
		SessionTitle:                newM.SessionTitle, // verbatim, empty included: the tailer owns the title's clearing rule (#2210)
		SubagentCompletions:         newM.SubagentCompletions,
		AppliedTaskDeltas:           newM.AppliedTaskDeltas,
		CumInputTokens:              newM.CumInputTokens,
		CumOutputTokens:             newM.CumOutputTokens,
		CumCacheReadTokens:          newM.CumCacheReadTokens,
		CumCacheCreationTokens:      newM.CumCacheCreationTokens,
		CompletedTurns:              newM.CompletedTurns,
		UserTurns:                   newM.UserTurns,
		CacheBloat:                  newM.CacheBloat,
		CacheBloatTooltip:           newM.CacheBloatTooltip,
		CacheBloatExplanation:       newM.CacheBloatExplanation,
		Tasks:                       newM.Tasks,
		NoSubstantiveActivity:       newM.NoSubstantiveActivity,
		SawManualCompactBoundary:    newM.SawManualCompactBoundary,
		SawMidPassTurnBoundary:      newM.SawMidPassTurnBoundary,
		RateLimit:                   newM.RateLimit,
		RateLimitForecastEta:        newM.RateLimitForecastEta,
		TaskEstimate:                newM.TaskEstimate,
		TaskCompletionEta:           newM.TaskCompletionEta,
		// The tailer recomputes this every pass from its own sticky state and
		// owns the clearing rule, so newM's value — nil included — is the
		// current verdict and is copied verbatim (#1798). It MUST be listed:
		// this allowlist silently drops any field it omits, which is how
		// TranscriptPermissionPending above came to be computed correctly and
		// thrown away on the only path that mattered. Deliberately NOT in
		// carryForwardOverlayState — see the field's own comment for why a
		// carry-forward would make the error unclearable.
		SessionError: newM.SessionError,

		// Per-pass, so newM's value is this pass's and is copied verbatim. It
		// is listed for the reason TranscriptPermissionPending is: a field
		// this allowlist omits never reaches the classify pass live (#2205).
		TranscriptPermissionResolvedThisPass: newM.TranscriptPermissionResolvedThisPass,
		// Per-pass, copied verbatim for the same reason; the --record decision
		// trace (#2222) reads them off the merged metrics.
		PassEventTypes: newM.PassEventTypes,
		PassEventCount: newM.PassEventCount,
		// Per-pass too; the numbers-only gate judges the merged metrics (#2372).
		PassCWDs: newM.PassCWDs,

		PassAccess: newM.PassAccess,

		// Copied verbatim, nil included: every metrics path republishes the
		// whole accumulator each pass (the tailer from its sticky state, the
		// opencode/hermes store folds from a full re-fold), so newM's value is
		// the current verdict, never "not observed this pass" (#737).
		ExecutionConfidence:        newM.ExecutionConfidence,
		ExecutionConfidenceLow:     newM.ExecutionConfidenceLow,
		ExecutionConfidenceTooltip: newM.ExecutionConfidenceTooltip,

		// Cost and token provenance (#2061): every metrics path republishes
		// it whole each pass, so newM's value is current. The carry-forward
		// helpers below move it together with the cost or token values it
		// describes when those are carried from oldM instead.
		PricingSource:    newM.PricingSource,
		UnpricedModels:   newM.UnpricedModels,
		TokensUnobserved: newM.TokensUnobserved,
		UsageCoverage:    newM.UsageCoverage,
	}
}

// KeepFinishedTurn puts back what old knows of the session's last turn when m
// is a merge of old with a reading that holds no event at all, and does nothing
// otherwise. MergeMetrics copies these fields from the reading as they are,
// because "empty" is an answer when the reader has followed the session. A
// reader that has just been opened on the session's next transcript segment has
// not, so its "empty" would erase the question the user still has to answer
// (#2334).
//
// Only a finished turn is kept. A segment that begins in the middle of a turn
// is read as it always was.
func (m *SessionMetrics) KeepFinishedTurn(old *SessionMetrics) {
	if m == nil || old == nil || m.LastEventType != "" || old.LastEventType != "turn_done" {
		return
	}
	m.LastEventType = old.LastEventType
	m.LastAssistantText = old.LastAssistantText
	m.LastTextAsks = old.LastTextAsks
	m.QuestionHeadline = old.QuestionHeadline
	m.PendingQuestionMarker = old.PendingQuestionMarker
	m.PendingWaitingCue = old.PendingWaitingCue
	m.SessionError = old.SessionError
	m.TaskSummary = old.TaskSummary
	m.IntentHeadline = old.IntentHeadline
	m.TaskEstimate = old.TaskEstimate
	m.TaskCompletionEta = old.TaskCompletionEta
	m.ExecutionConfidence = old.ExecutionConfidence
	m.ExecutionConfidenceLow = old.ExecutionConfidenceLow
	m.ExecutionConfidenceTooltip = old.ExecutionConfidenceTooltip
}

// carryForwardScalarFields preserves single-value measurements from oldM
// when merged's copy of newM reads as "not observed this pass" (zero,
// empty, or "unknown") rather than a real freshly computed value.
func carryForwardScalarFields(merged, oldM *SessionMetrics) {
	carryForwardContextFields(merged, oldM)
	carryForwardCoreMeasurements(merged, oldM)
	carryForwardCostFields(merged, oldM)
	carryForwardIdentityFields(merged, oldM)
}

// carryForwardContextFields preserves ContextWindow and the
// ContextWindowUnknown verdict that depends on it. Order matters:
// ContextWindowUnknown's carry-forward is conditioned on ContextWindow still
// reading as unset after its own carry-forward runs.
func carryForwardContextFields(merged, oldM *SessionMetrics) {
	if merged.ContextWindow == 0 && oldM.ContextWindow > 0 {
		merged.ContextWindow = oldM.ContextWindow
	}
	// Preserve a previously-known "unknown context" verdict over a fresh
	// false — pre-token TailAndProcess passes leave the flag at its zero
	// value, and we don't want the UI to flip the tentative bar off and
	// on between passes. The flag goes back to false only when the next
	// real computation produces a known window.
	if !merged.ContextWindowUnknown && oldM.ContextWindowUnknown && merged.ContextWindow == 0 {
		merged.ContextWindowUnknown = oldM.ContextWindowUnknown
	}
}

// carryForwardCoreMeasurements preserves the elapsed-time/token/model/
// pressure fields computed on (almost) every pass.
func carryForwardCoreMeasurements(merged, oldM *SessionMetrics) {
	if merged.ElapsedSeconds == 0 && oldM.ElapsedSeconds > 0 {
		merged.ElapsedSeconds = oldM.ElapsedSeconds
	}
	if merged.TotalTokens == 0 && oldM.TotalTokens > 0 {
		merged.TotalTokens = oldM.TotalTokens
	}
	if (merged.ModelName == "" || merged.ModelName == "unknown") && oldM.ModelName != "" && oldM.ModelName != "unknown" {
		merged.ModelName = oldM.ModelName
	}
	if merged.ContextUtilization == 0 && oldM.ContextUtilization > 0 {
		merged.ContextUtilization = oldM.ContextUtilization
	}
	if (merged.PressureLevel == "" || merged.PressureLevel == "unknown") && oldM.PressureLevel != "" && oldM.PressureLevel != "unknown" {
		merged.PressureLevel = oldM.PressureLevel
	}
}

// carryForwardCostFields preserves the cost/CO2 estimates.
func carryForwardCostFields(merged, oldM *SessionMetrics) {
	if merged.EstimatedCostUSD == 0 && oldM.EstimatedCostUSD > 0 {
		merged.EstimatedCostUSD = oldM.EstimatedCostUSD
		// The provenance describes the number shown, so it travels with it
		// (#2061): an old cost labelled with this pass's (empty) source would
		// read as priced from nothing.
		merged.PricingSource = oldM.PricingSource
		merged.UnpricedModels = oldM.UnpricedModels
	}
	// The coverage is a static per-adapter declaration; a pass from a path
	// that did not stamp it has not withdrawn it.
	if merged.UsageCoverage == nil && oldM.UsageCoverage != nil {
		merged.UsageCoverage = oldM.UsageCoverage
	}
	if merged.EstimatedCO2Grams == 0 && oldM.EstimatedCO2Grams > 0 {
		merged.EstimatedCO2Grams = oldM.EstimatedCO2Grams
		merged.CO2Tier = oldM.CO2Tier
	}
}

// carryForwardIdentityFields preserves session-identity fields that are
// typically only observed once (e.g. in the transcript header) and must
// survive the many markerless passes that follow.
func carryForwardIdentityFields(merged, oldM *SessionMetrics) {
	if merged.PermissionMode == "" && oldM.PermissionMode != "" {
		merged.PermissionMode = oldM.PermissionMode
	}
	// AgentVersion appears once in the transcript header — carry it across the
	// many markerless passes that follow, exactly like ModelName.
	if merged.AgentVersion == "" && oldM.AgentVersion != "" {
		merged.AgentVersion = oldM.AgentVersion
	}
}

// carryForwardCumulativeCounters preserves the cumulative token/turn
// counters across passes that didn't recompute them — their zero value
// means "not observed this pass", not "reset to zero".
func carryForwardCumulativeCounters(merged, oldM *SessionMetrics) {
	carried := carryCount(&merged.CumInputTokens, oldM.CumInputTokens)
	carried = carryCount(&merged.CumOutputTokens, oldM.CumOutputTokens) || carried
	carried = carryCount(&merged.CumCacheReadTokens, oldM.CumCacheReadTokens) || carried
	carried = carryCount(&merged.CumCacheCreationTokens, oldM.CumCacheCreationTokens) || carried
	// A carried count keeps the caveat it was published with (#2061): old
	// tokens with this pass's "all observed" would read as complete.
	if carried && oldM.TokensUnobserved {
		merged.TokensUnobserved = true
	}
	// CompletedTurns is incremented by the detector on the SessionState *after*
	// this merge; the tailer never sets it, so newM always carries 0. Carry the
	// accumulated count forward or every pass would reset it to zero.
	if merged.CompletedTurns == 0 && oldM.CompletedTurns > 0 {
		merged.CompletedTurns = oldM.CompletedTurns
	}
	// UserTurns is cumulative in its source (the tailer, the opencode re-fold),
	// so newM's value is current whenever it is non-zero. A zero is a source
	// that has read no user turn, and the old value is kept, as for the
	// token counters above.
	if merged.UserTurns == 0 && oldM.UserTurns > 0 {
		merged.UserTurns = oldM.UserTurns
	}
}

// carryCount keeps old in *merged when merged reads 0 ("not observed this
// pass") and old is a real count, and reports whether it did.
func carryCount(merged *int64, old int64) bool {
	if *merged == 0 && old > 0 {
		*merged = old
		return true
	}
	return false
}

// carryForwardOverlayState preserves detector-set overlay signals (the
// cache-bloat verdict, the task list, and rate-limit snapshots) across
// passes that didn't recompute them. TaskEstimate/TaskCompletionEta are
// deliberately excluded: see the comment at their use site below.
func carryForwardOverlayState(merged, oldM *SessionMetrics) {
	// CacheBloat / CacheBloatTooltip / CacheBloatExplanation are overlay flags
	// set by the detector on turn boundaries (newM never carries them). Keep
	// the last verdict sticky across mid-turn passes so the glyph doesn't
	// flicker; the detector overwrites it on the next turn boundary.
	if !merged.CacheBloat && oldM.CacheBloat {
		merged.CacheBloat = oldM.CacheBloat
		merged.CacheBloatTooltip = oldM.CacheBloatTooltip
		merged.CacheBloatExplanation = oldM.CacheBloatExplanation
	}
	// nil Tasks = "no data yet"; non-nil empty slice = "no tasks" — overwrite only for the latter.
	if merged.Tasks == nil && oldM.Tasks != nil {
		merged.Tasks = oldM.Tasks
	}
	// Rate-limit snapshots arrive sporadically — preserve the previous one
	// across passes that didn't observe a fresh sample. A Copilot reading goes,
	// with its forecast, in the pass that no longer finds Copilot paying, and any
	// reading goes in the pass that finds the transcript on another provider.
	if ReadingFits(oldM.RateLimit, merged) {
		if merged.RateLimit == nil && oldM.RateLimit != nil {
			merged.RateLimit = oldM.RateLimit
		}
		if merged.RateLimitForecastEta == nil && oldM.RateLimitForecastEta != nil {
			merged.RateLimitForecastEta = oldM.RateLimitForecastEta
		}
	}
	// TaskEstimate/TaskCompletionEta deliberately get NO nil carry-over:
	// the tailer itself persists the last-seen marker across markerless
	// passes (lastTaskEstimate), so a nil here is a real signal — the
	// estimate was reset by a new user message and must not be
	// resurrected from the previous task (issue #558).
}
