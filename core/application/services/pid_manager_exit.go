package services

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// HandleProcessExit deletes a session when its process exits. reason describes
// the triggering edge (e.g. "pid exited (ESRCH)") and is recorded on both the
// KindProcessExited event and the resulting deletion, so a trace explains why
// the session went away (issue #757).
// WHATEVER STATE THE ROW WAS IN — including mid-turn `working` (#1860). #1800
// added a branch in front of this that converted a mid-turn exit into a
// retained `error` row instead, on the theory that a process which vanished
// with a turn open had FAILED rather than finished. It was removed because the
// premise does not hold: irrlicht is not the agent's parent, so no exit status
// is available on any platform, and a segfault, an OOM kill, a `kill -9` and a
// clean exit(0) are one observation. The verdict had to be guessed from the
// session's SHAPE, and the guess was wrong for the two commonest endings — an
// ESC interrupt and a denied tool prompt — because the classifier's activity
// debounce means the exit edge routinely reads a row that has not yet seen
// them. A wrong red is worse than no red, so the whole producer is gone; a
// genuine mid-turn crash now disappears silently, which is the accepted cost.
//
// This is the single-session primitive: it acts on exactly the sessionID it
// is given, once. Two entry points funnel here — the periodic sweep
// (reapDeadOrInfraPID) calls it directly, once per session in its own
// snapshot, and the kqueue/pidfd watcher edge calls it indirectly, once per
// PID holder, via HandleWatcherExit (see that method's doc comment for why a
// single watcher callback needs to fan out here rather than call straight
// through).
func (pm *PIDManager) HandleProcessExit(pid int, sessionID, reason string) {
	pm.record(lifecycle.Event{Kind: lifecycle.KindProcessExited, SessionID: sessionID, PID: pid, Reason: reason})

	if pm.onSessionDeleted != nil {
		pm.onSessionDeleted(sessionID)
	}

	state, loadErr := pm.repo.Load(sessionID)
	if loadErr != nil || state == nil {
		pm.log.LogInfo(logComponentProcessExit, sessionID,
			fmt.Sprintf("pid %d exited but session not found (already cleaned up)", pid))
		return
	}

	pm.log.LogInfo(logComponentProcessExit, sessionID,
		fmt.Sprintf("pid %d exited, deleting session (was %s)", pid, state.State))

	pm.deleteWithChildren(state, reason)
}

// HandleWatcherExit is the fan-out entry point for the process-watcher exit
// edge (kqueue EVFILT_PROC NOTE_EXIT on darwin, pidfd/poll on linux — see
// monitor_darwin.go / monitor_linux.go). The watcher can only ever deliver
// its callback for ONE session per PID: its internal `watched` map is keyed
// by pid alone and last-write-wins, so when N sessions share a PID — a muse
// parent session plus its ParentSessionID-linked goal-reminder /
// verify-reminder subagents, which run in-process and report the same PID —
// only the session that most recently called Watch() for that PID is ever
// named, and N-1 of the others never see process_exited at this edge
// (issue #1962).
//
// This resolves attribution from the session repository instead: it
// snapshots every session currently bound to pid (state.PID == pid) under
// assignMu — the same lock assignPIDLocked and snapshotLivenessStates take —
// then, AFTER releasing the lock, calls the single-session primitive
// HandleProcessExit once per holder. Children (ParentSessionID != "") are
// delivered before parents, so each child is removed by its own edge and the
// parent's deleteWithChildren then finds nothing left to do; see pidHolders'
// own doc comment for why the ordering is sorted rather than left to
// repo.ListAll.
//
// When no session currently holds pid — the watcher's hint was already
// accurate, or something else already cleaned the session up — this still
// calls HandleProcessExit exactly once, with the passed sessionID, so
// today's "pid exited but session not found (already cleaned up)" log line
// and its recorded event are unchanged.
//
// pid <= 0 skips the repository scan entirely and falls through to the
// single-session primitive, matching the guard on essentially every other
// PID check in PIDManager (e.g. reapDeadOrInfraPID). This is defence in
// depth, not a reachable production path: both monitors' Watch rejects
// pid <= 0 outright (see monitor_darwin.go / monitor_linux.go), and each
// Run loop only ever derives pid from a live kevent/pidfd, so the watcher
// callback itself can never carry pid <= 0. Without the guard,
// pidHolders(0) would match every session still waiting on PID discovery —
// state.PID's zero value — and fan process_exited out to all of them
// (TestSessionDetector_HandleProcessExit_PIDZeroDoesNotMassDelete pins
// this).
//
// A hosted root is not among pid's holders when pid is only its client, so the
// roots recorded for pid as a client end here too (endRootsOfClient, #2233).
//
// The periodic sweep never calls this: reapDeadOrInfraPID already iterates
// every session's own liveness snapshot and calls HandleProcessExit
// directly, so routing it through here too would fan out a second time.
func (pm *PIDManager) HandleWatcherExit(pid int, sessionID, reason string) {
	if pid <= 0 {
		pm.HandleProcessExit(pid, sessionID, reason)
		return
	}
	holders := pm.pidHolders(pid)
	if len(holders) == 0 {
		holders = []string{sessionID}
	}
	for _, id := range holders {
		pm.HandleProcessExit(pid, id, reason)
	}
	pm.endRootsOfClient(pid, reason)
}

// rootPIDHolders returns the root sessions other than exclude that hold pid.
// Same lock as pidHolders, for the same reason: it reads state.PID across
// sessions.
func (pm *PIDManager) rootPIDHolders(pid int, exclude string) []*session.SessionState {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	var holders []*session.SessionState
	for _, s := range states {
		if s.PID == pid && s.ParentSessionID == "" && s.SessionID != exclude {
			holders = append(holders, s)
		}
	}
	return holders
}

// pidHolders returns the ids of every session currently bound to pid
// (state.PID == pid), children (ParentSessionID != "") first, each group
// sorted by session id. The production repository never needs this for
// determinism on its own: filesystem.SessionRepository.ListAll builds its
// slice from os.ReadDir (core/adapters/outbound/filesystem/repository.go),
// which returns entries already sorted by filename, and
// cachedSessionRepository.ListAll's deepCopySessions preserves that order
// (both read to confirm this). The sort exists for two things ListAll's
// order does NOT give: a fixed children-before-parents grouping regardless
// of id ordering, and determinism for the mockRepo test double used
// throughout this package's tests, which ranges over a Go map
// (testhelpers_test.go) and so has no stable order of its own. Reads under
// assignMu, the same lock assignPIDLocked and snapshotLivenessStates take,
// so the scan can't race a concurrent PID-discovery write.
func (pm *PIDManager) pidHolders(pid int) []string {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	var children, parents []string
	for _, s := range states {
		if s.PID != pid {
			continue
		}
		if s.ParentSessionID != "" {
			children = append(children, s.SessionID)
		} else {
			parents = append(parents, s.SessionID)
		}
	}
	sort.Strings(children)
	sort.Strings(parents)
	return append(children, parents...)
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

// deleteSession removes one session through a single choke point: caller-side
// tracking is evicted via onSessionDeleted (history rings, projectSessions —
// the leak in #593), the removal is logged and recorded for offline replay
// (same transcript_removed convention as the same-PID cleanup, issue #169),
// and the deletion is broadcast so clients drop the row. Every PIDManager
// session removal must route through here so no path leaks history again.
func (pm *PIDManager) deleteSession(s *session.SessionState, reason string) {
	pm.record(lifecycle.Event{
		Kind:           lifecycle.KindTranscriptRemoved,
		SessionID:      s.SessionID,
		Adapter:        s.Adapter,
		TranscriptPath: s.TranscriptPath,
		Reason:         reason,
	})
	if pm.onSessionDeleted != nil {
		pm.onSessionDeleted(s.SessionID)
	}
	if pm.onSessionRemoved != nil {
		pm.onSessionRemoved(s)
	}
	_ = pm.repo.Delete(s.SessionID)
	pm.unlinkClient(s.SessionID)
	pm.log.LogInfo("session-cleanup", s.SessionID,
		fmt.Sprintf("deleted (%s, state=%s)", reason, s.State))
	pm.broadcast(outbound.PushTypeDeleted, s)
}

// deleteWithChildren removes a session and all its child sessions (subagents).
// reason is recorded on the parent's deletion event so the trace explains why
// it was reaped; children carry "parent deleted" (issue #757).
func (pm *PIDManager) deleteWithChildren(state *session.SessionState, reason string) {
	if states, err := pm.repo.ListAll(); err == nil {
		for _, s := range states {
			if s.ParentSessionID == state.SessionID {
				pm.deleteSession(s, "parent deleted")
			}
		}
	}
	pm.deleteSession(state, reason)
}

// cleanupChildren removes all child sessions of the given parent.
func (pm *PIDManager) cleanupChildren(parentID string) {
	states, err := pm.repo.ListAll()
	if err != nil {
		return
	}
	for _, s := range states {
		if s.ParentSessionID == parentID && !strings.Contains(s.TranscriptPath, "?session=") {
			pm.deleteSession(s, "parent finished — child cleanup")
		}
	}
}
