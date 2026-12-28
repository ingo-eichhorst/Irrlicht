//go:build darwin

package processlifecycle

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

// bundleIDCmd builds the shellout for one named Info.plist. See bundleIDVia
// for why this one site takes a factory where the others take a shelloutCmd.
type bundleIDCmd func(plist string) shelloutCmd

// plutilBundleIDCmd is the production shellout for one app bundle's
// CFBundleIdentifier. `plutil` ships with macOS and reads both XML and binary
// Info.plists; bundles under /Applications are world-readable, so this needs
// no TCC consent.
func plutilBundleIDCmd(plist string) shelloutCmd {
	return func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, plutilPath, "-extract", "CFBundleIdentifier", "raw", "-o", "-", plist)
	}
}

// bundleIDForAppPath returns the CFBundleIdentifier of the application bundle
// at appPath (".../<App>.app"). Same bounded 2-second exec ceiling as the
// sibling ps helpers.
//
// The error is non-nil ONLY when plutil could not be ASKED, never when it
// answered — see bundleIDVia for why those are different facts and where the
// line between them falls (#1524).
//
// Since #1544 an ANSWER is memoized for the life of the process (bundleIDMemo
// below). The memo sits in FRONT of runProbe rather than inside it, so a hit
// starts no child, spends none of the caller's aggregate budget, and is invisible
// to shellout_guard_test.go's two rules — the run site is still the single
// `runProbe` call inside bundleIDVia, and it still classifies its own error.
func bundleIDForAppPath(ctx context.Context, appPath string) (string, error) {
	return bundleIDs.resolve(ctx, appPath, bundleIDUncached)
}

// bundleIDUncached is the plutil read itself, split out so the memo below has
// something to wrap and so a test can drive the memo without a real bundle.
func bundleIDUncached(ctx context.Context, appPath string) (string, error) {
	return bundleIDVia(ctx, appPath, plutilBundleIDCmd)
}

// bundleIDMemo caches app-path → CFBundleIdentifier for the life of the
// process. It is #1544's first half, and its LIFETIME is the opposite of
// ancestryReads' (ancestry.go) — the pairing is the whole design, so read them
// together:
//
//   - A CFBundleIdentifier is immutable for the life of a bundle. It is the
//     name LaunchServices, the keychain and every preferences domain key off,
//     so an app that changed it across an update would break its own state.
//     That is what makes a process-global memo defensible HERE and nowhere
//     near ancestryReads, whose subject — the process table — changes by the
//     second.
//   - Process-global therefore means shared between goroutines: PID discovery
//     and the liveness sweep both reach it (see refreshMultiplexerHosts' own comment
//     on running outside assignMu). It is synchronised with an RWMutex, the
//     same idiom clientHostMemo uses one file down.
//
// It carries no TTL and no eviction, and both are deliberate. No TTL because
// the entry describes something immutable — clientHostMemo's 5s exists
// precisely because ITS subject (who is attached to a herdr socket) is not.
// No eviction because the key space is the set of top-level `.app` bundles in
// one machine's process ancestry: a handful, bounded by what is installed and
// running, and reached only through topLevelAppPath — which already rejects
// every nested helper bundle.
//
// The two ways an entry could go stale, stated rather than waved past, since a
// dismissal is worth what its evidence is worth:
//
//   - An in-place app replacement that also CHANGES the bundle id. Requires the
//     daemon to outlive the update and the developer to have renamed their own
//     identifier; the memo would then name the previous id until restart.
//   - A path reused by a DIFFERENT app (`/Applications/Foo.app` removed, an
//     unrelated Foo.app installed). Same window, same restart.
//
// Neither is mitigated, and the cost of being wrong is bounded: the value feeds
// click-to-focus enrichment and the #784 embedded-host allow-list, not any
// persisted state.
//
// UNVERIFIED, and marked as such because #1544 carried the claim forward from
// #1538 without a profile: that the daemon seed makes N identical plutil calls
// with N persisted sessions under one host. What #1544 DID measure is the call
// SHAPE — one plutil per ancestry resolve that reaches a top-level `.app`, so N
// such resolves under one host collapse to one.
//
// The per-call COST is what #1572 was filed about, because two figures for this
// one exec disagreed 4x: #1524's "2.2ms median, n=150" and #1544's "9.7ms
// median, p99 13.8ms, n=300". Re-measured (darwin/arm64, 10 CPU, warm, n=300):
//
//	idle              median 5.4ms / 5.3ms   p99 7.2ms / 7.5ms   min 4.4ms / 4.5ms
//	12 busy loops     median 10.2ms          p99 15.9ms          min 7.5ms
//
// Which reconciles it. **The 4x is LOAD, not a difference in the exec.** #1544's
// 9.7ms/13.8ms is reproduced almost exactly by loading the machine, and the same
// run reports `ps.proc_info` at 7.1ms against 3.4ms idle — so #1544's whole
// session was taken under load, which explains its `ps` figure (ancestryReads,
// ancestry.go) by the same one cause. #1524's 2.2ms is NOT reproduced here at all:
// it is below this machine's measured floor for the exec (min 4.4ms) and below
// even `ps`'s floor (2.7ms). Why is undetermined — a faster machine is the
// obvious candidate and nothing here can confirm it. What IS ruled out by
// measurement is the subject: plutil costs 4.9-5.4ms across a 4x range of
// Info.plist sizes (Calculator 3.0 KB, kitty 9.0 KB, Finder 12.8 KB), so which
// `.app` was measured does not explain a 4x.
//
// So read min, not median, when carrying any of these to another machine: the
// median is a statement about the load as much as about the exec.
//
// regenerate: IRRLICHT_MEASURE_PROBE_COSTS=1 go test
// ./core/adapters/inbound/agents/processlifecycle/ -run TestMeasureProbeCosts -v
type bundleIDMemo struct {
	mu  sync.RWMutex
	ids map[string]string
}

// bundleIDs is the one process-global instance. Tests build their own rather
// than reaching for this, so nothing in the suite depends on the order tests
// run in — the exception is the wiring lock, which asserts that
// bundleIDForAppPath populates exactly this one.
var bundleIDs = &bundleIDMemo{ids: map[string]string{}}

// lookup reports what plutil last ANSWERED for appPath.
func (m *bundleIDMemo) lookup(appPath string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id, hit := m.ids[appPath]
	return id, hit
}

// record stores an answer. Only resolve calls it, and only on a nil error.
func (m *bundleIDMemo) record(appPath, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ids[appPath] = id
}

// resolve answers from the memo or runs probe, storing what probe ANSWERED.
//
// The admission rule is **memoize answers including the empty one, never
// memoize a non-answer**, and the two halves are separately load-bearing:
//
//   - The EMPTY answer is admitted. "" here means plutil ran and declined —
//     this ancestor has no bundle id we can name (bundleIDVia says where that
//     line falls). It is a verdict the walk continues on, so re-paying an exec
//     to be told it again is exactly what this memo exists to stop.
//   - A NON-answer is never admitted. That is the bug this family keeps
//     producing (#1485, #1492, #1513, #1524, #1533, #1537), and storing one
//     here would be strictly worse than every previous instance: those were
//     transient, and a cache entry is not. One loaded moment would freeze
//     "this ancestor is not an app" for the life of the daemon, which is the
//     verdict that REJECTS at the #784 admission gate and that SessionDetector
//     then caches in hostGateRejected and never evicts.
//
// #1514 reached the OPPOSITE conclusion for clientHostMemo — it memoizes
// non-answers on purpose — and the two must not be read as a contradiction,
// because they turn on a property this cache does not have. #1514's rule is
// that a non-answer may be cached only when every consumer sees it AS a
// non-answer: herdrClientLauncher returns `(*session.Launcher, bool)` and the
// memo carries that second bool through, so a cached "I could not look" is
// still a "I could not look" at the call site, and #1514 additionally guards
// the write so a non-answer never displaces a live answer. This cache has no
// such channel to carry: its consumers are ancestry walks whose only use of the
// value is `bid != ""`, so a stored non-answer would arrive as the empty
// ANSWER — indistinguishable, permanent, and wrong. The rule differs because
// the consumer does, not because one of the two is a mistake.
func (m *bundleIDMemo) resolve(ctx context.Context, appPath string, probe bundleIDProbe) (string, error) {
	if id, hit := m.lookup(appPath); hit {
		// #1534, and the sibling of ancestryReads.probe's line: a hit starts no
		// child, so the counter at runProbe cannot see it. Counting it here is
		// what keeps "answered" from silently meaning "answered, of the ones
		// that were not memoized" — #1544 flagged exactly this in its own
		// hand-back.
		observeProbeMemoHit(probePlutilBundleID)
		return id, nil
	}
	id, err := probe(ctx, appPath)
	if err != nil {
		return "", err
	}
	m.record(appPath, id)
	return id, nil
}

// bundleIDVia is bundleIDForAppPath with the shellout injected.
//
// It reports ("", nil) for an app whose bundle id plutil ANSWERED that it
// cannot supply, and ("", err) for one plutil never answered about at all —
// the #1524 distinction, and the reason this helper has an error return where
// the original swallowed everything into "".
//
// The line is drawn at "did the child run to a normal exit", NOT at the
// context error, and both halves of that are load-bearing:
//
//   - A non-zero exit IS an answer. plutil exits 1 both for a missing
//     Info.plist and for a plist that exists but carries no CFBundleIdentifier
//     (measured), and neither is evidence that the machine was too loaded to
//     look — treating either as a non-answer would fail the admission gate open
//     for any ancestor with an unusual bundle, widening #784 rather than
//     narrowing #1524.
//   - A kill IS NOT an answer, and `errors.Is(err, context.DeadlineExceeded)`
//     does not detect one. When CommandContext's deadline fires mid-run the
//     child is SIGKILLed and Output returns *exec.ExitError "signal: killed";
//     that error does not wrap the context's, so errors.Is reports false
//     (measured on go1.25, darwin/arm64). Keying on it would compile, read
//     correctly, and miss the exact condition #1524 is about. ProcessState
//     .Exited() is what separates a process that ran from one that was killed,
//     and it also covers the deaths the ceiling did not cause — an OOM kill, a
//     fork that failed under the same load, or a ctx already past its deadline
//     before Start (where the error is not an ExitError at all).
//
// build is a FACTORY producing a shelloutCmd rather than one directly, and it
// is the only site in the package that needs to be: the command depends on the
// Info.plist path, which this function derives from appPath. Everywhere else
// the site's arguments are closed over at the call site (see shelloutCmd).
func bundleIDVia(ctx context.Context, appPath string, build bundleIDCmd) (string, error) {
	if appPath == "" {
		return "", nil
	}
	plist := appPath + "/Contents/Info.plist"
	out, err := runProbe(ctx, probePlutilBundleID, build(plist))
	if err != nil {
		// No answeredExitCodes: for plutil ANY normal exit is an answer, which
		// is the empty-variadic form's whole reason for existing — see
		// probeAnswered, and the paragraph above for why exit 1 in particular
		// must stay one.
		if probeAnswered(err) {
			// plutil ran and declined: this ancestor has no bundle id we can
			// name. A real, readable verdict — the walk continues on it.
			return "", nil
		}
		return "", fmt.Errorf("plutil %s: %w", plist, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// resolveHostBundleIDFromAncestry walks the parent-process chain of pid and
// returns the CFBundleIdentifier of the first top-level application bundle it
// finds, plus that app's PID. It is the generic fallback used when the curated
// termProgramByAppName map matches no ancestor — it lets the UI bring an
// embedded-terminal GUI host (e.g. Obsidian) to the front without a per-app
// registry entry. Returns ("", 0) when no top-level app appears within
// maxAncestry levels. complete carries the same meaning as
// resolveHostFromAncestry's, and the first read is split out of the `ppid <= 1`
// guard for exactly that reason: "pid's parent is init" is a verdict, "pid
// could not be read" is not.
//
// This walk makes TWO bounded shellouts per ancestor, not one, and both feed
// that bit: the `ps` every walk makes, and the `plutil` behind
// bundleIDForAppPath. Reporting only the first is #1524 — a plutil over its
// ceiling returned an empty bundle id, the walk read it as "this ancestor is
// not an app", and the miss it eventually reported was indistinguishable from
// a walk that had actually seen every ancestor.
//
// It aborts at the FIRST ancestor whose bundle id it could not get, rather than
// walking on to look for an outer one. That is deliberate and it is the one
// place this walk takes a different polarity from resolveClientHostIdentity's
// "a found host wins outright": here the first top-level app IS the host, so an
// outer app that answers is not a better answer — it is the wrong window. An
// honest "I don't know" leaves click-to-focus with no target; carrying on would
// give it a confidently wrong one. It needs two top-level `.app` ancestors in
// one chain to matter at all, which the `Contents/Frameworks/` rejection in
// topLevelAppPath makes rare.
//
// The walk starts at pid's *parent*: the agent runs inside the host and is
// never the host itself, and an agent whose own binary lives in a top-level
// bundle (e.g. ClaudeCode.app) must not be mistaken for it.
//
// reads is the per-resolve read memo this walk shares with walk 1 (#1544), and
// the sharing is the point: both walks traverse the same ppid chain, so without
// it every PID here is read a second time. It is never nil on this platform.
func resolveHostBundleIDFromAncestry(ctx context.Context, pid int, reads *ancestryReads) (bundleID string, hostPID int, complete bool) {
	return resolveHostBundleIDVia(ctx, pid, reads.probe, bundleIDForAppPath)
}

// bundleIDProbe is the plutil half of the two bounded shellouts
// resolveHostBundleIDVia makes per ancestor (procInfoProbe, the other half,
// is declared in ancestry.go beside the memo that dedups it). Both are
// parameters for the same reason isKnownInteractiveHostVia injects its two
// walks: no arrangement of live processes can drive either into a chosen
// failure on purpose.
type bundleIDProbe func(ctx context.Context, appPath string) (string, error)

// resolveHostBundleIDVia is resolveHostBundleIDFromAncestry with both probes
// injected.
func resolveHostBundleIDVia(ctx context.Context, pid int, procInfo procInfoProbe, bundleID bundleIDProbe) (bundleIDOut string, hostPID int, complete bool) {
	ppid, _, err := procInfo(ctx, pid)
	if err != nil {
		return "", 0, false
	}
	if ppid <= 1 {
		return "", 0, true
	}
	cur := ppid
	for i := 0; i < maxAncestry && cur > 1; i++ {
		pp, cmd, err := procInfo(ctx, cur)
		if err != nil {
			return "", 0, false
		}
		if appPath := topLevelAppPath(cmd); appPath != "" {
			bid, err := bundleID(ctx, appPath)
			if err != nil {
				// #1524: the probe was never answered, so "" here says nothing
				// about this ancestor. Falling through would walk on and report
				// a completed miss — the verdict that REJECTS at the admission
				// gate, and that SessionDetector then caches forever.
				return "", 0, false
			}
			if bid != "" {
				return bid, cur, true
			}
		}
		if pp == cur || pp <= 1 {
			return "", 0, true
		}
		cur = pp
	}
	return "", 0, true
}
