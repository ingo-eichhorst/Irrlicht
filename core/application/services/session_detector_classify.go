package services

import (
	"fmt"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
)

// classifyAndTransition runs the content-based state-detection pass: it
// overlays the hook/transcript-derived signals ClassifyState reads, computes
// the candidate next state, applies the parent-child and same-pass-collapse
// corrections, and — if the corrected state differs from the current one —
// records and applies the transition with its side effects. Not called when
// this pass's metrics set NoSubstantiveActivity (see processActivityLocked's
// skipClassification guard). A zero-line hook pass still reaches it, which is
// why the verdict comes from ClassifyStateOnEvidence (#2034).
//
// It returns what it decided, for the decision trace (#2222); no decision
// reads the result.
func (d *SessionDetector) classifyAndTransition(state *session.SessionState, ev agent.Event) classifyOutcome {
	// Ready→working (if applicable) already ran in processActivityLocked,
	// before applyBackgroundLiveness — see that call site.

	// Overlay every held signal — the permission prompt (#108), the Stop hook's
	// authoritative turn-done (#1161), the idle_prompt hold (#1173), the
	// PreCompact force-working hold (#657) and the transcript-based
	// stalled-edit-tool fallback (#488) — onto the metrics ClassifyState is
	// about to read. Each signal's own lifecycle
	// rule (persistent vs consume-once, and when it goes stale) is declared in
	// session.signalPolicies rather than spelled out here; see
	// SignalHolds.Overlay for why their application order is load-bearing.
	//
	// Must happen after RefreshOnActivity, which rebuilds metrics from the
	// transcript and so zeroes every transient field these signals set, and
	// before ClassifyState, which reads them.
	//
	// One clock for the whole pass, read once: the overlays and the transition
	// stamp below must agree about when "now" was, and a held signal whose
	// staleness is time-based (session.holdContext) is only meaningful against
	// a single instant.
	passStart := d.nowFn()

	// Arm the transcript-based stalled-edit-tool fallback (#488) before the
	// overlay, not after: it is a held signal like the rest now (#1319), and
	// Overlay is what decides whether it has been open long enough to apply.
	d.armStalledEditTool(state, passStart)

	// Hook-liveness watchdog (#1368), before the overlay on purpose. It counts
	// turns off transcript-derived IsAgentDone, and Overlay is what writes the
	// hook-sourced turn-done onto that field — so measuring after it would let
	// the channel under test contribute to its own alibi. Reading first also
	// means a demotion decided this pass releases this pass's holds, rather
	// than leaving the session pinned for one more.
	releasedHookHolds := d.checkHookLiveness(state, passStart)

	expiries := d.signals.Overlay(state.SessionID, state.Metrics, passStart)
	d.reportHoldExpiries(state, expiries, passStart)

	// Content-based state detection. The tiered form is used here (and only
	// here) so the deciding rule and its authority tier reach the recorded
	// lifecycle event as provenance (#1288).
	now := passStart.Unix()
	verdict := ClassifyStateOnEvidence(state.State, state.Metrics, state.ParentSessionID != "")
	newState, reason := verdict.State, verdict.Reason
	newState, reason, parentHeldWorking := d.holdParentForActiveChildren(state, ev, newState, reason)

	// A synthesizer that fires re-bases the session's effective current state
	// before the real transition is applied. Remembering it here is what lets
	// the provenance stamp below tell "the ladder's verdict still stands" from
	// "something else authored this", structurally — rather than by comparing
	// reason prose, which would couple the correctness of the recorded trace
	// to the wording of a string.
	stateBeforeSynthesis := state.State

	newState, reason = d.synthesizeCollapsedTurnBoundaryIfNeeded(state, ev, classifierCandidate{
		NewState:          newState,
		Reason:            reason,
		ParentHeldWorking: parentHeldWorking,
	})
	newState, reason = d.synthesizeCollapsedWaitingIfNeeded(state, ev, classifierCandidate{
		NewState:          newState,
		Reason:            reason,
		ParentHeldWorking: parentHeldWorking,
	})

	// Did this pass re-base what the classifier was reading, rather than merely
	// read it? Two things can: a synthesizer moved the session's current state
	// out from under the verdict, or a hold ceiling expired and changed the
	// metrics. Both feed the dwell gate below (the provenance stamp re-tests
	// the synthesizer half inline), so the question is asked once, here.
	// Four things make this pass's verdict authoritative rather than a guess
	// the dwell should sit on; admitTransition's doc argues each. A hook-tier
	// verdict IS the correction the dwell waits for; a synthesizer moved the
	// current state out from under the verdict; a hold ceiling changed the
	// metrics it read. Folded here rather than passed separately so the gate
	// keeps one question.
	// releasedHookHolds is the #1368 sibling of the expiry term, and it has to
	// be here rather than fall out of expiries: checkHookLiveness deletes the
	// hold BEFORE Overlay runs, so a watchdog release can never appear in
	// expiries. admitTransition's argument for exempting a ceiling expiry
	// applies verbatim — the hold is gone and nothing re-asserts it, so
	// debouncing the un-pinning only delays it — and with the hook hold dropped
	// the deciding rule is transcript-tier by construction, so the TierHook arm
	// below cannot rescue it either. Without this term the watchdog's whole
	// point (relief in minutes rather than #1360's twelve hours) is handed
	// straight back to a dwell.
	rebased := state.State != stateBeforeSynthesis || len(expiries) > 0 || releasedHookHolds > 0
	authoritative := isAuthoritativePass(verdict.Tier, rebased, state.Metrics)

	judgedFrom := state.State
	dwell := d.admitTransition(state, newState, authoritative, passStart)
	if dwell.Admitted {
		applied := stateTransitionUpdate{NewState: newState, Reason: reason, Now: now}
		switch {
		case parentHeldWorking:
			// The parent hold overrode the ladder: this transition was
			// authored by the parent-child rule, not decided by the rule that
			// fired, so it records no tier rather than a confident wrong one.
		case state.State != stateBeforeSynthesis:
			// The collapsed-waiting synthesizer re-based the current state and
			// re-classified from it. What is being applied really is a
			// classifier verdict — just not the one computed above — so
			// attribute it to the re-run rather than dropping provenance.
			applied.Verdict = ClassifyStateTiered(state.State, state.Metrics)
		default:
			applied.Verdict = verdict
		}
		d.applyStateTransition(state, ev, applied)
	}

	// Cache-creation regression detection (#374). Driven every substantive
	// pass; the detector itself recognises turn boundaries (rising edge of
	// IsAgentDone) and is a no-op otherwise or when disabled.
	if d.cacheBloat != nil {
		d.cacheBloat.OnActivity(state)
	}
	return classifyOutcome{verdict: verdict, from: judgedFrom, candidate: newState, authoritative: authoritative, dwell: dwell, at: passStart}
}

// isAuthoritativePass reports whether this pass's verdict skips the #1366
// dwell: a hook-tier verdict (admitTransition's FIRST class), a pass that
// re-based what the classifier read (SECOND), a pass whose transcript
// resolved a prompt that was open (THIRD, #2205), or a pass that read a new
// user message (FOURTH, #2233). The last two are kept out of rebased because
// they re-base nothing the classifier read.
func isAuthoritativePass(tier session.SignalTier, rebased bool, m *session.SessionMetrics) bool {
	return tier == session.TierHook || rebased ||
		(m != nil && (m.TranscriptPermissionResolvedThisPass || m.UserTurnBeganThisPass))
}

// admitTransition is the #1366 grace-timer gate: the single place that decides
// whether this pass's classified state change is published or held back.
//
// It replaces a bare `newState != state.State`, and it is called on every pass
// rather than only on the passes that produce a change — session.StateDwell
// learns that a proposal was reversed by being told the classifier now agrees
// with the current state, and never learns it otherwise.
//
// It returns the dwell's whole decision rather than a bool, so the decision
// trace (#2222) can tell a held pass from one with nothing to publish; the
// caller publishes on Admitted.
//
// Four classes of change skip the dwell outright. All are cases where
// delaying publication could only lose information, never smooth it.
//
// FIRST: a HOOK-TIER VERDICT. The dwell exists to absorb a lower-tier guess
// being corrected; a TierHook verdict IS the correction, delivered out of band
// by the agent itself, and nothing below it is allowed to retire it anyway. The
// edge that makes this concrete is compact_in_progress — a TierHook rule that
// decides *working* (state_classifier_rules.go). A manual /compact issued while
// the session reads waiting would otherwise serve the full dwell plus a ticker
// interval, directly contradicting that hook handler's own reason for existing:
// "there is no transcript flush coming during the compaction window". Note this
// does NOT subsume the two bypasses below — after a ceiling expiry, and after
// the collapsed-waiting synthesizer re-bases, the deciding rule is
// transcript_activity, at TierTranscript.
// TestClassify_AHookTierVerdictIsNotDebounced.
//
// SECOND: THIS PASS RE-BASED WHAT THE CLASSIFIER READ (the `rebased` argument),
// which is true in either of two ways:
//
//   - A HOLD CEILING FIRED this pass (#1360). An expiry is not a flap and
//     cannot become one: the hold is deleted, nothing re-asserts it, and the
//     ceiling only fires after hours of wall clock. Debouncing it would at
//     best delay the unpinning by a dwell, and at worst lose it entirely — the
//     hold that kept SignalHolds.HasAny true is the very thing that just went
//     away, so refreshStaleSessions' held-session arm stops selecting this
//     session on the same pass that starts the dwell. That is a real hole and
//     it is closed twice over, here and by the Pending arm in
//     refreshStaleSessions, because #1360 exists precisely to guarantee a
//     pinned session eventually unpins and a grace timer must not be able to
//     take that back. TestClassify_CeilingExpiryIsNotSwallowedByTheDwell.
//   - A SYNTHESIZER RE-BASED the current state this pass. In practice that is
//     synthesizeCollapsedWaitingIfNeeded and only it: the collapsed-turn-
//     boundary synthesizer fires from working and re-bases back to working, so
//     it can never make this condition true. The collapsed-waiting synthesizer
//     authors a *pair* of transitions to reconstruct an edge the daemon
//     observed collapsed into one pass — a synthetic working→waiting, then the
//     classifier's verdict from that new base, which for a just-closed
//     user-blocking tool is ordinarily working. That second half is the
//     debounced edge, and holding it back would strand the session in a
//     synthetic waiting the same pass already knows has ended: inventing a
//     stall rather than suppressing a flap.
//     TestClassify_ASynthesizedWaitingIsNotLeftStranded.
//
// THIRD: THIS PASS'S TRANSCRIPT RESOLVED A PROMPT THAT WAS OPEN, by naming it
// (SessionMetrics.TranscriptPermissionResolvedThisPass, #2205; the tailer
// field's doc lists what sets it). The dwell waits for a slower signal to
// correct a guess; here the transcript itself ended the wait, and only a new
// row opens another. A drain at a user prompt is the user typing instead of
// answering, so working is right; a turn_end drain decides ready
// (TestClassifyState_KiroIDE_TurnEndClosesApproval), which is not dwelled
// anyway. A verdict that the session is still waiting — another prompt open,
// a hook hold up — is unaffected, because the classifier decides waiting and
// there is no exit to publish
// (TestClassify_AnAnsweredPromptStillYieldsToAHookHold). The live case it
// fixes is TestSessionDetector_KiroIDE_AnsweredApprovalLeavesWaitingAtOnce.
//
// FOURTH: THIS PASS READ A NEW USER MESSAGE (UserTurnBeganThisPass, #2233). The
// user has just acted on the session, so the advertisement that it needs a
// human has been answered, and a reply shorter than the dwell would otherwise
// never show working. As in the third class, a prompt that is still open keeps
// its waiting verdict, so there is no exit to publish
// (TestClassify_ANewUserMessageStillYieldsToAHookHold).
func (d *SessionDetector) admitTransition(
	state *session.SessionState,
	newState string,
	authoritative bool,
	now time.Time,
) session.DwellDecision {
	if authoritative {
		d.dwell.DropSession(state.SessionID)
		return session.DwellDecision{Admitted: newState != state.State}
	}
	return d.dwell.Decide(state.SessionID, state.State, newState, now)
}

// forceReadyToWorkingIfActive bounces a ready session straight to working
// when its freshly refreshed metrics show activity, so ClassifyState can
// then detect a genuine working→ready transition on this same pass, and so
// the background-liveness probe (see processActivityLocked's call site)
// evaluates against this pass's effective state rather than the prior
// pass's stale `ready`.
//
// Requires either real transcript growth this pass or a hook-synthetic event
// (ev.Synthetic — dispatchHookActivity's PreToolUse/PermissionRequest/
// PreCompact injection, which legitimately precedes the transcript flush).
// Without this guard, an fswatcher pass that fires on a content-less
// transcript touch — e.g. mistral-vibe writing no new bytes while handling a
// synchronous slash command — would force-bounce on the stale LastEventType
// left over from the session's prior turn_done (issue #905).
func (d *SessionDetector) forceReadyToWorkingIfActive(state *session.SessionState, ev agent.Event, transcriptGrew bool) {
	if state.State != session.StateReady || state.Metrics == nil || state.Metrics.LastEventType == "" {
		return
	}
	if !transcriptGrew && !ev.Synthetic {
		return
	}
	// The Notification/idle_prompt hook (#1173) dispatches a synthetic activity
	// on an already-ready session. Skip the bounce while that signal is
	// pending: the intent is that the synthetic event must not force
	// ready→working here (and then reclassify back), which would record a
	// spurious working blip on a session the hook says nothing new about
	// (#2176 changed the purpose from "correct ready→waiting"; the skip itself
	// is unchanged). ClassifyState still routes on its own — to waiting via the
	// idle_prompt rule when the turn reads waiting, to ready otherwise, or to
	// working via transcript_activity should real activity have arrived in the
	// same pass (the SignalIdlePrompt policy goes stale when IsAgentDone flips).
	// Run by hand while writing #2176 (not a committed fixture): deleting this
	// skip turned TestSessionDetector_IdlePromptHook_KeepsFinishedStatementTurnReady
	// red, with ready → working → ready recorded.
	if d.hasPendingIdlePrompt(state.SessionID) {
		return
	}
	// The tail of a turn a hook already ended — the store's or transcript's own
	// record of that turn end, read after the hook — is not new activity, and
	// forcing it would record a ready → working → ready bounce (#2109). See
	// IsHookTurnTail for the four conditions.
	if IsHookTurnTail(d.hookTurnEnd(state.SessionID), ev.Synthetic, state.Metrics) {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID, HookTurnTailReason)
		return
	}
	d.forgetHookTurnEnd(state.SessionID)
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, ForceReadyToWorkingReason)
	d.recordBypass("force-ready", lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, PrevState: session.StateReady, NewState: session.StateWorking, Reason: ForceReadyToWorkingReason})
	state.State = session.StateWorking
}

// hasPendingIdlePrompt reports whether an idle_prompt hook signal is being held
// for the session (#1173). Read by forceReadyToWorkingIfActive to skip the
// ready→working bounce on the hook's synthetic reclassify.
func (d *SessionDetector) hasPendingIdlePrompt(sessionID string) bool {
	return d.signals.Held(sessionID, session.SignalIdlePrompt)
}

// holdParentForActiveChildren fast-forwards a parent's own transition when
// it would otherwise land on ready, or on a turn-done "waiting"
// (question/cue), while a child subagent is still working or waiting, per
// holdIfChildrenActive/hasActiveChildren — mirroring the ready case so the
// dashboard doesn't read "nothing happening" while a subagent runs (issue
// #897). Before holding, it fast-forwards any "orphaned" children —
// subagents whose own tail has no open tool calls but whose transcript ends
// with `stop_reason: null` (Claude Code never writes end_turn for in-process
// subagents) — via holdIfChildrenActive, so a merely stale child doesn't
// hold the parent forever. Returns the (possibly overridden) newState/reason
// and whether the hold fired, so the caller can skip the same-pass
// collapsed-waiting synthesis: that path would otherwise reclassify from
// waiting and undo the hold.
func (d *SessionDetector) holdParentForActiveChildren(state *session.SessionState, ev agent.Event, newState, reason string) (string, string, bool) {
	if state.ParentSessionID != "" {
		return newState, reason, false
	}
	// The waiting case only counts as turn-done (question/cue), not a
	// permission prompt: IsAgentDone gates it, and an open tool call
	// (permission prompt) makes IsAgentDone return false.
	turnDoneWaiting := newState == session.StateWaiting && state.Metrics != nil && state.Metrics.IsAgentDone()
	if newState != session.StateReady && !turnDoneWaiting {
		return newState, reason, false
	}
	if !d.holdIfChildrenActive(state.SessionID, state.Metrics) {
		return newState, reason, false
	}
	logMsg := "holding parent working — active children still running"
	if turnDoneWaiting {
		logMsg = "holding parent working — active children still running (turn ended in waiting cue)"
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, logMsg)
	return session.StateWorking, "", true
}

// armStalledEditTool is the producer for the SignalOpenToolStalled hold (#488,
// #1319): it records that a permission-gated file-edit tool
// (Edit/Write/MultiEdit/NotebookEdit) is open, so the policy row can decide —
// stalledEditToolThreshold later — that the agent is blocked on a permission
// prompt the PermissionRequest hook never delivered.
//
// The whole rule beyond "is a tool open right now" lives in the policy row: the
// threshold, the deference to PermissionPending, and dropping the hold when the
// tool closes. This function only observes.
//
// This runs on every classify pass and re-observes the same lingering tool each
// time, so it must arm once: see SignalHolds.HoldIfAbsent for why Hold would be
// wrong here. Measuring from first observation is also why a fresh tool_use
// write is never flagged on the spot — only a later refreshStaleSessions
// re-evaluation of a lingering open tool is, which lets a held prompt flip
// without any new transcript write.
//
// A pass with no metrics arms nothing and releases nothing: Overlay returns
// early on nil metrics, so any existing hold is simply reconsidered on the next
// pass that has some.
func (d *SessionDetector) armStalledEditTool(state *session.SessionState, now time.Time) {
	if state.Metrics == nil || !state.Metrics.HasOpenEditPermissionTool() {
		return
	}
	d.signals.HoldIfAbsent(state.SessionID, session.SignalOpenToolStalled, session.SignalPayload{}, now)
}

// reportHoldExpiries surfaces the holds Overlay dropped because their
// wall-clock ceiling elapsed (#1360). It is the observability half of that
// fix, and it lives here rather than in the domain because core/domain/session
// owns no logger and may not import one — the architecture test enforces that
// direction, so the domain reports expiries as data and the caller decides
// what to do with them.
//
// A ceiling firing means a release that should have arrived never did: the
// hook fired, the PostToolUse (or the transcript's end-of-life marker) did
// not, and the session had been pinned by a signal nothing below it was
// allowed to correct. That is precisely the condition an operator cannot
// otherwise infer from a recording — before this, the only trace was a
// ClassifierInputs bit quietly reading false on some later transition, which
// is indistinguishable from the hold never having been placed.
//
// Both sinks are deliberate and neither substitutes for the other: the log
// line is what a human tailing the daemon sees live, and the lifecycle event
// is what the replay harness reads back out of a recording. Normal staleness
// releases are NOT reported — they are the expected path, and emitting them
// would bury the interesting case in one line per permission denial.
func (d *SessionDetector) reportHoldExpiries(state *session.SessionState, expiries []session.SignalExpiry, at time.Time) {
	for _, e := range expiries {
		d.log.LogInfo(logComponentSessionDetector, state.SessionID, fmt.Sprintf(
			"held signal %q (%v tier) expired after %v, past its %v ceiling — its release never arrived; "+
				"the session is no longer pinned by it",
			e.Kind, e.Tier, e.HeldFor.Round(time.Second), e.Ceiling))

		d.record(lifecycle.Event{
			Kind:       lifecycle.KindHoldExpired,
			Timestamp:  at,
			SessionID:  state.SessionID,
			Adapter:    state.Adapter,
			SignalKind: string(e.Kind),
			SignalTier: e.Tier.String(),
			HeldForMS:  e.HeldFor.Milliseconds(),
			CeilingMS:  e.Ceiling.Milliseconds(),
		})
	}
}
