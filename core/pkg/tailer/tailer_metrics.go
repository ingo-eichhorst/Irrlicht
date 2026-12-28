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
	// Applied here, on both routing paths: claudecode's title records are
	// Skip=true, and only applyMetadata runs for those as well as for ordinary
	// events (the #1256 trap). A title is a passive upgrade like away_summary
	// and does not make the pass substantive.
	if parsed.SessionTitle != nil {
		t.applySessionTitle(parsed.SessionTitle)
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
	t.metrics.BackgroundAgentLaunchedThisTurn = t.backgroundAgentLaunchedThisTurn
	t.metrics.SessionTitle = ""
	if t.sessionTitle != nil {
		t.metrics.SessionTitle = t.sessionTitle.Text
	}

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
	// has no tokens to divide; its own figure is the answer. The window is
	// the one the agent reported (#2192), never one from the capacity table,
	// and ContextWindowUnknown is left alone, as the early return below does.
	if t.metrics.TotalTokens == 0 && t.reportedContextPct > 0 {
		t.metrics.ContextWindow = t.contextWindowOverride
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
