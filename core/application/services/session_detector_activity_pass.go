package services

import (
	"fmt"
	"os"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// finalizeActivityPass persists this pass's outcome and runs the parent/child
// follow-ups. Always runs last, so — unlike the rest of processActivityLocked
// — nothing here is ordering-sensitive relative to the caller's other steps;
// extracted purely to keep processActivityLocked's own branching down.
func (d *SessionDetector) finalizeActivityPass(state *session.SessionState, ev agent.Event, transcriptGrew bool) {
	// Only treat this pass as an activity event when the transcript actually
	// grew. A bare refresh-tick re-read of a frozen transcript leaves the
	// activity markers (UpdatedAt / EventCount / LastEvent) alone so the
	// ready-TTL age-out can reap dead sessions (issue #667). A real state
	// transition still bumps UpdatedAt via the write inside processActivityLocked's
	// classify block, so #445's process-exit settle is unaffected.
	if transcriptGrew {
		state.UpdatedAt = d.nowFn().Unix()
		state.EventCount++
		state.LastEvent = "transcript_activity"
	}
	d.trackPlanUsage(state)

	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("failed to save activity update: %v", err))
		return
	}
	d.recordCost(state)
	d.recordQuotaReading(state)

	d.broadcast(outbound.PushTypeUpdated, state)

	// When a parent session finishes, clean up all its child sessions.
	if state.State == session.StateReady && state.ParentSessionID == "" {
		d.cleanupFinishedParent(state)
	}

	// When a child session changes state, re-evaluate the parent — it may
	// be held in working solely because of this child.
	if state.ParentSessionID != "" {
		d.reevaluateParent(state.ParentSessionID)
	}
}

// backfillAdapterFromIdentity fills in an empty Adapter from the watcher's
// identity. A session created via the no-identity fallback (debounce-
// coalesced / synthetic refresh during the startup race, see
// processActivity → onNewSession) starts with Adapter="" and never sees
// another transcript-NEW event while it stays continuously active, so
// onNewSession's existing-session backfill never fires. Doing it here
// unblocks PID discovery (TryDiscoverPID keys off the adapter) and the ghost
// sweep on the very next identity-carrying activity event (issue #643). Runs
// under WithSessionStateLock with the other existing-session writes (issue
// #606).
func (d *SessionDetector) backfillAdapterFromIdentity(id agent.Identity, state *session.SessionState, ev agent.Event) {
	if state.Adapter != "" || id.Name == "" {
		return
	}
	state.Adapter = id.Name
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		fmt.Sprintf("backfilled empty adapter=%s on activity", id.Name))
}

// applyPendingPID applies any deferred PID from a background discovery
// goroutine. This must happen before ClassifyState so that the PID and state
// transition are saved atomically, avoiding the race where
// HandlePIDAssigned's separate Save would overwrite a state change.
//
// It reports whether a pending PID was consumed, so the caller can capture
// the route once the working directory is refreshed.
func (d *SessionDetector) applyPendingPID(state *session.SessionState, ev agent.Event) bool {
	pid, ok := d.pidMgr.ConsumePendingPID(ev.SessionID)
	if !ok {
		return false
	}
	if state.PID != pid {
		state.PID = pid
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("applied deferred pid %d", pid))
	}
	// Capture launcher identity + background-agent marker idempotently —
	// HandlePIDAssigned normally populates them, but this path runs first in
	// startup races where the pending PID is applied before the direct save.
	// captureBackground must follow captureLauncher: it derives Detached from
	// the just-captured TTY (#744).
	d.pidMgr.captureLauncher(state, pid)
	d.pidMgr.captureBackground(state, pid)
	return true
}

// observeTranscriptGrowth reports whether this pass observed new transcript
// bytes. The 5s refreshStaleSessions ticker re-reads working sessions to
// recover missed tool-call events, but for a frozen transcript (e.g. a
// gemini-cli session whose process died mid-turn, pid=0) that re-read sees
// nothing new — yet an unconditional UpdatedAt bump would refresh it to
// wall-clock "now" every tick, defeating the ready-TTL age-out that reaps
// dead sessions (issue #667). Tracks size on the persisted
// LastTranscriptSize so UpdatedAt advances only on real activity. Fail-open:
// a stat error counts as growth so the bump is only ever suppressed when the
// transcript is positively confirmed unchanged.
//
// Extends the #667 byte-growth suppression to a second ghost shape. A PID==0
// session is transcript-first — discovered from its on-disk transcript with
// no agent process to liveness-check (an Antigravity IDE conversation is the
// canonical case). Its transcript can be a system log that keeps appending
// SYSTEM steps (CONVERSATION_HISTORY/CHECKPOINT, all parsed Skip=true) after
// the agent stopped, so the size check alone stays true and re-bumps
// UpdatedAt forever — now-UpdatedAt never crosses readyTTL and the PID==0
// sweep (PIDManager.CheckPIDLiveness) can never reap it (issue #735). When
// this pass consumed only non-substantive lines, treat it as no growth so it
// ages out like a dead-process session (see
// TestCheckPIDLiveness_DeadProcessWorking_Reaped). Scoped to PID==0: a
// PID-bound session is reaped by process liveness instead, and keeps the
// activity bump for noisy post-turn recaps so its "last activity" stays
// fresh (issue #329).
func (d *SessionDetector) observeTranscriptGrowth(state *session.SessionState, ev agent.Event) bool {
	transcriptGrew := true
	if ev.TranscriptPath != "" {
		if fi, err := os.Stat(ev.TranscriptPath); err == nil {
			transcriptGrew = fi.Size() != state.LastTranscriptSize
			state.LastTranscriptSize = fi.Size()
		}
	}
	if state.PID == 0 && state.Metrics != nil && state.Metrics.NoSubstantiveActivity {
		transcriptGrew = false
	}
	return transcriptGrew
}

// recordTaskDeltas records the task-list deltas folded in this pass — one
// task_delta lifecycle event each — so task tracking is an assertable
// observable in onboarding recordings (#662). Per-pass and transient
// (MergeMetrics copies AppliedTaskDeltas with no old-value fallback), so
// each delta is recorded exactly once. Recording-only: does not feed
// ClassifyState.
func (d *SessionDetector) recordTaskDeltas(id agent.Identity, ev agent.Event, state *session.SessionState) {
	if state.Metrics == nil {
		return
	}
	for _, td := range state.Metrics.AppliedTaskDeltas {
		d.record(lifecycle.Event{
			Kind:        lifecycle.KindTaskDelta,
			SessionID:   ev.SessionID,
			Adapter:     id.Name,
			TaskOp:      td.Op,
			TaskID:      td.ID,
			TaskSubject: td.Subject,
			TaskStatus:  td.Status,
		})
	}
}
