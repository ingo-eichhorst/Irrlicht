package tailer

import (
	"time"

	"irrlicht/core/domain/access"
	"irrlicht/core/domain/session"
)

// MessageEvent represents a single message event from transcript
type MessageEvent struct {
	Timestamp time.Time `json:"timestamp"`
	EventType string    `json:"event_type"`
	Content   string    `json:"content,omitempty"`
}

// AppliedTaskDelta records a task-list delta the tailer actually folded into
// its task list during a pass (a create or a status update). Surfaced per-pass
// on SessionMetrics so the daemon can record a task_delta lifecycle event;
// never persisted.
type AppliedTaskDelta struct {
	Op      string // create | update
	ID      string // task id (provisional at create, authoritative once assigned)
	Subject string
	Status  string
}

// SessionMetrics holds computed performance metrics
type SessionMetrics struct {
	MessagesPerMinute   float64        `json:"messages_per_minute"`
	ElapsedSeconds      int64          `json:"elapsed_seconds"`
	LastMessageAt       time.Time      `json:"last_message_at"`
	MessageHistory      []MessageEvent `json:"-"` // Sliding window, not serialized
	SessionStartAt      time.Time      `json:"session_start_at"`
	TotalTokens         int64          `json:"total_tokens,omitempty"`
	InputTokens         int64          `json:"input_tokens,omitempty"`
	OutputTokens        int64          `json:"output_tokens,omitempty"`
	CacheReadTokens     int64          `json:"cache_read_tokens,omitempty"`
	CacheCreationTokens int64          `json:"cache_creation_tokens,omitempty"`
	// Cumulative token totals across all API turns (for cost calculation).
	CumInputTokens         int64   `json:"cum_input_tokens,omitempty"`
	CumOutputTokens        int64   `json:"cum_output_tokens,omitempty"`
	CumCacheReadTokens     int64   `json:"cum_cache_read_tokens,omitempty"`
	CumCacheCreationTokens int64   `json:"cum_cache_creation_tokens,omitempty"`
	EstimatedCostUSD       float64 `json:"estimated_cost_usd,omitempty"`
	// EstimatedCO2Grams and CO2Tier mirror EstimatedCostUSD's cumulative-token
	// derivation (issue #829) — see capacity.EstimateCO2Grams. CO2Tier stores
	// capacity.CO2Tier's string value; kept plain so this package doesn't take
	// on more of capacity's API surface than the cost fields already do.
	EstimatedCO2Grams  float64 `json:"estimated_co2_grams,omitempty"`
	CO2Tier            string  `json:"co2_tier,omitempty"`
	ModelName          string  `json:"model_name,omitempty"`
	AgentVersion       string  `json:"agent_version,omitempty"`
	ContextWindow      int64   `json:"context_window,omitempty"`
	ContextUtilization float64 `json:"context_utilization_percentage,omitempty"`
	PressureLevel      string  `json:"pressure_level,omitempty"` // "safe", "caution", "warning", "critical"

	// PricingSource, UnpricedModels and TokensUnobserved say how
	// EstimatedCostUSD and the Cum*Tokens totals were formed (#2061); they
	// mirror the session.SessionMetrics fields of the same names, which
	// document them.
	PricingSource    string   `json:"pricing_source,omitempty"`
	UnpricedModels   []string `json:"unpriced_models,omitempty"`
	TokensUnobserved bool     `json:"tokens_unobserved,omitempty"`

	// ContextWindowUnknown is true when no context window could be resolved
	// for this model (no override, and no capacity entry — e.g. no LiteLLM
	// pricing), leaving ContextWindow at zero rather than a known value.
	// Clients use it to distinguish "unknown" from "not yet computed": the
	// macOS app renders tokens only, with no percentage, and shows "—" in
	// the cost/CO2 slots. See computeContextUtilization in tailer_metrics.go.
	ContextWindowUnknown bool `json:"context_window_unknown,omitempty"`

	// Raw event data for real-time client-side calculations
	TotalEventCount        int64     `json:"total_event_count,omitempty"`
	RecentEventCount       int64     `json:"recent_event_count,omitempty"`
	RecentEventWindowStart time.Time `json:"recent_event_window_start,omitempty"`

	// Tool call tracking — count unmatched tool_use/tool_result pairs
	HasOpenToolCall   bool `json:"has_open_tool_call"`
	OpenToolCallCount int  `json:"open_tool_call_count,omitempty"`

	// TranscriptPermissionPending is true when the transcript itself shows a
	// permission prompt opened and not yet resolved (unmatched
	// PermissionRequestIDs). Distinct from the hook-delivered
	// SessionMetrics.PermissionPending, which no parser can reach; see
	// ParsedEvent.PermissionRequestIDs for why the two stay separate.
	TranscriptPermissionPending bool `json:"transcript_permission_pending,omitempty"`

	// TranscriptPermissionResolvedThisPass is true when this pass read a
	// resolution (PermissionResolvedIDs) naming a prompt that was open when it
	// was read: an answer the agent recorded, or a parser's own drain of its
	// open prompts (junie at a user prompt, task end or cancel; kirov3 at
	// turn_end; vibe 3.x at its idle envelope). A user row that clears the
	// prompts without naming them, a rotation's reset, and a resolution naming
	// no open prompt do not set it; the re-read after a rotation can read an
	// answered pair again and does. Per-pass transient, cleared at the start
	// of every TailAndProcess. The detector reads it to publish the session's
	// exit from waiting without the #1366 dwell (#2205). Every case is pinned
	// by TestTailAndProcess_TranscriptPermissionResolvedThisPass.
	TranscriptPermissionResolvedThisPass bool `json:"-"`

	// PassEventTypes are the EventTypes of the events this pass applied
	// (processParsedEvent), oldest first, keeping only the last
	// session.MaxPassEventTypes once the pass ends; PassEventCount is how many there
	// were in all. Skipped
	// (Skip=true) lines are not events and are not listed. Per-pass transient,
	// cleared at the start of every TailAndProcess. Read only by the --record
	// decision trace (#2222); nothing classifies on it.
	PassEventTypes []string `json:"-"`
	PassEventCount int      `json:"-"`

	// OpenSubagents is the number of in-process child agents currently
	// running. The tailer leaves this at zero; adapters populate it from
	// LastOpenToolNames or whatever adapter-specific signal they use.
	OpenSubagents int `json:"open_subagents,omitempty"`

	// BackgroundProcessCount is the number of agent-spawned background
	// processes the transcript shows as still open: a Bash run_in_background
	// launch not yet observed terminating, or — since #1982 — a Monitor task
	// not yet released by its terminal notification, timeoutMs deadline, or
	// persistent hold ceiling. Derived from the openBackgroundProcs set (with
	// an expired Monitor entry purged first — see purgeExpiredBackgroundDeadlines).
	// See issues #445 and #1982.
	BackgroundProcessCount int `json:"background_process_count,omitempty"`

	// BackgroundProcessOutputs holds the output-file paths of those open
	// background processes, sorted for determinism. The daemon's liveness
	// probe lsof's them. Not serialized — recomputed each pass. See issue #445.
	BackgroundProcessOutputs []string `json:"-"`

	// BackgroundProcessPIDs holds the OS PIDs of those open background
	// processes whose adapter reports a PID rather than an output file (Gemini
	// CLI hides backgrounded output and surfaces only "(PID: N)"). The daemon's
	// liveness probe signals these directly. Sorted for determinism, not
	// serialized — recomputed each pass. See issue #661.
	BackgroundProcessPIDs []string `json:"-"`

	// BackgroundProcessClockBound is true when the open background-process set
	// includes at least one entry with no output file and no PID (Claude
	// Code's Monitor tool) whose recorded deadline has not yet elapsed.
	// Neither BackgroundProcessOutputs nor BackgroundProcessPIDs ever includes
	// such an entry — there is nothing for the daemon's lsof/PID probe to
	// check — so this is the signal that tells applyBackgroundLiveness the
	// entry is alive anyway, bounded by the clock instead of a probe. Not
	// serialized — recomputed from the transcript (plus the ledger-restored
	// deadline) each pass. See issue #1982.
	BackgroundProcessClockBound bool `json:"-"`

	// SubagentCompletions surfaces parent-side "subagent done" signals
	// discovered during the most recent TailAndProcess() pass. Cleared at
	// the start of every pass so the detector drains fresh events only.
	// See issue #134.
	SubagentCompletions []SubagentCompletion `json:"-"`

	// AppliedTaskDeltas surfaces the task-list deltas the tailer folded into the
	// session's task list during the most recent pass — one per applied
	// create/update. Cleared at the start of every pass (same per-pass contract
	// as SubagentCompletions) so the detector records each task_delta lifecycle
	// event exactly once. Not serialized.
	AppliedTaskDeltas []AppliedTaskDelta `json:"-"`

	// LastEventType is the event type of the most recent message event in
	// the transcript (e.g. "assistant", "user", "tool_use", "tool_result").
	// Used for content-based working/waiting detection.
	LastEventType string `json:"last_event_type,omitempty"`

	// LastOpenToolNames holds the tool names from the most recent assistant
	// message that called tools. Cleared when a user message appears.
	// Used to detect user-blocking tools (AskUserQuestion, ExitPlanMode).
	LastOpenToolNames []string `json:"last_open_tool_names,omitempty"`

	// LastWasUserInterrupt is true when the most recent user event was a
	// real ESC cancellation (the exact "[Request interrupted by user]" text
	// marker, without the "for tool use" suffix). Reset when any subsequent
	// non-interrupt user event arrives. The classifier uses this to
	// transition working/waiting → ready on genuine interrupts without
	// being fooled by normal tool failures or tool denials.
	LastWasUserInterrupt bool `json:"last_was_user_interrupt"`

	// LastWasToolDenial is true when the most recent user event was a tool
	// denial — the user clicked "no" on a permission prompt, producing the
	// "[Request interrupted by user for tool use]" text marker. Distinct
	// from LastWasUserInterrupt because a denial does NOT end the agent's
	// turn (the agent typically continues with a different approach), so
	// it must not feed the cancellation rule. Surfaced for observability
	// and replay-harness flicker categorization.
	LastWasToolDenial bool `json:"last_was_tool_denial,omitempty"`

	// LastCWD is the most recent working directory seen in the transcript.
	// Extracted during parsing so callers don't need a separate file read.
	LastCWD string `json:"last_cwd,omitempty"`

	// PassCWDs are the working directories the lines of this pass named, each
	// once. Per-pass transient, cleared at the start of every TailAndProcess.
	// LastCWD alone does not show a directory that was entered and left again
	// between two passes (#2372).
	PassCWDs []string `json:"-"`

	// PassAccess is what the tool calls of this pass touch (#2375), nil when the
	// pass read none and did not begin at the transcript's first line.
	PassAccess *access.Pass `json:"-"`

	// LastAssistantText is the text content of the most recent assistant
	// message, truncated to ~200 characters.
	LastAssistantText string `json:"last_assistant_text,omitempty"`

	// PendingWaitingCue is true when the most recent assistant message's FULL
	// text carried a literal question or imperative waiting cue (issue #1150).
	// Transient like the domain PendingQuestionMarker — recomputed each pass and
	// restored from the ledger on restart, never serialized into session JSON.
	PendingWaitingCue bool `json:"-"`

	// ExecutionConfidence is the decayed hedge accumulator behind the
	// execution-confidence score (issue #737), republished every pass from the
	// tailer's sticky state. The converter turns it into the domain score,
	// low flag and tooltip via session.ApplyExecutionConfidence. A value, not a
	// pointer, so a snapshot handed out here never aliases the live state the
	// next pass mutates.
	ExecutionConfidence session.ExecutionConfidenceAccumulator `json:"-"`

	// PermissionMode is the session's permission mode. Extracted from
	// "permission-mode" events. A census of 320 live Claude Code transcripts
	// found the values actually in use are overwhelmingly "auto" (~5000
	// occurrences) and "plan" (331), with "default" (8) and "acceptEdits" (3)
	// rare and "bypassPermissions" never observed. Claude Code v2.1.200
	// renamed "default" to "manual". Pass-through field only — nothing here
	// branches on its value.
	PermissionMode string `json:"permission_mode,omitempty"`

	// SawUserBlockingToolClosedThisPass is true when an AskUserQuestion or
	// ExitPlanMode tool opened and closed within a single TailAndProcess
	// call — the fswatcher-coalesce case where HasOpenToolCall is already
	// false by the time the classifier runs, collapsing the waiting
	// episode. Per-pass transient; daemon uses it to synthesise the
	// missing working→waiting step (issue #150).
	SawUserBlockingToolClosedThisPass bool `json:"-"`

	// SawMidPassTurnBoundary is true when a "turn_done" event was followed
	// by further substantive transcript activity within the SAME
	// TailAndProcess call — a genuinely distinct subsequent turn began (and
	// possibly also completed) before the classifier ever saw the
	// intervening ready state. This is the batch-scan analog of
	// SawUserBlockingToolClosedThisPass (#150): an agent whose message queue
	// drains a follow-up prompt synchronously, with no observable ready gap
	// between the two turns (e.g. mistral-vibe's in-memory queue, issue
	// #988), would otherwise have both turns collapsed into one
	// working→ready span. Per-pass transient; daemon uses it to synthesise
	// the missing ready→working step.
	SawMidPassTurnBoundary bool `json:"-"`

	// UserTurns is how many events this tailer has read for which
	// ParsedEvent.StartsNewUserTurn is true. Cumulative across passes; a
	// transcript rewrite resets it with the other accumulators
	// (resetAccumulatorsForRotation), and it is not in the ledger, so a daemon
	// restart starts it at zero. See session.SessionMetrics.UserTurns (#2109).
	UserTurns int `json:"-"`

	// NoSubstantiveActivity is true when a TailAndProcess pass consumed new
	// transcript content but every parsed line was Skip=true and produced no
	// state-relevant change (no SubagentCompletions, no TaskSnapshot, no
	// processParsedEvent call). Lets the detector treat post-turn writes
	// like Claude Code's `system/away_summary` recap as activity for
	// timestamp purposes only — the state machine must not be re-run, since
	// LastEventType still carries the prior turn_done and transcript_activity would
	// bounce a ready session back to working. Per-pass transient
	// (issue #329).
	NoSubstantiveActivity bool `json:"-"`

	// SawManualCompactBoundary is true when this pass parsed a manual
	// compact_boundary (user-invoked /compact) — the burst-written marker
	// Claude Code flushes when compaction finishes. Per-pass transient; the
	// detector uses it to clear the PreCompact force-working hold so the
	// session releases working → ready (#657, paired with #656). Auto-compaction
	// never sets it.
	SawManualCompactBoundary bool `json:"-"`

	// Tasks is the current task list for this session, accumulated from
	// TaskCreate / TaskUpdate tool_use events in the Claude Code transcript.
	// Nil for sessions that have not called TaskCreate.
	Tasks []Task `json:"tasks,omitempty"`

	// SessionError is the session's current unrecovered session-level failure
	// (issue #1798), or nil when the session is healthy. Recomputed from the
	// tailer's sticky sessionError on every pass, so it appears and
	// disappears exactly as the clearing rule says (see
	// clearSessionErrorOnRecovery) rather than accumulating.
	SessionError *SessionError `json:"session_error,omitempty"`

	// RateLimit is the most recent rate-limit snapshot observed for this
	// session. Populated by parsers that surface subscription quota (codex
	// from token_count events) and by the Claude Code statusline hook
	// receiver (which calls IngestRateLimit directly). Nil when no
	// snapshot has been seen.
	RateLimit *RateLimitSnapshot `json:"rate_limit,omitempty"`

	// RateLimitHistory is a small rolling buffer of changed snapshots used
	// to compute a burn-rate forecast. Sample-on-change: duplicates of the
	// most recent used_percent values are dropped before append, so the
	// slope calculation isn't diluted by zero-delta statusline ticks
	// (issue #309). Capped at rateLimitHistoryCap entries.
	RateLimitHistory []RateLimitSnapshot `json:"-"`

	// TaskEstimate is the most recent agent-emitted task-progress marker
	// (issue #558). Sporadic like RateLimit — the last one seen persists
	// across passes. Nil when the session never emitted a marker.
	TaskEstimate *TaskEstimate `json:"task_estimate,omitempty"`

	// TaskEstimateBase is the first marker of the current task — the rate
	// baseline for the completion forecast. Computation-only (the API
	// surfaces the derived eta, not the baseline).
	TaskEstimateBase *TaskEstimate `json:"-"`

	// TaskSummary is the most recent agent-emitted task-summary marker
	// (issue #738) — the one-line "what is this session about". Sporadic like
	// TaskEstimate; the last one seen persists across passes. Nil when the
	// session never emitted a summary marker.
	TaskSummary *TaskSummary `json:"task_summary,omitempty"`

	// FirstUserText is the first user message of the session, truncated. Used
	// as a daemon-side heuristic fallback for the surfaced task summary when
	// no marker is present (issue #738) — e.g. agents that don't emit one.
	FirstUserText string `json:"first_user_text,omitempty"`

	// TaskQuestion is the most recent agent-emitted task-question marker
	// (issue #759) — the terse one-line version of the question the agent is
	// blocked on. Sporadic like TaskSummary; the last one seen persists across
	// passes and is cleared on a real user message. Nil when the session never
	// emitted a question marker; the surfaced waiting headline then falls back
	// to compacting the raw last-assistant text.
	TaskQuestion *TaskQuestion `json:"task_question,omitempty"`

	// AwaySummary is Claude Code's own idle recap, once it has arrived (issue
	// #979) — a passive, higher-quality alternative source for the surfaced
	// waiting headline when no agent marker is present. Cleared on a real
	// user message, like TaskQuestion.
	AwaySummary *AwaySummary `json:"away_summary,omitempty"`

	// SessionTitle is the agent's own name for the session (issue #2210),
	// republished every pass from the tailer's sticky title. Empty when the
	// transcript carries no title record; renderers then fall back to the
	// git branch.
	SessionTitle string `json:"session_title,omitempty"`

	// PendingBackgroundAgentCount is Claude Code's own last-reported count
	// of still-running background subagents (issue #1036), read from the
	// turn_duration system event's pendingBackgroundAgentCount field. Zero
	// when never observed — adapters other than claudecode, and older
	// Claude Code versions, never set this — same as zero meaning "Claude
	// Code reports none pending"; nothing downstream needs to tell the two
	// apart (ParsedEvent's own field stays a pointer, since applyMetadata
	// does need to tell "this event carried no field" from "carried zero"
	// to decide whether to touch the sticky value at all).
	PendingBackgroundAgentCount int `json:"pending_background_agent_count,omitempty"`

	// OpenBackgroundAgentIDs lists, sorted, the agent ids of background Agent
	// launches whose task-notification has not arrived yet (issue #2184). The
	// daemon reads it beside PendingBackgroundAgentCount to tell a background
	// agent that is quiet on a long model call from a finished foreground
	// subagent. Nil when none are open; never set by adapters other than
	// claudecode.
	OpenBackgroundAgentIDs []string `json:"open_background_agent_ids,omitempty"`

	// BackgroundAgentLaunchedThisTurn is true when a background Agent launch
	// arrived after the transcript's last turn end that clears it, so
	// PendingBackgroundAgentCount, which Claude Code reports only at turn end,
	// does not count it yet (issue #2184). Once the transcript has shown a
	// count, only a turn end that carries one clears it; before that, any turn
	// end does. agents_killed clears it too. See applyBackgroundAgentDeltas.
	BackgroundAgentLaunchedThisTurn bool `json:"background_agent_launched_this_turn,omitempty"`
}
