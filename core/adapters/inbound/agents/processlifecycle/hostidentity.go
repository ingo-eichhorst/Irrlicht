package processlifecycle

import (
	"context"

	"irrlicht/core/domain/session"
)

// clientHostFor resolves the identity of the client displaying l's pane, for
// the one multiplexer l's session lives in.
//
// Three-valued on purpose, and the third value is the one worth reading twice.
// addressesAPane says l carries a pane address at all; probed is the
// #1485/#1492 tri-state for that pane's host. They come apart in exactly one
// case and it is the case #1499 was filed about: a launcher that carries a
// $TMUX_PANE it INHERITED — a GUI terminal or IDE launched from inside a pane —
// addresses a pane whose host it must not adopt, because its own host is real
// and the pane's belongs to a different process. So that case answers
// (nil, false, true): "this addresses a pane, and the pane's host was not
// looked up", which is precisely the shape ReadLauncherEnv's hostKnown contract
// tells a merging caller not to clear fields on.
//
// Since #1582 that case no longer arrives from ReadLauncherEnv, which drops the
// inherited address one step earlier (dropInheritedTmuxPane), so the branch is
// reached only by tests today. It is kept rather than deleted because it guards
// a DIFFERENT failure from the one that drop fixes — adopting a stranger's
// window onto a session that has its own, which is #1499 rather than #1582 —
// and the two are not one edit apart.
//
// It is the dispatcher, and having one is the point: the two producers differ
// only in how they enumerate clients (clientpids_darwin.go), and the ORDER they are
// tried in is #1348's — herdr first, because a herdr server started from inside
// a tmux pane hands every pane it spawns a $TMUX_PANE that is the server's.
// session.Launcher.pane applies the same precedence for the adoption's
// put-back, and the two must not disagree.
func clientHostFor(l *session.Launcher) (client *session.Launcher, probed, addressesAPane bool) {
	switch {
	case l.HerdrPaneID != "":
		client, probed = herdrClientLauncher(l.HerdrSocketPath)
		return client, probed, true
	case l.TmuxPane == "":
		return nil, false, false
	case !tmuxPaneAwaitsItsClient(l):
		return nil, false, true
	default:
		client, probed = tmuxClientLauncher(l.TmuxSocket)
		return client, probed, true
	}
}

// tmuxPaneAwaitsItsClient reports whether l is a tmux pane whose host can only
// come from the attached client.
//
// It is deliberately NARROWER than "$TMUX_PANE is set", and the difference is
// the whole reason #1499 keyed its suppression on tmux's own TERM_PROGRAM
// marker rather than on the pane address. $TMUX_PANE is not self-describing:
// every descendant of a pane inherits it, so a GUI terminal or IDE launched
// from inside one (`code .`, `kitty`) carries a stale pane address next to a
// perfectly good host identity of its own. Resolving THAT session's tmux client
// and adopting it would replace a correct host with the window displaying a
// pane the session is not in — the #1348 misroute, arriving through the fix for
// it.
//
// The three-term test is what tells those apart, and each term is doing work:
//
//   - TmuxPane non-empty: there is a pane address to resolve a client for.
//   - TermProgram and HostBundleID both empty: nothing has claimed a host for
//     this process. A descendant that reports its own $TERM_PROGRAM never had
//     it suppressed (launcherFromEnv), and one that reports none of its own —
//     kitty, upstream kitty#4793 — has just had it recovered by the ancestry
//     fallbacks, which hostIdentity deliberately runs for tmux for exactly that
//     reason. Either way the host is the process's own and is not the client's
//     to overwrite.
//
// A genuine pane passes all three, because its ancestry terminates at the
// reparented tmux server: the walk is inert there (hostIdentityVia says so),
// which is what leaves the two host fields empty for it and for nothing else.
// So this is the same "no local window" test resolveClientHostIdentityVia
// applies to a CANDIDATE, applied one level up to decide whether to look for
// candidates at all.
//
// Since #1582 the same three terms answer a second question — whether the pane
// address is worth RECORDING at all — and dropInheritedTmuxPane below asks it
// through this function rather than restating the terms. The two questions are
// the same one: an address that is not this process's own is neither a pane
// whose client we may adopt nor a pane we may address.
func tmuxPaneAwaitsItsClient(l *session.Launcher) bool {
	return l.TmuxPane != "" && l.TermProgram == "" && l.HostBundleID == ""
}

// dropInheritedTmuxPane clears l's tmux address when that address is not the
// process it was read from's own.
//
// $TMUX_PANE is inherited by every descendant of a pane, so a GUI terminal or
// IDE launched from inside one (`code .`, `kitty`, `open -a iTerm`) carries a
// pane address belonging to a different process in a different window. #1499
// already keeps such a session's own host identity — its suppression keys on
// tmux's own TERM_PROGRAM marker — and copied the pane address alongside it.
// Everything that routes on that address then addressed a stranger's pane
// (#1582). That is the failure #1348 removed for herdr, reached through the
// one field #1499 deliberately left populated for a descendant. (The consumer
// has since grown a socket requirement of its own, #1593 — an independent rule
// that would not have caught this one, because $TMUX is inherited beside
// $TMUX_PANE and a descendant carries both.)
//
// The CAPTURE is the only place this can be decided, which is why the fix is
// here and no consumer was touched by it. A stored launcher cannot tell the two
// apart: a genuine pane that adopted its client's identity (#1501) and a
// descendant that reported its own end up with the same fields —
// {TermProgram: iTerm.app, ITermSessionID, TmuxPane, TmuxSocket} — and nothing
// records which process the host came from. Requiring BOTH tmux fields the way
// a herdr address requires both of its own does not discriminate either: $TMUX
// is inherited beside $TMUX_PANE, so a descendant carries the socket too.
//
// It runs AFTER the ancestry fallbacks, and not inside launcherFromEnv, because
// the env alone does not answer the question. tmux stamps TERM_PROGRAM=tmux
// onto the panes it spawns, and a kitty window launched from a pane inherits
// exactly that (kitty sets no TERM_PROGRAM of its own, upstream kitty#4793) —
// so at env time a genuine pane and a kitty descendant are the same map, and an
// env-only check would leave that descendant addressing the pane kitty was
// launched from rather than its own kitty window. The walk is what separates
// them: from a genuine pane it
// terminates at the reparented tmux server having found nothing, and from a
// descendant it finds the host app.
//
// It fails towards DROPPING. An address wrongly dropped costs click-to-focus
// for that one session, which keeps its own host and stays visible; an address
// wrongly kept raises a terminal the user was not looking at, and no amount of
// it being rare makes that the better
// error. The residual is a descendant whose host cannot be resolved at all (no
// $TERM_PROGRAM of its own, no `.app` in its ancestry): it is indistinguishable
// from a genuine pane here and keeps the address, which is the same residual
// #1499's suppression already accepted.
func dropInheritedTmuxPane(l *session.Launcher) {
	if l.TmuxPane == "" || tmuxPaneAwaitsItsClient(l) {
		return
	}
	l.TmuxPane, l.TmuxSocket = "", ""
}

// hostIdentity resolves the window-owning identity of pid: its whitelisted
// env, the ancestry fallbacks, and its controlling TTY. This is the sequence
// that answers "which window is this process displayed in", and it is applied
// twice — once to the agent, and once to a herdr client standing in for it
// (clienthost_darwin.go). Keeping it in one function is what stops the two from
// drifting when a step is added.
//
// complete reports whether the reads behind that answer actually ran, so a
// caller can tell "this process has no local window" from "I could not read
// this process" (#1492). It is false when an ancestry walk aborted rather than
// reaching a verdict — on an unreadable process, or on a bundle-id probe that
// was never answered (#1524) — and, since #1533, when the controlling-TTY read
// never answered either. Every bounded shellout behind this answer now feeds
// it; the TTY one did not, because it runs after complete is computed and
// nothing folded it back in.
//
// It deliberately says nothing about the env read, which cannot fail: the
// ProcessObserver port defines an unreadable env as an empty map rather than
// an error, and all three implementations discard it (process_darwin.go,
// process_linux.go, process_other.go).
//
// On darwin that costs nothing, because an env yielding no host is exactly the
// condition that makes the ancestry fallbacks run — so a false "no local
// window" always passes through a walk, and the walk is where the distinction
// can be drawn. **That argument does not carry to linux or other**, where both
// ancestry helpers are stubs reporting complete: there the env IS the only host
// source, so a failed `/proc/<pid>/environ` read reports complete here. It is
// inert only because herdrClientLauncher — the sole consumer of this bit — is
// itself a stub off darwin. A second consumer on another platform needs the
// port widened first, and must not read this comment as saying otherwise.
//
// The ordering is load-bearing: ancestry before TTY, and both before any
// adoption by the caller.
//
// ctx carries the caller's aggregate budget, and every bounded shellout below
// derives its own shelloutTimeout from it — so a child is killed at whichever
// comes first, its own ceiling or the budget. That composition is what makes
// #1529's aggregate deadline real rather than advisory: this function is
// applied once per herdr candidate, and a candidate cut short by the shared
// budget reports complete=false, which is already the "could not be read"
// non-answer #1492 gave it. Callers with no aggregate to impose pass
// noAggregateBudget().
func hostIdentity(ctx context.Context, pid int) (l *session.Launcher, complete bool) {
	return hostIdentityVia(ctx, pid, processTTY)
}

// ttyProbe is the controlling-TTY read hostIdentityVia makes, injected so the
// #1533 non-answer can be arranged — a real `ps` cannot be driven over its
// ceiling on purpose. Same idiom as resolveHostBundleIDVia's two probes.
type ttyProbe func(ctx context.Context, pid int) (string, bool)

// hostIdentityVia is hostIdentity with the TTY read injected.
func hostIdentityVia(ctx context.Context, pid int, readTTY ttyProbe) (l *session.Launcher, complete bool) {
	// Env may be empty (err != nil) — hardened-runtime processes hide it
	// from sysctl. Don't bail here: the ancestry fallback below is the only
	// signal we have in that case. launcherEnvKeys is this reader's own
	// extraction set; the endpoint-route reader (endpoint_route.go) passes
	// its own, disjoint set instead (#2002).
	env, _ := osProc.EnvOf(pid, launcherEnvKeys)

	l = launcherFromEnv(env)
	complete = true

	// The ancestry fallbacks resolve the *host application* of the process
	// tree, so they are skipped for a herdr pane: that tree leads to the herdr
	// server, which is a different terminal from the one the pane is displayed
	// in — and often no terminal at all, once the server detaches. Running
	// them would undo launcherFromEnv's suppression by another route (a server
	// started in the foreground from kitty would give every pane
	// TermProgram=kitty plus a backfilled kitty socket and window id).
	//
	// The ancestry walk is cached because three guarded blocks may all need it
	// (kitty TermProgram override, hardened-runtime TermProgram fallback,
	// kitty field back-fill). Walking the ppid chain once instead of up to
	// three times keeps this bounded — each readProcInfo is a `ps` shellout
	// with a 2s ceiling.
	//
	// A tmux pane is deliberately NOT skipped here, though the same argument
	// looks like it should apply. It does not: tmux's server is reparented to
	// PID 1, so the walk from a genuine pane terminates there having found
	// nothing — it is inert, not dangerous, and cannot put back what
	// launcherFromEnv suppressed. Meanwhile it is the only thing that recovers
	// a host for a process launched from a pane by a terminal that reports
	// none of its own (kitty), whose fields the suppression above drops. So
	// skipping it would buy no correctness and cost exactly that case.
	if l.HerdrPaneID == "" {
		complete = applyAncestryFallbacks(ctx, l, pid, &ancestryProbe{pid: pid, reads: newAncestryReads()})
	}

	// Here rather than in launcherFromEnv, because the answer needs the walk
	// above: see dropInheritedTmuxPane.
	dropInheritedTmuxPane(l)

	// Capture the controlling TTY so Terminal.app (and potentially others)
	// can target the exact tab — Terminal.app's AppleScript dictionary
	// matches tabs by `tty` but has no session-UUID analog.
	tty, ttyProbed := readTTY(ctx, pid)
	l.TTY = tty
	// #1533: the TTY read is the third bounded shellout behind this answer, and
	// it was the one whose verdict was dropped — it runs AFTER complete is
	// computed, so folding it in has to be explicit. Its polarity is #1492's
	// rather than #1513's: this is enrichment, so the bit to carry is "this
	// field is missing rather than absent", not "admit on no evidence".
	return l, complete && ttyProbed
}
