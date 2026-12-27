// metrics.go holds SessionMetrics — the per-pass computed view of a
// session's transcript (tokens, cost, context pressure, open tool calls,
// task list, rate limits) — the turn-completion and tool-blocking logic
// derived from it, and MergeMetrics, which reconciles a fresh tailer pass
// against the previously merged state so a field's zero/empty reading
// ("not observed this pass") doesn't clobber a real value carried from
// before.
package session

import (
	"path/filepath"
	"slices"
	"strings"
)

// SessionMetrics holds computed performance metrics from transcript analysis.
type SessionMetrics struct {
	ElapsedSeconds int64  `json:"elapsed_seconds"`
	TotalTokens    int64  `json:"total_tokens"`
	ModelName      string `json:"model_name"`

	// AgentVersion is the upstream agent CLI's own version (e.g. Claude Code
	// "2.1.143"), distinct from DaemonVersion (irrlichd's version). Captured
	// from the transcript by adapters that expose it (claudecode, codex,
	// aider); empty for adapters whose transcript omits it. The cache-bloat
	// detector (issue #374) groups a project's completed sessions by this
	// value to attribute a regression to a specific version.
	AgentVersion string `json:"agent_version,omitempty"`

	ContextWindow      int64   `json:"context_window,omitempty"`
	ContextUtilization float64 `json:"context_utilization_percentage"`
	PressureLevel      string  `json:"pressure_level"`

	// ContextWindowUnknown signals that no context window could be resolved
	// for the model (e.g. no LiteLLM pricing entry), so ContextWindow is
	// left at zero rather than a known value. The UI uses this to keep
	// showing tokens — without a percentage — instead of suppressing the
	// context display entirely. Without this signal, sessions on local models like
	// `gemma-4-26b-a4b` (aider via LM Studio) had pressure_level="unknown"
	// which the macOS app treated as "no data" and hid the row's context
	// column.
	ContextWindowUnknown bool `json:"context_window_unknown,omitempty"`

	// Tool call tracking — count unmatched tool_use/tool_result pairs.
	HasOpenToolCall   bool `json:"has_open_tool_call"`
	OpenToolCallCount int  `json:"open_tool_call_count,omitempty"`

	// OpenSubagents is the number of in-process child agents currently running.
	// Populated by the adapter (e.g. claudecode counts open Agent tool calls)
	// and merged with file-based children via ComputeSubagentSummary. The
	// domain model is agnostic to how each adapter represents subagents.
	OpenSubagents int `json:"open_subagents,omitempty"`

	// BillingArrangement is who the transcript shows paying for the session's
	// current model: one of the BillingArrangement* constants, or "" when it
	// shows nothing (issue #2011). Only Copilot's parser reports one, and only
	// BillingArrangementPlanAllowance: its transcript can show that Copilot
	// charged a request, and cannot name a request it did not charge. So "" is
	// "not established", never "the user's own key". MergeMetrics drops a Copilot
	// reading in the pass that turns this to "".
	BillingArrangement string `json:"billing_arrangement,omitempty"`

	// PendingBackgroundAgentCount is Claude Code's own last-reported count of
	// still-running background subagents (Agent-tool launches), read from the
	// transcript's turn_duration system event. It is a second, independent
	// signal alongside the file-based child-session tracking that
	// holdParentForActiveChildren normally relies on — Claude Code's own
	// accounting closes a race where a child subagent's transcript finishes
	// and gets reclassified to ready moments before Claude Code delivers the
	// task-notification that gives the parent a reason to keep working (issue
	// #1036). Zero when Claude Code reports none pending, or when the
	// adapter/version doesn't surface this field at all — either way, the
	// file-based check remains the source of truth this signal is only ORed
	// against, never a replacement for it.
	PendingBackgroundAgentCount int `json:"pending_background_agent_count,omitempty"`

	// OpenBackgroundAgentIDs lists, sorted, the agent ids of the background
	// Agent launches this session made whose task-notification has not arrived
	// yet (issue #2184). A child whose transcript is agent-<id>.jsonl for one of
	// these ids is treated as a background agent still running, however long
	// its transcript has been quiet, while the parent can still have one
	// running: see AwaitsBackgroundAgent.
	//
	// It carries a real JSON tag on purpose. The production repository hands
	// out JSON round-tripped copies (filesystem.SessionRepository.Load reads
	// the session file; cachedSessionRepository.ListAll copies through
	// json.Marshal), and the liveness sweep and reevaluateParent find the
	// parent that way. A `json:"-"` field would read empty there and the
	// exemption would never fire, while the services tests' mockRepo, which
	// copies structs, would keep it and stay green.
	// TestSessionMetrics_OpenBackgroundAgentIDsSurviveJSON pins the tag.
	OpenBackgroundAgentIDs []string `json:"open_background_agent_ids,omitempty"`

	// BackgroundAgentLaunchedThisTurn is true when a background Agent launch
	// arrived that no PendingBackgroundAgentCount has covered yet: Claude Code
	// reports the count only at turn end (issue #2184). The tailer clears it at
	// a turn end that carries a count, at any turn end before the transcript
	// has shown one, and on agents_killed; it is not bounded by the launching
	// turn (see backgroundAgentsMayRun). A real JSON tag for the reason
	// OpenBackgroundAgentIDs carries one.
	BackgroundAgentLaunchedThisTurn bool `json:"background_agent_launched_this_turn,omitempty"`

	// BackgroundProcessCount is the number of agent-spawned background
	// processes the transcript shows as still open — for Claude Code, a
	// `Bash` tool call with `run_in_background: true` that has not yet been
	// observed terminating (via a `BashOutput` status or a `KillShell`), or —
	// since #1982 — a `Monitor` task not yet terminated by its own terminal
	// notification, timeoutMs deadline, or persistent hold ceiling. The Bash
	// subset is deterministic from the transcript alone, so it is stable
	// across replay; the Monitor subset also depends on wall-clock time (see
	// BackgroundProcessClockBound), so it is not. It is the agent's *claimed*
	// open count; HasLiveBackgroundProcess is the daemon's authoritative
	// liveness verdict. See issue #445.
	BackgroundProcessCount int `json:"background_process_count,omitempty"`

	// HasLiveBackgroundProcess is the daemon's authoritative answer to "does
	// this session still have a running background process?". Set by the
	// liveness probe in processActivity (lsof on a Bash process's output file,
	// or a signalled PID) for a probeable entry, and — since #1982 — asserted
	// directly from BackgroundProcessClockBound for a Claude Code Monitor task,
	// which has neither an output file nor a PID to probe. It gates IsAgentDone
	// so a session stays `working` past end_turn while a background process is
	// alive. Transient — set by the detector, so it is absent under replay
	// (where there is no live process to probe, and no Monitor fixture exists
	// in replaydata as of #1982 to exercise the clock-bound path either). See
	// issues #445 and #1982.
	HasLiveBackgroundProcess bool `json:"-"`

	// BackgroundProcessOutputs holds the output-file paths of the currently
	// open background processes (Claude Code writes each backgrounded
	// command's stdout/stderr to `tasks/<bash_id>.output`). The liveness
	// probe lsof's these to find a live writer. Transient — recomputed from
	// the transcript each pass, not persisted in session JSON.
	BackgroundProcessOutputs []string `json:"-"`

	// BackgroundProcessPIDs holds the OS PIDs of currently open background
	// processes whose adapter reports a PID rather than an output file (Gemini
	// CLI). The liveness probe signals these directly to decide whether the
	// session is still working. Transient — recomputed from the transcript each
	// pass, not persisted in session JSON. See issue #661.
	BackgroundProcessPIDs []string `json:"-"`

	// BackgroundProcessClockBound is true when the open background-process set
	// includes at least one entry with no probe path (Claude Code's Monitor
	// tool) whose deadline hasn't elapsed. applyBackgroundLiveness reads it to
	// assert HasLiveBackgroundProcess without a probe. Transcript-derived like
	// BackgroundProcessOutputs/PIDs, but wall-clock dependent like ElapsedSeconds
	// — recomputed each tailer pass, not persisted. See issue #1982.
	BackgroundProcessClockBound bool `json:"-"`

	// LastEventType is the type of the most recent transcript event
	// (e.g. "assistant", "user", "tool_use", "tool_result").
	LastEventType string `json:"last_event_type,omitempty"`

	// LastOpenToolNames holds tool names from the most recent assistant
	// message that called tools. Used to detect user-blocking tools.
	LastOpenToolNames []string `json:"last_open_tool_names,omitempty"`

	// LastWasUserInterrupt is true when the most recent user event was a
	// real ESC cancellation (the exact "[Request interrupted by user]" text
	// marker, without the "for tool use" suffix). Used by the classifier
	// to distinguish ESC from normal tool failures and tool denials.
	LastWasUserInterrupt bool `json:"last_was_user_interrupt,omitempty"`

	// LastWasToolDenial is true when the most recent user event was a tool
	// permission denial ("[Request interrupted by user for tool use]"
	// marker). Distinct from LastWasUserInterrupt because a denial does
	// NOT end the agent's turn — the cancellation rule must not fire on
	// it. Carried for observability and replay-harness flicker analysis.
	LastWasToolDenial bool `json:"last_was_tool_denial,omitempty"`

	// EstimatedCostUSD is the estimated session cost in USD, computed from
	// cumulative token totals and per-model pricing.
	EstimatedCostUSD float64 `json:"estimated_cost_usd,omitempty"`

	// EstimatedCO2Grams is the estimated CO2e footprint in grams, computed
	// from cumulative token totals and per-model energy coefficients (issue
	// #829). Always a model, never a measurement — no provider exposes
	// per-request energy telemetry — so it must be surfaced alongside
	// CO2Tier, not presented as a precise figure.
	EstimatedCO2Grams float64 `json:"estimated_co2_grams,omitempty"`

	// CO2Tier names the confidence tier behind EstimatedCO2Grams
	// (capacity.CO2Tier's string value: "provider_disclosed" or "fallback").
	// Kept as a plain string rather than importing capacity's type, matching
	// how EstimatedCostUSD stays decoupled from the capacity package.
	CO2Tier string `json:"co2_tier,omitempty"`

	// Cumulative token totals across all API turns (for cost breakdown).
	CumInputTokens         int64 `json:"cum_input_tokens,omitempty"`
	CumOutputTokens        int64 `json:"cum_output_tokens,omitempty"`
	CumCacheReadTokens     int64 `json:"cum_cache_read_tokens,omitempty"`
	CumCacheCreationTokens int64 `json:"cum_cache_creation_tokens,omitempty"`

	// --- Cost and token provenance (#2061). ---
	//
	// EstimatedCostUSD and the Cum*Tokens fields above are plain numbers, so
	// on their own a 0 cannot say whether it was counted or never seen. The
	// fields below say how each was formed. Adding them changes no existing
	// value.

	// PricingSource names what EstimatedCostUSD was priced from:
	// "litellm@<date>" (capacity.CapacityManager.PriceTableSource) when some
	// tokens were priced from the price table, "provider-reported" when some
	// turn's cost came from the agent itself, both joined by "+" when both
	// contributed, and "" when nothing was priced.
	PricingSource string `json:"pricing_source,omitempty"`

	// UnpricedModels lists the models whose tokens are counted in Cum*Tokens
	// but contributed 0 to EstimatedCostUSD because no price was known for
	// them ("" for tokens that carried no model name). Non-empty means
	// EstimatedCostUSD understates the cost. Recomputed on every pass from the
	// per-model token buckets, so a model the price table learns later drops
	// out of the list on the next pass.
	UnpricedModels []string `json:"unpriced_models,omitempty"`

	// TokensUnobserved is true when some turn reported a provider cost, which
	// the tailer takes instead of that turn's token counts (applyContribution
	// in core/pkg/tailer/tailer_metrics.go returns before the tokens are
	// added). The Cum*Tokens fields then understate the session's tokens.
	TokensUnobserved bool `json:"tokens_unobserved,omitempty"`

	// UsageCoverage is the session adapter's declaration of which token types
	// it counts (session.UsageCoverage), stamped by the metrics adapter on
	// every pass. Nil means the adapter declares nothing.
	UsageCoverage *UsageCoverage `json:"usage_coverage,omitempty"`

	// CompletedTurns counts the finished agent turns for this session — each
	// rising edge of IsAgentDone (a turn ending in ready, or in waiting on a
	// question), not just working→waiting. The cache-bloat detector (issue
	// #374) maintains it and uses it both as the per-session denominator for
	// "cache creation per turn" and as a variance guard (the rule does not
	// fire until ≥3 turns). Incremented by the detector on each turn boundary
	// and persisted so the per-project baseline can be computed over completed
	// sessions.
	CompletedTurns int `json:"completed_turns,omitempty"`

	// UserTurns counts the genuine user turns the metrics source has read for
	// this session: each event whose tailer.ParsedEvent.StartsNewUserTurn is
	// true (#2109 P5-0). The tailer counts them as it reads, and the opencode
	// store fold counts them on every re-fold. A tool result does not count, and
	// neither does a turn opener the agent writes itself (claudecode's isMeta
	// lines, #1858). Only a change in the value carries meaning, and only within
	// one daemon process: the detector compares it with the value it stored when
	// a hook ended the turn, to tell the tail of that turn from a new one.
	// Zero means the source does not count user turns (hermes), or has not read
	// one yet. Not persisted, like the marker it is compared with.
	UserTurns int `json:"-"`

	// CacheBloat is true when the cache-creation regression detector (issue
	// #374) has found this working session's median cache-creation per turn
	// exceeding the project's p25 baseline × threshold. Both UIs render it as
	// a "↑" glyph on the row. Set by the detector; never derived from the
	// transcript.
	CacheBloat bool `json:"cache_bloat,omitempty"`

	// CacheBloatPercent is how far the session's current median cache-creation
	// per turn sits above the project's p25 baseline, as a rounded percentage
	// (e.g. 340 means 340% above baseline). Set alongside CacheBloat by the
	// detector; both UIs append it to the badge so the glyph carries a
	// magnitude, not just an up-arrow (issue #946). Zero when CacheBloat is
	// false.
	CacheBloatPercent int `json:"cache_bloat_percent,omitempty"`

	// CacheBloatTooltip is the human-readable hover text for the CacheBloat
	// glyph, composed daemon-side so both UIs stay dumb. When the project's
	// lookback window contains ≥2 distinct agent versions with a large enough
	// per-version delta, it names the regressing version, e.g.
	// "claude-code 2.1.143 +14K cache tokens vs 2.1.98". Empty when no version
	// attribution is possible (no false attribution).
	CacheBloatTooltip string `json:"cache_bloat_tooltip,omitempty"`

	// CacheBloatExplanation is the longer plain-language hover text for the
	// CacheBloat badge, composed daemon-side (issue #827) from
	// CacheBloatTooltip so both UIs render the identical string verbatim
	// instead of each re-deriving it from the tooltip. Empty when CacheBloat
	// is false.
	CacheBloatExplanation string `json:"cache_bloat_explanation,omitempty"`

	// ExecutionConfidence is how decisive the agent sounds, 0–100 (100 =
	// decisive), scored from hedging and uncertainty language in its recent
	// assistant messages (issue #737). A pointer so a real 0 is not hidden by
	// omitempty; nil until the first assistant message with prose has been
	// scored, and nil for an adapter path that feeds no full assistant text.
	// Derived only by ApplyExecutionConfidence (execution_confidence.go).
	ExecutionConfidence *int `json:"execution_confidence,omitempty"`

	// ExecutionConfidenceLow is the daemon's verdict that ExecutionConfidence
	// is below ExecutionConfidenceLowThreshold — the condition both UIs show
	// their warning chip on, so neither re-derives the threshold.
	ExecutionConfidenceLow bool `json:"execution_confidence_low,omitempty"`

	// ExecutionConfidenceTooltip is the hover text for that chip, composed
	// daemon-side (the CacheBloatExplanation precedent, #827) so both UIs
	// render the identical string. Empty exactly when ExecutionConfidence is nil.
	ExecutionConfidenceTooltip string `json:"execution_confidence_tooltip,omitempty"`

	// LastCWD is the most recent working directory extracted from the
	// transcript during metrics parsing. Used to avoid a separate file read.
	LastCWD string `json:"-"` // transient — not persisted in session JSON

	// LastAssistantText is the text content of the most recent assistant
	// message, truncated to ~200 characters. Used to surface the question
	// or request when the session is in the waiting state.
	LastAssistantText string `json:"last_assistant_text,omitempty"`

	// TaskSummary is a human-readable one-line description of what the
	// session's current task is about (issue #738). The irrlicht-summary agent
	// marker was retired in #1186, so this is now sourced from the first user
	// message heuristic (an older marker in a live transcript still parses).
	// Decoded-but-not-rendered by any UI since the intent pill was removed
	// (#979) — a tolerated no-op, like IntentHeadline. (The question headline's
	// topic prefix is derived from the tailer's FirstUserText directly, not from
	// this field.)
	TaskSummary string `json:"task_summary,omitempty"`

	// IntentHeadline is the terse one-line version of TaskSummary, produced by
	// the compaction seam (issue #759). Decoded-but-not-rendered by any UI
	// since the intent pill was removed (#979); retained as a tolerated no-op.
	IntentHeadline string `json:"intent_headline,omitempty"`

	// QuestionHeadline is the terse one-line pending-question headline, shaped
	// as "<3–5 word topic>: <question>" (issue #1186). An agent-authored
	// irrlicht-question marker carries that whole shape (compacted verbatim);
	// otherwise the daemon composes it — a topic derived from the session's
	// first user prompt joined to the question extracted from LastAssistantText
	// / away_summary (issue #759). The sidebar renders this in the orange
	// "waiting" block; the full LastAssistantText is the tooltip. Empty when
	// there is no question source.
	QuestionHeadline string `json:"question_headline,omitempty"`

	// PendingQuestionMarker is true when the agent emitted an explicit in-band
	// irrlicht-question marker in its latest turn (issue #1138). Unlike
	// QuestionHeadline — whose source falls back to LastAssistantText and is
	// therefore populated on nearly every turn — this is set only from the
	// deliberate, agent-authored marker, so it is a trustworthy "the agent is
	// blocked on the user" signal for state classification. It is the fix for
	// the failure mode where the real question sits earlier in a long final
	// message and the prose heuristic (which only sees the tail-truncated
	// LastAssistantText) misses it. Recomputed fresh each pass by the
	// tailer→domain conversion, so it is transient and not persisted.
	PendingQuestionMarker bool `json:"-"`

	// PendingWaitingCue is true when the most recent assistant message's FULL
	// (untruncated) text carried a literal question or an imperative waiting cue
	// (issue #1150). It is the prose-heuristic analogue of PendingQuestionMarker:
	// derived by the adapter parser from the complete text, not from the
	// tail-truncated LastAssistantText the prose detectors below would otherwise
	// see, so a cue/question sitting before the trailing 200 runes still flips
	// the session to waiting. Recomputed fresh each pass (restored from the
	// tailer ledger on restart), so it is transient and not persisted here.
	PendingWaitingCue bool `json:"-"`

	// PermissionMode is the session's permission mode from the JSONL.
	// Verified on-disk census across 320 local Claude Code transcripts
	// (v2.1.210, 2026-07-15): "auto" 5000, "plan" 331, "default" 8,
	// "acceptEdits" 3 — "bypassPermissions" has never been observed. Claude
	// Code v2.1.200 (2026-07-03) renamed "default" to "manual"; not yet seen
	// on disk. Pure passthrough for UI/telemetry — ClassifyState never reads
	// this field, and the only comparison anywhere is `== ""` (see below).
	PermissionMode string `json:"permission_mode,omitempty"`

	// SessionTitle is the agent's own name for the session (issue #2210; the
	// tailer's applySessionTitle has the precedence). Renderers label the
	// session row with it and fall back to the git branch when it is empty.
	// Display only; ClassifyState never reads it.
	SessionTitle string `json:"session_title,omitempty"`

	// PermissionPending is true when a PermissionRequest hook has fired and no
	// corresponding PostToolUse/PostToolUseFailure has cleared it. Transient —
	// set by the hook receiver in processActivity, not derived from transcript.
	PermissionPending bool `json:"-"`

	// TranscriptPermissionPending is true when the TRANSCRIPT shows a
	// permission prompt still open — the agent wrote both the request and (on
	// answer) its resolution, so no hook is involved. Unlike PermissionPending
	// above this is derived, durable across a daemon restart, and populated
	// under replay, which is what lets a recorded session's waiting state be
	// verified offline. GitHub Copilot (#1256) is the first adapter to supply
	// it; the two are kept separate so a recorded trace still distinguishes a
	// hook-delivered verdict from a transcript-derived one.
	TranscriptPermissionPending bool `json:"transcript_permission_pending,omitempty"`

	// TranscriptPermissionResolvedThisPass is the last tailer pass's
	// tailer.SessionMetrics.TranscriptPermissionResolvedThisPass (its doc
	// defines what sets it): the pass resolved, by naming it, a transcript
	// prompt that was open. The detector publishes a waiting exit decided on
	// such a pass without the #1366 dwell (#2205). Transient — per-pass, not
	// persisted.
	TranscriptPermissionResolvedThisPass bool `json:"-"`

	// UserTurnBeganThisPass is set by the detector when this pass raised
	// UserTurns: the user sent a new message. A waiting exit decided on such a
	// pass skips the #1366 dwell (#2233). Transient — rewritten on every
	// activity pass, not persisted.
	UserTurnBeganThisPass bool `json:"-"`

	// PassEventTypes and PassEventCount are the last tailer pass's
	// tailer.SessionMetrics fields of the same names: the event types that
	// pass applied (the newest MaxPassEventTypes of them) and how many it
	// applied. Transient — never persisted — and read only by the --record
	// decision trace (#2222), which moves them off the metrics after each
	// read a classify pass decides from (the services package's
	// SessionDetector.stashEventTypes). Two reads decide no pass and are left
	// here, listed on no trace line, until the next Load drops them: a new
	// session's first read and the startup re-evaluation's.
	PassEventTypes []string `json:"-"`
	PassEventCount int      `json:"-"`

	// HookTurnDone is true when Claude Code's Stop hook fired for this session's
	// current turn — an authoritative, per-adapter turn-done push delivered at
	// true turn end (issue #1161). Transient and live-only: the detector's
	// SignalTurnDone policy applies it for the single classify pass the Stop
	// hook triggered and then releases the hold (consume-once), so it never
	// bleeds into the next turn. It IS set under replay since #1695 — the
	// harness holds the same signal off a recorded hook_received{Stop}, with
	// an empty SignalPayload (see hookSignalEffects) — which is what makes a
	// hook-produced ready distinguishable from a transcript-produced one in a
	// committed golden. IsAgentDone()
	// treats it as authoritative, taking precedence over the transcript-tail
	// heuristic (and its codex carve-out) below.
	HookTurnDone bool `json:"-"`

	// IdlePromptPending is true when Claude Code's Notification/idle_prompt hook
	// reported that the agent has finished its turn and is now sitting idle at
	// the prompt (issue #1173). The hook fires ~60 s after EVERY turn end, so it
	// does not mean the user is being asked anything (#2176): it is hook-tier
	// provenance, not a state. Transient and live-only: applied by the
	// SignalIdlePrompt policy from a SignalHolds entry held only while the
	// finished turn is still the last thing on the transcript, and never set
	// under replay. ClassifyState's idle_prompt rule reads it only together with
	// IsWaitingForUserInput, so it attributes a turn that already reads waiting
	// to the hook and never promotes a plain-statement turn from ready to
	// waiting (#1173 did, until #2176 removed that).
	IdlePromptPending bool `json:"-"`

	// SawUserBlockingToolClosedThisPass reflects the last tailer pass: true
	// when an AskUserQuestion / ExitPlanMode tool_use and its tool_result
	// were processed together in one pass. Triggers the daemon's synthetic
	// working→waiting emission so observers see the collapsed waiting
	// episode (issue #150). Transient — per-pass, not persisted.
	SawUserBlockingToolClosedThisPass bool `json:"-"`

	// SawMidPassTurnBoundary reflects the last tailer pass: true when a
	// turn_done was followed by further substantive transcript activity in
	// the same pass — a genuinely distinct subsequent turn began (and
	// possibly finished) before the classifier ever saw the intervening
	// ready state. Triggers the daemon's synthetic working→ready→working
	// emission so observers see the collapsed turn boundary instead of one
	// merged working→ready span (issue #988). Per-pass: MergeMetrics copies
	// it from newM with no fallback, and json:"-" keeps it out of
	// serialized state.
	SawMidPassTurnBoundary bool `json:"-"`

	// OpenToolStalled is a transient, live-only signal applied by the
	// SignalOpenToolStalled policy row (see signal_hold.go; before #1319 it was
	// a hand-rolled overlay on the detector) once the hold the detector armed
	// has ripened — i.e. when a permission-gated file-edit tool (Edit/Write/MultiEdit/
	// NotebookEdit) has stayed open long enough (stalledEditToolThreshold)
	// that the agent is almost certainly blocked on a permission prompt
	// rather than mid-execution. Those tools are usually fast, but a minority
	// run long (a ~16s tail has been observed), so the threshold is set well
	// past that tail to avoid flagging a slow-but-executing edit (#1130). It
	// is the transcript-based fallback for permission detection when the
	// curl-delivered PermissionRequest hook can't reach the daemon (#488).
	// Like HasLiveBackgroundProcess it is wall-clock derived and never set
	// under replay. Read by ClassifyState.
	OpenToolStalled bool `json:"-"`

	// NoSubstantiveActivity reflects the last tailer pass: true when the
	// pass consumed new transcript content but produced no state-relevant
	// change (every line was Skip=true with no SubagentCompletions and no
	// TaskSnapshot). The detector uses this to short-circuit the
	// classification pipeline for post-turn writes like Claude Code's
	// `system/away_summary` recap — without it, the force-bounce in
	// processActivity sees the stale LastEventType and flips a ready
	// session back to working (issue #329). Per-pass: MergeMetrics copies
	// it from newM with no fallback, and json:"-" keeps it out of
	// serialized state.
	NoSubstantiveActivity bool `json:"-"`

	// SawManualCompactBoundary reflects the last tailer pass: true when it
	// parsed a manual compact_boundary (user /compact), the marker Claude Code
	// burst-writes when compaction finishes. The detector uses it to clear the
	// PreCompact force-working hold so the session releases working → ready
	// (#657, paired with #656). Per-pass: MergeMetrics copies it from newM with
	// no fallback, and json:"-" keeps it out of serialized state.
	SawManualCompactBoundary bool `json:"-"`

	// CompactInProgress is an overlay flag set by the detector (NOT the parser)
	// while a manual /compact is running: the PreCompact hook recorded a pending
	// compaction and no compact_boundary has landed yet. ClassifyState forces
	// working while it is set, holding the session busy through the silent
	// compaction window where the transcript receives no writes (#657). Cleared
	// the pass SawManualCompactBoundary fires. Transient, never persisted.
	CompactInProgress bool `json:"-"`

	// SubagentCompletions surfaces parent-side "subagent done" signals
	// from the most recent transcript scan (origin.kind="task-notification"
	// lines parsed by the Claude Code adapter). Per-pass and transient —
	// drained by the detector each activity event. See issue #134.
	SubagentCompletions []SubagentCompletion `json:"-"`

	// AppliedTaskDeltas surfaces the task-list deltas folded into this session's
	// task list during the most recent scan — one per applied create/update.
	// Per-pass and transient (drained by the detector each activity event to
	// record task_delta lifecycle events). See issue #662.
	AppliedTaskDeltas []AppliedTaskDelta `json:"-"`

	// Tasks is the current task list for this session, populated from
	// TaskCreate / TaskUpdate tool calls in the Claude Code transcript.
	// Nil for sessions that have not used TaskCreate (including non-Claude-Code
	// adapters).
	Tasks []Task `json:"tasks,omitempty"`

	// SessionError is the session's current unrecovered session-level failure
	// (#1798), or nil when the session is healthy. It is what the classifier's
	// session_error rule reads to route a session to StateError, and what the
	// UIs render on the red error line (#1801, #1802).
	//
	// PER-PASS RECOMPUTED, NOT CARRIED FORWARD — an explicit decision the issue
	// asked for. The tailer holds the error sticky across passes and owns the
	// clearing rule (see clearSessionErrorOnRecovery), so by the time metrics
	// are built this field already IS the current verdict: non-nil for as long
	// as the error stands, nil the moment a successful turn clears it. It is
	// therefore copied verbatim in newMergedMetrics and deliberately absent
	// from carryForwardOverlayState.
	//
	// Adding it to a carry-forward helper would be the natural-looking change
	// and would break the feature: carry-forward preserves oldM's value when
	// newM's reads unset, and "unset" is precisely how the tailer says CLEARED.
	// An error would resurrect on every later pass and no session could ever
	// leave StateError.
	//
	// SURVIVES A DAEMON RESTART SINCE #1815, and NOT because of the json tag —
	// that was always here and was never sufficient. The value was persisted and
	// then destroyed before anything read it: seedReevaluateOne calls
	// enricher.RefreshMetrics first, which is MergeMetrics against a fresh tailer
	// pass carrying nil, and the line in newMergedMetrics copies that nil
	// verbatim — the same behaviour TestMergeMetrics_ClearedSessionErrorStaysCleared
	// locks in. A session that died on a provider error read GREEN after a
	// restart, which is the silent direction this state exists to eliminate.
	//
	// RefreshMetrics still merges against a fresh pass, and that copier is
	// unchanged. What changed is what the fresh pass CARRIES: the tailer now
	// persists its sticky error in LedgerState.SessionError, exactly as
	// LastTaskEstimate/FirstTaskEstimate are persisted there and for the
	// identical reason ("a daemon restart would otherwise blank the ETA chip"),
	// so the merge sees the real verdict instead of a nil.
	//
	// THIS ROUTE IS THE WHOLE OF IT, because the transcript is the only place a
	// session-level failure is ever written down. #1800 briefly added a second,
	// daemon-synthesized producer (a process that exited mid-turn), whose verdict
	// no ledger could reconstruct and which therefore needed a hold re-placed at
	// seed time; #1860 removed it, because the daemon is not the agent's parent
	// and so cannot tell a crash from a deliberate quit. What remains depends
	// only on the row still existing at seed time, which the ordinary reapers
	// decide.
	SessionError *SessionError `json:"session_error,omitempty"`

	// RateLimit is the most recent subscription quota snapshot observed for
	// this session. Populated by the Codex parser (from token_count events)
	// and by the Claude Code statusline hook. Nil when the underlying
	// provider doesn't surface quota (API-key Claude Code, Bedrock, Vertex)
	// or when no snapshot has arrived yet.
	RateLimit *RateLimitSnapshot `json:"rate_limit,omitempty"`

	// RateLimitForecastEta is the projected wall-clock time (Unix seconds)
	// at which the most-imminent rate-limit window will hit 100%, computed
	// from a rolling history of changed snapshots. Nil when forecasting is
	// not possible — insufficient history, flat or decreasing burn rate,
	// or the projected ETA exceeds the window's ResetsAt.
	RateLimitForecastEta *int64 `json:"rate_limit_forecast_eta,omitempty"`

	// TaskEstimate is the agent's self-reported task progress, parsed from
	// the most recent in-band marker in its transcript (issue #558). Nil
	// when the session never emitted a marker.
	TaskEstimate *TaskEstimate `json:"task_estimate,omitempty"`

	// TaskCompletionEta is the projected wall-clock time (Unix seconds) at
	// which the agent's current task completes, derived from TaskEstimate
	// via ForecastTaskCompletion. Nil when no projection is possible (no
	// marker, or no reported progress yet). UIs additionally suppress the
	// chip when the session is not `working`.
	TaskCompletionEta *int64 `json:"task_completion_eta,omitempty"`
}

// SubagentCompletion is the domain mirror of tailer.SubagentCompletion. The
// detector uses these to transition child sessions to ready as soon as their
// parent transcript records the authoritative task-notification event.
type SubagentCompletion struct {
	AgentID   string
	ToolUseID string
	Status    string
}

// AppliedTaskDelta is the domain mirror of tailer.AppliedTaskDelta — one
// task-list change the tailer folded in during a pass. The detector records a
// task_delta lifecycle event per entry, making task tracking an assertable
// observable in onboarding fixtures.
type AppliedTaskDelta struct {
	Op      string // create | update
	ID      string
	Subject string
	Status  string
}

// Task is the domain mirror of tailer.Task. It represents one item in the
// Claude Code task list, accumulated from TaskCreate / TaskUpdate tool calls.
type Task struct {
	ID          string `json:"id"`
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
	ActiveForm  string `json:"active_form,omitempty"`
	Status      string `json:"status"` // "pending" | "in_progress" | "completed"
	// CompletedAt is the unix-seconds transcript-event time the task was
	// observed transitioning to "completed" (0 = unstamped, e.g. completed
	// before stamping existed). Feeds the tasks-derived ETA rate (#604).
	CompletedAt int64 `json:"completed_at,omitempty"`
}

// NeedsUserAttention returns true when a user-blocking tool is open — one
// that always requires user input regardless of permission settings.
// Most tools auto-execute (Bash, Read, Write, Agent, MCP, etc.) and should
// NOT trigger a waiting state; only explicit user-interaction tools do.
func (m *SessionMetrics) NeedsUserAttention() bool {
	if m == nil || !m.HasOpenToolCall {
		return false
	}
	for _, name := range m.LastOpenToolNames {
		if isUserBlockingTool(name) {
			return true
		}
	}
	return false
}

// isUserBlockingTool returns true for tools that always block for user input,
// regardless of permission settings. These are the only tools that should
// trigger the "waiting" state.
//
// Adapters spell the same tool differently: claudecode emits PascalCase
// (AskUserQuestion/ExitPlanMode), vibe emits snake_case (ask_user_question —
// see its live tools_available). The match is exact rather than case-folded or
// substring, so near-miss names that are NOT user-blocking stay out.
//
// This list is duplicated at tailer.isUserBlockingToolName, which is kept local
// to that package to avoid a domain-package import. KEEP THE TWO IN SYNC — a
// tool added here must be added there too, and vice versa. Their twin tests
// (TestNeedsUserAttention_UserBlockingToolNames here, TestIsUserBlockingToolName
// in pkg/tailer) pin both sets, and TestUserBlockingListsAgree in each package
// (userblocking_contract_test.go) drives BOTH predicates against the same
// canonical table (core/internal/contracttesting/userblocking) so a tool added
// to only one copy fails a test, rather than relying on a human keeping two
// hand-written test files in lockstep.
func isUserBlockingTool(name string) bool {
	return name == "AskUserQuestion" || name == "ExitPlanMode" ||
		name == "question" || name == "ask_user_question" ||
		// GitHub Copilot's spellings (#1256): exit_plan_mode is its plan-mode
		// gate — the same concept as ExitPlanMode above, in snake_case — and
		// ask_user is its clarifying-question tool. Both hold a persisted
		// tool.execution_start open while the user decides.
		name == "exit_plan_mode" || name == "ask_user" ||
		// Muse's own dedicated ask-tool (issue #1960 stage 3): its system
		// prompt tells the model to "Prefer `request_user_input` when
		// available. Ask one blocking outcome question" (verified via
		// `strings` on the live muse-bin-1.2.1-R2847.1 binary — see
		// replaydata/agents/muse/scenarios/2-17_user-blocking-question/
		// metadata.json). Without this, an open request_user_input call had
		// no fallback at all: signal_hold.go's OpenToolStalled duration
		// heuristic covers only the five isPermissionGatedEditTool names, not
		// this one, so the session would read working (or eventually a
		// generic idle heuristic) instead of waiting.
		name == "request_user_input"
}

// HasOpenEditPermissionTool reports whether an open tool call is a
// permission-gated file-edit tool (Edit/Write/MultiEdit/NotebookEdit). These
// are usually fast, and while a minority run long their duration tail is
// bounded (~16s observed), so an open one that has lingered well past that
// tail (stalledEditToolThreshold) is a reasonable signal the agent is blocked
// on a permission prompt — the basis for the OpenToolStalled fallback (#488,
// #1130). Bash/WebFetch/MCP are deliberately excluded: they can run for
// minutes, so no fixed duration distinguishes "blocked" from "executing" for
// them (they rely on the hook).
func (m *SessionMetrics) HasOpenEditPermissionTool() bool {
	if m == nil || !m.HasOpenToolCall {
		return false
	}
	for _, name := range m.LastOpenToolNames {
		if isPermissionGatedEditTool(name) {
			return true
		}
	}
	return false
}

// isPermissionGatedEditTool reports whether name is a fast, in-process
// file-edit tool that prompts for permission by default.
//
// The match is case-insensitive because adapters name the same tool
// differently: claudecode emits PascalCase (Edit/Write/MultiEdit/
// NotebookEdit) while kiro-cli and pi emit lowercase (write/edit). All
// are fast in-process file edits, so an open one that lingers is the same
// "blocked on a permission prompt" signal regardless of casing (#588).
//
// write_file is the snake_case spelling emitted by vibe, gemini-cli and
// antigravity; each is a fast, permission-gated disk write, the same class as
// Write (#1087). Adding it kept vibe from being half-in: upstream's v2.14.0
// search_replace→edit rename had silently opted "edit" into this heuristic
// while "write_file" still fell through.
//
// No adapter names a long-running tool (bash/read/web_search/MCP) with one of
// these spellings, so case-folding introduces no false positives. That claim
// rests on the match being exact equality on the folded name, never a prefix
// or substring: codex's write_stdin is an interactive PTY session that can
// stream for seconds, and gemini-cli's write_todos is a todo list — both would  // NOSONAR (go:S1135) — "todo" is a tool name here, not a task marker
// be false positives under substring matching, and both are excluded here.
func isPermissionGatedEditTool(name string) bool {
	switch strings.ToLower(name) {
	case "edit", "write", "multiedit", "notebookedit", "write_file":
		return true
	default:
		return false
	}
}

// IsAgentDone returns true when the agent finished its turn. The primary
// signal is Claude Code's "turn_duration" system event which fires exactly
// once at the end of each turn. Legacy formats (Codex) fall back to the
// heuristic of "last event is assistant and no open tool calls".
//
// Open tool calls (e.g. the Agent tool waiting for a sub-agent) override
// turn_done: the turn isn't truly complete until all tool results arrive.
func (m *SessionMetrics) IsAgentDone() bool {
	if m == nil {
		return false
	}
	// Open tool calls mean the agent is still processing — a sub-agent
	// spawned via the Agent tool fires turn_done before the tool result
	// comes back, but the session is NOT idle.
	if m.HasOpenToolCall {
		return false
	}
	// A live background process outlives the turn that spawned it: Claude
	// Code writes end_turn the instant the launching tool call returns, but
	// the process/task keeps running. For a Bash run_in_background process
	// the daemon's liveness probe confirms it is still alive; for a Monitor
	// task (#1982) there is nothing to probe, so HasLiveBackgroundProcess is
	// asserted directly from its transcript-derived deadline instead. Either
	// way the session is NOT idle. See issues #445 and #1982.
	if m.HasLiveBackgroundProcess {
		return false
	}
	// Authoritative: Claude Code's Stop hook fired at true turn end (#1161),
	// overlaid by the detector for claudecode. It takes precedence over the
	// transcript-tail signals below — a clean, per-adapter turn-done push that
	// doesn't depend on the "assistant"/"assistant_output" heuristic (and its
	// codex carve-out). Set live, and — since #1695 — under replay too, from a
	// recorded hook_received{Stop} via hookSignalEffects. Checked after
	// the open-tool / live-background guards so a Stop that fires while a
	// sub-agent tool or Bash run_in_background is still outstanding does not
	// prematurely flip the session to ready.
	if m.HookTurnDone {
		return true
	}
	// Primary: Claude Code writes a system/turn_duration event at end of turn.
	if m.LastEventType == "turn_done" {
		return true
	}
	// Fallback: Claude Code pre-stop_hook transcripts lack turn_duration.
	// Claude Code's "assistant" event is safe because HasOpenToolCall is
	// checked first — mid-turn tool calls block this, and streaming chunks
	// use "assistant_streaming" which isn't matched.
	//
	// Codex is NOT in this fallback: codex agents routinely emit a
	// preliminary `assistant_message` BEFORE calling a tool, so matching it
	// here would flip the session ready→working→ready on every turn. Codex
	// must rely on the `turn_done` primary path (emitted from task_complete).
	switch m.LastEventType {
	case "assistant", "assistant_output":
		return true
	}
	return false
}

// AwaitsBackgroundAgent reports whether the child whose transcript is at
// childTranscriptPath is a background agent this session launched and still
// waits on (issue #2184): the transcript is Claude Code's agent-<id>.jsonl,
// <id> is in OpenBackgroundAgentIDs, and backgroundAgentsMayRun holds.
//
// Such a child is treated as running however long its transcript has been
// quiet. A long model call writes nothing until the response lands, so #2184's
// background agents went 184–288s without a write, past both the 90s orphan
// promotion and the 2-minute stale reap that this predicate exempts them from.
// The exemption ends when the parent's completion line closes the open entry,
// when Claude Code's agents_killed line closes every entry, when
// backgroundAgentsMayRun stops holding, or when the parent's process exits and
// takes its children with it. Closing the entry
// does not end the child by itself. A task-notification user line also
// promotes it (applySubagentCompletions). A queued_command attachment only
// closes the entry, after which the ordinary orphan promotion and stale reap
// end it as they did before #2184. The attachment is the common shape: it
// closed 247 of 335 launches in a one-off scan of the factory host's
// transcripts on 2026-12-12 (not committed).
//
// Both the open set and backgroundAgentsMayRun are required. The open set
// alone could hold a child whose completion the parser never saw; the second
// condition alone would exempt every foreground subagent of a parent that also
// has a background one running. Nil-safe: a session with no metrics awaits
// nothing.
func (m *SessionMetrics) AwaitsBackgroundAgent(childTranscriptPath string) bool {
	if m == nil || !m.backgroundAgentsMayRun() {
		return false
	}
	id, ok := strings.CutPrefix(filepath.Base(childTranscriptPath), "agent-")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, ".jsonl")
	return ok && slices.Contains(m.OpenBackgroundAgentIDs, id)
}

// backgroundAgentsMayRun reports whether this session can still have a
// background agent running: Claude Code counts agents pending, or a launch
// arrived that no count has covered yet (#2184).
//
// The second term exists because Claude Code reports the count only at a turn
// boundary: applyPendingBackgroundAgentCount reads it off turn_duration. Until
// then the count is the previous turn's value, 0 for a first launch. In #2184's
// own session the agents were launched at 19:44:15–19:44:59Z and first counted
// at 19:48:26Z, longer than the 2-minute stale reap. The gap also outlasts the
// turn itself: the parent reads as done on its final reply and on its Stop
// hook, both before turn_duration (at most 0.441s later across 433 turn ends
// with agents pending, in a one-off scan of the factory host on 2026-12-12, not
// committed), and the orphan promotion runs on exactly such a pass. So the term
// is read off the transcript's lines, never off the parent's turn state.
//
// The mark is NOT bounded by the launching turn. The tailer clears it at a
// turn end that carries a count, at any turn end before the transcript has
// shown one (Claude Desktop never writes one), and on agents_killed, which
// Claude Code writes after stopping every background agent
// (applyBackgroundAgentDeltas). An interrupt writes no turn end, and in Claude
// Code 2.1.283's source Esc or Ctrl+C during a turn leave the agents running,
// so the mark rightly stays.
// Claude Desktop writes its turn end late or not at all (PR #2214's acceptance
// review counted 94 end_turn replies followed by the end of the file). While
// the mark is set and the count is 0, an exempt child holds the parent working
// through HasWorkInFlight, so a launch whose agent ended with neither a
// completion line nor agents_killed holds both until a turn end clears the
// mark or the parent's process exits. On the factory host on 2026-12-12 (a
// one-off scan, not committed), each of the 15 async launches in the 5 Desktop
// transcripts was followed by a stop_hook_summary, and 6 of 339 launches in
// all had no turn end after them. Once the mark clears, only the count keeps
// the exemption, and a count above zero already holds the parent working in
// hasActiveChildren.
func (m *SessionMetrics) backgroundAgentsMayRun() bool {
	return m.PendingBackgroundAgentCount > 0 || m.BackgroundAgentLaunchedThisTurn
}

// MaxPassEventTypes bounds PassEventTypes, in the tailer that fills it and on
// the decision-trace line that collects it, so the first pass over a long
// transcript — every line of it is new — cannot write one enormous trace
// line. The newest are kept: they are the ones the pass's verdict reads.
const MaxPassEventTypes = 64

// MergeMetrics merges new metrics with old, preserving old values when new are zero/empty.
func MergeMetrics(newM, oldM *SessionMetrics) *SessionMetrics {
	if newM == nil {
		return oldM
	}
	if oldM == nil {
		return newM
	}
	merged := newMergedMetrics(newM)
	carryForwardScalarFields(merged, oldM)
	carryForwardCumulativeCounters(merged, oldM)
	carryForwardOverlayState(merged, oldM)
	return merged
}

// newMergedMetrics copies the fields a fresh tailer pass always recomputes
// verbatim from newM. Fields not listed here are deliberately left at their
// zero value: LastCWD, PermissionPending, HookTurnDone, IdlePromptPending,
// SawUserBlockingToolClosedThisPass, OpenToolStalled and CompactInProgress are
// per-pass overlay/transient signals that the detector (re-)sets fresh after
// each merge, so carrying stale values here would be a bug, not a convenience.
func newMergedMetrics(newM *SessionMetrics) *SessionMetrics {
	return &SessionMetrics{
		ElapsedSeconds:       newM.ElapsedSeconds,
		TotalTokens:          newM.TotalTokens,
		ModelName:            newM.ModelName,
		AgentVersion:         newM.AgentVersion,
		ContextWindow:        newM.ContextWindow,
		ContextUtilization:   newM.ContextUtilization,
		PressureLevel:        newM.PressureLevel,
		ContextWindowUnknown: newM.ContextWindowUnknown,
		HasOpenToolCall:      newM.HasOpenToolCall,
		OpenToolCallCount:    newM.OpenToolCallCount,
		OpenSubagents:        newM.OpenSubagents,
		// Recomputed every pass, and "" is a real verdict (the evidence is gone
		// after a model change), so it is copied verbatim too (#2011).
		BillingArrangement: newM.BillingArrangement,
		// PendingBackgroundAgentCount is already sticky one layer down (the
		// tailer carries the last-observed value across passes with no fresh
		// turn_duration event), and 0 is a legitimate, must-not-be-overridden
		// "none pending" verdict — so it's copied verbatim, like
		// BackgroundProcessCount, with no zero-carry-forward here.
		PendingBackgroundAgentCount: newM.PendingBackgroundAgentCount,
		// Sticky in the tailer like the count above, and an empty set is a
		// real "none open" verdict, so it is copied verbatim too (#2184).
		OpenBackgroundAgentIDs: newM.OpenBackgroundAgentIDs,
		// Recomputed by the tailer every pass, and false is a real verdict.
		BackgroundAgentLaunchedThisTurn: newM.BackgroundAgentLaunchedThisTurn,
		// Background-process fields are recomputed from the transcript every
		// pass (count + output paths + PIDs) — copy the new values verbatim.
		// HasLiveBackgroundProcess is set by the detector's probe *after* this
		// merge, so newM always carries its zero value here.
		BackgroundProcessCount:      newM.BackgroundProcessCount,
		BackgroundProcessOutputs:    newM.BackgroundProcessOutputs,
		BackgroundProcessPIDs:       newM.BackgroundProcessPIDs,
		BackgroundProcessClockBound: newM.BackgroundProcessClockBound,
		HasLiveBackgroundProcess:    newM.HasLiveBackgroundProcess,
		LastEventType:               newM.LastEventType,
		LastOpenToolNames:           newM.LastOpenToolNames,
		LastWasUserInterrupt:        newM.LastWasUserInterrupt,
		LastWasToolDenial:           newM.LastWasToolDenial,
		EstimatedCostUSD:            newM.EstimatedCostUSD,
		EstimatedCO2Grams:           newM.EstimatedCO2Grams,
		CO2Tier:                     newM.CO2Tier,
		LastAssistantText:           newM.LastAssistantText,
		TaskSummary:                 newM.TaskSummary,
		IntentHeadline:              newM.IntentHeadline,
		QuestionHeadline:            newM.QuestionHeadline,
		PendingQuestionMarker:       newM.PendingQuestionMarker,
		PendingWaitingCue:           newM.PendingWaitingCue,
		// Recomputed from the transcript every pass (the tailer derives it
		// from unmatched permission request ids), so it is copied verbatim —
		// and MUST be copied at all: this allowlist silently drops any field
		// it omits, and omitting this one meant the transcript-tier permission
		// rule could never fire live. Replay carries the field through its own
		// converter, so the parser, classifier and replay-fixture suites were
		// all green while live behaviour was broken (#1256).
		TranscriptPermissionPending: newM.TranscriptPermissionPending,
		PermissionMode:              newM.PermissionMode,
		SessionTitle:                newM.SessionTitle, // verbatim, empty included: the tailer owns the title's clearing rule (#2210)
		SubagentCompletions:         newM.SubagentCompletions,
		AppliedTaskDeltas:           newM.AppliedTaskDeltas,
		CumInputTokens:              newM.CumInputTokens,
		CumOutputTokens:             newM.CumOutputTokens,
		CumCacheReadTokens:          newM.CumCacheReadTokens,
		CumCacheCreationTokens:      newM.CumCacheCreationTokens,
		CompletedTurns:              newM.CompletedTurns,
		UserTurns:                   newM.UserTurns,
		CacheBloat:                  newM.CacheBloat,
		CacheBloatTooltip:           newM.CacheBloatTooltip,
		CacheBloatExplanation:       newM.CacheBloatExplanation,
		Tasks:                       newM.Tasks,
		NoSubstantiveActivity:       newM.NoSubstantiveActivity,
		SawManualCompactBoundary:    newM.SawManualCompactBoundary,
		SawMidPassTurnBoundary:      newM.SawMidPassTurnBoundary,
		RateLimit:                   newM.RateLimit,
		RateLimitForecastEta:        newM.RateLimitForecastEta,
		TaskEstimate:                newM.TaskEstimate,
		TaskCompletionEta:           newM.TaskCompletionEta,
		// The tailer recomputes this every pass from its own sticky state and
		// owns the clearing rule, so newM's value — nil included — is the
		// current verdict and is copied verbatim (#1798). It MUST be listed:
		// this allowlist silently drops any field it omits, which is how
		// TranscriptPermissionPending above came to be computed correctly and
		// thrown away on the only path that mattered. Deliberately NOT in
		// carryForwardOverlayState — see the field's own comment for why a
		// carry-forward would make the error unclearable.
		SessionError: newM.SessionError,

		// Per-pass, so newM's value is this pass's and is copied verbatim. It
		// is listed for the reason TranscriptPermissionPending is: a field
		// this allowlist omits never reaches the classify pass live (#2205).
		TranscriptPermissionResolvedThisPass: newM.TranscriptPermissionResolvedThisPass,
		// Per-pass, copied verbatim for the same reason; the --record decision
		// trace (#2222) reads them off the merged metrics.
		PassEventTypes: newM.PassEventTypes,
		PassEventCount: newM.PassEventCount,

		// Copied verbatim, nil included: every metrics path republishes the
		// whole accumulator each pass (the tailer from its sticky state, the
		// opencode/hermes store folds from a full re-fold), so newM's value is
		// the current verdict, never "not observed this pass" (#737).
		ExecutionConfidence:        newM.ExecutionConfidence,
		ExecutionConfidenceLow:     newM.ExecutionConfidenceLow,
		ExecutionConfidenceTooltip: newM.ExecutionConfidenceTooltip,

		// Cost and token provenance (#2061): every metrics path republishes
		// it whole each pass, so newM's value is current. The carry-forward
		// helpers below move it together with the cost or token values it
		// describes when those are carried from oldM instead.
		PricingSource:    newM.PricingSource,
		UnpricedModels:   newM.UnpricedModels,
		TokensUnobserved: newM.TokensUnobserved,
		UsageCoverage:    newM.UsageCoverage,
	}
}

// KeepFinishedTurn puts back what old knows of the session's last turn when m
// is a merge of old with a reading that holds no event at all, and does nothing
// otherwise. MergeMetrics copies these fields from the reading as they are,
// because "empty" is an answer when the reader has followed the session. A
// reader that has just been opened on the session's next transcript segment has
// not, so its "empty" would erase the question the user still has to answer
// (#2334).
//
// Only a finished turn is kept. A segment that begins in the middle of a turn
// is read as it always was.
func (m *SessionMetrics) KeepFinishedTurn(old *SessionMetrics) {
	if m == nil || old == nil || m.LastEventType != "" || old.LastEventType != "turn_done" {
		return
	}
	m.LastEventType = old.LastEventType
	m.LastAssistantText = old.LastAssistantText
	m.QuestionHeadline = old.QuestionHeadline
	m.PendingQuestionMarker = old.PendingQuestionMarker
	m.PendingWaitingCue = old.PendingWaitingCue
	m.SessionError = old.SessionError
	m.TaskSummary = old.TaskSummary
	m.IntentHeadline = old.IntentHeadline
	m.TaskEstimate = old.TaskEstimate
	m.TaskCompletionEta = old.TaskCompletionEta
	m.ExecutionConfidence = old.ExecutionConfidence
	m.ExecutionConfidenceLow = old.ExecutionConfidenceLow
	m.ExecutionConfidenceTooltip = old.ExecutionConfidenceTooltip
}

// carryForwardScalarFields preserves single-value measurements from oldM
// when merged's copy of newM reads as "not observed this pass" (zero,
// empty, or "unknown") rather than a real freshly computed value.
func carryForwardScalarFields(merged, oldM *SessionMetrics) {
	carryForwardContextFields(merged, oldM)
	carryForwardCoreMeasurements(merged, oldM)
	carryForwardCostFields(merged, oldM)
	carryForwardIdentityFields(merged, oldM)
}

// carryForwardContextFields preserves ContextWindow and the
// ContextWindowUnknown verdict that depends on it. Order matters:
// ContextWindowUnknown's carry-forward is conditioned on ContextWindow still
// reading as unset after its own carry-forward runs.
func carryForwardContextFields(merged, oldM *SessionMetrics) {
	if merged.ContextWindow == 0 && oldM.ContextWindow > 0 {
		merged.ContextWindow = oldM.ContextWindow
	}
	// Preserve a previously-known "unknown context" verdict over a fresh
	// false — pre-token TailAndProcess passes leave the flag at its zero
	// value, and we don't want the UI to flip the tentative bar off and
	// on between passes. The flag goes back to false only when the next
	// real computation produces a known window.
	if !merged.ContextWindowUnknown && oldM.ContextWindowUnknown && merged.ContextWindow == 0 {
		merged.ContextWindowUnknown = oldM.ContextWindowUnknown
	}
}

// carryForwardCoreMeasurements preserves the elapsed-time/token/model/
// pressure fields computed on (almost) every pass.
func carryForwardCoreMeasurements(merged, oldM *SessionMetrics) {
	if merged.ElapsedSeconds == 0 && oldM.ElapsedSeconds > 0 {
		merged.ElapsedSeconds = oldM.ElapsedSeconds
	}
	if merged.TotalTokens == 0 && oldM.TotalTokens > 0 {
		merged.TotalTokens = oldM.TotalTokens
	}
	if (merged.ModelName == "" || merged.ModelName == "unknown") && oldM.ModelName != "" && oldM.ModelName != "unknown" {
		merged.ModelName = oldM.ModelName
	}
	if merged.ContextUtilization == 0 && oldM.ContextUtilization > 0 {
		merged.ContextUtilization = oldM.ContextUtilization
	}
	if (merged.PressureLevel == "" || merged.PressureLevel == "unknown") && oldM.PressureLevel != "" && oldM.PressureLevel != "unknown" {
		merged.PressureLevel = oldM.PressureLevel
	}
}

// carryForwardCostFields preserves the cost/CO2 estimates.
func carryForwardCostFields(merged, oldM *SessionMetrics) {
	if merged.EstimatedCostUSD == 0 && oldM.EstimatedCostUSD > 0 {
		merged.EstimatedCostUSD = oldM.EstimatedCostUSD
		// The provenance describes the number shown, so it travels with it
		// (#2061): an old cost labelled with this pass's (empty) source would
		// read as priced from nothing.
		merged.PricingSource = oldM.PricingSource
		merged.UnpricedModels = oldM.UnpricedModels
	}
	// The coverage is a static per-adapter declaration; a pass from a path
	// that did not stamp it has not withdrawn it.
	if merged.UsageCoverage == nil && oldM.UsageCoverage != nil {
		merged.UsageCoverage = oldM.UsageCoverage
	}
	if merged.EstimatedCO2Grams == 0 && oldM.EstimatedCO2Grams > 0 {
		merged.EstimatedCO2Grams = oldM.EstimatedCO2Grams
		merged.CO2Tier = oldM.CO2Tier
	}
}

// carryForwardIdentityFields preserves session-identity fields that are
// typically only observed once (e.g. in the transcript header) and must
// survive the many markerless passes that follow.
func carryForwardIdentityFields(merged, oldM *SessionMetrics) {
	if merged.PermissionMode == "" && oldM.PermissionMode != "" {
		merged.PermissionMode = oldM.PermissionMode
	}
	// AgentVersion appears once in the transcript header — carry it across the
	// many markerless passes that follow, exactly like ModelName.
	if merged.AgentVersion == "" && oldM.AgentVersion != "" {
		merged.AgentVersion = oldM.AgentVersion
	}
}

// carryForwardCumulativeCounters preserves the cumulative token/turn
// counters across passes that didn't recompute them — their zero value
// means "not observed this pass", not "reset to zero".
func carryForwardCumulativeCounters(merged, oldM *SessionMetrics) {
	carried := carryCount(&merged.CumInputTokens, oldM.CumInputTokens)
	carried = carryCount(&merged.CumOutputTokens, oldM.CumOutputTokens) || carried
	carried = carryCount(&merged.CumCacheReadTokens, oldM.CumCacheReadTokens) || carried
	carried = carryCount(&merged.CumCacheCreationTokens, oldM.CumCacheCreationTokens) || carried
	// A carried count keeps the caveat it was published with (#2061): old
	// tokens with this pass's "all observed" would read as complete.
	if carried && oldM.TokensUnobserved {
		merged.TokensUnobserved = true
	}
	// CompletedTurns is incremented by the detector on the SessionState *after*
	// this merge; the tailer never sets it, so newM always carries 0. Carry the
	// accumulated count forward or every pass would reset it to zero.
	if merged.CompletedTurns == 0 && oldM.CompletedTurns > 0 {
		merged.CompletedTurns = oldM.CompletedTurns
	}
	// UserTurns is cumulative in its source (the tailer, the opencode re-fold),
	// so newM's value is current whenever it is non-zero. A zero is a source
	// that has read no user turn, and the old value is kept, as for the
	// token counters above.
	if merged.UserTurns == 0 && oldM.UserTurns > 0 {
		merged.UserTurns = oldM.UserTurns
	}
}

// carryCount keeps old in *merged when merged reads 0 ("not observed this
// pass") and old is a real count, and reports whether it did.
func carryCount(merged *int64, old int64) bool {
	if *merged == 0 && old > 0 {
		*merged = old
		return true
	}
	return false
}

// carryForwardOverlayState preserves detector-set overlay signals (the
// cache-bloat verdict, the task list, and rate-limit snapshots) across
// passes that didn't recompute them. TaskEstimate/TaskCompletionEta are
// deliberately excluded: see the comment at their use site below.
func carryForwardOverlayState(merged, oldM *SessionMetrics) {
	// CacheBloat / CacheBloatTooltip / CacheBloatExplanation are overlay flags
	// set by the detector on turn boundaries (newM never carries them). Keep
	// the last verdict sticky across mid-turn passes so the glyph doesn't
	// flicker; the detector overwrites it on the next turn boundary.
	if !merged.CacheBloat && oldM.CacheBloat {
		merged.CacheBloat = oldM.CacheBloat
		merged.CacheBloatTooltip = oldM.CacheBloatTooltip
		merged.CacheBloatExplanation = oldM.CacheBloatExplanation
	}
	// nil Tasks = "no data yet"; non-nil empty slice = "no tasks" — overwrite only for the latter.
	if merged.Tasks == nil && oldM.Tasks != nil {
		merged.Tasks = oldM.Tasks
	}
	// Rate-limit snapshots arrive sporadically — preserve the previous one
	// across passes that didn't observe a fresh sample. A Copilot reading goes,
	// with its forecast, in the pass that no longer finds Copilot paying.
	if ReadingFits(oldM.RateLimit, merged.BillingArrangement) {
		if merged.RateLimit == nil && oldM.RateLimit != nil {
			merged.RateLimit = oldM.RateLimit
		}
		if merged.RateLimitForecastEta == nil && oldM.RateLimitForecastEta != nil {
			merged.RateLimitForecastEta = oldM.RateLimitForecastEta
		}
	}
	// TaskEstimate/TaskCompletionEta deliberately get NO nil carry-over:
	// the tailer itself persists the last-seen marker across markerless
	// passes (lastTaskEstimate), so a nil here is a real signal — the
	// estimate was reset by a new user message and must not be
	// resurrected from the previous task (issue #558).
}
