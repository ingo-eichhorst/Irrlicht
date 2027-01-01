package services

import (
	"fmt"
	"time"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// seedFromDisk populates the projectSessions map from existing sessions,
// re-evaluates stale states, backfills metadata, and cleans up dead PIDs.
func (d *SessionDetector) seedFromDisk() {
	states, err := d.repo.ListAll()
	if err != nil {
		return
	}

	d.seedProjectSessions(states)
	if d.planUsage != nil {
		d.planUsage.Seed(states)
	}
	d.seedReevaluateStates(states)
	d.seedBackfillMetadata(states)

	// Clean up dead sessions and register alive PIDs with ProcessWatcher.
	d.pidMgr.SeedPIDs(states)

	d.pruneDeletedSessionsCache()
}

// seedProjectSessions populates the projectSessions map from persisted
// sessions' transcript paths, so parent derivation works for sessions that
// existed before this daemon start.
func (d *SessionDetector) seedProjectSessions(states []*session.SessionState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, state := range states {
		if state.TranscriptPath == "" {
			continue
		}
		if pdir := extractProjectDir(state.TranscriptPath); pdir != "" {
			d.projectSessions[state.SessionID] = pdir
		}
	}
}

// seedReevaluateStates re-evaluates state for sessions with transcripts:
// recompute metrics and apply the current detection logic. This ensures
// sessions persisted with stale states are corrected on startup (e.g. ready
// sessions whose last assistant message ends with a question should be
// waiting), and that stale persisted metrics from an older daemon version
// (e.g. pre-PR #110 codex cumulative token counts) are overwritten with a
// fresh recomputation under the current parser.
//
// Consent-gated per adapter (#570): RefreshMetrics re-reads the transcript
// file, which a pending/denied observe permission forbids — the upgrade
// contract is that previously monitored agents pause until the wizard is
// answered. Un-consented sessions stay persisted as-is.
func (d *SessionDetector) seedReevaluateStates(states []*session.SessionState) {
	for _, state := range states {
		if state.TranscriptPath == "" || !d.observeAllowed(state.Adapter) {
			continue
		}
		d.seedReevaluateOne(state)
	}
}

// seedReevaluateOne refreshes one persisted session's metrics, applies any
// resulting waiting/ready correction, and always re-persists — stale metrics
// from an older daemon version would otherwise linger on disk indefinitely
// for idle sessions that never get another transcript_activity event to
// trigger RefreshOnActivity + Save.
func (d *SessionDetector) seedReevaluateOne(state *session.SessionState) {
	// A daemon restarted right after a rotation finds the session on a segment
	// the agent has not written yet, which has nothing to re-read (#2187).
	if !d.unwrittenSegment(state.Adapter, state.TranscriptPath) {
		d.enricher.RefreshMetrics(state)
	}

	// Probe background-process liveness before re-classifying so a session
	// persisted as `working` solely because a Bash run_in_background
	// process is still alive (its open set rehydrated from the ledger) is
	// not wrongly demoted to ready on startup. Without this, IsAgentDone
	// would return true (count alone doesn't gate) and the session would
	// flip to ready and never re-probe (refreshStaleSessions is
	// working-only). See issue #445.
	d.applyBackgroundLiveness(state)

	// Only apply transitions to waiting or ready (not working promotion)
	// because seed is re-evaluating persisted state, not responding to
	// new activity.
	//
	// #1798: error is deliberately NOT added to the exclusion. The filter
	// exists to stop a persisted session being promoted to working on no
	// evidence — "working" is a claim that something is happening right now,
	// and at boot nothing is. An error is the opposite kind of claim: it
	// describes something that already happened, so re-asserting it at boot is
	// sound in a way re-asserting "working" is not.
	//
	// #1815: it fires rather than being dead code. RefreshMetrics used to merge
	// against a fresh tailer pass whose SessionError was nil, so a persisted
	// verdict was gone before ClassifyState read it and this path always saw a
	// healthy session. tailer.LedgerState.SessionError is what changed that: the
	// transcript-derived failure now survives the restart, and it is the only
	// failure channel there is (#1860 removed the daemon-synthesized one, which
	// no ledger could have reconstructed).
	newState, reason := ClassifyState(state.State, state.Metrics)
	if newState != state.State && newState != session.StateWorking {
		if reason != "" {
			d.log.LogInfo(logComponentSessionDetectorSeed, state.SessionID,
				fmt.Sprintf("re-evaluated %s on startup", reason))
		}
		// Records no lifecycle event (it never has, and adding one would
		// change events.jsonl), so the trace line is all there is (#2222).
		d.traceBypass("seed-reeval", lifecycle.Event{
			Seq: d.recordedSeq(), SessionID: state.SessionID,
			PrevState: state.State, NewState: newState, Reason: reason,
		})
		state.State = newState
	}
	_ = d.repo.Save(state)
	if d.historyTracker != nil {
		d.historyTracker.OnTransition(state.SessionID, state.State, time.Now())
	}
}

// seedBackfillMetadata fills ProjectName / CWD / GitBranch for sessions that
// were saved before these fields were populated. Same consent gate as
// seedReevaluateStates — BackfillMetadata reads transcripts
// (GetCWDFromTranscript).
func (d *SessionDetector) seedBackfillMetadata(states []*session.SessionState) {
	allowed := states[:0:0]
	for _, state := range states {
		if d.observeAllowed(state.Adapter) {
			allowed = append(allowed, state)
		}
	}
	for _, state := range d.enricher.BackfillMetadata(allowed) {
		state.UpdatedAt = d.nowFn().Unix()
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetectorSeed, state.SessionID,
				fmt.Sprintf("failed to backfill metadata: %v", err))
			continue
		}
		d.log.LogInfo(logComponentSessionDetectorSeed, state.SessionID,
			fmt.Sprintf("backfilled project=%s cwd=%s", state.ProjectName, state.CWD))
		d.broadcast(outbound.PushTypeUpdated, state)
	}
}

// pruneDeletedSessionsCache drops deletedSessions entries older than 1 hour,
// left over from a previous daemon run. Entries that old serve no purpose —
// the re-creation cooldown they guard is only 10 seconds. deletedStates is
// keyed identically and pruned in lockstep — it never outlives the tombstone
// that gates whether anything ever reads it back (issue #1772).
func (d *SessionDetector) pruneDeletedSessionsCache() {
	d.mu.Lock()
	defer d.mu.Unlock()
	pruneThreshold := time.Now().Add(-1 * time.Hour).Unix()
	for id, ts := range d.deletedSessions {
		if ts < pruneThreshold {
			delete(d.deletedSessions, id)
			delete(d.deletedStates, id)
			delete(d.replacedSessions, id)
		}
	}
}
