package processlifecycle

import (
	"context"
	"errors"

	"irrlicht/core/domain/session"
)

// procInfoProbe is one per-PID `ppid + comm` read — the unit both ancestry
// walks are built out of. It lives here rather than beside its darwin
// implementation because ancestryReads below is what the two walks SHARE, and
// that sharing is arranged by cross-platform code (hostIdentityVia).
type procInfoProbe func(ctx context.Context, pid int) (ppid int, cmd string, err error)

// errProcessGone is the error a per-PID read returns when the read ANSWERED and
// the answer was "there is no such process". It is part of this type's contract
// rather than one implementation's private detail, which is why it lives here
// beside procInfoProbe and not next to readProcInfo (osutil_darwin.go).
//
// It is #1574, and the asymmetry it removes was one file apart: processTTYVia
// classifies its `ps` with probeAnswered and says in its own doc why an exit 1
// must be an ANSWER — "a real 'no such process', not a probe that did not run —
// so the allowlist form would turn every reaped pid into a non-answer and poison
// hostIdentity's completeness for it" — while readProcInfo, eleven lines further
// down, returned a bare error for exactly that exit and did what that sentence
// warns against. #1534's counter then made the two visibly disagree: `ps` exit 1
// is ANSWERED by probeOutcomeRule, so the #784 gate reported "admitted on a walk
// I could not complete" beside a ps.proc_info row reporting perfect health
// (measured in PR #1576).
//
// What it does NOT do is change a walk's verdict. A gone process still ends the
// walk with no host and completeness false, because there is no ancestry left to
// read; what it changes is that the daemon can now say WHY, and the one caller
// that publishes the difference does (hostGateProcessGone, hostgate.go). The
// alternative — terminating the walk as if at PID 1, i.e. a COMPLETED walk that
// found no host — was considered and rejected: at the admission gate that turns
// a reaped pid into a rejection, which SessionDetector caches per session id and
// never evicts, so a short-lived agent whose process exits between PID discovery
// and the walk would be hidden for the lifetime of the daemon. That is the harm
// #1513 was filed about, and "this process is gone" is no more evidence of a
// non-interactive host than "this probe was killed" is.
var errProcessGone = errors.New("no such process")

// procInfoAnswer is one ANSWERED per-PID read. Only answers are representable:
// there is no error field, which is the admission rule of ancestryReads made
// structural rather than remembered.
type procInfoAnswer struct {
	ppid int
	cmd  string
}

// ancestryReads dedups the per-PID `ps` reads the two ancestry walks make,
// **within one resolve and no further**. It is the second half of #1544, and
// its lifetime is the OPPOSITE of the bundle-id memo's in bundleid_darwin.go —
// which is the single thing to get right here:
//
//   - A CFBundleIdentifier is immutable for the life of a bundle, so that memo
//     is process-global and synchronised.
//   - A ppid is not. The process table changes constantly: PIDs die, are
//     reaped, and are REUSED. A process-global memo of ppid/comm would resolve
//     a dead process's ancestry, or — the case that is a real defect rather
//     than a stale enrichment — a recycled PID's, reporting the window of
//     whatever process last held that number. So this one is created per
//     resolve, handed to both walks, and dropped when the resolve returns.
//
// Being per-resolve is also why it carries no mutex: one instance is reachable
// from exactly one goroutine, for the duration of one call. A shared instance
// would need one, and would be wrong for the reason above — so the missing
// mutex is a consequence of the lifetime, not an oversight to be "fixed" by
// adding one.
//
// What it buys, measured on the committed code rather than argued: both call
// sites run walk 1 to a full verdict and then walk 2 over the SAME chain, so
// every PID in the chain was read exactly twice — 2 x depth `ps` execs. At the
// maxAncestry ceiling that is ten wasted execs on the synchronous discovery
// path.
//
// The per-exec figure, re-measured under #1572 (darwin/arm64, 10 CPU, warm,
// n=300): median 3.4ms, p99 4.1ms, min 2.7ms IDLE. #1544 recorded 6.6ms median
// / 10.2ms p99 for the same exec, and that gap is LOAD, not a difference in the
// work: the same generator under twelve busy loops on this machine reports
// 7.1ms median / 11.4ms p99, which is #1544's figure. Both are true of the
// machine they were taken on; min is the one that travels.
//
// regenerate: IRRLICHT_MEASURE_PROBE_COSTS=1 go test
// ./core/adapters/inbound/agents/processlifecycle/ -run TestMeasureProbeCosts -v
//
// The admission rule is the same sentence as the bundle-id memo's, at a
// different lifetime: **memoize answers, never a non-answer.** A failed read is
// returned and forgotten, so walk 2 re-probes a PID walk 1 could not read. That
// keeps the change purely a performance one — the two walks reach exactly the
// verdicts they reached before, including when a `ps` is killed by its ceiling
// mid-chain and the second walk's retry succeeds.
type ancestryReads struct {
	read procInfoProbe
	seen map[int]procInfoAnswer
	// gone records that a read in THIS resolve was answered "there is no such
	// process" (#1574). It is the REASON behind whatever completeness bit the
	// walks report, and it is kept here because this memo is the only object
	// that sees every per-PID read of one evaluation — the two walks each
	// return a bare bool, and three callers consume it while only one (the #784
	// gate) acts on the difference.
	//
	// One flag rather than a per-read record, because a read that fails ends its
	// walk immediately and walk 2 runs only when walk 1 both completed and found
	// nothing: at most one read fails per resolve, so this flag IS that
	// failure's reason rather than a summary of several.
	gone bool
}

// newAncestryReadsVia builds a per-resolve memo over an injected read. The
// production binding is newAncestryReads (ancestry_darwin.go); every other
// platform's ancestry walks are stubs that never probe.
func newAncestryReadsVia(read procInfoProbe) *ancestryReads {
	return &ancestryReads{read: read, seen: map[int]procInfoAnswer{}}
}

// probe is the procInfoProbe the walks are handed. It answers from seen when it
// can, and records only what the underlying read ANSWERED.
func (r *ancestryReads) probe(ctx context.Context, pid int) (ppid int, cmd string, err error) {
	if answer, hit := r.seen[pid]; hit {
		// #1534: a hit starts no child, so runProbe never sees it, and an
		// "N answered" that silently excluded hits would understate how often
		// this probe is ASKED. #1544's own hand-back named this — "a memo now
		// also hides how often the probe runs" — so the hit is counted where it
		// happens, on the kind the underlying read would have used, and
		// published as its own outcome rather than folded into the runs.
		observeProbeMemoHit(probePSProcInfo)
		return answer.ppid, answer.cmd, nil
	}
	ppid, cmd, err = r.read(ctx, pid)
	if err != nil {
		// #1574: record WHICH kind of failure this was before returning it. A
		// gone process is an ANSWER — the caller that publishes gate outcomes
		// reads this so its "walk aborted" row keeps meaning "a child did not
		// answer" — while everything else about the failure path is unchanged.
		if errors.Is(err, errProcessGone) {
			r.gone = true
		}
		// Never memoize a non-answer. A `ps` killed by its ceiling says
		// nothing about this PID, and storing that would let one loaded moment
		// abort both walks instead of one — turning a transient into a verdict
		// for the whole resolve. #1524 drew this line for the plutil probe;
		// this is the same line one shellout over.
		//
		// A gone process is not memoized either, and that is deliberate rather
		// than an oversight: what would be stored is an absence, the walks
		// re-probe it at most once more, and the PID could be recycled between
		// the two reads — the hazard this memo's lifetime exists to bound.
		return 0, "", err
	}
	r.seen[pid] = procInfoAnswer{ppid: ppid, cmd: cmd}
	return ppid, cmd, nil
}

// sawProcessGone reports whether any read in this resolve was answered "there is
// no such process". Read AFTER the walks have run, by the one caller that
// distinguishes the two ways a walk can fail to reach a verdict (#1574).
func (r *ancestryReads) sawProcessGone() bool { return r.gone }

// ancestryProbe resolves pid's process ancestry via resolveHostFromAncestry at
// most once, caching the result for repeat calls. ReadLauncherEnv's
// ancestry-dependent fallbacks may all need the same walk; this keeps it
// bounded to a single `ps` shellout chain instead of up to three.
//
// It memoizes walk 1's VERDICT. reads memoizes the per-PID shellouts BELOW that
// verdict, and the two are different scopes rather than one mechanism spelled
// twice: the verdict memo cannot help walk 2, which asks a different question
// (#1544) and re-derives its own answer from the same chain.
type ancestryProbe struct {
	pid      int
	reads    *ancestryReads
	resolved bool
	term     string
	hostPID  int
	complete bool
}

// host walks the ancestry once and memoizes the result. ctx is a parameter
// rather than a field of the memo on purpose: a context stored in a struct
// outlives the call it was scoped to, and this memo is passed between three
// guarded blocks that each already hold the caller's budget.
func (a *ancestryProbe) host(ctx context.Context) (term string, hostPID int) {
	if !a.resolved {
		a.term, a.hostPID, a.complete = resolveHostFromAncestry(ctx, a.pid, a.reads)
		a.resolved = true
	}
	return a.term, a.hostPID
}

// walked reports whether this probe left nothing unread: either no walk was
// ever needed, or the one that ran reached a verdict rather than aborting on
// an unreadable process (#1492). Keeping the bit on the memo — rather than
// ANDing it at each of the guarded blocks that call host() — is what stops a
// block that forgets to accumulate from silently reporting an aborted walk as
// a complete one.
func (a *ancestryProbe) walked() bool { return !a.resolved || a.complete }

// applyAncestryFallbacks fills in Launcher fields that require walking pid's
// process ancestry — cases the env alone can't resolve: kitty's missing
// TERM_PROGRAM, hardened-runtime processes with no readable env at all, the
// generic top-level-.app host fallback, and kitty field back-fill for
// Apple-signed agents. ancestry is expected to be memoized by the caller so
// this can call it from multiple guarded blocks at no extra cost.
//
// The return is the AND of both walks it can run — the memoized ancestry probe
// and the separate bundle-id walk: false means one of them aborted on a probe
// it could not get an answer out of, so the fields it would have filled are
// missing rather than absent (#1492). A run in which neither was needed is
// complete by definition. The bundle-id walk aborts on an unreadable process
// AND on an unanswerable plutil (#1524); the memoized one has no plutil to
// make, so for it the two are the same thing.
func applyAncestryFallbacks(ctx context.Context, l *session.Launcher, pid int, ancestry *ancestryProbe) (complete bool) {
	return applyAncestryFallbacksVia(ctx, l, pid, ancestry, kittyWindowIDForPID)
}

// kittyWindowProbe is the `kitten @ ls` read applyKittyAncestryBackfill makes,
// injected for the same reason ttyProbe is: a real kitten cannot be driven over
// its ceiling on purpose.
type kittyWindowProbe func(ctx context.Context, socket string, sessionPID int) (string, bool)

// applyAncestryFallbacksVia is applyAncestryFallbacks with the kitty
// remote-control read injected.
func applyAncestryFallbacksVia(ctx context.Context, l *session.Launcher, pid int, ancestry *ancestryProbe, readKittyWindow kittyWindowProbe) (complete bool) {
	complete = true
	// kitty intentionally does not set TERM_PROGRAM (upstream kitty issue
	// #4793), so the env-captured value may be inherited from whatever
	// process launched kitty.app (e.g. a VS Code integrated terminal). When
	// KITTY_WINDOW_ID is present, kitty *is* the host of this session — but
	// we still verify via process ancestry to rule out the reverse case
	// (KITTY_WINDOW_ID leaked from a kitty shell that spawned VS Code).
	if l.KittyWindowID != "" && l.TermProgram != "kitty" {
		if term, _ := ancestry.host(ctx); term == "kitty" {
			l.TermProgram = "kitty"
		}
	}
	// Hardened-runtime processes (e.g. Anthropic's signed `claude` binary)
	// hide env from sysctl. Fall back to process-ancestry walking so the UI
	// can at least bring the host app to the front. Darwin-only; other
	// platforms return "" and this is a no-op.
	if l.TermProgram == "" {
		l.TermProgram, _ = ancestry.host(ctx)
	}
	// Generic host fallback: when no curated host matched (TermProgram still
	// empty), resolve the first top-level `.app` ancestor's bundle id so the
	// client can bring an embedded-terminal GUI host (e.g. Obsidian) to the
	// front without a per-app registry entry. Purely additive — it only runs
	// on a map miss, so every curated host keeps its exact behavior. Darwin-
	// only; other platforms return "" and this is a no-op.
	if l.TermProgram == "" {
		// ancestry.reads, not a fresh memo: the block above has already walked
		// this exact ppid chain, and handing walk 2 those reads is the whole of
		// #1544's second half. Every PID below was otherwise read twice.
		bundleID, _, ok := resolveHostBundleIDFromAncestry(ctx, pid, ancestry.reads)
		// AND, not assign: this bit is hand-accumulated three guarded blocks
		// down, and a block inserted above that also writes it would otherwise
		// be silently overwritten here — the failure ancestryProbe.walked()'s
		// doc describes for the sibling walk. Identical today (nothing writes
		// complete between its initialisation and here); the point is that it
		// stays identical after the next block lands.
		complete = complete && ok
		l.HostBundleID = bundleID
	}
	// Back-fill kitty fields for sessions whose own env is unreadable
	// (Apple-signed agents like `pi`, hardened-runtime binaries). If kitty
	// is the host per ancestry walk but env yielded no kitty signals,
	// derive them from kitty.app itself + its remote-control socket.
	// Without this, clicking the session in the UI raises kitty but can't
	// target the right tab — exactly the symptom reported for pi sessions
	// in issue #326.
	kittyProbed := applyKittyAncestryBackfill(ctx, l, pid, ancestry, readKittyWindow)
	return complete && ancestry.walked() && kittyProbed
}

// applyKittyAncestryBackfill fills in KittyPID/KittyListenOn/KittyWindowID
// for a session whose env yielded no kitty signals despite ancestry saying
// kitty is the host (Apple-signed agents like `pi`, hardened-runtime
// binaries) — split out of applyAncestryFallbacks so its nested guards don't
// compound that function's cognitive complexity (go:S3776).
//
// It is the one block that can be the ONLY caller of the ancestry probe in a
// run — a candidate whose env names kitty but carries no KITTY_PID skips all
// three blocks above — which is why its caller reads the verdict off the probe
// afterwards rather than trusting the blocks to have accumulated it.
//
// It makes TWO bounded shellouts, not one, and since #1537 both feed the
// caller's completeness bit: the ancestry `ps` chain behind ancestry.host()
// (read off the probe by the caller) and the `kitten @ ls` behind
// readKittyWindow (returned here). Only the first was reported before.
//
// Be exact about what that buys today, because it is less than it looks and
// the next reader must not conclude otherwise: NO consumer can currently
// observe the kitten half. This block only runs when TermProgram is already
// "kitty", and resolveClientHostIdentity returns a candidate with a non-empty
// TermProgram outright without reading complete; ReadLauncherEnv discards the
// bit entirely. So the verdict is carried for consistency with the walk beside
// it — a second probe in the same block whose verdict is dropped is how the
// first one went wrong — and it becomes load-bearing the moment a consumer
// reads completeness for a host-resolved candidate. The TTY fold in
// hostIdentityVia is NOT in this position: that one is reached by candidates
// with no TermProgram at all, which is exactly the branch that reads the bit.
func applyKittyAncestryBackfill(ctx context.Context, l *session.Launcher, pid int, ancestry *ancestryProbe, readKittyWindow kittyWindowProbe) (probed bool) {
	if l.TermProgram != "kitty" || l.KittyPID != 0 {
		return true
	}
	term, kpid := ancestry.host(ctx)
	if term != "kitty" || kpid <= 0 {
		return true
	}
	l.KittyPID = kpid
	if l.KittyListenOn == "" {
		l.KittyListenOn = kittyListenOnFor(kpid)
	}
	if l.KittyListenOn != "" && l.KittyWindowID == "" {
		id, ok := readKittyWindow(ctx, l.KittyListenOn, pid)
		l.KittyWindowID = id
		// #1537: the empty id from a kitten that never ran and the empty id
		// from a kitty with no matching window arrived here as the same value.
		// Returning the verdict is what lets the caller AND it into complete —
		// the sibling failure ancestryProbe.walked() exists for, one probe over.
		return ok
	}
	return true
}
