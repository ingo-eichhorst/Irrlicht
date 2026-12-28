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

// CleanupZombies is a one-shot synchronous startup sweep that deletes any
// persisted session whose process is provably gone. The same dead-PID and
// PID=0-orphan predicates also run later via SeedPIDs in seedFromDisk, but
// seedFromDisk executes inside the detector goroutine that starts after the
// HTTP server is already serving — so without this synchronous pre-pass the
// API briefly returns zombies inherited from the previous daemon run.
//
// Three predicates, all narrower than CheckPIDLiveness so we never delete an
// in-flight session (at startup nothing is in-flight, but the predicates
// stay conservative anyway in case CleanupZombies is ever called later):
//  1. Known PID and syscall.Kill returns ESRCH        → process exited.
//  2. PID == 0, not a subagent, transcript file has
//     not been modified within orphanTranscriptAge    → orphan that
//     never bound.
//  3. PID == 0, not a subagent, DB-backed transcript
//     (path contains "?session="), no live process of
//     the adapter's binary owns the session's CWD     → DB-backed orphan
//     (the carryover-state case for OpenCode where
//     isStaleTranscript can't help — the WAL is shared
//     across all sessions in the DB).
//
// Note: a "live PID, old record" case is intentionally NOT included. A
// long-idle but still-running agent (user away from keyboard for >2 min)
// would match that predicate and be wiped on the next daemon restart, even
// though the process is fine. Detecting recycled PIDs reliably needs an
// adapter-specific process-name cross-check, which is out of scope here.
//
// Thread-safety (issue #628): this reads shared *SessionState fields without
// assignMu, but it is a startup-only synchronous pass — main.go calls it
// before SessionDetector.Run, so the event loop hasn't started and no
// PID-discovery goroutine (spawned only by onNewSession/processActivity) can
// exist yet to write state.PID concurrently.
//
// Returns the number of sessions deleted.
func (pm *PIDManager) CleanupZombies() int {
	states, err := pm.repo.ListAll()
	if err != nil {
		return 0
	}
	// Memoize live-CWD lookups per adapter for the duration of this sweep —
	// when M ghost candidates share an adapter, the lookup is identical and
	// each call shells out to pgrep. At startup with heavy carryover state,
	// M can easily reach 10+.
	liveLookup := pm.newLiveLookupCache()
	deleted := 0
	for _, state := range states {
		if !pm.isStartupZombie(state, liveLookup) {
			continue
		}
		pm.log.LogInfo("startup-cleanup", state.SessionID,
			fmt.Sprintf("zombie session (pid=%d, state=%s, adapter=%s) — deleting", state.PID, state.State, state.Adapter))
		pm.deleteWithChildren(state, fmt.Sprintf("startup zombie sweep: pid=%d state=%s", state.PID, state.State))
		deleted++
	}
	return deleted
}

// newLiveLookupCache returns a memoizing adapter→live-CWDs lookup backed by
// pm.liveCWDs / pm.processNames. Returns nil when liveCWDs is unset (the
// DB-backed-orphan branch is disabled). The returned closure caches both
// successful results and the "no process name registered" / "lookup failed"
// states so that repeat calls within a single sweep don't re-fork pgrep.
func (pm *PIDManager) newLiveLookupCache() func(adapter string) map[string]struct{} {
	if pm.liveCWDs == nil {
		return nil
	}
	cache := make(map[string]map[string]struct{})
	cached := make(map[string]bool)
	return func(adapter string) map[string]struct{} {
		if cached[adapter] {
			return cache[adapter]
		}
		cached[adapter] = true
		name, ok := pm.processNames[adapter]
		if !ok || name == "" {
			return nil
		}
		live, err := pm.liveCWDs(name)
		if err != nil {
			return nil
		}
		cache[adapter] = live
		return live
	}
}

// isStartupZombie returns true for sessions whose process is provably gone.
// Mirrors the predicate documented on CleanupZombies. liveLookup may be nil
// (disables the DB-backed-orphan branch); callers that need the branch must
// supply one — typically pm.newLiveLookupCache().
func (pm *PIDManager) isStartupZombie(state *session.SessionState, liveLookup func(adapter string) map[string]struct{}) bool {
	if state == nil {
		return false
	}
	if state.PID > 0 {
		return syscall.Kill(state.PID, 0) == syscall.ESRCH
	}
	// Subagents share their parent's PID and are cleaned up via child-
	// specific paths in CheckPIDLiveness.
	if state.ParentSessionID != "" {
		return false
	}
	// DB-backed adapters: WAL is shared across sessions, so transcript-mtime
	// staleness is meaningless. Fall back to "is any process of this adapter
	// owning the session's CWD?" — no owner ⇒ orphan.
	if isDBBackedTranscriptPath(state.TranscriptPath) && state.CWD != "" && liveLookup != nil {
		if live := liveLookup(state.Adapter); live != nil {
			if _, alive := live[state.CWD]; !alive {
				return true
			}
		}
	}
	return isStaleTranscript(state.TranscriptPath)
}
