// Package processlifecycle owns the full process lifecycle for agent sessions:
// birth detection (polling) and death detection (exit watching). It unifies the
// previously separate processscanner and process/watcher packages. All OS
// coupling for process *discovery* (find-by-name/cmdline, cwd, file ownership,
// env) lives behind the outbound.ProcessObserver seam (process_darwin.go,
// process_linux.go, process_other.go), selected at compile time; this file,
// hostidentity.go and ancestry.go hold the OS-agnostic launcher-identity
// assembly, and procargs.go the darwin-specific KERN_PROCARGS2 parser used by
// the darwin observer.
package processlifecycle

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"irrlicht/core/domain/session"
)

// clientHostBudget is the ONE aggregate deadline covering an entire attached-
// client indirection: the scan that finds the attached clients and every
// candidate probed behind it (resolveHerdrClientLauncherVia and
// resolveTmuxClientLauncherVia, clientlauncher_darwin.go).
//
// It exists because every individual shellout on that path was bounded and the
// path was not (#1529). resolveClientHostIdentity loops over up to
// maxClientCandidates candidates; each costs two independent ancestry walks
// plus a tty `ps`, and the bundle-id walk pays a `plutil` per hop up to
// maxAncestry — so the bound was a COUNT, and one resolve could run to tens of
// seconds.
//
// ONE constant for BOTH producers, which #1501 decided rather than inherited.
// The two scans differ by more than an order of magnitude — `tmux -S <sock>
// list-clients` measured at 14ms/call against an `lsof` of a herdr client log
// at roughly 0.3s — so a per-producer budget was the obvious alternative. It is
// not taken, for three reasons:
//
//   - What the budget bounds is the CANDIDATE LOOP, and that is literally the
//     same function for both (resolveClientHostIdentityVia). The scan is the
//     cheap stage in both spellings; the ancestry walks behind it are what can
//     run to tens of seconds, and they do not know which producer found the pid.
//   - A cheaper scan does not want a smaller aggregate, it wants the same one:
//     it leaves MORE of the budget for the candidates, which is exactly the
//     trade resolveHerdrClientLauncherVia's doc says lsof loses.
//   - The sum this bounds has to fit inside one liveness-sweep tick, and that
//     assertion is over ONE number. Two constants would let one drift past the
//     tick while the test still passed on the other — a second number with no
//     second piece of evidence behind it.
//
// The value is set by what it has to fit inside rather than by what the probes
// cost: PIDManager.SweepDeadPIDs calls refreshMultiplexerHosts synchronously on
// its ticker, and Go's Ticker drops ticks it overruns, so a single client
// resolve delays dead-PID reaping for every session behind it.
// TestClientHostReadFitsTheLivenessSweepTick reads that cadence out of the
// services source and pins the sum against it, so the relation is measured
// rather than restated.
//
// Abandoning candidates is safe by construction and that is what makes the
// budget cheap: an abandoned candidate is a NON-answer (#1492), not a detach,
// so the caller is told "I could not look" and nothing clears a stored host.
//
// It lives here, platform-neutral, although the loop it bounds is darwin-only.
// The contract it defines is stated in ReadLauncherEnv's doc, which compiles on
// every platform, so a constant behind //go:build darwin would leave that doc
// naming a symbol a linux reader cannot look up, and would put the arithmetic
// that matters behind the same tag. It also belongs beside noAggregateBudget:
// together the two ARE the decision about which host reads get an aggregate and
// which deliberately do not, and splitting that across a build tag hides half
// of it.
//
// The order-of-magnitude gap the one-constant decision is argued against, since
// #1572 re-measurable rather than remembered: the herdr `lsof` scan is 289.5ms
// median / 339.7ms p99 / 257.4ms min (n=20, darwin/arm64, idle, warm), which is
// the "roughly 0.3s" above. The `tmux list-clients` side is NOT reproduced by
// that generator and stays as #1501 measured it (14ms/call) — asking a socket
// with no server STARTS one, so the generator refuses by default rather than
// having a side effect on a machine that may be running someone's session
// (IRRLICHT_MEASURE_TMUX_SOCKET opts in against a socket the operator names).
//
// regenerate: IRRLICHT_MEASURE_PROBE_COSTS=1 go test
// ./core/adapters/inbound/agents/processlifecycle/ -run TestMeasureProbeCosts -v
const clientHostBudget = 2 * time.Second

// noAggregateBudget is the context every host read that deliberately has NO
// aggregate deadline runs under. Naming it is the whole point: #1529 bounded
// the herdr client indirection (clientHostBudget above) and left these
// unbounded, and a named helper makes that a reviewable absence rather than a
// context.Background() whose meaning the next reader has to infer.
//
// Its two production call sites are the direct (non-herdr) launcher read in
// ReadLauncherEnv and the interactive-host admission gate
// (IsKnownInteractiveHost). Both keep exactly the aggregate they had before
// #1529 — a COUNT — and their reasons are OPPOSITE polarities rather than one
// shared argument, which is why they are stated separately instead of as
// "bounding either would change an answer":
//
//   - ReadLauncherEnv discards hostIdentity's completeness for the direct read
//     (see the call site), so an abandoned walk there arrives at consumers as a
//     determined "this process has no host" with hostKnown TRUE. Bounding it
//     would move answers in the host-CLEARING direction — the misroute #1348
//     opened and #1492 narrowed.
//   - IsKnownInteractiveHost fails OPEN on an incomplete walk (#1513), so
//     bounding it would move answers the other way: the #784 exclusion would
//     quietly stop excluding. Nothing counts how often either of its walks
//     fails to be answered (#1534), so that degradation would be invisible.
//     The standing cost is that this gate — reached synchronously from PID
//     discovery — is still bounded only by a COUNT: two walks of up to
//     maxAncestry hops, each hop a `ps` and possibly a `plutil`, every one of
//     them at shelloutTimeout. #1529 gathered no evidence about that path and
//     deliberately did not move it.
//
// It does not violate core/architecture_shellout_test.go, and note the reason
// is what is DONE with it rather than what it is: since #1559 that rule
// resolves this helper and would report it exactly like a literal
// context.Background(), so what keeps it legal is that nothing passes it to
// exec.CommandContext. Every shellout downstream still derives its own
// shelloutTimeout from it, so each CHILD keeps a ceiling. What is absent is
// only the ceiling ACROSS children.
func noAggregateBudget() context.Context { return context.Background() }

// CWDToProjectDir converts a working directory path to the directory name used
// by Claude Code under ~/.claude/projects/. Claude Code replaces both "/" and
// "." with "-", so "/Users/ingo/projects/foo" becomes "-Users-ingo-projects-foo"
// and "/path/.hidden/sub" becomes "-path--hidden-sub".
func CWDToProjectDir(cwd string) string {
	s := strings.ReplaceAll(cwd, "/", "-")
	return strings.ReplaceAll(s, ".", "-")
}

// launcherEnvKeys are the env vars whitelisted for launcher identity capture.
// Everything else is ignored — we never read the full env, only these keys.
var launcherEnvKeys = map[string]struct{}{
	"TERM_PROGRAM":      {},
	"ITERM_SESSION_ID":  {},
	"TERM_SESSION_ID":   {},
	"TMUX":              {},
	"TMUX_PANE":         {},
	"VSCODE_PID":        {},
	"TERMINAL_EMULATOR": {}, // JetBrains JediTerm sets this to "JetBrains-JediTerm"
	"KITTY_LISTEN_ON":   {}, // kitty remote-control socket path (e.g. "unix:/tmp/kitty-NNN/sock")
	"KITTY_WINDOW_ID":   {}, // kitty window ID for precise window targeting
	"KITTY_PID":         {}, // kitty.app PID; lets the macOS activator target this specific kitty instance
	"HERDR_PANE_ID":     {}, // herdr pane address (e.g. "w1:p2") — injected per pane, so unlike the vars above it always describes *this* pane
	"HERDR_SOCKET_PATH": {}, // herdr server socket; the complete addressing key for that server
}

// herdrClientLogName is the per-session file every attached herdr client holds
// open for writing, in the same directory as the server socket. It is what
// makes $HERDR_SOCKET_PATH — which the daemon already captures — a complete
// key for finding the client, with no need to also capture $HERDR_SESSION or
// to parse a client's argv (which differs between `herdr --session <name>`,
// a bare `herdr` on the default session, and `herdr session attach <name>`).
// Verified against herdr 0.8.0: the layout is identical for the default
// session (<config>/herdr.sock) and named ones
// (<config>/sessions/<name>/herdr.sock), and a session with no client attached
// has no writer on this file at all.
const herdrClientLogName = "herdr-client.log"

// herdrClientLogPath maps a captured $HERDR_SOCKET_PATH to the client log
// beside it. Returns "" for an empty socket path so callers inherit the
// "no address, no client" answer instead of probing a bare directory.
func herdrClientLogPath(socketPath string) string {
	if socketPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(socketPath), herdrClientLogName)
}

// ReadLauncherEnv returns the launcher identity captured from the process env
// of pid. Returns nil if env cannot be read or no interesting vars are present.
//
// hostKnown reports whether the host window could be *determined*, which is
// not the same as being found. It is false whenever this read established
// nothing: a pane whose client probe did not run (#1485 for herdr, #1501 for
// tmux), a pid that cannot be looked at at all (pid <= 0, or a process whose
// env, ancestry and tty all came back empty), and — at the wiring in
// cmd/irrlichd — a revoked launcher consent. A caller merging this read into a
// launcher it already holds must not clear host fields when hostKnown is false:
// their absence means "not looked up", not "gone". A caller capturing a
// session's first launcher may ignore it, because there is nothing to clear and
// dropping the read would cost the pane its address.
//
// Read it as "the host of the PANE this launcher addresses was determined",
// which is what the merging contract above actually needs, and which #1501
// separated from "a host was determined". For a launcher addressing no pane at
// all the two readings coincide and it is true, exactly as before.
//
// A process that merely INHERITED a $TMUX_PANE used to be the case that made
// the distinction bite: it has a host of its own and no claim on that pane's,
// so the answer for it was false and the merge left its own identity alone.
// Since #1582 it no longer carries the pane address at all
// (dropInheritedTmuxPane), so it is an ordinary launcher addressing no pane and
// the answer for it is true — which is also what stops the liveness sweep
// paying a re-read per tick for a session whose identity was never the pane's
// to change (services.hostedInAMultiplexerPane). The distinction itself stays:
// it is what a genuine pane whose client probe did not run still needs.
//
// Never prompts the user — on macOS we use
// `sysctl(kern.procargs2)` (no TCC prompt; `ps e` stopped exposing env on
// modern macOS). On Linux we read /proc/<pid>/environ. Other platforms return
// nil.
//
// On the herdr path this function is bounded at shelloutTimeout +
// clientHostBudget. One shelloutTimeout is the pane's own controlling-TTY
// `ps`, which is the ONLY child process the direct read starts for a herdr
// pane: launcherFromEnv returns early with HerdrPaneID set, hostIdentityVia
// skips the ancestry fallbacks for exactly that case, and the env read is a
// sysctl rather than a shellout. clientHostBudget is one aggregate deadline
// covering the entire client indirection below — the lsof scan and every
// candidate behind it. The sum is not restated here as a number, because a
// number a doc carries and nothing produces drifts: it is
// TestClientHostReadFitsTheLivenessSweepTick that measures it, against the sweep
// cadence that has to accommodate it. A pane whose environment cannot be read
// is asked of herdr first (adoptHerdrPane), which that sum leaves out. A server
// that accepts a request and does not answer costs herdrDialTimeout there, and
// twice that when the pane was remembered on it.
//
// It used to say "never blocks longer than 2 seconds", and then, honestly,
// that it said nothing at all. Every individual shellout was bounded at 2s and
// the function was not: resolveClientHostIdentity looped over up to
// maxClientCandidates candidates, each independently spending two ancestry
// walks plus a tty `ps`, with the bundle-id walk paying a `plutil` per hop.
// The bound was a COUNT, not a duration. #1529 gave that loop one aggregate
// deadline, so the arithmetic above is a real ceiling rather than a hope.
//
// The DIRECT path is deliberately still a count, and saying so is the point of
// scoping the sentence above to herdr. A non-herdr pid walks its ancestry
// under per-shellout ceilings only, up to maxAncestry hops on each of two
// walks. Bounding it would be a behaviour change in the host-CLEARING
// direction on a path #1529 has no evidence about: an abandoned direct walk
// returns an empty host with hostKnown TRUE — this function discards
// hostIdentity's completeness for the direct read, see below — which is
// exactly the shape the contract above tells callers they may act on. So the
// budget stops at the herdr indirection, and noAggregateBudget names what the
// direct read runs under instead.
func ReadLauncherEnv(pid int) (l *session.Launcher, hostKnown bool) {
	if pid <= 0 {
		return nil, false
	}
	// The agent's own identity deliberately ignores hostIdentity's second
	// return. hostKnown here is about the herdr CLIENT indirection below; a
	// direct session whose ancestry walk timed out is a different question
	// with different consumers (captureLauncher, launcherBackfillNeedsFor),
	// and widening it here would change behaviour for every non-herdr session
	// on a signal #1492 has no evidence about. See resolveClientHostIdentity
	// for the read that DOES act on it.
	l, _ = hostIdentity(noAggregateBudget(), pid)
	hostKnown = true

	// #1934: an agent that sets process.title overwrites the contiguous
	// argv+env region sysctl(kern.procargs2) exposes, so the read above found
	// no HERDR_PANE_ID for it even though the session is in a herdr pane. Ask
	// herdr, which certainly knows. See herdrpane.go for why the ancestry
	// fallback cannot recover it and why this is a socket read.
	//
	// Placed before clientHostFor deliberately: it consumes HerdrPaneID and
	// HerdrSocketPath, so recovering them here is also what makes #1350's
	// click-to-focus reach these sessions rather than only their pane id.
	adoptHerdrPane(l, pid)

	// A multiplexer pane's window belongs to the attached client, so its host
	// identity is resolved from that process instead — one indirection past
	// the ancestry walk (#1350 for herdr, #1501 for tmux). Runs after the TTY
	// capture so the pane keeps its own pty when nothing is attached, and is
	// overridden by the client's when something is: AdoptHostIdentity owns
	// that rule.
	if client, probed, addressesAPane := clientHostFor(l); addressesAPane {
		hostKnown = probed
		l.AdoptHostIdentity(client)
	}

	if l.IsEmpty() {
		// Nothing was determined, so say so rather than passing hostKnown
		// through: an empty read is "env, ancestry and tty all came back
		// blank", which is a hardened-runtime process or one that has already
		// exited as often as it is a process with genuinely no terminal. Every
		// consumer today bails on the nil before reading the flag, so this
		// costs nothing — but a future consumer that reads the flag first
		// would otherwise be told an unreadable process HAS no host.
		return nil, false
	}
	return l, hostKnown
}

// launcherFromEnv builds a Launcher from the whitelisted per-PID env vars
// alone, with no process-ancestry lookups. Split out of ReadLauncherEnv so
// the env-only assembly (TERM_PROGRAM and friends, tmux socket parsing,
// VS Code / JetBrains inference) can be reasoned about independently of the
// ancestry-walk fallbacks.
func launcherFromEnv(env map[string]string) *session.Launcher {
	// A herdr pane carries only its own address — see session.Launcher's
	// Herdr* fields for why everything else in that environment is a stale
	// description of the herdr server's. Returning early rather than clearing
	// fields one by one means an identity var added below later cannot
	// silently start leaking into herdr sessions (#1348).
	if pane := env["HERDR_PANE_ID"]; pane != "" {
		return &session.Launcher{
			HerdrPaneID:     pane,
			HerdrSocketPath: env["HERDR_SOCKET_PATH"],
		}
	}
	// A tmux pane is the same shape as a herdr pane and for the same reason,
	// so it keeps only its own address too — see session.Launcher's Tmux*
	// fields.
	//
	// The condition is $TMUX_PANE *and* tmux's own TERM_PROGRAM marker, never
	// $TMUX_PANE alone. $TMUX_PANE is not self-describing: every descendant of
	// a pane inherits it, including a GUI terminal or IDE launched from inside
	// one (`code .`, `kitty`), and such a process carries the stale pane
	// address alongside a correct host identity it reported itself. Keying on
	// the address alone discards that host and turns a working click-to-focus
	// into a silent no-op. tmux stamps TERM_PROGRAM=tmux onto the panes it
	// spawns, so a process claiming any other host claimed it for itself and
	// is left alone; one claiming no host of its own (kitty sets none —
	// upstream kitty#4793) is suppressed here and recovered by the ancestry
	// fallbacks, which is why hostIdentity must not skip them for tmux.
	//
	// What this branch decides is which HOST fields survive, never whether the
	// pane ADDRESS is the process's own — both shapes above carry one and only
	// one of them is in that pane, and this map cannot tell them apart. That is
	// dropInheritedTmuxPane's question, asked once the ancestry walk has run
	// (#1582).
	//
	// Checked *after* herdr on purpose: a herdr server started from a tmux
	// pane hands every pane a $TMUX_PANE as well, and that one is the
	// server's, not the agent's (#1348). herdrPaneEnv in the tests is exactly
	// that env, and TestLauncherFromEnv_HerdrCapture locks the ordering.
	if pane := env["TMUX_PANE"]; pane != "" && env["TERM_PROGRAM"] == tmuxTermProgram {
		return &session.Launcher{
			TmuxPane:   pane,
			TmuxSocket: tmuxSocketFromEnv(env["TMUX"]),
		}
	}
	l := &session.Launcher{
		TermProgram:    env["TERM_PROGRAM"],
		ITermSessionID: env["ITERM_SESSION_ID"],
		TermSessionID:  env["TERM_SESSION_ID"],
		TmuxPane:       env["TMUX_PANE"], // provisional; see dropInheritedTmuxPane (#1582)
		KittyListenOn:  env["KITTY_LISTEN_ON"],
		KittyWindowID:  env["KITTY_WINDOW_ID"],
		TmuxSocket:     tmuxSocketFromEnv(env["TMUX"]),
	}
	if v := env["VSCODE_PID"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			l.VSCodePID = n
		}
	}
	if v := env["KITTY_PID"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			l.KittyPID = n
		}
	}
	// Treat VSCODE_PID as an implicit TERM_PROGRAM hint when the env only
	// exposes VS Code / Cursor / Windsurf indirectly (their integrated
	// terminal sets VSCODE_PID but not always TERM_PROGRAM=vscode).
	if l.TermProgram == "" && l.VSCodePID > 0 {
		l.TermProgram = "vscode"
	}
	// JetBrains IDEs embed JediTerm which sets TERMINAL_EMULATOR but not
	// TERM_PROGRAM. Map it to the shared "jetbrains" term_program key that
	// the Swift registry routes to JetBrainsActivator.
	if l.TermProgram == "" && env["TERMINAL_EMULATOR"] == "JetBrains-JediTerm" {
		l.TermProgram = "jetbrains"
	}
	return l
}

// tmuxTermProgram is the value tmux writes into $TERM_PROGRAM for the panes it
// spawns (measured on 3.6a, alongside TERM_PROGRAM_VERSION=3.6a). It is not a
// host — it names a multiplexer, matches no entry in the macOS activator
// registry, and being non-empty it suppresses the TermProgram=="" guards that
// reach the ancestry fallbacks — so it is used only as evidence that tmux, and
// not something launched from within it, spawned this process.
const tmuxTermProgram = "tmux"

// tmuxSocketFromEnv extracts the server socket from $TMUX, whose value is
// "/path/to/socket,pid,session". Returns "" for an empty $TMUX so a launcher
// with no tmux server keeps a zero socket rather than an empty-but-set one.
// Shared by both branches of launcherFromEnv: a tmux pane's address is the one
// thing it keeps, so the parse must not live only on the path that no longer
// runs for it.
func tmuxSocketFromEnv(tmux string) string {
	if tmux == "" {
		return ""
	}
	if i := strings.Index(tmux, ","); i > 0 {
		return tmux[:i]
	}
	return tmux
}

// processTTY is the controlling-TTY half of the host-enrichment capability;
// it is darwin-only (ps-based, osutil_darwin.go) and a no-op stub elsewhere
// (osutil_linux.go, osutil_other.go). Like the kitty/ancestry helpers, it
// enriches a session for window targeting and never gates observation.

// readProcessEnv is implemented per-platform (osutil_darwin.go,
// osutil_linux.go, osutil_other.go) and returns the whitelisted env vars
// for pid. Returns nil, nil on unsupported platforms.
