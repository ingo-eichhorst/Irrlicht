package services

import "irrlicht/core/domain/session"

// SyntheticWaitingReason is the reason string used for the working→waiting
// transition synthesised when a user-blocking tool's tool_use and
// tool_result are processed in the same tailer pass (issue #150).
const SyntheticWaitingReason = "user-blocking tool opened and closed in one pass → synthetic waiting"

// ForceReadyToWorkingReason is the reason string used when a ready session's
// metrics show fresh activity — the classifier forces the working transition
// so the next step can emit the eventual working→ready in the same pass.
const ForceReadyToWorkingReason = "force ready→working on first activity"

// ShouldSynthesizeCollapsedWaiting reports whether the caller should emit
// a synthetic working→waiting transition before applying the classifier's
// result. This recovers the brief waiting episode that fswatcher collapsed
// when it coalesced the tool_use and tool_result writes of a user-blocking
// tool (AskUserQuestion / ExitPlanMode) into one event.
//
// Fires only when the session was already working (so the classifier has
// no natural way to route through waiting) and the classifier is NOT
// already transitioning to waiting on its own. Two concrete same-pass
// collapse variants reach this:
//
//   - Case A: tool_result carries is_error=true AND a trailing user text
//     "[Request interrupted by user for tool use]" sets LastWasToolDenial.
//     Classifier returns ready via the user_interrupt rule.
//   - Case B: the denial user text is followed by another user event in
//     the same pass, which clears LastWasToolDenial. Classifier then
//     returns working via the transcript_activity default. Without this helper the user
//     never sees the waiting episode at all.
//
// Callers (SessionDetector.processActivity and the replay harness) should,
// on true: emit working→waiting with SyntheticWaitingReason, set the
// effective current state to waiting, and re-run ClassifyState so the
// next transition carries the correct "while waiting" phrasing.
func ShouldSynthesizeCollapsedWaiting(currentState, newState string, metrics *session.SessionMetrics) bool {
	if currentState != session.StateWorking || newState == session.StateWaiting {
		return false
	}
	if metrics == nil {
		return false
	}
	return metrics.SawUserBlockingToolClosedThisPass
}

// SyntheticTurnSettleReason is the reason string for the synthetic
// working→ready transition emitted when a tailer pass collapses a
// genuinely distinct queued turn boundary (issue #988): a turn completed
// and a follow-up turn began in the same pass, with no observable ready
// gap between them (e.g. mistral-vibe's in-memory message queue, which
// drains a follow-up prompt the instant the prior turn clears).
const SyntheticTurnSettleReason = "turn completed, queued follow-up began in the same pass → synthetic settle"

// SyntheticQueuedTurnStartReason is the reason string for the synthetic
// ready→working transition immediately following SyntheticTurnSettleReason,
// representing the queued follow-up turn's own start.
const SyntheticQueuedTurnStartReason = "queued follow-up turn began → synthetic re-open"

// ShouldSynthesizeCollapsedTurnBoundary reports whether the caller should
// emit a synthetic working→ready→working pair before applying the
// classifier's result. This recovers the turn boundary that the tailer's
// batch scan collapsed when a queued follow-up turn began (and possibly
// completed) in the same pass as the prior turn's own turn_done — the
// batch-scan analog of ShouldSynthesizeCollapsedWaiting (issue #150), but
// for a turn_done boundary instead of a user-blocking tool.
//
// Fires only when the session was already working (a settle→re-open pair
// only makes sense mid-turn) and no overlay signal says the session is
// actually blocked on something else this pass (a real pending permission
// prompt or an in-progress manual compaction) — those forced states are
// not consistent with "a turn genuinely completed and restarted".
//
// Callers (SessionDetector.classifyAndTransition and the replay engine)
// should, on true: emit working→ready with SyntheticTurnSettleReason, then
// ready→working with SyntheticQueuedTurnStartReason, and set the effective
// current state to working so the classifier's already-computed verdict
// (typically ready, since LastEventType is the queued turn's own
// turn_done) applies as the real final transition.
func ShouldSynthesizeCollapsedTurnBoundary(currentState string, metrics *session.SessionMetrics) bool {
	if currentState != session.StateWorking {
		return false
	}
	if metrics == nil {
		return false
	}
	if metrics.PermissionPending || metrics.CompactInProgress {
		return false
	}
	return metrics.SawMidPassTurnBoundary
}

// SyntheticCatchUpTurnStartReason is the reason string for the synthetic
// ready→working transition emitted when a brand-new session's very first
// observation already shows a completed turn — discovery was delayed long
// enough that the turn finished before the daemon ever looked (issue #996).
// Paired with SyntheticCatchUpTurnDoneReason; see ShouldSynthesizeCatchUpTurn
// for when this fires.
const SyntheticCatchUpTurnStartReason = "new session created (turn already in progress at first discovery)"

// SyntheticCatchUpTurnDoneReason is the reason string for the second half,
// out of working into the state the session settled in, of the same synthetic pair (see SyntheticCatchUpTurnStartReason).
const SyntheticCatchUpTurnDoneReason = "turn already complete at first discovery → synthetic catch-up"

// ShouldSynthesizeCatchUpTurn reports whether a brand-new session's initial
// lifecycle record should be a synthetic ready→working→ready pair instead of
// a single flat "new session created" transition — for when discovery was
// delayed long enough that the first turn already completed (metrics.IsAgentDone())
// before the daemon ever looked, which would otherwise silently swallow it
// and mislead downstream turn-boundary consumers about which turn was first
// (issue #996, extended to child/subagent sessions by issue #999).
//
// hasLiveOrigin is the load-bearing half of the gate — proof of a genuinely
// live precursor, not an ordinary cold-start rediscovery of a large backlog
// of old, already-finished sessions (which must never get a spurious
// bounce). Its meaning depends on the caller: for a top-level session it's
// true only when this session is superseding a pre-session (proc-<pid>) the
// daemon was already live-tracking for the same project/cwd (see
// cleanupPreSessionsForProject's doc comment); for a child/subagent session,
// which never gets a pre-session of its own, it's true when the parent
// session's own OS process is still alive right now (see
// PIDManager.parentProcessLive).
func ShouldSynthesizeCatchUpTurn(hasLiveOrigin bool, metrics *session.SessionMetrics) bool {
	return hasLiveOrigin && metrics.IsAgentDone()
}
