package services

import (
	"fmt"
	"sort"
	"strings"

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
