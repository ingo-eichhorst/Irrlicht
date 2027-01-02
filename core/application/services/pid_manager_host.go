package services

import "irrlicht/core/domain/session"

// RequiresKnownHost reports whether adapter has opted into the host-ancestry
// admission gate (Process.RequireKnownHost), so callers can decide whether
// it's worth resolving a cwd before calling AllowsSession.
func (pm *PIDManager) RequiresKnownHost(adapter string) bool {
	return pm.requireKnownHost[adapter]
}

// AllowsSession reports whether a new session should be admitted for adapter,
// given the candidate PID (if any) a synchronous one-shot discovery attempt
// finds at cwd. Adapters that don't opt into RequireKnownHost always return
// true — this check is additive and inert everywhere except antigravity.
//
// When the adapter opts in: a PID discovered now but whose ancestry doesn't
// resolve to a known terminal/IDE rejects admission outright, so no
// SessionState (and no menu-bar circle) is ever created for it. No PID found
// yet fails open — discovery is best-effort and a real session's process is
// virtually always already running by the time its transcript file appears,
// but a rare timing race must not block a legitimate session forever.
//
// Uses the same claim-aware disambiguator as TryDiscoverPID (via sessionID)
// so this check and the real PID binding that follows always agree on which
// PID they're looking at — a mismatch would let the gate ancestry-check a
// stale/unrelated PID sharing the same cwd instead of the one that's actually
// about to be bound. An adapter that declares a HostGatePID gives that up on
// purpose: the gate judges only what that lookup names, and binding may name
// another process, which is then admitted unjudged (hostGateCandidate).
//
// Note what a `true` from here does and does not mean, because #1525 turned on
// it: only the LAST return is a gate outcome. The four before it — the adapter
// did not opt in, no discoverer is installed, no PID was found, no gate is
// wired — are admissions the gate was never asked about, and they are
// indistinguishable from a resolved interactive host at this layer and at every
// layer above it. That is why the gate's own outcomes are counted where they
// are decided rather than here.
func (pm *PIDManager) AllowsSession(sessionID, adapter, cwd, transcriptPath string) bool {
	if !pm.requireKnownHost[adapter] {
		return true
	}
	pid := pm.hostGateCandidate(sessionID, adapter, cwd, transcriptPath)
	if pid == 0 {
		return true
	}
	if pm.isKnownHost == nil {
		return true
	}
	return pm.isKnownHost(sessionID, pid)
}

// hostGateCandidate returns the PID the host gate judges for a session, or 0
// when there is none: the adapter's HostGatePID's answer when it declares one,
// else the PID binding would name.
func (pm *PIDManager) hostGateCandidate(sessionID, adapter, cwd, transcriptPath string) int {
	discover := pm.hostGatePIDs[adapter]
	if discover == nil {
		return pm.DiscoverPIDOnly(sessionID, adapter, cwd, transcriptPath)
	}
	pid, err := discover(cwd, transcriptPath, pm.claimAwareDisambiguate(sessionID))
	if err != nil {
		return 0
	}
	return pid
}

// captureLauncher invokes the launcher-env reader if one is installed and
// the session does not yet have a launcher recorded. Safe to call multiple
// times; only populates on the first successful read.
//
// The read is of launcherSourcePID's answer, which is pid itself except for a
// root its adapter's Process.LauncherPID attributes to another process
// (#2083); state.PID is never changed here. A root bound to a host with no
// client (hostedWithoutClient) captures none (#2107): the host's env is the
// spawning client's, not the session's.
func (pm *PIDManager) captureLauncher(state *session.SessionState, pid int) {
	if pm.launcherEnv == nil || state == nil || state.Launcher != nil || pid <= 0 {
		return
	}
	if pm.hostedWithoutClient(state.Adapter, pid) {
		return
	}
	// hostKnown is deliberately ignored: a first capture has no stored host to
	// protect, and refusing the read over an unresolved one would leave the
	// session with no Launcher at all — losing the herdr address, and with it
	// herdr host resolution, to buy nothing. The refresh paths, which do have
	// something to lose, are where it is honoured (#1485).
	if l, _ := pm.launcherEnv(pm.launcherSourcePID(state, pid)); l != nil {
		state.Launcher = l
	}
}

// launcherSourcePID returns the PID whose env and tty feed state's launcher
// while state is bound to pid: its adapter's Process.LauncherPID answer when
// that names a process (#2083), else pid. The hook reads the adapter's own
// processes, so it runs only behind the adapter's observe consent, like
// sharedPIDOwners and releasedPIDs, and only while the launcher read it feeds
// is granted.
//
// Its caller is captureLauncher, so it runs on three paths, each where the
// launcher read it feeds already runs and only while the session has no
// launcher yet. Both bind paths hold assignMu: assignPIDLocked takes it
// directly, and the detector's applyPendingPID runs inside
// processActivityLocked, which both of its callers wrap in
// WithSessionStateLock (read in session_detector_activity.go). The third is
// the startup seed (backfillLauncher). Its cost is the adapter's to bound;
// codex's is described on codex.LauncherPID.
// refreshMultiplexerHosts skips a hosted root rather than ask it on every
// sweep, and AdoptSelfReportedHerdrPane does not consult it: only pi's hooks
// send that report, and pi declares no LauncherPID.
func (pm *PIDManager) launcherSourcePID(state *session.SessionState, pid int) int {
	hook := pm.launcherPIDs[state.Adapter]
	if hook == nil || !pm.observeAllowed(state.Adapter) {
		return pid
	}
	if !pm.launcherGranted() {
		return pid
	}
	if src := hook(state.CWD, state.TranscriptPath, pid); src > 0 {
		return src
	}
	return pid
}

// boundToSessionHost reports whether state is bound to its adapter's session
// host (Process.SessionHostArgv) and that adapter declares a LauncherPID —
// the roots whose launcher must never be read from their own PID once set
// (#2083). Behind observe consent, because it reads the bound PID's argv.
func (pm *PIDManager) boundToSessionHost(state *session.SessionState) bool {
	return pm.launcherPIDs[state.Adapter] != nil && pm.onSessionHost(state.Adapter, state.PID)
}

// captureRoute invokes the route reader if one is installed and the session
// does not yet have an INFORMATIVE route recorded. Safe to call multiple
// times.
//
// RouteDenied is deliberately NOT locked in the way every other status is:
// it means "the permission was pending or denied at read time", a fact about
// consent state, not about the process's environment — and consent can
// change after this capture runs. Every other status
// (observed/absent/unreadable/malformed) is locked in on first read,
// matching captureLauncher's own set-once shape for Launcher. For an
// env-sourced route that is exact (the env is fixed at exec time); for a
// settings-sourced one it is the value at first assignment — see
// RouteReader for the mid-session-edit limitation.
//
// Before this guard existed, ObserveRoute's non-nil-on-every-call contract
// (unlike LauncherEnvReader, which returns nil on denial) meant the very
// first capture attempt under a pending grant stored `denied` permanently:
// state.Route != nil was already true, so no later call — including
// backfillRoute (pid_manager_backfill.go) — ever looked again, even after the
// user granted the permission. A caller must still supply a FRESH grant-state
// read each call (the wiring in startup_permissions.go reads
// permService.Granted per invocation) for the retry to see the grant.
func (pm *PIDManager) captureRoute(state *session.SessionState, pid int) {
	if pm.routeEnv == nil || state == nil || pid <= 0 {
		return
	}
	if state.Route != nil && state.Route.Status != session.RouteDenied {
		return
	}
	state.Route = pm.routeEnv(pid, state.Adapter, state.CWD)
}

// captureBackground flags state as a background agent when the reader recognizes
// its PID, stamping Detached from the captured Launcher TTY. Must run AFTER
// captureLauncher so the controlling TTY is known. Returns true when it set
// Background so callers can persist (#744).
//
// Set-once, but only the IDENTIFICATION half: this is a no-op once Background
// is already set, when no reader is installed, or for an unrecognized PID.
// Detached is not an identification, it is derived from a field that is
// explicitly repairable, so it is re-derived by refreshBackgroundDetached on
// the paths that repair it (#1546).
func (pm *PIDManager) captureBackground(state *session.SessionState, pid int) bool {
	if pm.background == nil || state == nil || state.Background != nil || pid <= 0 {
		return false
	}
	bg := pm.background(pid)
	if bg == nil {
		return false
	}
	bg.Detached = detachedFromLauncher(state.Launcher)
	state.Background = bg
	if state.NumbersOnly != "" {
		state.DropText() // the job's label says what it works on (#2372)
	}
	return true
}

// detachedFromLauncher derives BackgroundAgent.Detached from the launcher a
// session currently holds: no controlling terminal ⇒ no window/tab owns it,
// which is the "detached" signature (#744). One function so the first stamp
// and every later re-derivation cannot drift apart on what the badge means.
func detachedFromLauncher(l *session.Launcher) bool {
	return l == nil || l.TTY == ""
}

// refreshBackgroundDetached re-derives Detached for a session that already
// carries a background badge, and reports whether the value moved so the
// caller can persist and push only on a real change. It is #1546.
//
// Launcher.TTY has two ways of being empty and they are not the same fact: the
// process genuinely has no controlling terminal, or the `ps` behind
// processTTY was killed by its 2s ceiling and never answered. Nothing that
// reaches this layer distinguishes them — ReadLauncherEnv discards
// hostIdentity's completeness verdict for the agent's own read — so
// captureBackground's first stamp can be a claim made on no evidence. Read
// that discard carefully before building on it: its stated reasons (see
// ReadLauncherEnv's doc comment) are about the ANCESTRY walk and predate
// #1533 folding the tty probe into the same bit, so the verdict being dropped
// now carries tty information its rationale does not cover.
//
// The rest of the codebase already handles that correctly by treating an empty
// TTY as MISSING rather than absent: launcherBackfillNeedsFor returns
// `tty: l.TTY == ""`, and both refresh paths re-read it until one answers. What
// was missing is the second half — the badge derived from that field never
// followed it, because captureBackground is set-once and a record carrying a
// wrong badge is by definition one that already has a Background. So the
// repair ran and its result was discarded, and since SessionState is persisted
// whole the badge outlived the daemon that wrote it: a permanent amber "no open
// window; runs in the daemon pool" on a session with a perfectly good terminal.
//
// This can only ever move the badge true → false, which is why it is a repair
// and not a new way to be wrong: applyLauncherBackfill copies a fresh TTY only
// when it is non-empty, AdoptHostIdentity refuses to move a client's tty onto a
// pane that has none, and no path ever nils a stored Launcher — so the field
// this reads is monotone once set. Correcting a stale FALSE (an agent whose
// window closed after capture) would need the stored TTY to be invalidated,
// which nothing does today; that is a separate gap, not one this closes.
func refreshBackgroundDetached(state *session.SessionState) bool {
	if state == nil || state.Background == nil {
		return false
	}
	want := detachedFromLauncher(state.Launcher)
	if state.Background.Detached == want {
		return false
	}
	state.Background.Detached = want
	return true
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

// launcherGranted reports whether the user allows the launcher capture. True
// without a gate, as in most tests.
func (pm *PIDManager) launcherGranted() bool {
	return pm.launcherReadAllowed == nil || pm.launcherReadAllowed()
}
