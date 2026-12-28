package services

import (
	"context"
	"syscall"
	"time"

	"irrlicht/core/domain/session"
)

// SweepDeadPIDs periodically checks all sessions for dead processes and deletes
// them. This is a safety net for cases where kqueue misses an exit (PID not
// registered, daemon restart window, race conditions). Blocks until ctx is
// cancelled. The sweep interval backs off from 5s to 15s when no dead PIDs
// are found for several consecutive sweeps.
func (pm *PIDManager) SweepDeadPIDs(ctx context.Context) {
	// baseInterval is read out of this source, by name and in this spelling, by
	// processlifecycle's TestClientHostReadFitsTheLivenessSweepTick: this handler
	// calls refreshMultiplexerHosts synchronously, so the herdr launcher read has to
	// fit inside one tick, and an adapter can neither import this package nor a
	// function-local const. Renaming or moving it fails that test loudly rather
	// than silently unpinning the bound — which is the intended behaviour, not a
	// nuisance: it means re-pointing the test, or noticing that the coupling has
	// changed.
	const baseInterval = 5 * time.Second
	const backoffInterval = 15 * time.Second
	const cleanThreshold = 3

	ticker := time.NewTicker(baseInterval)
	defer ticker.Stop()

	cleanSweeps := 0
	currentInterval := baseInterval

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			foundDead := pm.CheckPIDLiveness()

			if foundDead {
				cleanSweeps = 0
			} else {
				cleanSweeps++
			}

			var targetInterval time.Duration
			if cleanSweeps >= cleanThreshold {
				targetInterval = backoffInterval
			} else {
				targetInterval = baseInterval
			}
			if targetInterval != currentInterval {
				ticker.Reset(targetInterval)
				currentInterval = targetInterval
			}
		}
	}
}

// livenessSnapshot freezes the volatile *SessionState fields CheckPIDLiveness
// bases its decisions on (PID/State/UpdatedAt, plus the immutable identity
// fields it branches on). The values are read once under assignMu so the sweep
// never reads state.PID/UpdatedAt mid-write by a discovery goroutine's
// assignPIDLocked (issue #628). The state pointer is retained only for the
// delete callbacks, which run after assignMu is released.
type livenessSnapshot struct {
	state           *session.SessionState
	pid             int
	sessionState    string
	updatedAt       int64
	parentSessionID string
	transcriptPath  string
	adapter         string
	cwd             string
	// multiplexerPane marks a session hosted in a herdr or tmux pane — the
	// Launchers whose host identity is not static for the process's lifetime,
	// and so the only ones the sweep re-resolves (#1405 for herdr, #1501 for
	// tmux; refreshMultiplexerHosts).
	multiplexerPane bool
	// awaitedBackgroundAgent marks a child its parent still awaits as a
	// running background agent (session.SessionMetrics.AwaitsBackgroundAgent),
	// read off the parent in the same locked pass as every other field here
	// (#2184). reapStaleChild spares such a child its stale-transcript reap.
	awaitedBackgroundAgent bool
}

// hostedInAMultiplexerPane reports whether l's host belongs to an attached
// client rather than to l's own process — the gate that decides which sessions
// the periodic refresh pays a read for.
//
// It is deliberately CHEAPER than the test the reader itself applies
// (processlifecycle.tmuxPaneAwaitsItsClient): this runs under assignMu for
// every session on every sweep, so it may only look at fields.
//
// It used to be WIDER as well, because the stored launcher could not
// distinguish a genuine tmux pane whose host was ADOPTED from one whose
// $TMUX_PANE was merely inherited by a GUI terminal launched from a pane — both
// ended up with a pane address and a host, and nothing recorded which process
// the host came from. #1582 removed the shape rather than the ambiguity: the
// capture no longer stores an inherited address at all
// (processlifecycle.dropInheritedTmuxPane), so a TmuxPane reaching this gate is
// the pane its process is in.
//
// One case survives that, and it is why the cost argument stays here rather
// than being deleted with the shape: a session whose Launcher was captured by a
// daemon older than #1582 keeps its inherited address in the persisted state,
// and this gate pays a read per sweep for it. What that does NOT cost is
// correctness — the reader re-derives the narrow test from the live env every
// time, so such a session resolves to its OWN identity, which is what it
// already stored, and the merge reports no change and writes nothing. The wide
// gate spends work on it; it cannot corrupt it.
func hostedInAMultiplexerPane(l *session.Launcher) bool {
	return l != nil && (l.HerdrPaneID != "" || l.TmuxPane != "")
}

// snapshotLivenessStates reads every session's liveness-relevant fields under
// assignMu — the same lock assignPIDLocked takes — so the sweep's reads of
// state.PID/UpdatedAt don't race a concurrent discovery write. The lock is held
// only for the field copies; no callback or syscall runs inside it.
func (pm *PIDManager) snapshotLivenessStates() []livenessSnapshot {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	byID := make(map[string]*session.SessionState, len(states))
	for _, state := range states {
		byID[state.SessionID] = state
	}
	snaps := make([]livenessSnapshot, 0, len(states))
	for _, state := range states {
		snaps = append(snaps, livenessSnapshot{
			state:                  state,
			pid:                    state.PID,
			sessionState:           state.State,
			updatedAt:              state.UpdatedAt,
			parentSessionID:        state.ParentSessionID,
			transcriptPath:         state.TranscriptPath,
			adapter:                state.Adapter,
			cwd:                    state.CWD,
			multiplexerPane:        hostedInAMultiplexerPane(state.Launcher),
			awaitedBackgroundAgent: awaitedByParent(byID, state),
		})
	}
	return snaps
}

// awaitedByParent reports whether state is a child that its parent, looked up
// in byID, still awaits as a running background agent (#2184). Called from
// snapshotLivenessStates, so the parent is read from the same ListAll, under
// the same assignMu hold, as the child's own fields, never from snap.state
// later in the sweep (#628).
func awaitedByParent(byID map[string]*session.SessionState, state *session.SessionState) bool {
	if state.ParentSessionID == "" {
		return false
	}
	parent := byID[state.ParentSessionID]
	return parent != nil && parent.Metrics.AwaitsBackgroundAgent(state.TranscriptPath)
}

// CheckPIDLiveness checks all sessions for dead PIDs and stale state.
// Returns true if any dead PID was found and cleaned up.
//
// Runs off the event loop (the SweepDeadPIDs goroutine), so its reads of the
// shared *SessionState fields would otherwise race a concurrent discovery
// goroutine's assignPIDLocked write of state.PID/UpdatedAt (issue #628). The
// fields are snapshotted under assignMu first (snapshotLivenessStates); the
// sweep then acts on the immutable snapshot, never holding assignMu across a
// delete callback (the invariant documented on assignMu).
func (pm *PIDManager) CheckPIDLiveness() bool {
	// Retire proc-* ghosts whose real session was PID-bound to a sibling
	// process — the seed-time sweep can't reach them (issue #645) — and the
	// placeholders hosted roots' clients left behind (issue #2082).
	pm.sweepSupersededPreSessionsPeriodic()
	// Retire real-UUID duplicate root sessions sharing a live PID with a
	// newer sibling, minted after startup — dedupeByPID only runs once, at
	// seed time (issue #1992).
	pm.dedupeByPIDPeriodic()

	snaps := pm.snapshotLivenessStates()
	foundDead := false
	for _, snap := range snaps {
		if pm.reapDeadOrInfraPID(snap) {
			foundDead = true
		}
	}
	// A root hosted by a process that outlives it never sees that process
	// exit, so the reap above never fires for it: it ends when its client is
	// gone (#2233), or, with no client recorded, once the host has released
	// its transcript (#2080).
	if pm.endClientlessRoots() {
		foundDead = true
	}
	if pm.endReleasedRoots(snaps) {
		foundDead = true
	}

	// Sweep stale sessions that can't be cleaned up via PID liveness:
	// - Ready sessions (idle beyond TTL)
	// - Working/waiting sessions with PID=0 (zombies where PID discovery
	//   failed and no kqueue/sweep cleanup path can fire)
	// - Child sessions: ready or stale transcript (finished/zombie subagents)
	if pm.readyTTL > 0 {
		for _, snap := range snaps {
			pm.sweepStaleSnapshot(snap)
		}
	}

	// Last, so a session reaped above is already gone by the time its refresh
	// tries to load it — and gets nothing back — rather than being written
	// out again.
	pm.refreshMultiplexerHosts(snaps)
	return foundDead
}

// IsPIDAlive reports whether pid still refers to a live OS process, using the
// same syscall.Kill(pid, 0) probe reapDeadOrInfraPID already uses for
// dead-PID reaping. Exposed as a standalone predicate so callers outside the
// periodic sweep (e.g. parentProcessLive, issue #999) can reuse the exact
// same liveness semantics instead of re-deriving them. A pid <= 0 is never
// alive (mirrors reapDeadOrInfraPID's own guard, which never calls this probe
// for such a pid, but a defensive check keeps this exported predicate safe
// for any future caller). Note: like reapDeadOrInfraPID's own check, this
// can't distinguish a still-alive original process from an unrelated process
// that later reused the same PID — an existing, accepted risk, not one this
// helper introduces.
func (pm *PIDManager) IsPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) != syscall.ESRCH
}

// parentProcessLive is the child-session analog of a superseded live
// pre-session (see finalizeNewSession's liveSignal computation in
// session_detector_new_session.go): proof that a subagent's parent OS process is
// still running right now, as opposed to the daemon cold-rediscovering an
// already-finished historical subagent after a restart (issue #999). Returns
// false — and thus no synthesis — when the parent session is unknown or was
// never PID-bound (state.PID <= 0), so a genuinely live but
// very-recently-spawned parent (PID discovery still in flight) is treated the
// same as a dead one: a narrow, deliberately accepted false-negative window
// traded for guaranteed safety against a backlog flood.
//
// Lives on PIDManager rather than SessionDetector because every dependency it
// touches — repo, WithSessionStateLock, IsPIDAlive — already lives here; it is
// pure PID-liveness plumbing, not session-detection policy (unlike
// holdParentWorkingForNewChild, which mutates the parent's classified state
// and stays a SessionDetector-level decision).
//
// Runs under WithSessionStateLock, matching holdParentWorkingForNewChild's
// existing parent-load pattern: the parent may have its own PID-discovery
// goroutine in flight, and reading its fields without the lock would race
// that goroutine's assignPIDLocked write to the same shared *SessionState
// (issue #606).
func (pm *PIDManager) parentProcessLive(parentID string) bool {
	live := false
	pm.WithSessionStateLock(func() {
		parent, err := pm.repo.Load(parentID)
		if err != nil || parent == nil || parent.PID <= 0 {
			return
		}
		live = pm.IsPIDAlive(parent.PID)
	})
	return live
}
