package services

import (
	"time"

	"irrlicht/core/domain/session"
)

// backfillLauncher reattempts Launcher capture for pre-existing sessions that
// shipped before newer fields existed. Each missing field is filled in
// independently from a fresh env read, without clobbering fields that are
// already populated (the stored env-based identity is the authoritative one).
//
// Currently backfills:
//   - TTY: shipped after the initial Launcher type — older sessions are missing it.
//   - KittyPID: shipped to support per-process kitty activation (issue #326).
//     Without it, KittyActivator on macOS falls back to bundle-level activation
//     which can pick the wrong kitty when multiple kitty.app instances run.
//   - The host identity of a herdr pane (issue #1350), which is resolved from
//     the attached herdr client rather than from the pane itself. A session
//     that was detached when its PID was bound has no host to record, so this
//     is the path by which one attached since then is picked up at startup.
//     It is no longer the *only* such path: because a herdr pane's host is the
//     one Launcher field that is not static for the process's lifetime, it is
//     also re-resolved on every periodic liveness sweep (refreshMultiplexerHosts,
//     #1405). Both share launcherBackfillNeedsFor/applyLauncherBackfill, so
//     the seed and the sweep cannot drift apart on what a refresh means.
//
// A root bound to its adapter's session host whose adapter declares a
// LauncherPID keeps a launcher it already has (#2083): its own PID is the
// host's, whose env is not this session's terminal, so nothing is merged in
// from it. Nor is the stored launcher re-attributed: nothing records whether
// it was read from the host or from a client the hook named, and the review of
// PR #2090 found a counterexample for each rule tried that inferred it from
// the fields. A root with no launcher yet is captured above, through
// the hook. So a hosted root whose launcher came from the host — captured
// before #2083, or while its cwd was ambiguous — keeps it for its life.
func (pm *PIDManager) backfillLauncher(state *session.SessionState) {
	if state.Launcher == nil {
		pm.captureLauncher(state, state.PID)
		if state.Launcher != nil {
			pm.touchAndSave(state)
		}
		return
	}
	if pm.launcherEnv == nil {
		return
	}
	if pm.boundToSessionHost(state) {
		return
	}
	needs := launcherBackfillNeedsFor(state.Launcher)
	if !needs.any() {
		return
	}
	fresh, hostKnown := pm.launcherEnv(state.PID)
	if fresh == nil {
		return
	}
	if applyLauncherBackfill(state.Launcher, needs, fresh, hostKnown) {
		pm.touchAndSave(state)
	}
}

// backfillRoute reattempts Route capture for a session carrying no
// informative observation yet: nil (predates the field) or RouteDenied (the
// endpoint permission was pending or denied the last time this session was
// read). Mirrors backfillLauncher's top branch, minus its per-field merge —
// Route is one atomic value, not a struct assembled from independently
// missing parts.
//
// This is what makes a permission granted AFTER a session's first PID
// assignment actually take effect for that already-running session: nothing
// re-probes a live process's env continuously, so seeding at the next daemon
// startup is the sole retry path (#2002 review finding). Outside this seed,
// captureRoute runs only where a PID is first bound: assignPIDLocked on a NEW
// pid, and the activity pass that applies a pending one (#2010,
// processActivityLocked). Neither runs again for a session whose PID never
// changes.
func (pm *PIDManager) backfillRoute(state *session.SessionState) {
	if state.Route != nil && state.Route.Status != session.RouteDenied {
		return
	}
	before := state.Route
	pm.captureRoute(state, state.PID)
	if state.Route != before {
		pm.touchAndSave(state)
	}
}

// touchAndSave bumps UpdatedAt and persists state, ignoring the save error
// (mirrors the existing best-effort backfill-save call sites).
func (pm *PIDManager) touchAndSave(state *session.SessionState) {
	state.UpdatedAt = time.Now().Unix()
	_ = pm.repo.Save(state)
}

// launcherBackfillNeeds tracks which Launcher fields are missing and should
// be refreshed from a fresh env read.
type launcherBackfillNeeds struct {
	tty, kittyPID, kittyListen, kittyWindow, multiplexerHost bool
}

// any reports whether anything needs refreshing. Compares against the zero
// value rather than or-ing the fields, so a need added to the struct is covered
// without a second edit here.
func (n launcherBackfillNeeds) any() bool {
	return n != launcherBackfillNeeds{}
}

// launcherBackfillNeedsFor computes which fields of l are missing and
// eligible for backfill. The three Kitty-specific fields only ever need
// backfilling for a kitty launcher.
//
// A pane — herdr since #1350, tmux since #1501 — returns exactly one need, and
// it is unconditional. Both halves of that matter:
//
//   - None of the kitty ones, because a pane owns no kitty field — they are
//     adopted wholesale from the attached client (AdoptHostIdentity). Under
//     the earlier rule the kitty needs happened to be mutually exclusive with
//     the herdr one, since they all required TermProgram == "kitty" and the
//     herdr need required it to be empty. Dropping that precondition removes
//     the coincidence, and a herdr pane whose *client* runs in kitty is exactly
//     the shape that would satisfy both — so the exclusivity is now by
//     construction. Letting the per-field kitty copies run first would report
//     an update for a client that never moved.
//   - The tty need stays, and it is the one host-ish field that is NOT covered
//     by the adoption: AdoptHostIdentity deliberately refuses to move the
//     client's tty onto a pane that has none, because BackgroundAgent.Detached
//     is derived from it (#744). So a pane launcher stored without a tty —
//     processTTY's `ps` timed out at capture, say — has no other route to
//     acquiring one, and dropping this need would stall Terminal.app's
//     tab-level targeting for that session permanently.
//   - Unconditional, because "a host was already resolved" is not a reason to
//     stop looking. Every other Launcher field is static for a process's
//     lifetime; the attached client is not — detach-here-reattach-there is the
//     whole point of a persistent multiplexer, and gating on *no* host ever
//     being recorded meant a session that moved terminals kept naming the one
//     the user left (#1405).
//
// A TMUX pane ADDS the host need to the ordinary set instead of replacing it,
// which is the one place the two multiplexers are not symmetric. The herdr
// branch can replace, because $HERDR_PANE_ID is injected per pane and so always
// describes THIS pane; $TMUX_PANE is inherited by every descendant, so this
// branch was also reached by sessions whose host is their own and whose pane
// address is stale. Suppressing their kitty needs would take a working
// per-field backfill away from them in exchange for an adoption that
// ReadLauncherEnv correctly refuses to make, leaving them with neither.
//
// Since #1582 the capture no longer stores such an address, so the only
// launchers still carrying one were captured by an older daemon — see
// hostedInAMultiplexerPane. The asymmetry is kept because it is conservative
// for exactly those, not because it is load-bearing for a fresh capture.
func launcherBackfillNeedsFor(l *session.Launcher) launcherBackfillNeeds {
	if l.HerdrPaneID != "" {
		return launcherBackfillNeeds{tty: l.TTY == "", multiplexerHost: true}
	}
	isKitty := l.TermProgram == "kitty"
	return launcherBackfillNeeds{
		tty:         l.TTY == "",
		kittyPID:    isKitty && l.KittyPID == 0,
		kittyListen: isKitty && l.KittyListenOn == "",
		kittyWindow: isKitty && l.KittyWindowID == "",
		// Equivalent to hostedInAMultiplexerPane here — the herdr disjunct is
		// already spent by the early return above — and spelled as the field so
		// the two gates stay one set.
		multiplexerHost: l.TmuxPane != "",
	}
}

// applyLauncherBackfill copies each field fresh has that l is missing per
// needs. Returns true when any field was updated.
//
// hostKnown gates only the herdr host adoption, not the whole merge: the tty
// and kitty fields are read from the process itself and are unaffected by a
// client probe that did not run, so a pane still acquires a missing tty on a
// sweep where the host is unknown.
func applyLauncherBackfill(l *session.Launcher, needs launcherBackfillNeeds, fresh *session.Launcher, hostKnown bool) bool {
	updated := false
	if needs.tty && fresh.TTY != "" {
		l.TTY = fresh.TTY
		updated = true
	}
	if applyKittyLauncherBackfill(l, needs, fresh) {
		updated = true
	}
	if applyMultiplexerHostBackfill(l, needs, fresh, hostKnown) {
		updated = true
	}
	return updated
}

// applyMultiplexerHostBackfill adopts the host identity a fresh read resolved
// from the attached client. Split out for the same reason
// applyKittyLauncherBackfill is — applyLauncherBackfill stays one branch per
// *kind* of backfill — and because the two conditions it ANDs are unrelated
// facts about different things, which is worth a line each rather than a
// three-term conditional.
//
// needs.multiplexerHost comes from the STORED launcher: does this address a
// pane at all.
// hostKnown comes from the FRESH read: did it determine that pane's host — and
// since #1501 those are genuinely two questions rather than one asked twice,
// because a stored $TMUX_PANE can be inherited. Such a session satisfies the
// need and fails hostKnown, and the AND below is what leaves its own identity
// alone. fresh was
// produced by the same reader, so its host fields are already the attached
// client's, and a still-detached session yields none — AdoptHostIdentity then
// reports no change rather than writing empties over empties.
//
// Unless the reader could not determine the host at all, in which case those
// empties are not "detached" — they are "unknown", and adopting them clears a
// resolved host on a probe that never ran (#1485). The stored host stays until
// a probe actually answers; a genuine detach still clears it on the first
// sweep whose probe runs.
func applyMultiplexerHostBackfill(l *session.Launcher, needs launcherBackfillNeeds, fresh *session.Launcher, hostKnown bool) bool {
	if !needs.multiplexerHost || !hostKnown {
		return false
	}
	return l.AdoptHostIdentity(fresh)
}

// applyKittyLauncherBackfill copies the three kitty fields fresh has that l is
// missing per needs. Split out of applyLauncherBackfill so that function stays
// one branch per *kind* of backfill rather than one per field.
func applyKittyLauncherBackfill(l *session.Launcher, needs launcherBackfillNeeds, fresh *session.Launcher) bool {
	updated := false
	if needs.kittyPID && fresh.KittyPID != 0 {
		l.KittyPID = fresh.KittyPID
		updated = true
	}
	if needs.kittyListen && fresh.KittyListenOn != "" {
		l.KittyListenOn = fresh.KittyListenOn
		updated = true
	}
	if needs.kittyWindow && fresh.KittyWindowID != "" {
		l.KittyWindowID = fresh.KittyWindowID
		updated = true
	}
	return updated
}
