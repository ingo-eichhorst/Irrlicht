package services

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/domain/agent"
)

// ConsumePendingPID returns and removes a pending PID for the given session.
// Called by processActivity to atomically apply PID assignment during the
// normal state-update flow, avoiding the race with direct Save.
func (pm *PIDManager) ConsumePendingPID(sessionID string) (int, bool) {
	pm.pendingMu.Lock()
	defer pm.pendingMu.Unlock()
	pid, ok := pm.pendingPIDs[sessionID]
	if ok {
		delete(pm.pendingPIDs, sessionID)
	}
	return pid, ok
}

// WithSessionStateLock runs fn while holding assignMu, the lock that also
// guards assignPIDLocked's write to the shared *SessionState. The SessionDetector
// event loop wraps its own load-modify-save of session state in this so the
// PID-discovery goroutine it spawns can't write state.PID concurrently with the
// loop writing state.State on the same pointer (issue #606). fn must not call
// back into any PIDManager method that takes assignMu (assignPIDLocked,
// claimedPIDs) — those run only from the spawned goroutine, never inline.
func (pm *PIDManager) WithSessionStateLock(fn func()) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	fn()
}

// claimedPIDs returns the set of PIDs already assigned to sessions other than
// excludeSessionID.
func (pm *PIDManager) claimedPIDs(excludeSessionID string) map[int]bool {
	// Guarded by assignMu: this scan reads state.PID across all sessions and
	// would otherwise race a concurrent assignPIDLocked write.
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	claimed := make(map[int]bool)
	for _, s := range states {
		if s.PID > 0 && s.SessionID != excludeSessionID {
			claimed[s.PID] = true
		}
	}
	return claimed
}

// TryDiscoverPID finds the PID for a session using the adapter-specific
// discovery function. Prefers unclaimed PIDs but falls back to already-
// claimed PIDs when no unclaimed candidate exists (the /clear scenario where
// the same process starts a new transcript). Returns true if a PID was found
// and the session may have it (claimRefused).
func (pm *PIDManager) TryDiscoverPID(sessionID, cwd, transcriptPath, adapter string) bool {
	found, _ := pm.tryDiscoverPID(sessionID, cwd, transcriptPath, adapter)
	return found
}

// tryDiscoverPID is TryDiscoverPID that also returns the adapter's error, for
// the caller that acts on agent.ErrOwnerGone (retryDiscoverPID).
func (pm *PIDManager) tryDiscoverPID(sessionID, cwd, transcriptPath, adapter string) (bool, error) {
	state, _ := pm.repo.Load(sessionID)
	if state != nil && state.PID > 0 {
		return true, nil
	}

	// Pre-sessions encode their PID in the session ID by construction
	// (processlifecycle/scanner_tracking.go mints `proc-<pid>`). Skip adapter-level
	// CWD discovery — it can misattribute the PID to a sibling process
	// sharing the same CWD during the new agent's brief pre-`cd` window
	// (issue #345). This bypass intentionally runs before the pw / discoverFn
	// guards below: it only needs to parse the ID and call HandlePIDAssigned,
	// which is safe regardless of whether the adapter has a PIDForSession
	// registered or whether the daemon has a live ProcessWatcher.
	if strings.HasPrefix(sessionID, "proc-") {
		var pid int
		if _, err := fmt.Sscanf(sessionID, "proc-%d", &pid); err == nil && pid > 0 {
			pm.log.LogInfo(logComponentSessionDetector, sessionID,
				fmt.Sprintf("encoded pid %d for %s pre-session", pid, adapter))
			pm.HandlePIDAssigned(pid, sessionID)
			return true, nil
		}
		return false, nil
	}

	if pm.pw == nil {
		return false, nil
	}
	pid, err := pm.discoverOwner(sessionID, adapter, cwd, transcriptPath)
	if err != nil {
		return false, err
	}
	return pm.assignPID(pid, sessionID, fmt.Sprintf("discovered pid %d for %s session", pid, adapter)), nil
}

// DiscoverPIDOnly runs adapter's PID discovery for a session and returns the
// PID it names, or 0, without assigning it (TryDiscoverPID does that).
// AllowsSession and replaced-session revival (issue #2059) use it as evidence.
func (pm *PIDManager) DiscoverPIDOnly(sessionID, adapter, cwd, transcriptPath string) int {
	pid, err := pm.discoverOwner(sessionID, adapter, cwd, transcriptPath)
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

// errNoPIDDiscovery is discoverOwner's answer for an adapter that declares no
// PID discovery.
var errNoPIDDiscovery = errors.New("adapter declares no pid discovery")

// discoverOwner runs adapter's PID discovery for a session and returns its
// answer uncollapsed: an owner; (0, nil) for "looked and found nobody";
// agent.ErrOwnerGone for "the owner has provably ended"; or any other error for
// "could not ask". DiscoverPIDOnly folds the last three into 0.
func (pm *PIDManager) discoverOwner(sessionID, adapter, cwd, transcriptPath string) (int, error) {
	discover := pm.pidDiscovers[adapter]
	if discover == nil {
		return 0, errNoPIDDiscovery
	}
	return discover(cwd, transcriptPath, pm.claimAwareDisambiguate(sessionID))
}

// claimAwareDisambiguate builds a disambiguator that prefers the highest
// unclaimed PID among candidates sharing a cwd, falling back to the highest
// claimed PID when every candidate is already claimed by another session
// (the /clear scenario). Shared by TryDiscoverPID and AllowsSession so both
// pick the same PID for the same session — they used to disagree (AllowsSession
// passed a nil disambiguate, which falls back to each adapter's own default,
// e.g. antigravity's lowestPID), letting the admission gate ancestry-check a
// different, possibly stale, PID than the one that would actually get bound.
func (pm *PIDManager) claimAwareDisambiguate(sessionID string) func([]int) int {
	claimed := pm.claimedPIDs(sessionID)
	return func(pids []int) int {
		bestUnclaimed, bestAny := 0, 0
		for _, p := range pids {
			if p > bestAny {
				bestAny = p
			}
			if !claimed[p] && p > bestUnclaimed {
				bestUnclaimed = p
			}
		}
		if bestUnclaimed > 0 {
			return bestUnclaimed
		}
		return bestAny
	}
}

// DiscoverPIDWithRetry tries to discover a PID immediately, then retries at
// 500ms, 1s, 2s intervals. This covers the timing where the agent process
// hasn't started yet or the transcript file isn't open yet.
//
// Once a root is bound, it records the client the root belongs to
// (linkClient).
func (pm *PIDManager) DiscoverPIDWithRetry(sessionID, cwd, transcriptPath, adapter string) {
	found := pm.TryDiscoverPID(sessionID, cwd, transcriptPath, adapter)
	offered := pm.takePreSessionPID(sessionID)
	if offered > 0 && pm.inheritPreSessionPID(sessionID, offered) {
		found = true
	}
	if !found {
		pm.retryDiscoverPID(sessionID, cwd, transcriptPath, adapter)
	}
	pm.linkClient(sessionID, offered)
}

// retryDiscoverPID is DiscoverPIDWithRetry's delayed attempts.
//
// When the last one answers agent.ErrOwnerGone, the session is removed: its
// process ended before the daemon could watch it, so no exit will ever arrive,
// and a turn that was open then reads working until the ready TTL (#2192). Only
// the last answer counts. The attempts before it are the time an agent has to
// put its own record in place of the dead process's, for a session a user has
// just reopened.
func (pm *PIDManager) retryDiscoverPID(sessionID, cwd, transcriptPath, adapter string) {
	var err error
	for _, delay := range []time.Duration{500 * time.Millisecond, 1 * time.Second, 2 * time.Second} {
		time.Sleep(delay)
		state, _ := pm.repo.Load(sessionID)
		if state == nil || state.PID > 0 {
			return
		}
		var found bool
		if found, err = pm.tryDiscoverPID(sessionID, cwd, transcriptPath, adapter); found {
			return
		}
	}
	if errors.Is(err, agent.ErrOwnerGone) {
		pm.endOwnerlessRoot(sessionID)
	}
}

// endOwnerlessRoot removes sessionID and its children, unless it has been bound
// to a process since, or is a child: a subagent runs in its parent's process and
// ends with it. It reads the row under assignMu, like stillBoundTo.
func (pm *PIDManager) endOwnerlessRoot(sessionID string) {
	pm.assignMu.Lock()
	state, err := pm.repo.Load(sessionID)
	ownerless := err == nil && state != nil && state.PID == 0 && state.ParentSessionID == ""
	pm.assignMu.Unlock()
	if !ownerless {
		return
	}
	pm.deleteWithChildren(state, "owner process is gone, by the agent's own record — pid discovery")
}

// OfferPreSessionPID records that sessionID retired the pre-session for pid, so
// DiscoverPIDWithRetry can fall back to that process when the adapter's own
// discovery finds nothing (issue #2042). The pre-session match is by project
// or cwd, not by process, so the offer never overrides a discovered PID.
func (pm *PIDManager) OfferPreSessionPID(sessionID string, pid int) {
	if pid <= 0 {
		return
	}
	pm.pendingMu.Lock()
	pm.preSessionPIDs[sessionID] = pid
	pm.pendingMu.Unlock()
}

// takePreSessionPID returns and removes sessionID's offered pre-session PID,
// or 0 when there is none.
func (pm *PIDManager) takePreSessionPID(sessionID string) int {
	pm.pendingMu.Lock()
	defer pm.pendingMu.Unlock()
	pid := pm.preSessionPIDs[sessionID]
	delete(pm.preSessionPIDs, sessionID)
	return pid
}

// inheritPreSessionPID binds pid to sessionID when that process is still
// alive and the session is still unbound. The unbound check is what keeps a
// PID the adapter's discovery just bound from being overwritten. It runs right
// after the first
// discovery attempt rather than after the retries: in the #2042 incident the
// resume process exited 0.5s after its pre-session was retired, and binding it
// is what lets that exit end the session.
func (pm *PIDManager) inheritPreSessionPID(sessionID string, pid int) bool {
	if !pm.IsPIDAlive(pid) {
		return false
	}
	if state, _ := pm.repo.Load(sessionID); state == nil || state.PID != 0 {
		return false
	}
	pm.log.LogInfo(logComponentSessionDetector, sessionID,
		fmt.Sprintf("adapter discovery found no pid; inheriting pid %d from the retired pre-session", pid))
	if !pm.assignPID(pid, sessionID, "") {
		pm.log.LogInfo(logComponentSessionDetector, sessionID,
			fmt.Sprintf("pid %d not inherited: it is not this session's (claimRefused)", pid))
		return false
	}
	return true
}

// HasLiveProcessInCWD reports whether a live process of adapter's binary
// currently has cwd as its working directory. Used by the stale-transcript
// rescue (issue #576): when consent is granted after sessions started, the
// backfill sweep sees idle transcripts whose process is still alive. Returns
// false when the lookup is unavailable or fails — "unknown" must preserve
// the orphan-skip behavior, never force a session into existence. The cwd is
// canonicalized via EvalSymlinks before the membership test because LiveCWDs
// builds its set from OS-canonical CWDOf paths, while transcript-derived
// cwds may carry symlink components (macOS /var → /private/var).
func (pm *PIDManager) HasLiveProcessInCWD(adapter, cwd string) bool {
	if pm.liveCWDs == nil || cwd == "" {
		return false
	}
	name, ok := pm.processNames[adapter]
	if !ok || name == "" {
		return false
	}
	live, err := pm.liveCWDs(name)
	if err != nil || len(live) == 0 {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	_, alive := live[cwd]
	return alive
}

// StaleTranscriptWriter returns the pid of the live process holding
// transcriptPath open for writing, for the stale-transcript admission of issue
// #2081: (pid, nil) for a writer, (0, nil) when the probe found none or was
// not asked, and an error when the probe could not run.
//
// Only an adapter declaring a SharedPIDOwner is asked, because its
// PIDForSession is a per-session probe: read in each such adapter's pid.go
// (codex, dsh and muse on 2026-10-11), each one asks
// processlifecycle.DiscoverPIDByTranscriptWriter about the transcript or its
// session lock. Muse asks about the lock and then the transcript, so a muse
// session nobody holds costs two probes. Kiro-ide (#513) reads the session's
// lease file instead and returns the leasing process only while it is alive
// with a Kiro IDE argv (kiroide/pid.go) — a holder of that one session, not a
// writer, and no lsof. Opencode declares one too (#2107),
// with a cwd-match PIDForSession, and is never asked here: its keys are
// DB-backed (`?session=`), for which isStaleTranscript is false, so
// admitStaleTranscript admits before reaching this probe (see
// agent.Process.SharedPIDOwner). Every other adapter, including
// claude-code, which writes and closes its transcript, gets (0, nil) and no
// probe. The probe sits behind the same observe-consent gate as the shared-PID
// probes. Its darwin cost is the lsof.writer row of the measurement quoted on
// darwinObserver.HoldsForWriting.
func (pm *PIDManager) StaleTranscriptWriter(sessionID, adapter, cwd, transcriptPath string) (int, error) {
	if pm.sharedPIDOwners[adapter] == nil || pm.pidDiscovers[adapter] == nil || !pm.observeAllowed(adapter) {
		return 0, nil
	}
	pid, err := pm.discoverOwner(sessionID, adapter, cwd, transcriptPath)
	if errors.Is(err, agent.ErrOwnerGone) {
		return 0, nil // it looked, and nobody holds the transcript
	}
	return pid, err
}
