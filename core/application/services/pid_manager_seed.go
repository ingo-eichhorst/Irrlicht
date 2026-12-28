package services

import (
	"fmt"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/domain/session"
)

// SeedPIDs cleans up dead sessions and registers alive PIDs with ProcessWatcher
// during startup. Called from SessionDetector.seedFromDisk.
//
// Thread-safety (issue #628): SeedPIDs and its helpers (handleAlivePIDState,
// backfillLauncher, dedupeByPID, sweepSupersededPreSessions) read and write
// shared *SessionState fields without assignMu. This is safe because
// seedFromDisk runs synchronously inside SessionDetector.Run BEFORE the event
// loop's select begins and BEFORE the SweepDeadPIDs goroutine is spawned — so
// no PID-discovery goroutine (spawned only by onNewSession/processActivity from
// inside that loop) can be in flight to write state.PID concurrently.
func (pm *PIDManager) SeedPIDs(states []*session.SessionState) {
	newestByPID := pm.seedAlivePIDs(states)
	pm.dedupeByPID(states, newestByPID)
	pm.sweepSupersededPreSessions(states)
}

// seedAlivePIDs walks all seeded sessions, deletes dead ones, watches alive
// PIDs, backfills missing launcher info, and records the newest non-subagent
// session per PID for later dedup.
func (pm *PIDManager) seedAlivePIDs(states []*session.SessionState) map[int]*session.SessionState {
	newestByPID := make(map[int]*session.SessionState)
	for _, state := range states {
		switch {
		case state.PID > 0:
			if pm.handleAlivePIDState(state) {
				pm.trackNewestByPID(state, newestByPID)
			}
		case state.PID == 0 && isOrphanAtSeed(state):
			// Orphan from exited process (PID discovery never succeeded).
			// Child sessions (ParentSessionID set) are exempt — they run
			// inside the parent process and never get their own PID.
			// cwdMissing also catches zombies re-touched by `claude --resume`
			// after the worktree was deleted (#321).
			pm.log.LogInfo(logComponentSessionDetectorSeed, state.SessionID, "deleting orphan session")
			pm.deleteWithChildren(state, "orphan session at seed — PID discovery never succeeded")
		}
	}
	return newestByPID
}

// trackNewestByPID records state as the newest non-subagent, non-proc-*
// session for its PID, for later dedup via dedupeByPID. Subagents (identified
// by ParentSessionID) and proc-* placeholders are exempt from tracking.
func (pm *PIDManager) trackNewestByPID(state *session.SessionState, newestByPID map[int]*session.SessionState) {
	if state.ParentSessionID != "" || strings.HasPrefix(state.SessionID, "proc-") {
		return
	}
	if prev, ok := newestByPID[state.PID]; ok && prev.FirstSeen >= state.FirstSeen {
		return
	}
	newestByPID[state.PID] = state
}

// isOrphanAtSeed reports whether state is an orphan from an exited process at
// seed time: not a child session, and either its transcript is stale or its
// CWD no longer exists.
func isOrphanAtSeed(state *session.SessionState) bool {
	return state.ParentSessionID == "" && (isStaleTranscript(state.TranscriptPath) || cwdMissing(state.CWD))
}

// handleAlivePIDState processes a state whose PID > 0: deletes it when the
// process is dead, otherwise watches it and backfills launcher metadata.
// Returns true when the state remains alive after processing.
func (pm *PIDManager) handleAlivePIDState(state *session.SessionState) bool {
	if syscall.Kill(state.PID, 0) == syscall.ESRCH {
		// A SECOND DEAD-PID DELETER. CleanupZombies runs first and would normally
		// have taken this row already; this path is what catches it when that sweep
		// is skipped (demo mode) or when SeedPIDs is reached by any route that did
		// not run it.
		pm.log.LogInfo(logComponentSessionDetectorSeed, state.SessionID,
			fmt.Sprintf("pid %d dead, deleting session", state.PID))
		pm.deleteWithChildren(state, fmt.Sprintf("pid %d dead at seed (ESRCH)", state.PID))
		return false
	}
	if pm.pw != nil {
		if err := pm.pw.Watch(state.PID, state.SessionID); err != nil {
			pm.log.LogError(logComponentSessionDetectorSeed, state.SessionID,
				fmt.Sprintf("failed to watch existing pid %d: %v", state.PID, err))
		}
	}
	pm.backfillLauncher(state)
	pm.backfillRoute(state) // independent of Launcher (#2002)
	// Re-attach the background-agent badge to sessions persisted before the
	// field existed, or restored after a daemon restart (#744). Runs after
	// backfillLauncher so Detached reflects the refreshed TTY.
	stamped := pm.captureBackground(state, state.PID)
	// ...and for a session restored WITH a badge, captureBackground is a
	// set-once no-op, so the refreshed TTY reaches Detached only through this
	// second call. That is the whole of #1546: a record already carrying the
	// wrong badge is precisely the one the line above cannot correct. Both
	// calls are evaluated — no short-circuit — because a just-stamped badge is
	// already consistent and the refresh then reports no change anyway.
	refreshed := refreshBackgroundDetached(state)
	if stamped || refreshed {
		state.UpdatedAt = time.Now().Unix()
		_ = pm.repo.Save(state)
	}
	return true
}
