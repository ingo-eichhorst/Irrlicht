package services

import (
	"fmt"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// AdoptSelfReportedHerdrPane records the herdr pane sessionID reported for
// itself and, when that session's launcher has none, repairs it on the spot
// (#1936). paneID and socketPath are already validated and confined by the
// receiver that decoded them.
//
// # Why the repair is here rather than on a sweep
//
// A pane-less launcher asks for nothing: launcherBackfillNeedsFor returns no
// need for it, and refreshMultiplexerHosts skips it because
// hostedInAMultiplexerPane is false. Both are deliberate — they are what keeps
// a machine running no multiplexer from paying a read per session per sweep —
// and neither should change for this. Adding a "the pane might be missing"
// need would make needs.any() true for essentially every session on every
// machine, which is a cost regression against exactly what that gate exists to
// prevent (#1405, #1485, #1492).
//
// So the repair is driven by the event instead. A report arriving IS the cheap
// evidence that this session is in a herdr pane, and it is the only moment at
// which anything new can be learned, so one read is paid here and none
// anywhere else. A machine with no herdr never reaches this function: no
// report is ever sent.
//
// # Why it re-reads instead of writing the reported pane straight in
//
// Writing paneID onto the stored launcher would produce a session that
// addresses a pane and has no window to raise. The host of a pane belongs to
// the herdr CLIENT displaying it (#1350), which only ReadLauncherEnv resolves
// — and it would stay unresolved forever after, because the periodic refresh
// requires the fresh read to describe the same pane (SamePaneAs) and a read
// that cannot see the pane never will. Recording first and re-reading second
// is what puts the pane in front of that resolution.
//
// At most one read per report, and only for a session that is missing a pane:
// a session that already has one records the report — so a later read, after a
// daemon restart or a PID re-bind, is the cheap kind — and returns.
func (pm *PIDManager) AdoptSelfReportedHerdrPane(sessionID, paneID, socketPath string) {
	if pm.herdrPaneRecorder == nil {
		return
	}
	pid, paneMissing := pm.launcherPaneState(sessionID)
	if pid <= 0 {
		// No PID bound yet: the hook beat process discovery. Nothing is
		// stashed for later, because the extension re-sends the report at
		// every turn end — the next one finds a bound session. A stash would
		// buy one turn of latency in exchange for a map whose entries have no
		// natural end.
		return
	}
	pm.herdrPaneRecorder(pid, paneID, socketPath)
	if !paneMissing || pm.launcherEnv == nil {
		return
	}
	// Outside the lock, like every other launcher read: it can block on the
	// herdr socket and on the client probe, and assignMu serializes PID
	// discovery for every session.
	fresh, hostKnown := pm.launcherEnv(pid)
	if fresh == nil || fresh.HerdrPaneID == "" {
		// The report did not survive confirmation against herdr — the pane no
		// longer holds this pid, or no server answered. Either way the session
		// keeps what it had.
		return
	}
	state := pm.applySelfReportedHerdrPane(sessionID, fresh, hostKnown)
	if state == nil {
		return
	}
	pm.log.LogInfo(logComponentSessionDetector, sessionID,
		fmt.Sprintf("herdr pane adopted from the session's own report: pane=%q host_bundle_id=%q tty=%q",
			state.Launcher.HerdrPaneID, state.Launcher.HostBundleID, state.Launcher.TTY))
	pm.broadcast(outbound.PushTypeUpdated, state)
}

// launcherPaneState reports sessionID's PID and whether its launcher exists
// and is missing a herdr pane — the two facts AdoptSelfReportedHerdrPane
// decides on, read together under the lock so they cannot disagree.
//
// A session with no Launcher at all reports paneMissing false rather than
// true: there is nothing to repair yet, and captureLauncher will run the
// ordinary read (which now consults the report just recorded) when the PID is
// bound.
func (pm *PIDManager) launcherPaneState(sessionID string) (pid int, paneMissing bool) {
	pm.WithSessionStateLock(func() {
		state, err := pm.repo.Load(sessionID)
		if err != nil {
			return
		}
		if state == nil {
			return
		}
		pid = state.PID
		paneMissing = paneLessLauncher(state) != nil
	})
	return pid, paneMissing
}

// paneLessLauncher returns state's launcher when there is one and it carries no
// herdr pane — the single condition both halves of the self-report path decide
// on, so they cannot come to differ about what "needs a pane" means.
//
// Sequential guards rather than one disjunction: the three ways to answer nil
// are unrelated facts (no session, no launcher, a pane already resolved) and
// only the last of them is about this feature at all.
func paneLessLauncher(state *session.SessionState) *session.Launcher {
	if state == nil {
		return nil
	}
	if state.Launcher == nil {
		return nil
	}
	if state.Launcher.HerdrPaneID != "" {
		return nil
	}
	return state.Launcher
}

// applySelfReportedHerdrPane merges a read that resolved a pane into
// sessionID's stored launcher, returning the updated state when something
// changed and nil otherwise.
//
// Load-modify-save under WithSessionStateLock for the reason
// applyMultiplexerHostRefresh gives: the caller's read happened outside the
// lock, so the session may have been reaped or re-bound meanwhile, and the
// lock is the one assignPIDLocked takes around its own load-modify-save.
//
// The pane guard is re-checked rather than trusted from before the read: a
// concurrent capture may have resolved the same pane already, and overwriting
// it here would race two sources for one field.
func (pm *PIDManager) applySelfReportedHerdrPane(sessionID string, fresh *session.Launcher, hostKnown bool) *session.SessionState {
	var updated *session.SessionState
	pm.WithSessionStateLock(func() {
		state, err := pm.repo.Load(sessionID)
		if err != nil {
			return
		}
		launcher := paneLessLauncher(state)
		if launcher == nil {
			return
		}
		launcher.HerdrPaneID = fresh.HerdrPaneID
		launcher.HerdrSocketPath = fresh.HerdrSocketPath
		// hostKnown gates only the host adoption, exactly as
		// applyMultiplexerHostBackfill does: a client probe that did not run
		// yields empty host fields that mean "not looked up", and adopting them
		// would write emptiness over the ancestry-derived host the session
		// already has (#1485). The pane itself is unconditional — it came from
		// the process, not from the probe.
		if hostKnown {
			launcher.AdoptHostIdentity(fresh)
		}
		// The pane may have arrived with a tty the stored launcher lacked, and
		// BackgroundAgent.Detached is derived from it (#744/#1546).
		refreshBackgroundDetached(state)
		pm.touchAndSave(state)
		updated = state
	})
	return updated
}

// refreshMultiplexerHosts re-resolves the host window of every herdr-hosted session,
// on the periodic liveness sweep. Called from CheckPIDLiveness.
//
// Why the sweep and not capture time: every other Launcher field describes
// something fixed for the life of the process, so capturing it once is
// correct. A herdr pane's host is not — it belongs to whichever client is
// attached right now, and detaching in one terminal to re-attach in another is
// the entire point of a persistent multiplexer. Resolved once and never
// revisited, the session goes on naming the terminal the user walked away
// from, and a click raises that window: the misroute class #1348 was opened to
// remove, arriving by a slower route (#1405). The sweep is the only thing that
// runs while a session sits idle, which is exactly when a user re-attaches.
//
// Why not at focus time instead: the macOS row tap (SessionRowView →
// SessionLauncher.jump) reads the session state the app already holds and
// never round-trips to the daemon, so resolving there would route the
// most-used interaction in the app through the daemon. Refreshing here needs
// no click-path change — the corrected launcher rides the ordinary
// session_updated push.
//
// Why this is affordable on a 5s timer:
//
//   - It is gated on the *stored* launcher already being a herdr pane, so a
//     machine running no herdr sessions pays one bool per session per sweep
//     and never calls the reader at all.
//   - A herdr pane skips the process-ancestry walk by construction (see
//     hostIdentity), which is the `ps` shellout chain the non-herdr path
//     memoizes precisely because it is the expensive part. It still pays one
//     `ps` for its controlling tty (~2ms measured), which is why the read is
//     memoized per PID across the pass.
//   - The one genuinely costly step — the lsof scan that finds the
//     attached client, and the per-candidate identity probes behind it —
//     is memoized per socket path, so N panes of one herdr server cost one
//     probe per socket per TTL rather than N — "per sweep" while a pass runs
//     inside one TTL, which is the normal case and is now also the case under
//     the load that produces a non-answer, because #1529 capped what one such
//     probe can cost (clientHostBudget) rather than only how often it is
//     paid. That now holds for every outcome,
//     including the ones that determine nothing, and it did not always:
//     #1492 routed an unreadable candidate to the same "could not look"
//     answer as a failed scan, and #1485's rule was that such an answer is
//     never memoized — so from #1492 until #1514 this bullet was false in
//     exactly the case that costs the most: N panes each re-paid a scan
//     plus up to four candidates, every candidate two ancestry walks on a
//     2s ceiling, under precisely the load that made the candidate
//     unreadable. herdrClientLauncher carries the reversal and its
//     argument.
//   - applyLauncherBackfill reports no change when the client has not moved,
//     so the steady state writes nothing: no Save, no UpdatedAt bump, no push.
//     The UpdatedAt bump is churn only, not a lifetime hazard: this runs solely
//     for pid > 0 sessions, and sweepStaleSnapshot exempts any session with a
//     live PID from the readyTTL reap before UpdatedAt is ever consulted.
//
// The read runs outside assignMu deliberately: ReadLauncherEnv may block, and
// assignMu serializes PID discovery for every session. Only the merge is taken
// under the lock. What it may block FOR, on this path, is
// processlifecycle.shelloutTimeout + clientHostBudget: the pane's own
// controlling-tty `ps` plus one aggregate deadline over the whole herdr client
// indirection. That sum is asserted to fit inside SweepDeadPIDs' baseInterval,
// by processlifecycle's TestClientHostReadFitsTheLivenessSweepTick, which reads
// that cadence out of pid_manager_liveness.go rather than restating it. A pane
// whose process hides its environment is asked of herdr first, which is not in
// that sum (processlifecycle.ReadLauncherEnv).
//
// This said "for up to two seconds", and it was wrong in the same way the
// bullet above was: each shellout was bounded at 2s and the herdr candidate
// loop was bounded by a COUNT rather than by time, so one resolve could outlast
// this ticker — which drops ticks it overruns. #1529 gave that loop the
// aggregate deadline; the memo above makes the cost rarer, and this is what
// makes it short.
func (pm *PIDManager) refreshMultiplexerHosts(snaps []livenessSnapshot) {
	if pm.launcherEnv == nil {
		return
	}
	// Memoized for the duration of one pass because subagent sessions share
	// their parent's PID and each carries its own herdr launcher: a parent
	// with five subagents in one pane would otherwise pay six identical reads,
	// every one of them a `ps` shellout for the controlling tty.
	read := memoizedLauncherEnv(pm.launcherEnv)
	for _, snap := range snaps {
		if !snap.multiplexerPane || snap.pid <= 0 {
			continue
		}
		// A root bound to its adapter's session host is skipped (#2083): its
		// PID is the host's, whose env carries whichever pane the client that
		// spawned the host was in, and asking the LauncherPID hook for the
		// right process costs a process scan with no bound on every sweep. So
		// a hosted pane root's client reattach is not followed for that
		// root's life. The check is one argv read, and only for a pane
		// launcher of an adapter declaring the hook.
		if pm.boundToSessionHost(snap.state) {
			continue
		}
		fresh, hostKnown := read(snap.pid)
		if fresh == nil {
			continue
		}
		state := pm.applyMultiplexerHostRefresh(snap.state.SessionID, fresh, hostKnown)
		if state == nil {
			continue
		}
		// Not "host re-resolved": since #1546 this pass reports a change when
		// the host moved, when the background badge was re-derived from a
		// repaired tty, or both — and in the badge-only case all three values
		// printed here are identical to the ones printed last time, so the
		// older wording named the one thing that provably had NOT happened.
		pm.log.LogInfo(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("herdr session refreshed: term_program=%q host_bundle_id=%q tty=%q",
				state.Launcher.TermProgram, state.Launcher.HostBundleID, state.Launcher.TTY))
		pm.broadcast(outbound.PushTypeUpdated, state)
	}
}

// memoizedLauncherEnv wraps read so repeated calls for the same PID within one
// pass resolve it once. Deliberately per-pass and not a field: the whole point
// of the refresh is to observe a change between sweeps, so nothing here may
// outlive the sweep that created it.
func memoizedLauncherEnv(read LauncherEnvReader) LauncherEnvReader {
	type result struct {
		launcher  *session.Launcher
		hostKnown bool
	}
	seen := map[int]result{}
	return func(pid int) (*session.Launcher, bool) {
		if r, ok := seen[pid]; ok {
			return r.launcher, r.hostKnown
		}
		l, hostKnown := read(pid)
		seen[pid] = result{launcher: l, hostKnown: hostKnown}
		return l, hostKnown
	}
}

// applyMultiplexerHostRefresh merges fresh into sessionID's stored launcher and
// persists it, returning the updated state when something actually changed and
// nil otherwise — so the caller pushes only on a real move.
//
// The load-modify-save under WithSessionStateLock is not ceremony. The sweep's
// snapshot holds a deep copy (the repository hands those out so callers can
// mutate freely), so writing through it would persist nothing; and the lock is
// the one assignPIDLocked takes around its own load-modify-save of the same
// session, which is what keeps a concurrent PID discovery from being clobbered
// by this one.
func (pm *PIDManager) applyMultiplexerHostRefresh(sessionID string, fresh *session.Launcher, hostKnown bool) *session.SessionState {
	var updated *session.SessionState
	pm.WithSessionStateLock(func() {
		// Gone: reaped between the snapshot and here — possibly earlier in this
		// very sweep. Returning rather than saving is what stops a deleted
		// session being written back out.
		state, err := pm.repo.Load(sessionID)
		if err != nil || state == nil {
			return
		}
		// Present but no longer launcher-bearing: a separate concern from
		// existing, and the guard launcherBackfillNeedsFor's deref relies on.
		if state.Launcher == nil {
			return
		}
		needs := launcherBackfillNeedsFor(state.Launcher)
		if !needs.multiplexerHost {
			return
		}
		// The fresh read has to still be the same pane. It may not be: a PID
		// can be reused by an unrelated process, and assignPIDLocked re-binds a
		// session to a new PID while captureLauncher — set-once — keeps the old
		// Launcher (the --bg-spare pool re-bind of #727). Either way the reader
		// sees no HERDR_PANE_ID, so launcherFromEnv skips its herdr
		// early-return, hostIdentity runs the ancestry fallbacks that resolve
		// the herdr *server's* terminal, and AdoptHostIdentity would copy that
		// wholesale — re-introducing the #1348 misroute on a timer, which is
		// the opposite of what this refresh exists to do. A genuinely detached
		// pane still carries its own address, so the honest clear survives.
		//
		// SamePaneAs rather than a field comparison, because the question is
		// about the session's OWN pane and which multiplexer that is now has
		// two answers (#1501). Comparing both addresses would be wrong in the
		// direction that matters: a herdr client running inside tmux
		// contributes a TmuxPane of its own, and requiring THAT to be stable
		// would freeze the refresh for exactly the sessions whose client moved.
		if !state.Launcher.SamePaneAs(fresh) {
			return
		}
		changed := applyLauncherBackfill(state.Launcher, needs, fresh, hostKnown)
		// The tty this sweep may just have acquired is what
		// BackgroundAgent.Detached is derived from — launcherBackfillNeedsFor's
		// doc gives that derivation as the whole reason the tty need survives
		// the client adoption for a herdr pane. For such a session this is the
		// only repair that runs inside a daemon's lifetime; everything else
		// waits for a restart (#1546). It does not disturb the affordability
		// argument above: once badge and tty agree this reports no change, so
		// the steady state still writes nothing.
		if refreshBackgroundDetached(state) {
			changed = true
		}
		if changed {
			pm.touchAndSave(state)
			updated = state
		}
	})
	return updated
}
