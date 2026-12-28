//go:build darwin

package processlifecycle

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"irrlicht/core/pkg/pathutil"
)

// herdrClientPIDs returns the PIDs of every herdr client currently attached to
// the session addressed by socketPath, newest attach first, and whether the
// probe actually ran. A detached session yields (nil, true) — verified live
// against herdr 0.8.0, where a session with no client has no writer on its
// client log, and one with two clients attached (herdr supports attaching from
// more than one place) has two.
//
// The second return value is the whole of #1485. "Nobody is attached" and "I
// could not look" are different facts, and a caller that merges this answer
// into a host it already has must be able to tell them apart: the first is
// evidence, the second is not. Collapsing them was harmless while the host was
// resolved once and never revisited, and became a defect when #1405 made the
// liveness sweep re-resolve it — a probe that fails to run then overwrites a
// good host with nothing.
//
// Only writers count. "Holds the log open" is not the predicate: a `tail -f`
// reader is not a client, and adopting its terminal as the host of every
// session on that server would be the #1348 misroute with a new cause — and,
// being the newer process, it would sort first. Hence the FD-column filter,
// which is also why this cannot use `lsof -t` (that form drops the column).
//
// Ordering answers open question 3 of #1350: the most recently attached client
// is the window the user most recently chose to view the session in, and PIDs
// are allocated ascending, so descending PID is "newest first". lsof matches
// by device and inode rather than by string, so a symlinked path (a macOS
// t.TempDir() lives under /var -> /private/var) needs no canonicalisation here.
func herdrClientPIDs(ctx context.Context, socketPath string) (pids []int, probed bool) {
	logPath := herdrClientLogPath(socketPath)
	if logPath == "" {
		return nil, false
	}
	// Stat before probing, because lsof answers exit 1 for BOTH "the file
	// exists and nobody holds it open" and "there is no such file" (measured,
	// lsof 4.91: the second also writes a "status error on <path>" line to
	// stderr, which .Output() discards). Only the first is a detach. Without
	// this, a client log that resolves to NOTHING — herdr moving or renaming
	// it between releases — reads as a permanent, self-consistent "nobody is
	// attached" rather than as a probe that never reached the question.
	//
	// It covers only that case, and deliberately not the neighbouring one: a
	// socket path addressing a *different, real* herdr session resolves to a
	// client log that exists, so the stat passes and lsof honestly reports no
	// holders. Verified live against herdr 0.8.0 — a detached session keeps
	// its client log (~/.config/herdr/sessions/factory/herdr-client.log, 505
	// bytes, no holders), so file existence cannot separate "detached" from
	// "probed somebody else's session". Only deriving the path correctly can.
	if _, err := os.Stat(logPath); err != nil {
		return nil, false
	}
	out, err := runProbe(ctx, probeLsofHerdrClients, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, lsofPath, logPath)
	})
	if !lsofProbeRan(err) {
		return nil, false
	}
	return sortedDistinctPIDs(herdrClientWriters(string(out), os.Getpid())), true
}

// sortedDistinctPIDs sorts pids newest-attach-first and collapses repeats.
// Sorts in place and reuses the argument's backing array — slices.Compact's
// documented contract — so the result aliases pids. Fine for the single
// production caller, which passes a slice herdrClientWriters just built and
// does not look at it again.
//
// The sort answers open question 3 of #1350; the dedup is what makes the
// result a list of CLIENTS rather than of file descriptors. parseLsofFDs emits
// one entry per FD row by design, so a client holding the client log on two
// write handles is reported twice — and every consumer downstream treats the
// list as one entry per client: resolveClientHostIdentity would run the same
// two ancestry walks twice for it, and maxClientCandidates, whose doc says it
// "bounds how many attached clients are probed", would count it twice against
// the cap and so reach its truncation at three clients instead of five.
//
// Unobserved on herdr 0.8.0 — herdrClientPIDs' own doc records a live check
// where two attached clients produced exactly two writers — so this is a
// latent dependency on herdr's FD layout being one handle per client, not a
// defect today. It is closed here rather than left standing because the cap's
// truncation is one of the two triggers of #1514, and a duplicate is a way to
// reach it that has nothing to do with how many clients are attached.
//
// Deduping BEFORE the cap therefore also moves resolveClientHostIdentity's
// readAll from false to true in those cases, which is a change in the
// host-CLEARING direction and so deserves saying out loud. It is the honest
// direction: the cap poisons the answer because a dropped candidate is one we
// declined to look at, and a second FD row for a candidate we DID look at is
// not that. Removing it removes a false claim of incompleteness, it does not
// weaken #1492 — a candidate genuinely dropped by the cap still poisons.
func sortedDistinctPIDs(pids []int) []int {
	slices.Sort(pids)
	pids = slices.Compact(pids)
	slices.Reverse(pids)
	return pids
}

// lsofProbeRan reports whether an lsof invocation that returned err
// nevertheless ran and answered. Exit 1 is lsof's "nothing to report", which —
// on a path herdrClientPIDs has already confirmed exists — is the detached
// case and not an error. Every other failure is a probe that did not run: the
// 2s deadline above, a fork failure, a signal (a process killed under an
// exhausted CPU limit exits 152, measured on this machine), a missing binary.
// None of them carry information about who is attached, and returning them as
// "detached" is #1485.
//
// Split out so the classification is testable without arranging a real lsof
// failure — its table of committed cases is the evidence that a revert to
// `if err != nil` would be caught. runPgrep (process_darwin.go) draws the same
// distinction for pgrep's exit 1.
func lsofProbeRan(err error) bool {
	return probeAnswered(err, lsofNothingToReport)
}

// lsofNothingToReport is lsof's "I looked and there is nothing to report" exit
// status. Named because it is the entire per-tool half of lsofProbeRan: the
// hard half — what separates a child that ran from one that was killed — is
// probeAnswered's and is shared with every other shellout in this package
// (#1538).
const lsofNothingToReport = 1

// herdrClientWriters selects the client PIDs from an lsof table. 'u' counts
// alongside 'w': it is read/write, which a client's log handle may legitimately
// be, whereas a plain 'r' reader never is. Split out so the rule is testable
// without a live herdr.
func herdrClientWriters(out string, self int) []int {
	var pids []int
	for _, e := range parseLsofFDs(out, self) {
		if mode := e.Mode(); mode == 'w' || mode == 'u' {
			pids = append(pids, e.PID)
		}
	}
	return pids
}

// tmuxPath is the tmux CLI, resolved once at package init.
//
// Resolved with pathutil.Resolve rather than MustResolve, unlike psPath and
// plutilPath at the top of this file, and the difference is deliberate. Those
// two are macOS platform binaries under /usr/bin, so a miss there means
// something is deeply wrong and falling back to the bare name costs nothing.
// tmux is a third-party install that is routinely absent — and MustResolve's
// fallback is the bare name, which hands the lookup to exec.Command's PATH
// search. The daemon runs under launchd with a minimal PATH, so on a machine
// where tmux lives outside the trusted directories that fallback does not find
// it either; it just pays a fork per sweep to be told so. An empty string here
// is checked once instead (tmuxClientPIDs).
//
// pathutil's trusted set covers /opt/homebrew/bin and /usr/local/bin, which is
// where Homebrew puts tmux on Apple Silicon and Intel respectively — the two
// installs this actually has to find (measured: /opt/homebrew/bin/tmux on this
// machine, a symlink into the Cellar, which Stat follows).
var tmuxPath = func() string {
	p, err := pathutil.Resolve("tmux")
	if err != nil {
		return ""
	}
	return p
}()

// tmuxClientPIDFormat asks list-clients for one client PID per line and
// nothing else. tmux's own format language, so the parse below has no columns
// to get wrong — the contrast with herdrClientPIDs, which has to select the
// write handles out of an lsof table, is the whole of what makes this the
// cheaper half of #1350's shape.
const tmuxClientPIDFormat = "#{client_pid}"

// tmuxClientPIDs asks the tmux server at socketPath which clients are attached,
// newest-attach-first.
//
// The second return is the same tri-state herdrClientPIDs draws: true means the
// list is evidence, false means the question did not reach the server and a
// caller must not read the absence of clients as a detach.
//
// A missing tmux binary is (nil, false) — "I could not look" — and NOT the
// settled-property reading kittyWindowIDForPIDVia gives its absent kitten. The
// two look alike and are not: kitten's absence means this installation has no
// kitty to describe windows, which is a fact about the machine, whereas a
// session in a tmux pane is standing proof that tmux exists here and only our
// lookup failed. Reporting "no client attached" on that would be a claim that
// nothing is displaying a session that plainly is displayed. The cost of the
// honest answer is bounded: a permanent non-answer clears no stored host
// (#1485/#1492) and adopts none, which is exactly the state such a machine was
// in before this existed.
func tmuxClientPIDs(ctx context.Context, socketPath string) (pids []int, probed bool) {
	if tmuxPath == "" || socketPath == "" {
		return nil, false
	}
	return tmuxClientPIDsVia(ctx, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, tmuxPath, "-S", socketPath, "list-clients", "-F", tmuxClientPIDFormat)
	})
}

// tmuxClientPIDsVia is tmuxClientPIDs with the shellout injected.
func tmuxClientPIDsVia(ctx context.Context, build shelloutCmd) (pids []int, probed bool) {
	out, err := runProbe(ctx, probeTmuxClients, build)
	if !tmuxListedClients(err) {
		return nil, false
	}
	// Sorted and deduped through the shared helper, which is where
	// resolveClientHostIdentityVia's "producers must feed it DISTINCT pids"
	// obligation is discharged. tmux emits one line per client, so the dedup is
	// inert here — reusing the helper rather than asserting that in a comment is
	// what keeps it inert if tmux ever grows a second row per client.
	return sortedDistinctPIDs(tmuxClientPIDsFrom(string(out))), true
}

// tmuxListedClients reports whether a `tmux list-clients` that returned err
// answered the question it was asked.
//
// It is the strictest classifier in this package, and the strictness is
// measured rather than assumed (tmux 3.6a, this machine):
//
//	live server, no client attached   exit 0, empty stdout
//	no server at that path            exit 1, "no server running on <path>"
//	path is not a socket              exit 1, "error connecting to <path> …"
//	path does not exist               exit 1, "error connecting to <path> …"
//
// So tmux has NO "nothing to report" status: the detach case, which is lsof's
// exit 1 and pgrep's exit 1, is tmux's exit ZERO. An allowlist modelled on
// lsofProbeRan would therefore turn every socket we cannot reach into an
// authoritative "nobody is displaying this session" — #1485's defect with a
// different tool, and on the one path where it clears a resolved host.
//
// probeAnswered still decides the harder half, and it is called rather than
// folded away even though `err == nil` implies it. Two facts are being
// separated, they are measured separately, and only one of them is tmux's: a
// child killed by the ceiling or one that never started is a non-answer
// everywhere in this package (#1538), and a reader who saw only a nil check
// would learn neither that nor why the allowlist is empty.
func tmuxListedClients(err error) bool {
	if !probeAnswered(err) {
		return false
	}
	return err == nil
}

// tmuxClientPIDsFrom parses tmuxClientPIDFormat output: one PID per line.
// Unparseable lines are skipped rather than failing the read — tmux writes
// nothing else to stdout under -F, so a line that is not a number is a format
// change we do not understand, and dropping the read entirely would report a
// working server as unreachable.
func tmuxClientPIDsFrom(out string) []int {
	var pids []int
	for _, line := range strings.Split(out, "\n") {
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil || pid <= 0 {
			continue
		}
		pids = append(pids, pid)
	}
	return pids
}
