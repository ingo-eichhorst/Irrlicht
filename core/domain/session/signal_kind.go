package session

import "time"

// SignalKind identifies one out-of-band state signal that is held for a
// session between the moment it arrives and the moment it stops describing
// reality.
//
// A hold exists because every signal above TierTranscript arrives on a
// different goroutine than the one that classifies, and — per the #1141 spike
// — usually arrives *late*: the Notification/idle_prompt hook fires ~6s after
// the turn goes idle, by which point the transcript tier has already guessed
// and the badge already says something. Holding the authoritative signal is
// what lets it correct that guess instead of racing it.
type SignalKind string

const (
	// SignalPermissionPrompt is Claude Code's / Codex's PermissionRequest
	// hook: a permission prompt is open and the user is blocked on it right
	// now (#108, #1171). The one genuinely instant signal in the system.
	SignalPermissionPrompt SignalKind = "permission_prompt"

	// SignalTurnDone is the Stop hook: the turn ended, authoritatively, at
	// true turn end (#1161, #1171).
	SignalTurnDone SignalKind = "turn_done"

	// SignalIdlePrompt is the Notification/idle_prompt hook: the agent is
	// sitting idle at the prompt waiting for the user (#1173). The signal
	// waiting_cue's prose regex exists to approximate.
	SignalIdlePrompt SignalKind = "idle_prompt"

	// SignalCompactInProgress is Claude Code's PreCompact hook for a manual
	// /compact (#657): compaction is running and writing nothing to the
	// transcript, so the session must be held working through that silent
	// window. Named for the condition rather than the hook, so the string
	// matches the classifier rule id that reads it.
	//
	// The fourth hook signal, and the one that could not migrate in #1288 —
	// see holdContext for why its half-wall-clock rule needed a clock first.
	SignalCompactInProgress SignalKind = "compact_in_progress"

	// SignalOpenToolStalled is the transcript-based fallback for a held
	// permission prompt (#488): a permission-gated file-edit tool has been open
	// and idle long enough that the agent is almost certainly blocked on a
	// prompt the curl-delivered PermissionRequest hook never managed to
	// deliver.
	//
	// The first non-hook signal, and the first arm-then-fire one — the hold is
	// placed the moment the tool is seen open, but does not apply until
	// stalledEditToolThreshold has passed (see the policy's ripe rule). Named
	// for the condition rather than the producer, so the string matches the
	// classifier rule id that reads it.
	SignalOpenToolStalled SignalKind = "open_tool_stalled"

	// SignalSessionError is #1798's fourth-state signal: the session's own
	// machinery failed — the provider refused or failed the call, credentials
	// were rejected, the agent process died mid-turn — and the session must
	// read StateError rather than a silently green ready.
	//
	// TierTranscript, because the only producer this phase can have reads the
	// failure out of the transcript: claudecode's `system`/`api_error` and its
	// terminal `isApiErrorMessage` event, copilot's `session.error`.
	//
	// A POSSIBLE SECOND CHANNEL, AND WHY IT IS NOT HERE. #1800 added process
	// death — the agent's process vanishing mid-turn — as a second failure
	// producer at TierProcess, deliberately as its own kind rather than by
	// widening this one: a policy row declares exactly one tier, and routing
	// process evidence through this row would have recorded TierProcess evidence
	// as TierTranscript, which understates a tier and so never trips the ladder
	// invariant. #1860 removed that producer entirely (the daemon is not the
	// agent's parent, so a crash and a deliberate quit are one observation), and
	// the reasoning is kept because it is what any future non-transcript failure
	// channel has to answer: it arrives as its own kind, not as this one.
	//
	// Named for the condition rather than the producer, matching the two rows
	// above it, so the string is also the classifier rule id.
	SignalSessionError SignalKind = "session_error"
)

// compactHoldTimeout bounds the SignalCompactInProgress hold (#657). Normally
// the hold clears when the manual compact_boundary lands, but an interrupted or
// failed /compact may never write one — without a ceiling the session would be
// re-held working on every refreshStaleSessions tick and stranded forever (the
// very failure #656 fixed). A real manual compaction runs at most a few minutes
// (the #656 live evidence was ~161s), so this timeout sits comfortably beyond
// any genuine window: after it elapses an orphaned hold is dropped and the
// session re-classifies normally.
const compactHoldTimeout = 5 * time.Minute

// permissionPromptHoldTimeout bounds the SignalPermissionPrompt hold (#1360).
//
// WHICH PROMPTS HAVE A SAFETY NET, AND WHICH DO NOT. This matters more than
// the number, because expiry means something different for each group. The
// only transcript-tier signal that can re-derive "a prompt is open" is #488's
// SignalOpenToolStalled, and it fires solely for the five names
// isPermissionGatedEditTool matches (edit/write/multiedit/notebookedit/
// write_file). Since #1861 claudecode's installed matcher is match-all
// (hookinstaller_matchers.go, hookMatcher), so the partition is no longer four of
// nine named alternatives — it is those five names against every other tool
// Claude Code has:
//
//   - COVERED (expiry is soft): Write, Edit, MultiEdit, NotebookEdit. If the
//     tool is still open, SignalOpenToolStalled ripens the moment
//     PermissionPending stops being set and re-derives the same waiting, one
//     tier down where anything can still correct it.
//   - NOT COVERED (expiry is silent): every other tool — Bash, WebFetch,
//     mcp__*, AskUserQuestion, ExitPlanMode, and since #1861 also Read, Grep,
//     Glob, Task, Skill and the rest of the set the old allowlist never
//     reached. Nothing re-derives the prompt. The session simply stops
//     reading waiting. #1861 widened who can ARM this hold, so it widened
//     this group too; what keeps that from being a net loss is that those
//     prompts previously did not read waiting AT ALL, and that #1861 added a
//     turn-end clearing edge (see the row's stale rule) so the ceiling is no
//     longer the only end of life for a prompt PostToolUse never closes.
//
// The uncovered group is not the marginal one. hookMatcherPreToolUse is
// exactly "AskUserQuestion|ExitPlanMode" — the #307 fast path, whose entire
// reason to exist is flipping working→waiting without transcript-flush
// latency — so the one prompt class with no fallback at all is also the one
// the fast path was built for. A plan approval and a Bash approval are
// ordinary, not edge cases.
//
// WHY TWELVE HOURS. The ceiling is therefore calibrated against the uncovered
// group, where being wrong is expensive and invisible: a phantom waiting is
// visible and the user clears it by looking, but a dropped waiting means the
// session has stopped advertising that it needs a human and there is no cue to
// go and check — the precise failure this project exists to prevent. The
// governing workflow is an agent left running overnight and reviewed the next
// morning: a session that hits ExitPlanMode at 22:00 must still read waiting
// at 08:00. Twelve hours spans that with margin while still bounding the pin
// inside a single day, so a stuck session heals before the following night
// rather than persisting across two.
//
// An hour was the first cut here and it was wrong — justified by the fallback
// above without checking how far the fallback reaches.
//
// The residual is a weekend: a prompt opened Friday night expires before
// Monday. No finite ceiling covers that, and an effectively infinite one would
// restore the bug. The hold_expired event this drops (see SignalExpiry) is how
// that case is told apart from a session that was never pinned.
//
// Cutting a real wait short remains the lesser error overall, because it is
// bounded and diagnosable, whereas the failure being replaced is neither:
// TierHook forbids every lower tier from retiring this hold, so one missed
// release pins the session at waiting until the daemon restarts. A late
// PostToolUse reaching an already-expired hold is a no-op in Release.
const permissionPromptHoldTimeout = 12 * time.Hour

// idlePromptHoldTimeout bounds the SignalIdlePrompt hold (#1360).
//
// This row has NO transcript-tier fallback at all — not the partial coverage
// permissionPromptHoldTimeout describes, none. #488's SignalOpenToolStalled
// keys off an open edit tool, and an idle prompt is by definition a session
// with no tool open. So every expiry here is the silent kind: the session
// stops reading waiting and nothing re-derives it.
//
// It therefore takes the same value as the permission ceiling, and for the
// same governing reason — an agent left overnight must still read waiting when
// its user looks in the morning. The two constants stay separate rather than
// collapsing into one because their coverage stories differ (that row is
// four-ninths covered, this one is not at all), so a future change to either
// calibration must not silently move the other.
//
// Four hours was the first cut and it was too short: an idle prompt reached at
// 22:00 expired at 02:00 and read ready by breakfast, which is exactly the
// invisible failure the ceiling is supposed to be worth its cost against.
//
// The upside is that this ceiling is rarely the thing that ends the hold. Its
// staleness rule — IsAgentDone going false — fires on any user reply or tool
// open, which is a far more reliable release than the permission row's
// PostToolUse round-trip. The ceiling is a backstop for a transcript that
// stopped being parsed, not the expected path.
const idlePromptHoldTimeout = 12 * time.Hour

// sessionErrorHoldTimeout bounds the SignalSessionError hold (#1798).
//
// A ceiling is not strictly required here — TestSignalPolicies_HookPersistentHolds
// DeclareACeiling only compels one for persistent TierHook rows, and this row
// is TierTranscript. It is declared anyway because the argument that made that
// test exist applies with more force, not less: TierTranscript is the BOTTOM
// of the ladder, so there is no lower tier left to correct a stuck hold. The
// hold's own staleness rule is its only other end-of-life, and that rule reads
// a hook signal — so a session whose hook channel goes away (an uninstalled
// hook, a port change, a daemon restart mid-turn) would hold an error hold
// with nothing able to retire it.
//
// Twelve hours, matching permissionPromptHoldTimeout and idlePromptHoldTimeout
// rather than picking a third number, because the governing workflow is the
// same one: an agent left running overnight and reviewed the next morning. A
// session that died on a provider error at 22:00 must still read red at 08:00
// — that is the entire point of the state — and a shorter ceiling would turn
// the failure green again while the user slept, which is the silent direction.
//
// It stays a separate constant from the other two despite the identical value
// because the coverage stories differ: those rows are corrected from below by
// a transcript-tier fallback (partly, and not at all, respectively), while
// this one has no tier beneath it. Collapsing them would let a future retune
// of one silently move the others.
const sessionErrorHoldTimeout = 12 * time.Hour

// stalledEditToolThreshold is how long a permission-gated file-edit tool
// (Edit/Write/MultiEdit/NotebookEdit) may stay open before it is read as a held
// permission prompt and SignalOpenToolStalled applies — the transcript-based
// fallback for when the PermissionRequest hook can't reach the daemon (#488,
// ClassifyState's open_tool_stalled rule).
//
// It is deliberately NOT the detector's staleWorkingRefreshInterval. That
// constant is a polling cadence (how often a lingering working session is
// re-read); reusing it as the "a human is looking at a prompt" threshold
// conflated two unrelated quantities. Edit tools are usually near-instant
// (observed median ~0.1s, mean ~1.4s), but a real minority run long —
// legitimately-executing, prompt-free edits of 14–16s have been observed — so a
// 5s gate sat inside that tail and mislabelled slow-but-progressing edits as
// stalled, flickering working→waiting→working (#1130). 30s clears the observed
// tail with margin while still catching a genuinely held prompt, which stays
// open until the user answers.
//
// Measured from the hold's HeldSince — first observation, not most recent — so
// a fresh tool_use is never flagged on the spot. That is what the policy's ripe
// rule and the arm-once HoldIfAbsent exist to guarantee; #1319 moved this
// constant here from the detector when the rule became a policy row.
const stalledEditToolThreshold = 30 * time.Second

// SignalPayload is the data a held signal carries beyond its own existence.
// Only SignalTurnDone populates it today; the zero value is correct for a
// signal whose whole content is "this happened".
type SignalPayload struct {
	// LastAssistantText is the turn's final assistant message as the hook
	// delivered it (display-truncated). The Stop hook carries this, which is
	// why it does double duty: IsWaitingForUserInput needs the final text,
	// and the hook has it before the transcript flush does.
	LastAssistantText string

	// WaitingCue is the adapter's waiting-cue verdict computed over the
	// hook's *full* message text, rather than the 200-rune transcript tail
	// the classifier would otherwise see (#1150).
	WaitingCue bool

	// SessionError is the failure a SignalSessionError hold is asserting
	// (#1798). Only that row reads it, and only an out-of-band producer sets
	// it — the transcript path writes SessionMetrics.SessionError directly
	// from the tailer and places no hold at all, exactly as the transcript
	// permission signal writes TranscriptPermissionPending rather than going
	// through SignalPermissionPrompt.
	SessionError *SessionError
}

// TierOf reports the authority tier of a signal kind, or TierNone for a kind
// with no declared policy. It is how the classifier's rules resolve their own
// tier, so a signal's authority is declared exactly once — in its policy row —
// rather than restated by every rule that reads it and left to drift.
func TierOf(kind SignalKind) SignalTier {
	for _, p := range signalPolicies {
		if p.kind == kind {
			return p.tier
		}
	}
	return TierNone
}
