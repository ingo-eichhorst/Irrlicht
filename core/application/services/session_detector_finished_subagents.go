package services

import (
	"fmt"

	"irrlicht/core/domain/session"
)

// onSessionRemoved is PIDManagerDeps.OnSessionRemoved. deleteSession fires it
// before it deletes the session's row, and the PIDManager's child removals —
// cleanupChildren at parent-ready, reapStaleChild on the liveness sweep,
// deleteWithChildren — all go through deleteSession (same-PID dedup skips
// child sessions: isDedupDeleteCandidate).
func (d *SessionDetector) onSessionRemoved(state *session.SessionState) {
	d.cacheDeletedSnapshot(state)
	d.retainFinishedSubagent(state)
	d.retainFinishedSession(state)
	if d.enricher.access.Records(state.Adapter) {
		d.finalMetrics(state) // for the accesses the last pass did not see
	}
}

// retainFinishedSubagent records a removed child session's final usage
// (#2061), so `irrlicht-ls --herdr-usage` still lists the subagent after its
// session is gone. A removed root keeps its records: the same session ID can
// come back (`claude --continue`), and pruneFinishedSubagents drops them only
// once the root has been absent for the store's retention window.
//
// The record goes to the FinishedSubagentStore, never onto the parent's
// session state. At parent-ready this call runs inside the parent's own
// activity pass (finalizeActivityPass → cleanupFinishedParent →
// cleanupChildren), and cleanupFinishedParent then saves the parent from the
// in-memory copy that pass holds — so a record written onto the parent's row
// here would be overwritten by that save. The store has one writer: this.
func (d *SessionDetector) retainFinishedSubagent(state *session.SessionState) {
	if d.finishedSubagents == nil || !isChildSession(state) {
		return
	}
	err := d.finishedSubagents.Retain(session.FinishedSubagent{
		SessionID:       state.SessionID,
		ParentSessionID: state.ParentSessionID,
		Adapter:         state.Adapter,
		FirstSeen:       state.FirstSeen,
		FinishedAt:      d.nowFn().Unix(),
		Usage:           session.UsageSnapshot(d.finalMetrics(state)),
	})
	if err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to keep the removed subagent's usage: %v", err))
	}
}

// finalMetrics is state's metrics plus whatever its transcript holds that the
// last activity pass had not read: the session is being removed, so no later
// pass will read it. The re-read is an observation like any other, so it
// waits on the adapter's observe consent; without it the stored metrics are
// what is kept.
func (d *SessionDetector) finalMetrics(state *session.SessionState) *session.SessionMetrics {
	if d.metrics == nil || state.TranscriptPath == "" {
		return state.Metrics
	}
	if !d.observeAllowed(state.Adapter) {
		return state.Metrics
	}
	fresh, _ := d.metrics.ComputeMetrics(state.TranscriptPath, state.Adapter)
	final := *state
	final.Metrics = session.MergeMetrics(fresh, state.Metrics)
	d.enricher.finishLastPass(&final)
	return final.Metrics
}

// isChildSession reports whether state is a session with a parent.
func isChildSession(state *session.SessionState) bool {
	return state != nil && state.ParentSessionID != ""
}

// pruneFinishedSubagents drops the retained records of roots that have been
// gone from the session list for the store's retention window (#2061). Run
// at start and on finishedSubagentPruneInterval; it writes only when a root's
// presence changes.
func (d *SessionDetector) pruneFinishedSubagents() {
	if d.finishedSubagents == nil {
		return
	}
	err := d.finishedSubagents.PruneOrphans(func(rootID string) bool {
		s, _ := d.repo.Load(rootID)
		return s != nil
	})
	if err != nil {
		d.log.LogError(logComponentSessionDetector, "", fmt.Sprintf("finished-subagent prune: %v", err))
	}
}

// RunFinishedSubagentPruneForTest runs one pruneFinishedSubagents pass.
func (d *SessionDetector) RunFinishedSubagentPruneForTest() {
	d.pruneFinishedSubagents()
}
