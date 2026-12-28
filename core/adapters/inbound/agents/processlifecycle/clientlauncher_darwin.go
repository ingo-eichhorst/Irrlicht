//go:build darwin

package processlifecycle

import (
	"context"

	"irrlicht/core/domain/session"
)

// herdrClientLauncher resolves the host-window identity of the herdr session
// addressed by socketPath, by reading it from the attached client exactly the
// way it would be read from any directly-hosted agent (hostIdentity). Returns
// (nil, true) when nothing is attached, or when every attached client was read
// and none has a local GUI host — an SSH client has a real tty but no local
// window, and reporting one anyway is the misroute #1348 removed. (nil, false)
// is the third state, "I could not look": either the lsof probe did not run
// (#1485) or a candidate's own identity could not be read (#1492).
//
// "Was read and has no host" rather than "reported no host" is the whole of
// #1492; resolveClientHostIdentity's doc carries the argument, and this
// function only passes its verdict through.
//
// A miss costs at most clientHostBudget, and that is a real ceiling rather
// than a sum of per-child ones (#1529): resolveHerdrClientLauncherVia derives
// ONE deadline covering the lsof scan and every candidate behind it. Before
// that the cost here was bounded by a COUNT — up to maxClientCandidates
// candidates, each two independent ancestry walks plus a tty `ps`, the
// bundle-id walk paying a `plutil` per hop up to maxAncestry — so one resolve
// could run to tens of seconds inside a 5s liveness-sweep tick. A cache HIT is
// free either way and is the common case; the budget bounds the miss.
//
// Only ever called with a socket path the daemon captured from the pane's own
// $HERDR_SOCKET_PATH, so a resolved identity always accompanies a complete
// herdr address; the session keeps addressing herdr (session.Launcher.pane()
// tests HerdrPaneID before TmuxPane) rather than any tmux/kitty identity
// adopted from the client.
//
// Every outcome is memoized briefly, non-answers included, because every pane
// of one herdr server shares a socket and both the startup seed and the
// liveness sweep resolve them one after another, synchronously: an lsof scan
// costs ~0.3s on a quiet machine, so eight panes would otherwise pay eight
// identical scans before the daemon starts serving.
//
// Memoizing the non-answer REVERSES #1485's rule, which was "never memoize a
// non-answer" on the grounds that "caching 'unknown' would spread a single
// failed probe across every session that shares this socket for the next 5
// seconds, which is the opposite of what the tri-state buys". Both halves of
// that reason stopped holding, and the replacement rule is below (#1514):
//
//   - Spreading an unknown is INERT, so it is not the opposite of what the
//     tri-state buys. What the tri-state buys is that a probe which did not run
//     is never mistaken for a detach and never clears a stored host — and a
//     memoized non-answer keeps that exactly, because it is stored AS a
//     non-answer and every consumer of the bit sees the identical (nil, false)
//     pair either way: captureLauncher ignores it outright, and backfillLauncher
//     and refreshMultiplexerHosts both route it through applyMultiplexerHostBackfill, which
//     returns before touching the stored launcher. The one thing a cached
//     unknown costs is deferring a RECOVERY — a probe that would have
//     answered. Note the honest bound on that deferral is a SWEEP, not a TTL:
//     the entry expires one TTL after the probe that wrote it, but nothing
//     reads it in between, so what a user observes is quantized to
//     refreshMultiplexerHosts' cadence. See the TTL note below.
//   - The failure the reason describes is no longer the failure that arrives
//     here. #1485 was written when the only non-answer was a failed lsof probe,
//     which fails fast, so re-paying it per pane was nearly free and the spread
//     was the only cost worth naming. #1492 routed the most EXPENSIVE outcome in
//     this function to the same branch: every candidate probed and none
//     readable, which is the whole clientHostBudget spent before an answer
//     arrives. Re-paying now dominates, and the trade the rule was making
//     inverted. (Until #1529 that outcome had no ceiling at all — up to
//     maxClientCandidates candidates, two independent ancestry walks each on
//     readProcInfo's 2s ceiling, with a `plutil` per hop — which is why #1514's
//     memo made it rarer without making it shorter.)
//
// The new rule: the memo holds what ONE probe of this socket determined, for
// one TTL — an answer or the absence of one. A non-answer keeps probed=false on
// the way out, so nothing downstream can tell a cached one from a fresh one.
//
// The unknown deliberately shares the answer's TTL rather than getting a
// shorter one of its own. A shorter TTL does not survive the interleaving: the
// sweep iterates sessions, not sockets, so two panes of one herdr server need
// not be adjacent, and any TTL shorter than a whole sweep pass can expire
// between them.
//
// What a deferred recovery actually costs, stated honestly rather than as one
// TTL: the reader is the liveness sweep, so recovery lands on the next sweep
// whose probe runs. SweepDeadPIDs (pid_manager_liveness.go) ticks at 5s and backs off
// to 15s after three clean sweeps — the idle steady state — so the worst case
// is about one 15s interval. At the 5s cadence it can instead take two
// intervals, because entry.at is stamped when the probe FINISHES rather than
// when the pass began, so an entry written late in a pass is not yet expired
// when the next pass reaches it. It cannot slip further than that, because
// clientHostMemo.get does not restamp on a hit: a sweep served from the memo
// costs nothing and so cannot keep pushing the expiry ahead of itself.
func herdrClientLauncher(socketPath string) (*session.Launcher, bool) {
	return herdrClientHosts.resolve(socketPath, resolveHerdrClientLauncher)
}

func resolveHerdrClientLauncher(socketPath string) (*session.Launcher, bool) {
	return resolveHerdrClientLauncherVia(socketPath, herdrClientPIDs, hostIdentity)
}

// tmuxClientLauncher resolves the host-window identity of the tmux session
// displayed in socketPath's server, by reading it from an attached client
// exactly the way a herdr pane's is read (#1501, #1350's counterpart).
//
// It is #1350 one step cheaper, and the step it saves is the whole reason this
// was worth doing separately: herdr has to be asked WHO holds its per-session
// client log open, with an `lsof` scan, while tmux answers the question itself
// in one line of output. Everything downstream — the candidate cap, the
// aggregate budget, the tri-state, the #1492 poisoning rule — is the same code
// (resolveClientHostIdentityVia).
//
// Process ancestry cannot substitute for it, which is why the indirection is
// needed at all rather than being a cheaper alternative to a walk: the tmux
// server daemonizes at first use and is reparented to PID 1 (measured, tmux
// 3.6a — a pane's shell has the server as its parent and the server has init),
// so the walk from a pane terminates at init having found nothing. That is
// exactly what left a genuine tmux pane with no host at all after #1499, and
// therefore with a click that did nothing.
//
// The same memoization argument as herdr's applies and is stronger: every pane
// of one tmux server shares a socket, and a user with eight panes open is
// ordinary. Every outcome is memoized, non-answers included — clientHostMemo
// carries #1514's rule and its argument.
//
// Only ever called with a socket path the daemon parsed from the pane's own
// $TMUX, so a resolved identity always accompanies the pane address it belongs
// to; AdoptHostIdentity puts that address back over the client's own (the
// client is a GUI terminal and carries none), which is what keeps control and
// the macOS TmuxActivator addressing the pane rather than the window.
func tmuxClientLauncher(socketPath string) (*session.Launcher, bool) {
	return tmuxClientHosts.resolve(socketPath, resolveTmuxClientLauncher)
}

func resolveTmuxClientLauncher(socketPath string) (*session.Launcher, bool) {
	return resolveTmuxClientLauncherVia(socketPath, tmuxClientPIDs, hostIdentity)
}

// resolveTmuxClientLauncherVia is resolveTmuxClientLauncher with both probes
// injected. It derives the aggregate deadline rather than taking one, for the
// reason resolveHerdrClientLauncherVia's doc gives: a test driving it exercises
// clientHostBudget itself rather than a budget the test supplied.
//
// The two functions are deliberately NOT merged into one parameterised by its
// scan. They would differ only in the probe, and the probe is already a
// parameter — but the budget derivation is the thing under test in both, and a
// single shared body reached through two one-line wrappers is what
// resolveHerdrClientLauncherVia already is. What is shared is the part that can
// drift (the loop, the budget, the tri-state); what is duplicated is two lines
// naming this producer's own probes.
func resolveTmuxClientLauncherVia(socketPath string, scan clientPIDProbe, identify hostIdentityProbe) (*session.Launcher, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), clientHostBudget)
	defer cancel()
	pids, probed := scan(ctx, socketPath)
	if !probed {
		return nil, false
	}
	return resolveClientHostIdentityVia(ctx, clientLoopTmux, pids, identify)
}

// clientPIDProbe is the attached-client scan resolveHerdrClientLauncherVia
// makes — the lsof half of the budget, injected so a test can drive the loop
// behind it without a live herdr server.
type clientPIDProbe func(ctx context.Context, socketPath string) (pids []int, probed bool)

// resolveHerdrClientLauncherVia is resolveHerdrClientLauncher with both probes
// injected. It DERIVES the aggregate deadline rather than taking one, so a test
// driving it exercises clientHostBudget itself rather than a budget the test
// supplied — the same reason #1390 collapsed a receiver's two constructors into
// the one the daemon builds.
//
// One context spans both stages on purpose: two deadlines, one per stage, would
// read as a bound while summing to twice the budget, and what the herdr
// indirection costs is one number, so it is one context.
//
// What sharing COSTS, stated rather than argued away. The two stages compete
// for one budget and the scan goes first, so an lsof that runs to nearly
// clientHostBudget and still SUCCEEDS leaves the loop nothing: every candidate
// is abandoned and the answer is (nil, false). On a machine where lsof is
// chronically slow-but-answering, a herdr host would then never resolve, where
// before #1529 it resolved slowly. Three things bound that, and none of them
// makes it go away:
//
//   - It fails to the SAFE side. A non-answer clears no stored host (#1492) and
//     the memo re-probes on the next sweep, so the cost is a deferred recovery
//     rather than a wrong answer.
//   - The band is narrow. An lsof at its own shelloutTimeout is normally KILLED
//     rather than slow, and a killed one is already (nil, false) via
//     lsofProbeRan — so only the slow-and-successful window is new.
//   - Somebody would now see it, which is the ONE of the three that changed.
//     #1558 counts it: `client_host_loops[].starved_by_scan` in the diagnostics
//     bundle's probes.json is exactly this case — an abandonment with no
//     candidate probed, so nothing but the scan can have spent the budget — and
//     it is keyed per multiplexer, because a merged figure could not say
//     whether the ~0.3-0.45s lsof or the ~14ms `tmux list-clients` had starved.
//     Until then the degradation was invisible by construction: #1573's
//     abandonment scalar counted the loop spending its own share identically.
//
// Splitting the budget between the stages is the obvious alternative and is
// deliberately still NOT taken: it needs evidence about the real distribution
// of scan times, which #1529 has none of and which a starvation COUNT does not
// supply either — the count says whether the case ever occurs, not what a
// per-stage cap should be. This is the same trade #1553 records for the git
// adapter — an unbounded call that answered slowly becomes a bounded one that
// does not answer at all — and #1603 reached the same conclusion for DORA's
// stages, declining a per-stage split for the same missing distribution.
func resolveHerdrClientLauncherVia(socketPath string, scan clientPIDProbe, identify hostIdentityProbe) (*session.Launcher, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), clientHostBudget)
	defer cancel()
	pids, probed := scan(ctx, socketPath)
	if !probed {
		return nil, false
	}
	return resolveClientHostIdentityVia(ctx, clientLoopHerdr, pids, identify)
}
