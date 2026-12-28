package services

import (
	"fmt"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// classifierCandidate carries the classifier's candidate next state/reason
// plus whether holdParentForActiveChildren already overrode it — keeping
// the synthesizeCollapsed*IfNeeded functions' parameter lists small
// (go:S107) instead of threading each field through individually. Shared by
// synthesizeCollapsedTurnBoundaryIfNeeded and synthesizeCollapsedWaitingIfNeeded.
type classifierCandidate struct {
	NewState          string
	Reason            string
	ParentHeldWorking bool
}

// synthesizeCollapsedTurnBoundaryIfNeeded emits a synthetic
// working→ready→working pair when the tailer's batch scan coalesces a
// genuinely distinct queued turn boundary — e.g. mistral-vibe's in-memory
// message queue, which drains a follow-up prompt synchronously the instant
// the prior turn's agent_running() clears, leaving no observable ready gap
// between the two turns (issue #988). Without this, the debounce/batch scan
// folds both turns' activity into a single working→ready span and the
// queued turn's own start is never observed. Skipped when
// holdParentForActiveChildren already rewrote newState: that parent has
// active children and must stay working, so briefly recording it as ready
// (even synthetically) would misrepresent the hold. Mirrors
// synthesizeCollapsedWaitingIfNeeded's same-pass-collapse shape (issue
// #150) but for a turn_done boundary instead of a user-blocking tool.
func (d *SessionDetector) synthesizeCollapsedTurnBoundaryIfNeeded(state *session.SessionState, ev agent.Event, candidate classifierCandidate) (string, string) {
	newState, reason := candidate.NewState, candidate.Reason
	if candidate.ParentHeldWorking || !ShouldSynthesizeCollapsedTurnBoundary(state.State, state.Metrics) {
		return newState, reason
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, SyntheticTurnSettleReason)
	d.recordBypass("synth-turn-boundary", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: ev.SessionID,
		PrevState: session.StateWorking,
		NewState:  session.StateReady,
		Reason:    SyntheticTurnSettleReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	d.recordBypass("synth-turn-boundary", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: ev.SessionID,
		PrevState: session.StateReady,
		NewState:  session.StateWorking,
		Reason:    SyntheticQueuedTurnStartReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	state.State = session.StateWorking
	return newState, reason
}

// synthesizeCollapsedWaitingIfNeeded emits a synthetic working→waiting
// transition when fswatcher coalesces a user-blocking tool_use
// (AskUserQuestion / ExitPlanMode) with its tool_result into a single pass —
// HasOpenToolCall is already false by the time the classifier runs, so the
// brief waiting episode would otherwise never be observed (issue #150). It
// then reclassifies from waiting so the caller's next transition carries the
// correct "while waiting" phrasing. Skipped when
// holdParentForActiveChildren already rewrote newState: that parent has
// active children and must stay working, and reclassifying from waiting
// would let the user_interrupt rule fire and transition it to ready despite children still
// running — undoing the hold.
func (d *SessionDetector) synthesizeCollapsedWaitingIfNeeded(state *session.SessionState, ev agent.Event, candidate classifierCandidate) (string, string) {
	newState, reason := candidate.NewState, candidate.Reason
	if candidate.ParentHeldWorking || !ShouldSynthesizeCollapsedWaiting(state.State, newState, state.Metrics) {
		return newState, reason
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, SyntheticWaitingReason)
	d.recordBypass("synth-collapsed-waiting", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: ev.SessionID,
		PrevState: session.StateWorking,
		NewState:  session.StateWaiting,
		Reason:    SyntheticWaitingReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	state.State = session.StateWaiting
	return ClassifyState(state.State, state.Metrics)
}

// stateTransitionUpdate carries a state transition already determined to
// differ from state.State, plus the timestamp to stamp it with — keeping
// applyStateTransition's parameter list small (go:S107) instead of
// threading each field through individually.
type stateTransitionUpdate struct {
	NewState string
	Reason   string
	Now      int64
	// Verdict is the classifier result this transition came from, carried
	// only so its provenance (deciding rule + tier) reaches the recorded
	// lifecycle event. Zero when the transition was synthesized rather than
	// classified, which records no tier — see withProvenance.
	Verdict StateVerdict
}

// applyStateTransition records and applies a state transition already
// determined to differ from state.State, plus the per-target-state side
// effects: waiting stamps WaitingStartTime, working clears it, and ready
// captures the yield verdict for the revert-correlation sweep (#373).
func (d *SessionDetector) applyStateTransition(state *session.SessionState, ev agent.Event, update stateTransitionUpdate) {
	newState, reason, now := update.NewState, update.Reason, update.Now
	if reason != "" {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID, reason)
	}
	d.record(lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, PrevState: state.State, NewState: newState, Reason: reason, Inputs: withProvenance(classifierInputs(state.Metrics), update.Verdict)})
	state.State = newState
	state.UpdatedAt = now
	// A hook-decided ready leaves a marker; every other transition drops it.
	d.noteHookTurnEnd(state.SessionID, HookTurnEndOf(newState, update.Verdict, state.Metrics))

	// Autonomy spans (#1905) open and close on this same edge, and read the
	// state BEFORE the per-target-state switch below rewrites it — see
	// applyAutonomySpanTransition. Deliberately not folded into that switch:
	// its `default` arm carries meaning (any state that is not working or
	// ready ends a span under its own name), while the switch below is an
	// exhaustive per-state audit with nothing to say about the states it does
	// not name.
	d.applyAutonomySpanTransition(state, newState, now)

	switch newState {
	case session.StateWaiting:
		state.WaitingStartTime = &now
	case session.StateWorking:
		state.WaitingStartTime = nil
	case session.StateReady:
		// Stamp HEAD + yield verdict on the turn-done → ready edge so the
		// yield sweep can correlate reverts back to it (#373).
		d.enricher.CaptureYieldOnReady(state)
	case session.StateError:
		// #1798, audited deliberately rather than left to the zero case:
		//
		//   - WaitingStartTime is NOT set. It measures how long a human has
		//     been kept waiting on a prompt, and drives the waiting-duration
		//     display; an errored session is not blocked on the user, so
		//     starting that clock would report a fabricated wait.
		//   - WaitingStartTime is NOT cleared either. error is reachable from
		//     waiting (a session blocked on a prompt whose next call fails),
		//     and the settled clearing rule sends it back through working or
		//     ready — both of which own the field above. Clearing it here
		//     would lose a real, still-running wait on a round trip the user
		//     never participated in.
		//   - CaptureYieldOnReady is NOT called. The yield verdict answers
		//     "did this session's work survive in the repo", which is a
		//     question about a FINISHED session; a failed turn has not
		//     finished, and the next successful one will reach ready and
		//     stamp it then. Stamping here would also record a HEAD for a
		//     turn that produced nothing.
	}
}

// cleanupFinishedParent deletes all child sessions of a parent that just
// reached ready, then refreshes and re-persists/re-broadcasts the subagent
// summary so the turn's final parent message has the cleared badge AND the
// repo copy is clean — hook-path transitions re-broadcast the persisted
// summary as-is (#593). Gated on the summary actually changing so the common
// no-children case adds no push traffic.
func (d *SessionDetector) cleanupFinishedParent(state *session.SessionState) {
	prevSummary := state.Subagents
	d.pidMgr.cleanupChildren(state.SessionID)
	d.refreshSubagentSummary(state)
	if state.Subagents.Equal(prevSummary) {
		return
	}
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to persist cleared subagent summary: %v", err))
	}
	d.broadcast(outbound.PushTypeUpdated, state)
}
