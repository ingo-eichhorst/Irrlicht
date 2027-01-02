// metrics.go holds SessionMetrics — the per-pass computed view of a
// session's transcript (tokens, cost, context pressure, open tool calls,
// task list, rate limits). The turn-completion and tool-blocking logic
// derived from it is in metrics_predicates.go. MergeMetrics, which reconciles
// a fresh tailer pass against the previously merged state so a field's
// zero/empty reading ("not observed this pass") doesn't clobber a real value
// carried from before, is in metrics_merge.go.
package session

import "irrlicht/core/domain/access"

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

	// BillingArrangement is who is shown to pay for the session's current model:
	// one of the BillingArrangement* constants, or "" when nothing shows it
	// (issue #2011). Two parsers report one. Copilot's reports only
	// BillingArrangementPlanAllowance: its transcript can show that Copilot
	// charged a request, and cannot name a request it did not charge. Claude
	// Code's reports only BillingArrangementBYOK (issue #2369): an API key,
	// Bedrock or Vertex pays. So "" is "not established", never "the user's own
	// key". MergeMetrics drops a Copilot reading in the pass that turns this to
	// "".
	BillingArrangement string `json:"billing_arrangement,omitempty"`

	// TranscriptProvider is the provider that the session's own transcript names
	// for its current model: a Provider* constant, ProviderOther, or "" when it
	// names none (issue #2396). Only Pi's parser reports it. A reading of any
	// other provider does not fit the session (ReadingFits).
	TranscriptProvider string `json:"transcript_provider,omitempty"`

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
	// in core/pkg/tailer/tailer_tokens.go returns before the tokens are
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

	// PassCWDs is the last tailer pass's tailer.SessionMetrics field of the
	// same name: every directory the pass's lines named. Transient, and read
	// only by the numbers-only gate (#2372).
	PassCWDs []string `json:"-"`

	// PassAccess is the last tailer pass's tailer.SessionMetrics field of the same
	// name (#2375). The access recorder takes it out again at the end of the pass,
	// so it is in no saved or sent session.
	PassAccess *access.Pass `json:"-"`

	// LastAssistantText is the text content of the most recent assistant
	// message, truncated to ~200 characters. Used to surface the question
	// or request when the session is in the waiting state.
	LastAssistantText string `json:"last_assistant_text,omitempty"`

	// LastTextAsks stands in for LastAssistantText in a numbers-only session
	// (#2372): whether that text, dropped by DropText, read as waiting for the
	// user (ProseIndicatesWaiting). Nil means the text was not dropped. It has
	// a real JSON tag because a pass that reads no transcript is classified
	// from the stored session.
	LastTextAsks *bool `json:"last_text_asks,omitempty"`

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
	// heuristic (and its codex carve-out) in the same method.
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
	// SignalOpenToolStalled policy row (see signal_policy.go; before #1319 it was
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

	// ModelLimits are the weekly limits the account in RateLimit has for this
	// session's own model (issue #2410), nil for none. No transcript has them: a
	// sweep puts them here (SessionDetector.SetModelLimits), and a pass keeps them
	// while the model is the same (carryForwardModelLimits).
	ModelLimits []ModelLimit `json:"model_limits,omitempty"`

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
