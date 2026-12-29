// hook_reverify.go implements the periodic hook-entry re-verification loop
// (issue #1372).
//
// irrlicht's hook model was "install once on consent, then assume it is there".
// That assumption is false for any agent whose own UI rewrites its config.
// gemini-cli's settings writer is sync-by-omission — applyKeyDiff deletes every
// key on disk that is absent from the snapshot the CLI took at startup,
// recursively — and #1355's Phase C audit verified it live: with gemini
// running, an externally added top-level key AND an externally added
// hooks.PreCompress entry were both deleted by a single /theme change. One of
// the write paths that can do it, saveModelChange, is not user-initiated.
// Claude Code and Codex have the same exposure to a hand-edit or a future
// in-app settings surface, and it has never been checked.
//
// # The three hook diagnoses, and why this one is separate
//
// The user-visible symptom is identical in all three cases — "irrlicht stopped
// detecting waiting" — so the whole value of these features is that they
// produce DIFFERENT evidence. Collapsing any two would put the reader back
// where they started:
//
//   - install FAILED — the entries were never written. Surfaced as the
//     permission's EffectError, retried by re-answering (#1362/#1365). This
//     loop's repair failures route into that same slot rather than inventing a
//     second one.
//   - entries PRESENT, nothing arriving — the channel is dead for some other
//     reason (a port mismatch the CLI does not report, a CLI that does not run
//     our hooks). #1368's liveness watchdog demotes it to the transcript tier.
//     It reads receipts and turns, and deliberately never re-reads the file.
//   - entries GONE — this file. It re-reads the file and knows nothing about
//     receipts. #1368's hooks.json note already points here by number, because
//     "silent" and "removed" look the same from inside the watchdog.
//
// # Consent
//
// Re-verification READS a user config file, and the repair WRITES one. Both are
// exactly what the hooks permission's disclosure covers, so both stay behind
// it. Three independent refusals, deliberately not one:
//
//  1. this loop consults Granted before it reads — every pass, never cached, and
//     before the back-off check, so a target sitting in a long cooling-off
//     window still notices its consent went away;
//  2. PermissionService.RepairGrantedHookInstall re-reads the recorded state
//     before it queues anything; and
//  3. runEffects re-reads it a third time under effectMu, immediately before
//     running the closure.
//
// The third is what makes revocation authoritative rather than eventually
// noticed: gates 1 and 2 can only be as fresh as the instant they were asked,
// and the write that follows may wait on a mutex behind an in-flight wizard
// answer. A background repair that outlives consent would break #570 more
// thoroughly than the bug it fixes, so the loop owns no write path of its own —
// it can only ask the service, and the service can say no.
//
// Gates 1 and 3 have each been individually deleted and seen to turn a test
// red — see hook_reverify_gate_internal_test.go for gate 3, the one that only
// a race can reach. Gate 2 cannot be shown that way: gate 3 re-derives the
// identical fact from the same recorded state immediately before the closure
// runs, so no write-observing test can ever tell "gate 2 refused" from "gate 2
// let it through and gate 3 refused a moment later" (#1751, mutation-verified
// via tools/mutate.sh). Gate 2's own, independently provable property is
// contention avoidance, not write safety — see
// hook_reverify_gate_internal_test.go's header and
// TestRepairGrantedHookInstall_DoesNotContendForEffectMuWhenNotGranted.
package services

import (
	"context"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/ports/outbound"
)

// Defaults for the production loop. The cadence is deliberately unhurried: the
// cost of a late repair is one degraded turn, the cost of a hot loop is writing
// to a user's config file all day.
const (
	defaultReverifyInterval    = 5 * time.Minute
	defaultReverifyBackoffBase = 5 * time.Minute
	defaultReverifyBackoffMax  = time.Hour

	// reverifyStormThreshold is the number of consecutive repairs after which
	// the loop says out loud that it is losing. Repeated repairs are a signal
	// in their own right — a config being rewritten every few seconds is a
	// different problem from one clobbered once — and it is the one thing the
	// counters alone would not put in front of a reader of events.log.
	reverifyStormThreshold = 3

	// reverifyNoPassYet is the last_outcome published for a target the loop has
	// not yet examined. Not a ReverifyOutcome: nothing counts it, because no
	// decision was made.
	reverifyNoPassYet = "no_pass_yet"
)

// HookEntryReverifyConfig holds the loop's tunables and collaborators.
type HookEntryReverifyConfig struct {
	// Interval is the pass cadence. <= 0 takes the default; Run does nothing
	// when there are no targets.
	Interval time.Duration
	// BackoffBase is the deferral after a single repair; it doubles per
	// consecutive repair up to BackoffMax.
	BackoffBase time.Duration
	BackoffMax  time.Duration

	// Agents is the registry projection the targets are derived from, so a new
	// hook adapter is covered by declaring Verify and nothing else.
	Agents []agent.Agent

	// Granted is the consent gate, consulted before every read. Nil reads as
	// "nothing is granted", which disables the loop rather than opening it —
	// the safe direction for a gate.
	Granted func(agentName, key string) bool

	// Repair re-runs the install behind the service's own consent re-check. It
	// reports whether the write was ATTEMPTED and, if so, whether it worked.
	// Nil disables repair while leaving verification and reporting intact.
	Repair func(agentName, key string) (bool, error)

	Log outbound.Logger
	// Now is injectable for tests; nil means time.Now.
	Now func() time.Time
}

// HookEntryVerifier re-verifies installed hook entries on a schedule and
// repairs them through the permission service.
//
// It needs a mutex for the same reason the liveness watchdog does: its writer
// is the loop goroutine, but Snapshot is read from the diagnostics HTTP
// handler on another.
type HookEntryVerifier struct {
	mu      sync.Mutex
	cfg     HookEntryReverifyConfig
	targets []reverifyTarget
	state   map[string]*reverifyState
	counts  [len(reverifyOutcomes)]atomic.Uint64

	// grantedFn and repairFn are the permission service's two entry points.
	// They live outside cfg because the daemon builds this verifier before the
	// permission service exists — the same startup ordering HookLivenessWatchdog
	// solves with SetChannelReady — and because they are then read from the loop
	// goroutine while SetConsent may still be writing them.
	grantedFn func(agentName, key string) bool
	repairFn  func(agentName, key string) (bool, error)
}

// SetConsent wires the permission service's gate and repair entry points. Until
// it is called the verifier reports every target unwatched and writes nothing,
// which is the honest reading: before the permission service exists, nothing
// has been consented to.
func (v *HookEntryVerifier) SetConsent(granted func(agentName, key string) bool, repair func(agentName, key string) (bool, error)) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.grantedFn, v.repairFn = granted, repair
}

// consent returns the two collaborators as one atomic read, so a pass cannot
// use a gate from before SetConsent with a repair from after it.
func (v *HookEntryVerifier) consent() (func(string, string) bool, func(string, string) (bool, error)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.grantedFn, v.repairFn
}

// NewHookEntryVerifier builds the loop and resolves its targets from the agent
// registry: every modify-kind permission declaring a HookInstall with a Verify,
// or with per-major variants (#2108), which are verified through the variant
// the installed version selects (verifyTarget).
//
// An adapter that declares a hook install but no Verify is SKIPPED rather than
// faulted here — one adapter's missing declaration must not disable the loop
// for the others. TestEveryHookInstallDeclaresAVerifier is what stops that
// omission being permanent, and it fires in the adapter package, before the
// adapter has a test of its own.
func NewHookEntryVerifier(cfg HookEntryReverifyConfig) *HookEntryVerifier {
	if cfg.Interval <= 0 {
		cfg.Interval = defaultReverifyInterval
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = defaultReverifyBackoffBase
	}
	// Two clamps, not a copy-paste. The first supplies the default for an unset
	// or nonsensical cap; the second catches the case the default cannot serve —
	// a caller passing a BackoffBase LARGER than the default cap, where leaving
	// the default in place would make the cap smaller than the base and
	// backoffFor's guard would return the cap on the very first repair.
	if cfg.BackoffMax < cfg.BackoffBase {
		cfg.BackoffMax = defaultReverifyBackoffMax
	}
	if cfg.BackoffMax < cfg.BackoffBase {
		cfg.BackoffMax = cfg.BackoffBase
	}

	v := &HookEntryVerifier{
		cfg:       cfg,
		state:     map[string]*reverifyState{},
		grantedFn: cfg.Granted,
		repairFn:  cfg.Repair,
	}
	for _, a := range cfg.Agents {
		for _, p := range a.Permissions {
			// Verify is the precise gate, not the hooks key: it is the only
			// field that says re-verification is possible at all. #1383
			// widened Writes to every managed user file, so the
			// instruction-block and kitty permissions reach here too — they
			// declare no Verify and drop out, which is the correct answer
			// rather than a coincidence.
			t, ok := reverifyTargetFor(a.Identity.Name, p)
			if !ok {
				continue
			}
			v.targets = append(v.targets, t)
			v.state[t.id()] = &reverifyState{}
		}
	}
	sort.Slice(v.targets, func(i, j int) bool { return v.targets[i].id() < v.targets[j].id() })
	return v
}

// Run drives one pass per Interval until ctx is cancelled. Its own goroutine
// and its own ticker — shape (A) of the two periodic-loop shapes in this
// package (see PIDManager.SweepDeadPIDs) — because it is an independent concern
// measured in wall time, unlike the liveness watchdog, which rides the
// detector's event loop because it counts turns.
func (v *HookEntryVerifier) Run(ctx context.Context) {
	if v == nil || len(v.targets) == 0 {
		return
	}
	// One pass immediately, before the first tick. Two reasons: a clobber that
	// happened while the daemon was down is repaired at once rather than up to
	// an Interval later, and — the reporting one — a bundle collected in the
	// first few minutes of uptime would otherwise show every row in its zero
	// state, which reads as "not granted, nothing wrong" for a permission that
	// may be granted and an install that may be gone.
	//
	// Safe to run here: the caller starts this only after PermissionService.Start
	// has synchronously re-applied every granted install, so this pass observes
	// the boot repair rather than racing it.
	v.pass(ctx, v.now())

	ticker := time.NewTicker(v.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			v.pass(ctx, v.now())
		}
	}
}

// RunPassForTest runs exactly one pass synchronously at the given instant. The
// package convention (RunPIDLivenessSweepForTest, RunStaleSessionRefreshForTest)
// is a plain synchronous seam onto the same function the ticker calls, rather
// than a fake clock.
func (v *HookEntryVerifier) RunPassForTest(now time.Time) { v.pass(context.Background(), now) }

func (v *HookEntryVerifier) now() time.Time {
	if v.cfg.Now != nil {
		return v.cfg.Now()
	}
	return time.Now()
}

// pass is THE decision point: the one place a target's outcome is decided, so
// that every counter, log line and diagnostics row describes the same verdict
// rather than several near-simultaneous ones that could disagree.
//
// The order of the guards is the contract, not an optimization. Consent is
// asked FIRST, before the back-off check and before the file is opened, so a
// revoked permission cannot be read even once — and so a target sitting in a
// long back-off window still notices its consent went away.
//
// ctx is Run's, so a daemon shutdown cancels a version probe a variant target's
// verification is running (#2108); cliprobe bounds every probe itself either
// way.
func (v *HookEntryVerifier) pass(ctx context.Context, now time.Time) {
	if v == nil {
		return
	}
	granted, repair := v.consent()
	for _, t := range v.targets {
		v.checkTarget(ctx, t, now, granted, repair)
	}
}

func (v *HookEntryVerifier) checkTarget(ctx context.Context, t reverifyTarget, now time.Time, granted func(string, string) bool, repair func(string, string) (bool, error)) {
	if granted == nil || !granted(t.adapter, t.permKey) {
		v.mu.Lock()
		st := v.state[t.id()]
		st.reset()
		st.lastOutcome = ReverifyNoConsent
		v.mu.Unlock()
		v.count(ReverifyNoConsent)
		return
	}

	v.mu.Lock()
	st := v.state[t.id()]
	deferred := !st.nextEligible.IsZero() && now.Before(st.nextEligible)
	v.mu.Unlock()
	if deferred {
		v.count(ReverifyBackoff)
		return
	}

	status, upgrade, err := verifyTarget(ctx, t, granted)
	if err != nil {
		v.recordUnreadable(t, err, now)
		return
	}
	if status.Intact() {
		v.recordIntact(t)
		return
	}
	v.repair(t, status, upgrade, now, repair)
}
