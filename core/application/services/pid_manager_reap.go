package services

import (
	"fmt"
	"strings"
	"syscall"
	"time"

	"irrlicht/core/domain/session"
)

// reapDeadOrInfraPID handles the two ways a bound PID can prove the session is
// gone: the process has actually exited (ESRCH), or — for the case ESRCH can
// never catch — the PID is alive but is the adapter's background infra (e.g.
// Claude Code's --bg-spare pool helper) that discovery mis-bound rather than
// the interactive session; such a helper outlives every session, so it must
// be recognized by argv instead of liveness (issue #727). Returns true when it
// reaped the session via HandleProcessExit. A PID <= 0 is left untouched —
// PID=0 ghosts are handled by the readyTTL sweep below, not here.
func (pm *PIDManager) reapDeadOrInfraPID(snap livenessSnapshot) bool {
	if snap.pid <= 0 {
		return false
	}
	if syscall.Kill(snap.pid, 0) == syscall.ESRCH {
		pm.HandleProcessExit(snap.pid, snap.state.SessionID, "pid exited (ESRCH)")
		return true
	}
	if pm.isBoundToInfra(snap) {
		pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
			fmt.Sprintf("pid %d is %s background infra, not the session — reaping ghost",
				snap.pid, snap.adapter))
		pm.HandleProcessExit(snap.pid, snap.state.SessionID,
			fmt.Sprintf("infra-bound ghost: pid %d is %s background infra, not the session", snap.pid, snap.adapter))
		return true
	}
	return false
}

// sweepStaleSnapshot applies the readyTTL-branch special cases to one
// snapshot, in priority order: finished/zombie subagents, PID=0 ghosts whose
// transcript went stale shortly after creation, and finally the general
// idle-beyond-TTL reap. Each case is mutually exclusive with the others for a
// given snapshot (a child session is fully handled by reapStaleChild and
// never falls through to the PID=0 or TTL checks), mirroring the original
// continue-chained control flow.
func (pm *PIDManager) sweepStaleSnapshot(snap livenessSnapshot) {
	// Child sessions: clean up immediately when ready, or when stale
	// (transcript stopped updating — zombie from a previous run). Exception:
	// DB-backed adapters (TranscriptPath contains "?session=") manage their
	// own session lifetime via maxAge; their subagents are persistent
	// historical records, not transient process-bound children.
	if snap.parentSessionID != "" {
		pm.reapStaleChild(snap)
		return
	}

	// Sessions with PID=0 that are ready: the process likely exited before
	// PID discovery succeeded. Clean up quickly (30s) rather than waiting the
	// full readyTTL — BUT only if the transcript itself is stale. A
	// freshly-written transcript with no PID yet means PID discovery is
	// still catching up (e.g. Claude hasn't written ~/.claude/sessions/
	// <pid>.json yet, or multiple claude processes share a cwd and the
	// metadata lookup is retrying). Deleting under those conditions causes
	// the flap loop in issue #109.
	if pm.reapUnboundReadyGhost(snap) {
		return
	}

	if !pm.reapsIdleTopLevel(snap) {
		return
	}
	pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
		fmt.Sprintf("%s session (pid=%d) idle for >%v, deleting",
			snap.sessionState, snap.pid, pm.readyTTL))
	pm.deleteWithChildren(snap.state,
		fmt.Sprintf("%s session (pid=%d) idle >%v — liveness sweep", snap.sessionState, snap.pid, pm.readyTTL))
}

// reapsIdleTopLevel reports whether an idle top-level session is due for
// deletion by the liveness sweep. Broken out of sweepStaleSnapshot so the
// decision has a name and the sweep reads as dispatch rather than as a ladder
// of guards.
func (pm *PIDManager) reapsIdleTopLevel(snap livenessSnapshot) bool {
	if !isStaleUpdatedAt(snap.updatedAt, pm.readyTTL) {
		return false
	}
	if pm.livePIDKeeps(snap) {
		return false
	}
	return snap.sessionState == session.StateReady || snap.pid == 0
}

// livePIDKeeps reports whether snap's process is still alive and so keeps the
// session from the idle reap — unless that process is a host whose life says
// nothing about the session's (idlesOnHost).
func (pm *PIDManager) livePIDKeeps(snap livenessSnapshot) bool {
	if snap.pid <= 0 || syscall.Kill(snap.pid, 0) != nil {
		return false
	}
	return !pm.idlesOnHost(snap)
}

// idlesOnHost reports whether snap's root is bound to its adapter's session
// host (onSessionHost) while that adapter declares no ReleasedPID — the root
// whose live PID is no evidence the session is still open (#2107).
// The host outlives every session it holds, and with no release probe nothing
// else ends one: opencode 2.x's service hosts the sessions no client runs, and
// a client detaching writes nothing distinctive to the store (#2104's
// measurement). So for such a root the ready-session TTL is the end rule,
// which reapsIdleTopLevel applies. Codex declares a ReleasedPID and ends a
// released root through endReleasedRoots instead, so its idle roots keep the
// live-PID protection: TestCheckPIDLiveness_IdleCodexRootOnAppServerIsNotReapedAsInfra
// is that lock.
func (pm *PIDManager) idlesOnHost(snap livenessSnapshot) bool {
	return pm.releasedPIDs[snap.adapter] == nil && pm.onSessionHost(snap.adapter, snap.pid)
}

// onSessionHost reports whether pid is adapter's session host: the adapter
// declares a Process.SessionHostArgv and pid's argv matches it. Behind observe
// consent, because it reads the PID's argv; an unreadable argv is not the
// host, as the SessionHostArgv contract has it — which also covers a pid <= 0,
// whose argv processlifecycle.ReadArgv answers nil without a read.
func (pm *PIDManager) onSessionHost(adapter string, pid int) bool {
	isHost := pm.sessionHosts[adapter]
	if isHost == nil || pm.hostReadArgv == nil {
		return false
	}
	return pm.observeAllowed(adapter) && isHost(pm.hostReadArgv(pid))
}

// hostedWithoutClient reports whether pid is adapter's session host while the
// adapter declares no LauncherPID — a root bound there has no client process
// to take a launcher from (#2107). Opencode 2.x's service is such a host: it
// hosts the sessions no client runs, and it inherits the env of whichever
// client spawned it, so its terminal is no session's.
func (pm *PIDManager) hostedWithoutClient(adapter string, pid int) bool {
	return pm.launcherPIDs[adapter] == nil && pm.onSessionHost(adapter, pid)
}

// reapStaleChild deletes snap when it's a finished or zombie subagent (ready,
// its transcript stopped updating, or its transcript is confirmed deleted)
// and notifies onChildDeleted so the parent — which may have been held in
// `working` solely because of this child — gets re-evaluated. Without that
// nudge the parent stays stuck until its own next transcript event, which may
// never come for a finished session. DB-backed adapters are exempt: they
// manage their own subagent lifetime via maxAge.
func (pm *PIDManager) reapStaleChild(snap livenessSnapshot) {
	if strings.Contains(snap.transcriptPath, "?session=") {
		return
	}
	if snap.sessionState != session.StateReady && !snap.childTranscriptGone() {
		return
	}
	reason := "child ready — liveness sweep"
	if snap.sessionState != session.StateReady {
		reason = "child transcript stale — liveness sweep"
	}
	pm.deleteSession(snap.state, reason)
	if pm.onChildDeleted != nil {
		pm.onChildDeleted(snap.parentSessionID)
	}
}

// childTranscriptGone reports whether the child's transcript says it is
// finished or gone, for reapStaleChild.
//
// A subagent whose transcript has been deleted outright (its worktree
// was torn down mid-run, or similar) is orphaned regardless of its own
// State or inherited PID — subagents share their parent's PID rather than
// owning one, so a live PID proves nothing about this specific child, and
// the sweep is its only backstop (see the comment on isStartupZombie).
// isDeletedTranscript can't tell "deleted" apart from "not written yet",
// so it's only trusted once the child has existed for orphanTranscriptAge
// — long past any normal spawn-to-first-write race.
//
// A background agent its parent still awaits is spared the stale-mtime
// term only (#2184): a long model call leaves its transcript unwritten
// past orphanTranscriptAge while the agent runs. A deleted transcript still
// counts as gone for it, reapStaleChild still reaps it once it is ready, and
// the parent's own exit removes it through deleteWithChildren.
func (snap livenessSnapshot) childTranscriptGone() bool {
	stale := !snap.awaitedBackgroundAgent && isStaleTranscript(snap.transcriptPath)
	return stale ||
		(isDeletedTranscript(snap.transcriptPath) &&
			time.Since(time.Unix(snap.state.FirstSeen, 0)) > orphanTranscriptAge)
}

// reapUnboundReadyGhost deletes snap when it's a ready, non-child session
// that never got a PID and whose transcript has been stale for over 30s —
// the pre-session-never-bound-a-process signature. Returns true when it
// deleted the session.
func (pm *PIDManager) reapUnboundReadyGhost(snap livenessSnapshot) bool {
	if snap.pid != 0 || snap.sessionState != session.StateReady {
		return false
	}
	if time.Since(time.Unix(snap.updatedAt, 0)) <= 30*time.Second {
		return false
	}
	if !isStaleTranscript(snap.transcriptPath) {
		return false
	}
	pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
		"ready session with no PID and stale transcript for >30s, deleting")
	pm.deleteWithChildren(snap.state,
		"ghost reaped: PID=0, ready, stale transcript >30s — pre-session never bound a process")
	return true
}

// isBoundToInfra reports whether snap's still-alive bound PID is one of the
// adapter's background-infra processes (per its Process.ExcludeArgv) rather than
// the interactive session — AND the session has been inert long enough that
// reaping cannot interrupt real work. It returns false when no reaper is wired,
// the adapter declares no ExcludeArgv, the PID's argv is unreadable (never reap
// on absence of evidence — the ExcludeArgv contract), the session is a subagent
// (it shares the parent's PID), or either staleness guard fails. The two guards
// (stale transcript AND stale UpdatedAt) make this strictly narrower than the
// TTL-branch reap below: a genuinely active session — including one blocked on a
// permission prompt, which is bound to the real `claude` PID, not infra — is
// never reaped here.
func (pm *PIDManager) isBoundToInfra(snap livenessSnapshot) bool {
	if pm.readArgv == nil || snap.pid <= 0 || snap.parentSessionID != "" {
		return false
	}
	exclude := pm.argvExcluders[snap.adapter]
	if exclude == nil {
		return false
	}
	if !isStaleTranscript(snap.transcriptPath) || !isStaleUpdatedAt(snap.updatedAt, pm.readyTTL) {
		return false
	}
	return exclude(pm.readArgv(snap.pid))
}

// isStaleUpdatedAt mirrors SessionState.IsStale on a snapshotted UpdatedAt so
// the staleness test reads the frozen value rather than the live pointer's
// (issue #628).
func isStaleUpdatedAt(updatedAt int64, maxAge time.Duration) bool {
	if maxAge <= 0 {
		return false
	}
	return time.Since(time.Unix(updatedAt, 0)) > maxAge
}
