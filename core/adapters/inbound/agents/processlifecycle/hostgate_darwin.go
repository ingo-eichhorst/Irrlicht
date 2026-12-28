//go:build darwin

package processlifecycle

import "context"

// IsKnownInteractiveHost reports whether pid's process ancestry traces back to
// a recognized terminal emulator or IDE (the curated termProgramByAppName map,
// via resolveHostFromAncestry), or to another host known to embed a real
// terminal (knownEmbeddedHostBundleIDs, e.g. Obsidian), or to a server whose
// terminals have no app above them (knownTerminalServers, e.g. tmux, #2330). It
// gates session admission for adapters whose process can be spawned non-interactively by
// unrelated tooling — issue #784, where a third-party menu-bar app (CodexBar)
// kept an Antigravity `agy` CLI process running in the background for quota
// polling, with no distinguishing argv or cwd.
//
// Unlike resolveHostBundleIDFromAncestry (which accepts ANY top-level app, for
// click-to-focus purposes where bringing an unrecognized host forward is still
// useful), this is a real allow-list: an ancestor that is a legitimate `.app`
// but isn't a curated terminal/IDE and isn't in knownEmbeddedHostBundleIDs
// returns false — which is exactly what excludes CodexBar.
//
// It honours the completeness bit both walks report (#1492) and fails OPEN on a
// walk that could not be completed (#1513). An aborted walk and a genuine miss
// both resolve to "", and they are different facts: the second is the #784
// evidence itself, the first is no evidence at all.
//
// The direction is the opposite of #1492's for the same bit, because this call
// site is an ADMISSION gate rather than a click target: a false answer here does
// not degrade an enrichment, it declines a legitimate session outright. It
// declines it permanently, too — SessionDetector caches the rejection in
// hostGateRejected, checks that cache ahead of the gate, and never evicts from
// it — so one slow `ps` cost the user a session for the lifetime of the daemon.
// Failing open is what core/pkg/cliversion already does for a CLI version it
// cannot read, what PIDManager.AllowsSession (this function's only caller)
// already does for a PID it cannot discover, and what this function's own
// linux/other stubs already do unconditionally.
//
// A COMPLETED walk that found no allow-listed host still rejects: that is #784
// and it is unchanged.
//
// Which outcome each evaluation reached IS counted (#1525): the walk is
// classified once, by hostGateOutcomeFrom, and this bool is derived from that
// classification rather than computed beside it. hostgate.go carries why the
// count lives here and not at the admission gate above, and what the bundle does
// with it. The per-probe non-answer counts underneath it are #1534's, and the
// two figures reconcile: since #1574 a walk stopped by an ANSWERED "no such
// process" is its own row rather than an abort, so admitted.walk_aborted means a
// child that did not answer and can be read against those counts directly.
//
// Measured on one machine, plutil stays ~25x under its ceiling even at 12x CPU
// oversubscription, so whatever triggers a real non-answer is not CPU pressure
// and is still unidentified.
//
// That is also why #1529 bounded the herdr client indirection and left THIS
// call site running under noAggregateBudget(): here an aggregate deadline would
// manufacture the very non-answer the gate fails open on, so it would move
// answers toward admitting — invisibly, per the paragraph above. The walks
// therefore remain bounded by a COUNT (two of them, up to maxAncestry hops
// each, every hop a `ps` and possibly a `plutil` at shelloutTimeout), which is
// a real standing hazard on the discovery path and is stated rather than
// implied. noAggregateBudget carries the polarity argument for both call sites
// side by side.
//
// "Complete" means every probe in the walk was ANSWERED, which is wider than
// "no readProcInfo call failed" — the walk also shells out to plutil (#1524).
// resolveHostBundleIDFromAncestry says why that mattered; bundleIDVia is where
// the line between an answer and a non-answer is drawn.
func IsKnownInteractiveHost(pid int) bool {
	return hostGateFor(pid).admits()
}

// hostGateFor is IsKnownInteractiveHost's outcome rather than its verdict, and
// is what the production entry point (HostGate, hostgate.go) evaluates.
//
// Both spellings go through this one function, so the logging gate and the bare
// predicate cannot disagree about a pid — the #1390 lesson, which is that "the
// thing under test" and "the thing the daemon builds" must be one object rather
// than two that are believed to match.
func hostGateFor(pid int) hostGateOutcome {
	return hostGateOutcomeSharingReads(noAggregateBudget(), pid, newAncestryReads(), bundleIDForAppPath)
}

// isKnownInteractiveHostSharingReads builds both walks over ONE per-resolve
// read memo and hands them to isKnownInteractiveHostVia (#1544).
//
// This is the call site the sharing matters most at, and the reason is the
// short-circuit one function down: walk 2 runs only when walk 1 found nothing
// AND completed, which for walk 1 means it walked the chain to its END. So walk
// 2 never reads a PID walk 1 did not already read — the duplication here is not
// partial, it is total. Measured on a synthetic chain that misses the curated
// map: 2 x depth `ps` execs, D duplicates at depth D, up to maxAncestry.
//
// Both probes are injected rather than the two walks, which is the difference
// from isKnownInteractiveHostVia below: that one exists so the ORDER between
// the walks is testable, this one so what the walks READ is countable. A test
// that injected walks could not observe a memo the walks are built out of.
func isKnownInteractiveHostSharingReads(ctx context.Context, pid int, reads *ancestryReads, bundleID bundleIDProbe) bool {
	return hostGateOutcomeSharingReads(ctx, pid, reads, bundleID).admits()
}

// hostGateOutcomeSharingReads is isKnownInteractiveHostSharingReads' outcome.
func hostGateOutcomeSharingReads(ctx context.Context, pid int, reads *ancestryReads, bundleID bundleIDProbe) hostGateOutcome {
	return hostGateOutcomeVia(ctx, pid,
		func(ctx context.Context, pid int) (string, int, walkEnd) {
			term, hostPID, complete := resolveHostFromAncestryVia(ctx, pid, reads.probe)
			return term, hostPID, walkEndOf(complete, reads)
		},
		func(ctx context.Context, pid int) (string, int, walkEnd) {
			host, hostPID, complete := resolveHostBundleIDVia(ctx, pid, reads.probe, bundleID)
			if host == "" && complete {
				// No app the walk could name: the chain may hold a terminal server
				// (#2330). An app it did name keeps deciding, so a listed server
				// below a background app does not admit it.
				host, hostPID, complete = nearestNamedAncestor(ctx, pid, reads.probe, terminalServerName)
			}
			return host, hostPID, walkEndOf(complete, reads)
		})
}

// walkEnd is how an ancestry walk ended, as the #784 gate reads it.
//
// The walks themselves still return a bare `complete bool`, and that is the
// decision rather than a step not taken: three callers consume that bit and only
// this one acts on the difference between its two false cases. hostIdentity's
// consumer (resolveClientHostIdentity) wants both treated alike — a candidate
// that vanished between the lsof scan and the identity read means the candidate
// LIST is stale, so "I could not look" is the honest answer there and clearing a
// stored host on it would be the #1348 misroute — and ReadLauncherEnv discards
// completeness entirely. Widening the shared bit would carry a distinction two
// callers must then be shown to ignore, in exchange for the same behaviour.
//
// So the reason travels beside the bit, from the per-resolve read memo that is
// the only object seeing every read of one evaluation (ancestryReads.gone), and
// walkEndOf below is where the two are put back together.
type walkEnd int

const (
	// walkCompleted is a walk that reached its verdict on its own terms: it
	// found a host, ran out of chain, or ran out of depth.
	walkCompleted walkEnd = iota
	// walkProcessGone is a walk stopped because a `ps` ANSWERED that a process
	// in the chain does not exist (#1574). No verdict about the host either —
	// there is no ancestry left to read — but nothing failed to answer.
	walkProcessGone
	// walkUnanswered is a walk stopped by a bounded child that did NOT answer: a
	// `ps` or `plutil` killed by its ceiling, never started, or whose fork
	// failed (#1492/#1513/#1524). Also the end a `ps` that answered with an
	// unparseable line reaches, which readProcInfo's doc states out loud.
	walkUnanswered
)

// walkEndOf pairs a walk's completeness bit with the reason its reads recorded.
//
// The lookup is safe in the only shape it is used — one evaluation, one memo,
// both walks — because a read that fails ends its walk immediately and walk 2
// runs only after walk 1 completed, so a resolve has at most one failed read and
// this flag is that read's reason. ancestryReads.gone carries the same argument
// at the field it is stored in.
func walkEndOf(complete bool, reads *ancestryReads) walkEnd {
	switch {
	case complete:
		return walkCompleted
	case reads.sawProcessGone():
		return walkProcessGone
	default:
		return walkUnanswered
	}
}

// ancestryWalk is the shape resolveHostFromAncestry and
// resolveHostBundleIDFromAncestry share, as the gate consumes it: a host string,
// the PID it was found at, and how the walk ended.
type ancestryWalk func(ctx context.Context, pid int) (host string, hostPID int, end walkEnd)

// isKnownInteractiveHostVia is IsKnownInteractiveHost with both walks injected,
// so the ORDER between them is testable — the pure isKnownInteractiveHostFrom
// below cannot see it, and no arrangement of live processes can drive the two
// walks to different verdicts on purpose.
//
// The `complete` half of the short-circuit is load-bearing, not an
// optimization, and the asymmetry between the two allow-lists is why: walk 1
// recognizes every curated terminal and IDE by app name (termProgramByAppName),
// while walk 2 recognizes exactly the hosts in knownEmbeddedHostBundleIDs and
// knownTerminalServers. So walk 2 can CONFIRM an embedded host and can
// never rule out a curated one. Letting it answer alone after walk 1 aborted
// would reject every iTerm, VS Code, kitty and JetBrains session whose first
// walk timed out — #1513 again, one walk over, and the very sessions this gate
// exists to admit.
//
// The consequence, stated plainly because it is the trade and not an accident:
// a walk 1 that aborts TRANSIENTLY (its ps over the 2s ceiling, rather than an
// unreadable process) admits without re-probing, where a second walk might have
// completed and found CodexBar. That is the deliberate polarity — a re-probe
// could only move the answer toward rejection, on evidence this gate has
// already decided not to trust.
func isKnownInteractiveHostVia(ctx context.Context, pid int, walkTerm, walkBundle ancestryWalk) bool {
	return hostGateOutcomeVia(ctx, pid, walkTerm, walkBundle).admits()
}

// hostGateOutcomeVia is isKnownInteractiveHostVia's outcome, and is the ONE
// place a gate evaluation is counted (#1525).
//
// Counted here rather than in the pure hostGateOutcomeFrom below, or in
// hostGateFor above, and the middle is the right place for a reason at each
// end. hostGateOutcomeFrom is reached by a table test with synthetic inputs and
// no walk behind it, so counting there would count decisions nobody made;
// hostGateFor is reached only with live ancestry, so counting there would leave
// every outcome but the machine's own unreachable from a test. This function is
// the innermost point that both performs one complete evaluation and can be
// driven to any of them by injecting the walks.
func hostGateOutcomeVia(ctx context.Context, pid int, walkTerm, walkBundle ancestryWalk) hostGateOutcome {
	term, _, end := walkTerm(ctx, pid)
	bundleID := ""
	if term == "" && end == walkCompleted {
		// Only reached when walk 1 ran to a verdict, so this also skips the
		// duplicate ps shellouts whenever the curated map already matched.
		bundleID, _, end = walkBundle(ctx, pid)
	}
	return observeHostGate(hostGateOutcomeFrom(term, bundleID, end))
}

// isKnownInteractiveHostFrom is the pure decision behind IsKnownInteractiveHost,
// split out so the allow-list logic can be tested with synthetic ancestry
// results instead of depending on whatever launched the test binary.
//
// Since #1525 it is derived from hostGateOutcomeFrom rather than deciding
// anything itself, so the bool the daemon acts on and the row the diagnostics
// bundle publishes come from ONE classification of ONE walk. A second copy of
// the allow-list check — one to decide, one to label — is the drift this repo
// keeps paying for elsewhere, and there is no version of it that fails
// visibly.
func isKnownInteractiveHostFrom(termProgram, bundleID string, end walkEnd) bool {
	return hostGateOutcomeFrom(termProgram, bundleID, end).admits()
}

// hostGateOutcomeFrom is the classification the gate's bool is derived from:
// which of the outcomes in hostgate.go this walk reached.
//
// How the walk ENDED is checked first and on its own: when it did not reach a
// verdict, termProgram and embeddedHost (a bundle id or a terminal server's
// name) are "" for a reason that says nothing about
// the host, so reading the allow-list at all would be reading a value that was
// never observed. That ordering is also what keeps the two admitted-on-no-
// evidence arms distinguishable from the completed-miss arm — all three carry
// the same two empty strings, and how the walk ended is the only thing
// separating a session admitted on no evidence from #784 doing its job.
//
// The two no-evidence arms are separated for the reason #1574 was filed:
// admitted.walk_aborted is meant to be read beside #1534's per-probe non-answer
// rows, and a walk stopped by an ANSWERED "no such process" made that row climb
// on a machine whose probes were perfectly healthy. Both still admit.
//
// Written as a switch with the fallthrough on the no-evidence side, so an end
// nobody classified admits rather than reaching the allow-list with values no
// walk observed — the same polarity admits()'s own trailing return takes, and
// TestEveryWalkEndDeclaresItsOutcome is what stops it becoming a place decisions
// hide.
//
// Pure, and deliberately does not count: it is reached by a table test with
// synthetic inputs and no walk behind it. hostGateOutcomeVia counts.
func hostGateOutcomeFrom(termProgram, embeddedHost string, end walkEnd) hostGateOutcome {
	switch end {
	case walkCompleted:
		if termProgram != "" || knownEmbeddedHostBundleIDs[embeddedHost] || knownTerminalServers[embeddedHost] {
			return hostGateHostMatched
		}
		return hostGateNoKnownHost
	case walkProcessGone:
		return hostGateProcessGone
	}
	return hostGateWalkAborted
}
