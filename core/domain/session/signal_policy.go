package session

import "time"

// holdContext is everything a staleness rule may read: the metrics the signal
// is about to be folded onto, and the clock. Deliberately unexported, like the
// policy table it serves — no caller outside this package can write a policy,
// so widening it later (see the arming caveat below) costs nothing.
//
// The clock is the part #1297 added, and the reason the fourth hook signal
// could finally migrate. Before it, stale could only ask "do the metrics
// contradict me", never "have I been held too long" — so
// SignalCompactInProgress, whose rule is half wall-clock, was inexpressible as
// a policy row and stayed a hand-rolled map on SessionDetector.
//
// The clock serves both halves of a grace timer, which took two changes to
// get to. #1297 added the *expiry* half, which is what Phase 5 of #1129 needs:
// a process probe that re-Holds on every poll where it sees model API traffic
// expresses "no traffic for N seconds" as a stale rule, because a re-Hold
// resets HeldSince. #1319 added the *arming* half — see signalPolicy.ripe —
// because expiry alone could not express "apply only once N has passed":
// Overlay applied on the first pass after Hold, unconditionally, so
// markStalledEditTool (#488) had to stay a hand-rolled overlay map on
// SessionDetector.
//
// What the pair delivers is precisely "a condition that has persisted for a
// wall-clock interval". That is NOT the same as "a condition observed N times",
// and #1129 Phase 6 (screen buffer byte-identical for N snapshots) wants the
// latter: elapsed time ripens on the *absence* of evidence, so a stalled or
// descheduled snapshot poller would ripen a stability rule having observed
// nothing. SignalOpenToolStalled does not expose that gap only because the
// classify pass which ripens it is itself the observation; a Phase 6 producer
// would poll on a different cadence than Overlay. Landing Phase 6 as a row
// therefore needs an observation counter on heldSignal (surfaced here as, say,
// Observations int), not just this clock. Deliberately not built here: no row
// today needs it, and guessing its shape from one hypothetical caller is how
// the wrong abstraction gets frozen in.
//
// #1360 then moved the expiry half back *out* of stale, into the declared
// signalPolicy.ceiling — see that field for why a duration a test can read
// beats a clock term only a closure can see. Now stays here regardless: ripe
// reads it, and Overlay measures every ceiling against this same injected
// instant, so an expiry replays on the transcript's timeline like everything
// else.
//
// Now is injected by the caller rather than read from time.Now here, so
// staleness stays testable and — for the offline replay harness, which runs on
// the transcript's virtual timeline — deterministic.
type holdContext struct {
	// Metrics is the freshly-rebuilt transcript metrics for this pass. Never
	// nil: Overlay returns early on nil metrics rather than calling a policy.
	Metrics *SessionMetrics

	// HeldSince is when Hold recorded this signal — arrival, or the most recent
	// re-Hold, which resets it. One axis, not two: a policy needing "first
	// armed" and "last refreshed" at once would need a second timestamp here.
	HeldSince time.Time

	// Now is this pass's clock, on the same timeline as HeldSince — wall time
	// in the daemon, the transcript's virtual time under replay. A policy reads
	// it rather than calling time.Now itself; that is what keeps replay
	// deterministic.
	Now time.Time

	// Payload is what the signal carried beyond its own existence. The zero
	// value is correct for a signal whose whole content is "this happened",
	// which is every row but SignalTurnDone.
	Payload SignalPayload
}

// signalPolicy declares how one kind of held signal behaves — how long it
// outranks lower tiers, when it stops being true, and what it folds onto
// metrics. It is deliberately data rather than code: before #1288 each of
// these was a hand-written overlay method on SessionDetector with its own
// lifecycle rule, plus another copy in the replay harness, and the remaining
// phases of #1129 would have added six more. Adding a signal should mean
// adding a row here.
type signalPolicy struct {
	// kind is the signal this policy governs. Carried in the row rather than
	// used as a map key so the ordered table below is the single declaration
	// of both *what* the policies are and *what order* they apply in — see
	// signalPolicies' comment on why that order is load-bearing.
	kind SignalKind

	// tier is where this signal sits on the authority ladder. Read by
	// TierOf, which is what the classifier's rules resolve their own tier
	// through — so this is the single source of truth for a signal's
	// authority, not a second copy of something the classifier restates.
	tier SignalTier

	// consumeOnce drops the hold as it is applied, so it affects exactly the
	// one classify pass it triggered and never bleeds into the next turn.
	// The alternative — persistent — re-applies every pass until stale
	// reports the signal no longer describes reality, so that a lower-tier
	// reclassify in between cannot revert the correction.
	consumeOnce bool

	// stale reports that the held signal has stopped describing reality and
	// must be dropped *without* being applied. Nil means "only consumeOnce,
	// an explicit Release, or the ceiling below ends this hold".
	stale func(c holdContext) bool

	// ceiling bounds how long this hold may survive on the wall clock,
	// measured from HeldSince. Zero means unbounded, which is only defensible
	// for a row a lower tier can still correct — see
	// TestSignalPolicies_HookPersistentHoldsDeclareACeiling for the rows where
	// it is not, and permissionPromptHoldTimeout for how one is calibrated.
	//
	// Declared as data rather than folded into stale as another clock term
	// (#1360), for two reasons the merged form cannot serve:
	//
	//   - Observability. Overlay reports a ceiling expiry back to its caller,
	//     which logs it and records a KindHoldExpired lifecycle event. A stale
	//     closure returns one bool and so cannot say which of its terms fired;
	//     a ceiling hidden inside it would rewrite session state silently,
	//     which is a new debugging blind spot rather than a fix.
	//   - Enforceability. A structural test can read this field. It cannot
	//     read intent out of a closure, and the alternative — probing stale
	//     with a synthetic clock — needs a hand-written "not yet stale"
	//     metrics fixture per row, which is one more table for the author of
	//     the next row to forget to update.
	//
	// A ceiling is a backstop, not an end-of-life rule. stale is evaluated
	// first, so a hold that ended for its own declared reason is not reported
	// as an expiry and only a hold that genuinely ran out of time is.
	//
	// CONSTRAINT for a row that also declares ripe: the ceiling must leave the
	// row a window in which it can actually fire, i.e. it must exceed whatever
	// elapsed threshold ripe measures. Overlay checks ceiling *before* ripe —
	// an expiry beats a pending arm, because "never came due and no longer
	// describes reality" is an expiry — so a ceiling shorter than the ripen
	// threshold would drop the hold before it ever applied and report it as a
	// lost release, which is a lie in the trace rather than a missing signal.
	// No row combines the two today; TestSignalPolicies_HookPersistentHoldsDeclareACeiling
	// enforces it for the first one that does.
	ceiling time.Duration

	// ripe reports that the held signal is ready to be applied. Nil means
	// "ripe on arrival", which is every hook signal: a hook fires because the
	// condition it names just became true, so there is nothing to wait for.
	//
	// It is stale's mirror image, and the pair is what makes an arm-then-fire
	// rule expressible. stale answers "is this over?" and ends the hold; ripe
	// answers "has this started?" and does not — an unripe hold is neither
	// applied nor dropped nor consumed, it simply waits for a later pass. A
	// rule that must observe a condition persist before believing it
	// (SignalOpenToolStalled's threshold) is inexpressible without it, because
	// Overlay would otherwise apply on the first pass after Hold,
	// unconditionally. See holdContext for what this does and does not reach —
	// notably that it measures elapsed time, not observation count.
	//
	// Evaluated after stale, so a signal that is both over and not yet ripe is
	// dropped rather than left holding: "this never came due and no longer
	// describes reality" is an expiry, not a pending arm.
	//
	// stale and ripe are both called on the same holdContext each pass, so a
	// future row whose two predicates share an expensive sub-computation pays
	// for it twice. Free today (every predicate is a field read or a
	// subtraction); if that changes, memoise on holdContext rather than
	// reordering the gate.
	ripe func(c holdContext) bool

	// apply folds the signal onto the metrics the classifier is about to
	// read. It takes the same holdContext the predicates do — Metrics is the
	// object it writes to, and the clock and Payload are there for a rule that
	// wants to fold an elapsed value or hook-delivered text onto metrics.
	apply func(c holdContext)
}

// isStale asks the row's stale rule; a row without one is never stale.
func (p signalPolicy) isStale(c holdContext) bool {
	return p.stale != nil && p.stale(c)
}

// isRipe asks the row's ripe rule; a row without one is always ripe.
func (p signalPolicy) isRipe(c holdContext) bool {
	return p.ripe == nil || p.ripe(c)
}

// signalPolicies is the declared behaviour of every out-of-band signal, in
// the order Overlay applies them.
//
// THE ORDER IS LOAD-BEARING, which is why this is an ordered slice and not a
// map keyed by SignalKind: a map range would silently randomise it.
// SignalIdlePrompt's staleness test calls IsAgentDone, which reads the
// HookTurnDone that SignalTurnDone.apply has just set. Applied in this order, a
// Stop hook and an idle_prompt hook arriving for the same turn agree — the turn
// is done, so the idle hold survives and correctly holds the session in
// waiting. Reverse them and idle_prompt evaluates staleness against metrics
// that do not yet know the turn ended: on any adapter whose transcript tail is
// not literally "turn_done", IsAgentDone reads false, the hold is dropped as
// stale, and the hook's verdict (provenance, since #2176) is thrown away one
// instruction before it would have been applied.
//
// The order also matters for the last row: SignalOpenToolStalled's ripe rule
// reads PermissionPending, which SignalPermissionPrompt's apply sets on the
// same pass. It sits last so it observes the hook's verdict rather than
// racing it — the same position the hand-rolled overlay it replaced ran in.
//
// Every row but the last is TierHook. That is not a redundancy to factor out —
// it is the current state of a ladder whose other tiers are filed and unbuilt
// (Phases 4-7 of #1129), and the field is what lets a Phase 4 OTel signal land
// as a row here rather than as another bespoke overlay. SignalOpenToolStalled
// is the first non-hook row: a transcript-tier inference, held because it must
// observe a condition persist before it is believed rather than because it
// arrived on another goroutine.
var signalPolicies = []signalPolicy{
	{
		kind:        SignalTurnDone,
		tier:        TierHook,
		consumeOnce: true,
		apply: func(c holdContext) {
			c.Metrics.HookTurnDone = true
			if c.Payload.LastAssistantText != "" {
				c.Metrics.SetLastAssistantText(c.Payload.LastAssistantText)
			}
			// Only ever adds to the cue verdict, never clears it: the hook
			// can push a finished turn to waiting, but must not mask a cue
			// the transcript already found on its own.
			if c.Payload.WaitingCue {
				c.Metrics.PendingWaitingCue = true
			}
		},
	},

	{
		kind: SignalPermissionPrompt,
		tier: TierHook,
		// POSITION: after SignalTurnDone, whose apply sets the HookTurnDone
		// this row's staleness now reads (#1861) — the same one-directional
		// dependency SignalIdlePrompt, SignalSessionError and
		// SignalProcessDeath already have on that row. This row led the table
		// until #1861; the move is behaviourally inert on its own, because
		// turn_done's apply reads nothing this row writes. It must still stay
		// BEFORE SignalOpenToolStalled, whose ripe rule reads the
		// PermissionPending this row's apply sets.
		//
		// Persistent: the prompt stays open until the agent acts on it, and
		// the hold must survive every fswatcher re-evaluation in between.
		// Cleared normally by PostToolUse/PostToolUseFailure via Release.
		//
		// Denial is the case that needs stale: Claude Code fires no
		// PostToolUseFailure when the user rejects a prompt, so the only
		// evidence the prompt closed is the transcript's own
		// "[Request interrupted by user for tool use]" marker. A lower tier
		// retiring a higher one reads backwards, but it is sound here — this
		// is not the transcript overruling the hook's verdict, it is the
		// transcript supplying the end-of-life notice the hook never sends.
		//
		// TURN END is the second stale case, and #1861 is why it exists. That
		// issue added an asserter of this signal that is not keyed on a tool at
		// all — claudecode's Notification/permission_prompt, the only hook
		// signal for a blocking dialog carrying no tool name. Claude Code fires
		// it once on a ~6s timer and emits nothing when the dialog closes, and
		// a dialog with no tool behind it produces no PostToolUse either, so
		// for the two dialogs that appear before any tool runs
		// (managed_settings_security, auto_mode_setup_review) neither existing
		// path fires and the ceiling below would have been the only end of
		// life. A hold whose only clearing edge is a 12-hour backstop is the
		// defect class #1088 shipped.
		//
		// The rule is HookTurnDone rather than IsAgentDone deliberately, in
		// both halves:
		//
		//   - HookTurnDone, not IsAgentDone's transcript-tail fallback. Only
		//     the Stop hook sets HookTurnDone, so the term is authoritative
		//     hook-tier evidence retiring a hook-tier hold — no tier inversion,
		//     and no exposure to the "last event was an assistant message"
		//     heuristic, which can read true in the window between an
		//     assistant message flushing and the tool_use that follows it. That
		//     window is exactly where #307's PreToolUse fast path arms this
		//     signal, so the heuristic half would let a Stop-less race retire
		//     the fast path's hold.
		//   - AND no open tool call. IsAgentDone's own doc records that a
		//     turn-done signal can arrive while a tool is still outstanding (a
		//     sub-agent spawned via the Agent tool). An open tool call is the
		//     shape every tool-gated permission prompt has, #307's
		//     AskUserQuestion / ExitPlanMode included, so releasing on a bare
		//     HookTurnDone would drop precisely the holds that path places.
		//     That guard is solid once the tool_use is flushed:
		//     sweepOpenToolCallsOnTurnDone deliberately preserves Agent /
		//     AskUserQuestion / ExitPlanMode across a turn_done, so
		//     HasOpenToolCall stays true for exactly those tools.
		//
		// What remains true is the narrow, safe claim: Claude Code cannot end a
		// turn while a blocking dialog is on screen, so an authoritative turn
		// boundary with nothing outstanding is proof no dialog is open.
		//
		// THE RESIDUAL WINDOW, stated so a future change does not widen it
		// unknowingly. "Only the Stop hook sets HookTurnDone" does not by
		// itself close the race, because Hold runs on the HTTP handler
		// goroutine while Overlay runs on the event loop: a Stop POST can hold
		// SignalTurnDone and enqueue its synthetic event, a PreToolUse POST can
		// then hold SignalPermissionPrompt, and the loop can drain the first
		// afterwards — dropping a hold placed after the turn ended. Reaching it
		// needs a human reply AND a model round trip inside one undrained
		// debouncedEvents slot, which is far shorter than any human reply, so
		// it is not reachable in practice. It would become reachable if the
		// event loop were made to lag.
		//
		// WHO ELSE THIS AFFECTS. HookStop is name-keyed in hookSignalEffects,
		// so every adapter routing "Stop" through HandleStopHook sets
		// HookTurnDone, and this row is shared by all five asserters of
		// SignalPermissionPrompt. The rule is safe for each, but for different
		// reasons, so it is worth having them written down:
		//   - claudecode, codex: a permission prompt is modelled as an open
		//     tool call (codex's plan approval included — see codex's parser
		//     tests, which pin HasOpenToolCall=true after proposed_plan), so
		//     the !HasOpenToolCall guard holds.
		//   - geminicli, opencode, hermes: each also calls
		//     ReleasePermissionPromptHold around its own turn-end hook.
		//
		// ⚠ THOSE THREE CALLS ARE NOT MADE REDUNDANT BY THIS RULE — do not
		// delete them as duplication. They are UNCONDITIONAL; this rule is
		// guarded by !HasOpenToolCall, and the case they exist for is exactly
		// the one the guard excludes: a turn torn down with an approval still
		// pending never completes its tool call, so HasOpenToolCall is TRUE and
		// this rule does not fire. Removing them would reinstate the 12-hour
		// pin for the precise scenario they were written against. This rule
		// generalises "a turn boundary retires a permission hold" for adapters
		// that have no such call — it does not subsume the stronger one.
		//
		// THE EDGE IS ONE-SHOT, which bounds what it can promise. HookTurnDone
		// is written only by SignalTurnDone's apply, and that row is
		// consumeOnce, so this term can only fire on the single Overlay pass
		// that consumes a Stop hook. If HasOpenToolCall is true on that pass
		// the edge is spent and does not return. What remains for that case is
		// the tool's own PostToolUse release (which is why hookMatcher going
		// match-all matters) and, failing that, the ceiling. #1799 hit the same
		// one-pass property for SignalSessionError and answered it with a
		// DURABLE turn-boundary fact (IngestTurnBoundary) alongside the policy
		// rule; the equivalent here — a turn-boundary timestamp on holdContext
		// rather than a flag another row happens to write this pass — is filed
		// rather than built, because it changes the hold mechanism itself.
		//
		// All three of those paths are things that must *happen*. None fires if
		// the daemon never sees the POST — a crash, a restart, a port change,
		// an uninstalled hook — or if the adapter stops writing the denial
		// marker in the shape LastWasToolDenial matches. This row sits at the
		// top of the authority ladder, so no lower-tier signal may correct it,
		// and without the ceiling below a session pinned that way stayed
		// pinned for the life of the process (#1360).
		stale: func(c holdContext) bool {
			return c.Metrics.LastWasToolDenial ||
				(c.Metrics.HookTurnDone && !c.Metrics.HasOpenToolCall)
		},
		ceiling: permissionPromptHoldTimeout,
		apply:   func(c holdContext) { c.Metrics.PermissionPending = true },
	},

	{
		kind: SignalIdlePrompt,
		tier: TierHook,
		// Persistent, and deliberately so: this is the hold that makes the
		// ~6s-late correction stick. A stray lower-tier reclassify between
		// the hook landing and the user replying would otherwise route the
		// corrected waiting straight back to ready via the turn-done rule.
		//
		// The signal holds only while the finished turn is still the last
		// thing that happened. IsAgentDone going false means either the user
		// replied or a tool opened — either way the idle window is over and
		// the rules that own those cases take it from here.
		//
		// That is a transcript observation, so the rule is exactly as good as
		// the parse: a transcript that stops being read, a rotated file, or an
		// adapter whose turn-done marker changes shape all leave IsAgentDone
		// stuck true and this TierHook hold uncorrectable from below. Hence
		// the ceiling (#1360).
		stale:   func(c holdContext) bool { return !c.Metrics.IsAgentDone() },
		ceiling: idlePromptHoldTimeout,
		apply:   func(c holdContext) { c.Metrics.IdlePromptPending = true },
	},

	{
		kind: SignalCompactInProgress,
		tier: TierHook,
		// Persistent: a manual /compact writes nothing to the transcript for
		// tens of seconds to minutes, and the hold has to survive every
		// re-evaluation in that window or the stale pre-compact turn_done
		// leaks the session back to ready (#657).
		//
		// The first row to be bounded by the clock, and the reason holdContext
		// exists. It clears on the first of:
		//
		//   - the manual compact_boundary landing: the normal path —
		//     compaction finished, release working → ready (#656);
		//   - compactHoldTimeout elapsing — see that constant for why the
		//     ceiling is there and why five minutes.
		//
		// Those two were one merged stale predicate until #1360, which split
		// the clock term out into the declared ceiling below. Behaviour is
		// unchanged — Overlay still drops the hold at >= compactHoldTimeout
		// measured from HeldSince — but the expiry is now reported rather than
		// silent, and this row stopped being the one place the pattern lived.
		//
		// Position-independent: its staleness reads only transcript-derived
		// state, its ceiling is time-only, and the field it applies is read by
		// no other policy. It was last in the table when #1297 added it — where the
		// hand-rolled overlay it replaced ran — and #1319 appended
		// SignalOpenToolStalled after it, which is fine precisely because
		// nothing here depends on being last. The row that genuinely does is
		// SignalOpenToolStalled; see TestSignalPolicies_OrderIsPinned.
		stale:   func(c holdContext) bool { return c.Metrics.SawManualCompactBoundary },
		ceiling: compactHoldTimeout,
		apply:   func(c holdContext) { c.Metrics.CompactInProgress = true },
	},

	{
		kind: SignalSessionError,
		tier: TierTranscript,
		// Persistent: a failure stands until the session recovers, and the
		// hold must survive every poll in between — which for an errored
		// session is most of them, since a failed turn produces no further
		// transcript activity to re-derive it from.
		//
		// POSITION: after SignalTurnDone, whose apply sets the HookTurnDone
		// this row's staleness reads — the same one-directional dependency
		// SignalIdlePrompt has on the same row, and for the same reason.
		// Reverse them and a Stop hook arriving alongside a held error would
		// be evaluated against metrics that do not yet know the turn ended, so
		// the error would survive a turn that actually completed. Before
		// SignalOpenToolStalled, which must stay last (it reads the
		// PermissionPending that the first row writes).
		//
		// STALE = the settled clearing rule's hook half: "error → ready on
		// turn_done". A Stop hook is an authoritative turn boundary, so a turn
		// completed and the failure is over. The transcript half of the same
		// rule lives in the tailer, which is the only layer that sees whether
		// the boundary arrived before or after the error — see
		// clearSessionErrorOnRecovery. Neither half is a timeout: there is no
		// minimum hold and no decay, by decision (#1796).
		stale:   func(c holdContext) bool { return c.Metrics.HookTurnDone },
		ceiling: sessionErrorHoldTimeout,
		// Applies only into an EMPTY slot. Overlay runs after the metrics are
		// rebuilt, so an unconditional write would let this row silently
		// outrank the transcript path — two writers at the same tier, with the
		// winner decided by call order rather than by anything declared. The
		// transcript is the fresher observation (it was just re-read this
		// pass), so it keeps the slot; a hold fills in only when the
		// transcript reports nothing. No production code places a hold of this
		// kind today — the row exists to give the classifier's session_error
		// rule its tier through TierOf — so this apply states the rule a future
		// out-of-band producer must satisfy rather than describing a live case.
		// #1800's process death was such a producer and had its own kind; #1860
		// removed it.
		apply: func(c holdContext) {
			if c.Metrics.SessionError == nil && c.Payload.SessionError != nil {
				c.Metrics.SessionError = c.Payload.SessionError
			}
		},
	},

	{
		kind: SignalOpenToolStalled,
		tier: TierTranscript,
		// The first arm-then-fire row, and the first non-hook one. The producer
		// (SessionDetector.armStalledEditTool) arms it via HoldIfAbsent — see
		// that method for why arm-once and not Hold — the moment it sees a
		// permission-gated edit tool open; ripe is what keeps it from firing on
		// that same pass.
		//
		// Persistent: a genuinely held prompt stays open indefinitely, and the
		// hold has to survive every re-evaluation in between.
		//
		// Ends when the tool closes — the tool_result arriving is the whole
		// end-of-life notice, whether the user approved, rejected, or the edit
		// simply finished executing.
		stale: func(c holdContext) bool { return !c.Metrics.HasOpenEditPermissionTool() },
		// Two "not yet" conditions, and neither is an expiry — both leave the
		// hold in place:
		//
		//   - under the threshold: the tool may still be legitimately executing
		//     (#1130), so believing it stalled now would route an actively
		//     working session to waiting;
		//   - PermissionPending: carried over verbatim from the hand-rolled
		//     overlay this row replaced. It is NOT tier arbitration — the
		//     classifier ladder already decides that, and its permission_prompt
		//     rule short-circuits before open_tool_stalled is ever reached, so
		//     the flag changes no state outcome while a prompt is open. What it
		//     affects is the open_tool_stalled bit in the recorded
		//     ClassifierInputs trace. Kept so this migration stays
		//     behaviour-preserving; do not generalise a supersedes-mechanism
		//     from it. Not stale either — releasing the prompt while the tool
		//     stays open must leave the fallback armed, with its original clock.
		//
		// Reading PermissionPending is what pins this row's position; see the
		// table header.
		ripe: func(c holdContext) bool {
			return !c.Metrics.PermissionPending &&
				c.Now.Sub(c.HeldSince) >= stalledEditToolThreshold
		},
		apply: func(c holdContext) { c.Metrics.OpenToolStalled = true },
	},
}
