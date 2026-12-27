// Package tailer provides transcript tailing and metrics computation.
// Format-specific parsing is delegated to TranscriptParser implementations
// that live in each agent adapter package.
package tailer

import (
	"regexp"
	"strings"
	"time"

	"irrlicht/core/domain/session"
)

// ToolUse represents a single tool invocation with its unique ID.
type ToolUse struct {
	ID   string // unique tool call ID (e.g. "toolu_01FUU...", "call_TkY0...", "call_63hf...")
	Name string // tool name (e.g. "Bash", "Read", "shell")
}

// SubagentCompletion is an authoritative "subagent done" signal that lives on
// the parent transcript (Claude Code writes it as a user-origin event with
// origin.kind="task-notification"). The subagent's own JSONL is structurally
// ambiguous when stop_reason is null; this parent-side event resolves it
// without timing-based heuristics. See issue #134.
type SubagentCompletion struct {
	AgentID   string // <task-id> — matches the agent-<id>.jsonl filename
	ToolUseID string // <tool-use-id> — the parent's Agent tool_use call
	Status    string // <status> — "completed", etc.
}

// Task status and operation constants for TaskCreate / TaskUpdate tool_use events.
const (
	TaskStatusPending    = "pending"
	TaskStatusInProgress = "in_progress"
	TaskStatusCompleted  = "completed"

	TaskOpCreate = "create"
	TaskOpUpdate = "update"
	// TaskOpAssignID carries the authoritative task ID from a TaskCreate
	// tool_result back to the provisionally-numbered task created by the
	// matching tool_use (paired via ToolUseID). Claude Code's task IDs are
	// monotonic per session, so a tailer that starts (or restarts) mid-session
	// cannot reconstruct them by counting creates — see issue #615.
	TaskOpAssignID = "assign_id"
)

// Task represents a single item in the session's Claude Code task list,
// accumulated from TaskCreate / TaskUpdate tool_use events in the transcript.
type Task struct {
	ID          string `json:"id"`
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
	ActiveForm  string `json:"active_form,omitempty"`
	Status      string `json:"status"` // TaskStatusPending | TaskStatusInProgress | TaskStatusCompleted
	// CompletedAt is the unix-seconds event time of the observed transition
	// to TaskStatusCompleted (0 = unstamped, e.g. restored from a pre-#604
	// ledger). Stamped on the edge only — re-asserted completions keep the
	// original stamp. Feeds the tasks-derived ETA rate.
	CompletedAt int64 `json:"completed_at,omitempty"`
}

// TaskDelta is emitted by the Claude Code parser for each TaskCreate or
// TaskUpdate tool_use block, and for each TaskCreate tool_result carrying the
// authoritative task ID. The tailer folds deltas into its tasks slice.
type TaskDelta struct {
	Op          string // "create" | "update" | "assign_id"
	ID          string // update: taskId input; assign_id: toolUseResult.task.id; empty on create
	Subject     string // TaskCreate only
	Description string // TaskCreate only
	ActiveForm  string // TaskCreate only
	Status      string // TaskUpdate only; "pending" on create is applied by tailer
	ToolUseID   string // create: the TaskCreate tool_use id; assign_id: the result's tool_use_id
}

// TaskSnapshotEntry is one row in a Claude Code task_reminder attachment, an
// authoritative snapshot of which tasks Claude is still actively tracking and
// their current status. Used by the tailer to reconcile drift after a stale
// or bogus TaskUpdate that never gets a follow-up `completed`. See issue #282.
type TaskSnapshotEntry struct {
	ID         string
	Subject    string
	ActiveForm string
	Status     string // "pending" | "in_progress" | "completed"
}

// BackgroundSpawn signals that a `Bash` tool call with `run_in_background:
// true` reported its background id. Claude Code returns this in the Bash
// tool_result text ("Command running in background with ID: <id>. Output is
// being written to: <path>"), so the parser reads it off the result rather
// than the tool_use input (which carries only the run_in_background flag).
// The tailer folds these into its open-background-process set. See issue #445.
//
// Claude Code's `Monitor` tool is a second launch shape folded into the same
// struct (issue #1982): it also wakes the agent on its own schedule, so it
// belongs in the same open-background-process ledger, but it reports no
// output file and no PID for the daemon's lsof/PID liveness probe to check —
// IsMonitor plus the two Monitor* fields carry what the tailer needs to bound
// it by a deadline instead. OutputPath is always "" for a Monitor entry.
type BackgroundSpawn struct {
	BashID     string // the background shell id, or a Monitor task id (e.g. "bhqmawaqk")
	OutputPath string // tasks/<bash_id>.output — where stdout/stderr is written; "" for a Monitor entry

	// IsMonitor is true when this spawn is a Claude Code `Monitor` task
	// rather than a Bash run_in_background launch. See issue #1982.
	IsMonitor bool
	// MonitorTimeoutMs is the launch's own `toolUseResult.timeoutMs` — the
	// Monitor tool's stated upper bound on how long it runs before ending
	// itself, absent a terminal task-notification first. Meaningless when
	// MonitorPersistent is true (Claude Code reports 0 for those launches).
	MonitorTimeoutMs int64
	// MonitorPersistent is the launch's own `toolUseResult.persistent` — true
	// for a Monitor with no timeout ("runs until TaskStop or session end"),
	// which needs the tailer's own hold ceiling rather than MonitorTimeoutMs.
	MonitorPersistent bool

	// NoProbeHold is true for an adapter-specific background job that reports
	// neither an output path nor a PID, but does persist an explicit terminal
	// notification. The tailer holds it until that notification or its bounded
	// deadline. It is not specific to Claude Code Monitor tasks.
	NoProbeHold          bool
	NoProbeHoldTimeoutMs int64
}

// BashOutputPoll records a `BashOutput` tool_use: the agent polling a
// background process by id. ToolUseID is the poll call's own id; BashID is
// the background process it targets. The tailer remembers the pairing so a
// later tool_result reporting a terminated status (TerminatedBashOutputIDs)
// can be attributed to the right background process. See issue #445.
type BashOutputPoll struct {
	ToolUseID string
	BashID    string
}

// ParsedEvent is the normalized output from a format-specific transcript parser.
// Each parser maps its native event structure into these fields.
type ParsedEvent struct {
	EventType string    // normalized: "assistant_message", "user_message", "turn_done", etc.
	Timestamp time.Time // event timestamp
	Skip      bool      // true → ignore this line entirely

	// Tool tracking — parser reports deltas, tailer accumulates.
	ToolUses       []ToolUse // tool invocations from this event (id + name)
	ToolResultIDs  []string  // IDs of completed tool results in this event
	IsError        bool      // true if the tool result had is_error=true
	ClearToolNames bool      // true → reset open tool state (on user messages)

	// IsUserInterrupt is true only for real user ESC cancellations — the
	// exact "[Request interrupted by user]" text marker on a user event,
	// without the "for tool use" suffix. Kept distinct from IsError so the
	// classifier can tell an ESC apart from a normal tool failure (grep
	// with no matches, a failing build, etc.). See issue #102 Bug B.
	IsUserInterrupt bool

	// IsManualCompactBoundary is true only for a compact_boundary system event
	// whose compactMetadata.trigger == "manual" — a user-invoked /compact. The
	// parser also sets EventType="turn_done" for it (the context was replaced,
	// the prior turn is definitively over). The tailer surfaces it as the
	// per-pass SessionMetrics.SawManualCompactBoundary so the detector can clear
	// the PreCompact force-working hold (#657). Auto-compaction never sets this.
	IsManualCompactBoundary bool

	// IsAgentResume is true for an event the ADAPTER itself identifies as
	// resuming a stalled or failed session, as opposed to the user typing a
	// fresh prompt (#1858). Claude Code's isMeta:true resume prompts —
	// auto-continuation once a usage limit resets, and the "user sent a new
	// message while you were working" wrapper it also uses to resume a
	// subagent — are short-circuited by handleUserEvent before ClearToolNames
	// is ever raised, so StartsNewUserTurn is false for them even though they
	// ARE the next turn starting. Set only by claudecode today; other
	// adapters that never synthesize a resume simply leave it false.
	//
	// Consumed narrowly: clearSessionErrorOnRecovery gates it on
	// SessionError.ClearedByAgentResume (TERMINAL phase only). It is
	// deliberately NOT folded into ClearToolNames/StartsNewUserTurn — the
	// origin.kind:"human" shape is not exclusive to a resume, Claude Code
	// uses the identical wrapper for a genuine mid-turn interjection, and
	// that path also resets the task estimate/summary/question and sweeps
	// open tool calls (#558, #641). Doing that for an ordinary interjection
	// unrelated to any error would be wrong; scoping this field to the one
	// place that only ever matters when a terminal error is already standing
	// keeps it a no-op everywhere else.
	IsAgentResume bool

	// PendingBackgroundAgentCount, when non-nil, is Claude Code's own
	// live count of background subagents (Agent-tool launches) still
	// running as of this turn_duration event. Nil when the transcript's
	// turn_duration event carries no such field (older Claude Code
	// versions) — absence must not be read as zero. See issue #1036.
	PendingBackgroundAgentCount *int

	// IsToolDenial is true when the user denied a permission prompt for a
	// tool call ("[Request interrupted by user for tool use]" text marker).
	// This is a *different* signal from IsUserInterrupt: a tool denial does
	// not end the agent's turn — the agent typically continues with a
	// different approach — so it must NOT feed the cancellation rule.
	// Tracked separately for observability and to suppress the spurious
	// working→ready→working flicker that happened when the parser lumped
	// both markers under IsUserInterrupt.
	IsToolDenial bool

	// PermissionRequestIDs / PermissionResolvedIDs carry a permission prompt
	// that the TRANSCRIPT itself reports, opening and closing it by the
	// agent's own request id. They pair exactly like ToolUses/ToolResultIDs,
	// which is why they are id slices rather than a bare bool: an agent may
	// have more than one prompt outstanding, and a bool would let the first
	// resolution clear all of them.
	//
	// This is the transcript-tier twin of the hook-delivered permission
	// signal. SessionMetrics.PermissionPending is set only through the signal
	// hold a hook drives (session.SignalPermissionPrompt), is json:"-", and is
	// never populated under replay — so an adapter whose agent writes its
	// permission prompts to the transcript had no way to reach `waiting`
	// before this. GitHub Copilot is the first: it emits permission.requested
	// / permission.completed as ordinary events, paired on requestId. Keeping
	// the two paths distinct preserves tier provenance on the lifecycle event
	// (a hook-delivered verdict must stay distinguishable from an inferred
	// one) and lets a recorded session replay to `waiting`, which the
	// hook-only path cannot do.
	PermissionRequestIDs  []string
	PermissionResolvedIDs []string

	// SubagentCompletions are parent-side signals that a child subagent has
	// finished (parsed from origin.kind="task-notification" lines). The
	// detector drains these on the parent path to transition children to
	// ready without depending on the subagent's own ambiguous final line.
	SubagentCompletions []SubagentCompletion

	// TaskDeltas are TaskCreate / TaskUpdate events from the Claude Code
	// transcript. The tailer folds them into a running tasks slice.
	TaskDeltas []TaskDelta

	// BackgroundSpawns are Bash run_in_background launches observed in this
	// event (read from the Bash tool_result text). The tailer adds each to
	// its open-background-process set. See issue #445.
	BackgroundSpawns []BackgroundSpawn

	// BackgroundAgentLaunches are the agent ids of background Agent launches
	// observed in this event (Claude Code's `toolUseResult.status ==
	// "async_launched"` result). The tailer keeps each open until a
	// SubagentCompletion or a TerminatedBackgroundTaskIDs entry names the same
	// id, and publishes the open set as SessionMetrics.OpenBackgroundAgentIDs.
	// See issue #2184.
	BackgroundAgentLaunches []string

	// BackgroundAgentsKilled is true on Claude Code's system/agents_killed
	// line: Claude Code has just stopped every running background agent. The
	// line names no agent, and the stopped agents never get a completion line
	// that names them, so the tailer closes every open launch, clears the
	// launched-this-turn mark and sets the pending count to 0 on it. See
	// applyBackgroundAgentDeltas and issue #2184.
	BackgroundAgentsKilled bool

	// BashOutputPolls are BashOutput tool_use calls in this event, pairing the
	// poll's tool_use id with the background id it targets. See issue #445.
	BashOutputPolls []BashOutputPoll

	// TerminatedBashOutputIDs are tool_result ids whose content reports a
	// terminated background-process status (anything other than "running").
	// The tailer matches each against a remembered BashOutputPoll to drop the
	// corresponding background process from its open set. See issue #445.
	TerminatedBashOutputIDs []string

	// KilledShellIDs are background ids named by a KillShell tool_use in this
	// event — an explicit, single-event termination signal. See issue #445.
	KilledShellIDs []string

	// TerminatedBackgroundTaskIDs are background ids (== backgroundTaskId)
	// reported done by a terminal <task-notification> rather than a BashOutput
	// poll. Orchestrated / SDK-harnessed claude sessions report background
	// completion this way (TaskOutput + task-notification) instead of via
	// BashOutput / KillShell. The tailer drops each from its open set; a
	// non-background id (e.g. a subagent's) is a harmless no-op. See issue #445.
	TerminatedBackgroundTaskIDs []string

	// OriginTaskNotification is true for an agent-origin terminal notification
	// that resumes the owning session. The tailer combines this flag with a
	// matching TerminatedBackgroundTaskID to start the next inference turn.
	// A subagent notification has no matching process entry and stays passive.
	// See issue #1899.
	OriginTaskNotification bool

	// TaskSnapshot, when non-nil, is the authoritative list of tasks Claude
	// Code is currently tracking, parsed from a task_reminder attachment.
	// Pointer-to-slice so an empty list (legitimate "nothing active" signal)
	// is distinguishable from "no snapshot in this event". The tailer applies
	// it after TaskDeltas as a defensive reconciliation pass against drift
	// from stale/bogus TaskUpdate deltas. See issue #282.
	TaskSnapshot *[]TaskSnapshotEntry

	// Metadata extracted by the parser.
	ModelName string
	// AgentVersion is the upstream agent CLI's version, if the transcript
	// exposes it (claudecode header `version`, codex `session_meta.cli_version`,
	// aider `> Aider vX.Y.Z`). Empty otherwise. See issue #374.
	AgentVersion  string
	ContextWindow int64
	// ContextUtilizationPct is the context window's fill as a percentage,
	// for an agent that reports only that: Kiro's V3 session store writes
	// session_metadata/contextUsage {usagePercentage} with no token count and
	// no window (#513). The tailer uses it only while the session has no
	// token snapshot, so an agent that reports tokens is unaffected. Zero
	// means "not reported".
	ContextUtilizationPct float64
	// Tokens is the latest-turn snapshot used for context-utilization display.
	// It is NOT used for cost accumulation — use Contribution for that.
	Tokens *TokenSnapshot
	// Contribution, when non-nil, signals that the adapter has completed a
	// billable turn. The tailer sums these per-model instead of the old
	// scalar cum* accumulators.
	Contribution *PerTurnContribution
	// CumulativeTokens and RequestID are retained for the legacy tailer code
	// path and the testParser. They will be removed once all adapters emit
	// Contribution and the old 3-way branch in tailer.go is deleted.
	CumulativeTokens *TokenSnapshot
	RequestID        string
	AssistantText    string // ≤200 chars, for waiting-state display
	// PendingWaitingCue is true when the FULL (untruncated) assistant text of
	// this event carries a literal question or an imperative waiting cue. The
	// adapter parser computes it from the complete text because AssistantText
	// above is tail-truncated to 200 runes and would hide a cue/question that
	// sits before the trailing text — the prose-heuristic analogue of the
	// TaskQuestion marker path. See issue #1150.
	PendingWaitingCue bool
	// Hedge is this event's execution-confidence sample (issue #737): the
	// weighted hedge-phrase hits and prose word count of the FULL assistant
	// text, measured by session.MeasureHedging at the adapter call site that
	// holds that text. Never derived from AssistantText above — the 200-rune
	// display tail would drop most of the message. nil when the event carries
	// no assistant prose; the tailer then leaves its decayed score untouched.
	Hedge *session.HedgeSample
	// HedgeKey, when set, is the adapter's stable id for the message Hedge
	// was measured from (a message id, a step id). Adapters whose transcript
	// re-emits one message as several lines (gemini-cli rewrites a streaming
	// message in place under one id, junie replays stepId-keyed block
	// updates) set it so the tailer observes a repeat with an identical
	// sample only once. Empty means "every event is a new message".
	HedgeKey       string
	CWD            string // working directory if found
	PermissionMode string // Claude Code only

	// RateLimit, when non-nil, is a subscription-quota snapshot extracted from
	// this event. Codex emits one per token_count event_msg; Claude Code feeds
	// them in via the statusline hook (different path — parser only fills this
	// for in-band transcript signals).
	RateLimit *RateLimitSnapshot

	// TaskEstimate, when non-nil, is the agent's self-reported task progress,
	// parsed from an in-band HTML-comment marker in this event's assistant
	// text (issue #558). Latest valid marker wins; the tailer keeps the most
	// recent one across passes.
	TaskEstimate *TaskEstimate

	// TaskSummary, when non-nil, is the agent's one-line description of what
	// the current task is about, parsed from an in-band HTML-comment marker
	// (issue #738). Latest non-empty marker wins; the tailer keeps the most
	// recent one across passes.
	TaskSummary *TaskSummary

	// TaskQuestion, when non-nil, is the agent's terse one-line version of the
	// question it is currently blocked on, parsed from an in-band HTML-comment
	// marker (issue #759). Latest non-empty marker wins; the tailer keeps the
	// most recent one across passes and clears it on a real user message.
	TaskQuestion *TaskQuestion

	// AwaySummary, when non-nil, is Claude Code's own idle "away_summary"
	// recap read from a system transcript event (issue #979) — a passive,
	// higher-quality upgrade over the deterministic fallback, arriving a few
	// minutes after the turn ends. Adapters without an equivalent recap
	// simply never set this field.
	AwaySummary *AwaySummary

	// SessionTitle, when non-nil, is the agent's own name for the session read
	// off this event (issue #2210). The tailer holds one title across passes;
	// TranscriptTailer.applySessionTitle has the precedence. Adapters without
	// session titles never set it.
	SessionTitle *SessionTitle

	// UserText is the prose of a genuine user prompt on this event (not a
	// tool result). The tailer captures the FIRST non-empty one as the
	// heuristic-fallback task summary (issue #738). Adapters that don't set
	// it simply have no heuristic fallback (the marker still works).
	UserText string

	// SessionError, when non-nil, reports that this event is a SESSION-LEVEL
	// failure: the provider refused or failed the call, credentials were
	// rejected, the turn was aborted (issue #1798). The tailer holds it as
	// the session's current unrecovered error until the next successful turn
	// clears it, and the classifier routes such a session to
	// session.StateError.
	//
	// KEPT STRICTLY DISTINCT FROM IsError above, which is a tool_result
	// failure. A grep that matched nothing, a failing build, a command
	// exiting non-zero — those are the agent working normally and must never
	// turn a session red. The precedent is IsUserInterrupt, which is kept
	// distinct from IsError for exactly the same reason ("so the classifier
	// can tell an ESC apart from a normal tool failure"); this is that
	// argument applied to the other end of the severity scale.
	//
	// The one existing adapter that already conflates the two is geminicli,
	// which sets IsError=true on a top-level type:"error" event and smuggles
	// the reason out through AssistantText because IsError has no readers.
	// #1800 moves it onto this field.
	//
	// Nil for the overwhelming majority of events, so the pointer costs
	// nothing and keeps "no error on this event" distinguishable from a
	// zero-valued error — the same shape as RateLimit, TaskEstimate and
	// AwaySummary above.
	SessionError *SessionError
}

// ErrorPhase mirrors session.ErrorPhase inside the tailer package. See that
// type for why terminal-ness is the adapter's verdict and never derived from
// Attempt == MaxAttempts.
type ErrorPhase string

const (
	ErrorPhaseUnknown  ErrorPhase = ""
	ErrorPhaseRetrying ErrorPhase = "retrying"
	ErrorPhaseTerminal ErrorPhase = "terminal"
)

// SessionError mirrors session.SessionError inside the tailer package so
// parsers can report a session-level failure without importing the domain —
// the same boundary RateLimitSnapshot, TaskEstimate and AwaySummary sit on,
// converted by the adapter glue (core/application/replayengine/metrics.go).
//
// Every numeric field is a pointer because the recorded payloads disagree
// about which numbers exist at all. See session.SessionError for the argument
// and the fixture evidence.
// The struct tags exist for ONE consumer: LedgerState.SessionError, which puts
// this type on disk so an errored session stays red across a daemon restart
// (#1815). Nothing else marshals it — the adapter glue converts field-by-field
// into session.SessionError, which owns the CLIENT-facing wire form and its
// custom retry_in_ms codec. Spelled out here so the two are not mistaken for
// one contract: this one may be renamed with a ledger schema bump, that one may
// not.
//
// RetryIn is tagged with its unit because a bare Duration marshals as unlabelled
// nanoseconds, which is the exact complaint session.SessionError.RetryIn's doc
// makes about its own wire form. Plain int64 nanoseconds round-trip losslessly,
// so the ledger needs no codec of its own — only an honest key.
type SessionError struct {
	Phase       ErrorPhase     `json:"phase,omitempty"`
	Class       string         `json:"class,omitempty"`
	Message     string         `json:"message,omitempty"`
	HTTPStatus  *int           `json:"http_status,omitempty"`
	Attempt     *int           `json:"attempt,omitempty"`
	MaxAttempts *int           `json:"max_attempts,omitempty"`
	RetryIn     *time.Duration `json:"retry_in_ns,omitempty"`
}

// ClearedByTurnBoundary reports whether a completed turn retires this error
// (#1799). It is the single predicate behind BOTH channels that can deliver
// such a boundary — the transcript's own `turn_done` line
// (clearSessionErrorOnRecovery) and the Stop hook (IngestTurnBoundary) — because
// those describe the same event and a rule that differed between them would be
// decided by delivery latency rather than by what happened.
//
// ONLY ErrorPhaseRetrying qualifies, and the two exclusions are the interesting
// half:
//
//   - ErrorPhaseTerminal. The agent gave up, and the boundary that follows a
//     give-up is the failed turn's OWN epilogue, not a later turn that
//     succeeded. claudecode writes `system`/`turn_duration` on the line
//     immediately after its "API Error: …" message, and its Stop hook fires for
//     that same turn — so treating either as a recovery turns the session green
//     a few milliseconds after it failed. session.ErrorPhaseTerminal's doc
//     already stated the intended rule: "Only the next turn the user starts
//     clears it."
//   - ErrorPhaseUnknown. The agent did not say whether another attempt was
//     coming, and an absence of information is not evidence of recovery.
//     Reading it as one is the silent direction — the session goes green while
//     the failure stands. copilot's `session.error` is exactly this case and it
//     lands AFTER copilot's own `assistant.turn_end`, so an optimistic rule
//     would paint every copilot failure green.
//
// A retrying error is the one shape where a turn boundary genuinely means
// recovery: the agent said another attempt was coming, and the turn then
// completed. That is what makes provider-overloaded-retry end green rather than
// staying red forever.
//
// nil-receiver safe so callers can ask without a nil check first.
func (e *SessionError) ClearedByTurnBoundary() bool {
	return e != nil && e.Phase == ErrorPhaseRetrying
}

// ClearedByAgentResume reports whether an agent-initiated resume
// (ParsedEvent.IsAgentResume) retires this error (#1858). The mirror image
// of ClearedByTurnBoundary above, for the phase that predicate deliberately
// excludes:
//
//   - ErrorPhaseTerminal is the ONLY phase that qualifies. A give-up
//     produces no turn boundary of its own to clear it — that is exactly
//     why StartsNewUserTurn's doc says "only the next turn the user starts
//     clears it" — and #1858 found a shape of "the next turn starting"
//     that StartsNewUserTurn cannot see: Claude Code sometimes writes that
//     turn's opening prompt itself (auto-continuation after a usage-limit
//     reset; the "user sent a new message while you were working" wrapper
//     it also uses to resume a stalled subagent), flags it isMeta:true, and
//     handleUserEvent short-circuits it before ClearToolNames is ever
//     raised. IsAgentResume is the adapter's substitute signal for that one
//     case.
//   - ErrorPhaseRetrying is EXCLUDED on purpose, not by omission. It already
//     has a working, well-tested exit — ClearedByTurnBoundary, the turn
//     actually completing — and origin.kind:"human" (one of the two shapes
//     IsAgentResume recognizes) is not exclusive to a resume: Claude Code
//     uses the identical wrapper for a genuine mid-turn interjection, which
//     by definition can only land while a turn is still open, i.e. exactly
//     the window a retrying error occupies. Granting it a second, earlier
//     exit here would mean an ordinary "hang on, also do X" typed while a
//     retry is in flight retires the error before the retry has actually
//     resolved. Giving only the terminal phase this exit avoids that: a
//     terminal error has no live turn left for an interjection to land
//     inside, since the failed turn's own epilogue (turn_duration) already
//     fired before any resume prompt does.
//
// nil-receiver safe, matching ClearedByTurnBoundary.
func (e *SessionError) ClearedByAgentResume() bool {
	return e != nil && e.Phase == ErrorPhaseTerminal
}

// StartsNewUserTurn reports whether this event begins a GENUINE new user turn
// — a fresh prompt, an ESC, an answer to a question — as opposed to a tool
// round-trip.
//
// The distinction exists because several transcript formats deliver tool
// results on USER-ROLE lines. Claude Code is the one that bites: its parser
// raises ClearToolNames for every `user` event, so a bare ClearToolNames check
// reads every tool result as a new turn. #558 is what that costs — the
// task-estimate chip was reset on each tool call and vanished mid-task until
// the agent emitted another marker.
//
// Named once here rather than re-spelled per caller: before this the same
// expression appeared verbatim at three sites in tailer.go plus a fourth in
// tailer_metrics.go, each re-explaining #558 in its own words, and the #1798
// session-error clearing rule was written as the fourth copy. A concept that
// four callers agree on is a method on the event, not a convention.
//
// Note tailer.go's assistant-text reset deliberately does NOT use this: it
// clears on a bare ClearToolNames, tool results included. That is an exception
// on purpose, and it reads as one now that the shared rule has a name.
func (e *ParsedEvent) StartsNewUserTurn() bool {
	return e.ClearToolNames && len(e.ToolResultIDs) == 0
}

// RateLimitSnapshot mirrors session.RateLimitSnapshot inside the tailer
// package so parsers can emit snapshots without importing the domain. The
// adapter glue (core/adapters/outbound/metrics) converts to the domain type
// at the same boundary it converts Task and SubagentCompletion.
//
// Only the identity-stamp subset of session.RateLimitSnapshot's issue #1994
// additive fields is mirrored here — Provider, ObservationSource,
// AttributionEvidence, and AttributionQuality — because those are the only
// ones a parser in this package stamps today (codex/parser.go). The rest
// (Product, ConfirmedAccountRef, QuotaScope, QuotaID, LastSuccessAt,
// LastAttemptAt, RetrievalFailure) have no producer on this side of the
// boundary yet; add them here when one exists rather than mirroring unused
// fields speculatively.
type RateLimitSnapshot struct {
	Windows     []RateLimitWindow
	PlanType    string
	Credits     *CreditsSnapshot
	ReachedType string
	SampledAt   int64

	Provider            string
	ObservationSource   string
	AttributionEvidence string
	AttributionQuality  string
}

// ProviderAnthropic and ProviderOpenAI mirror session.ProviderAnthropic and
// session.ProviderOpenAI (core/domain/session/rate_limit.go) — duplicated
// rather than imported, for the same reason RateLimitSnapshot above mirrors
// the domain type instead of embedding it. Pinned against the domain
// originals by TestRateLimitProviderConstantsAgree
// (rate_limit_provider_contract_test.go), the same pattern
// TestUserBlockingListsAgree uses for this package's other deliberately
// duplicated constant — an unpinned copy is exactly the kind of drift a
// later rename or retype on one side would leave silently unnoticed on the
// other.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
)

// AttributionQualityConfirmed mirrors session.AttributionQualityConfirmed —
// see the pinning note above.
const AttributionQualityConfirmed = "confirmed"

// RateLimitWindow mirrors session.RateLimitWindow.
type RateLimitWindow struct {
	UsedPercent   float64
	WindowMinutes int
	ResetsAt      int64
}

// CreditsSnapshot mirrors session.CreditsSnapshot.
type CreditsSnapshot struct {
	HasCredits bool
	Unlimited  bool
	Balance    float64
}

// TaskEstimate mirrors session.TaskEstimate inside the tailer package so
// parsers can emit estimates without importing the domain (same boundary as
// RateLimitSnapshot above). It carries the agent's self-reported progress
// from an in-band marker like
//
//	<!-- {"marker":"irrlicht-eta","total_rounds":10,"completed_rounds":2} -->
//
// A "round" is the agent's own unit (≈ a task phase) — never counted
// daemon-side. See issue #558.
type TaskEstimate struct {
	TotalRounds     int
	CompletedRounds int
	Risk            string
	Confidence      *float64
	// ObservedAt is the unix-seconds timestamp of the transcript event the
	// marker appeared in (replay-deterministic, unlike daemon wall-clock).
	ObservedAt int64
}

// TaskSummary mirrors the agent's one-line task description parsed from an
// in-band marker like
//
//	<!-- {"marker":"irrlicht-summary","summary":"Add a logout button"} -->
//
// It is the stable companion to TaskEstimate (issue #738): a human-readable
// "what is this session about" that the UI surfaces in both the waiting and
// ready states. Wall-clock independent, so it survives replay.
type TaskSummary struct {
	Text string
	// ObservedAt is the unix-seconds timestamp of the transcript event the
	// marker appeared in (replay-deterministic), used for latest-wins.
	ObservedAt int64
}

// TaskQuestion mirrors the agent's terse one-line question parsed from an
// in-band marker like
//
//	<!-- {"marker":"irrlicht-question","question":"Run the migration now?"} -->
//
// It is the question-state companion to TaskSummary (issue #759): the preferred
// source for the surfaced waiting-state headline when the agent supplies one.
// Wall-clock independent, so it survives replay.
type TaskQuestion struct {
	Text string
	// ObservedAt is the unix-seconds timestamp of the transcript event the
	// marker appeared in (replay-deterministic), used for latest-wins.
	ObservedAt int64
}

// AwaySummary mirrors Claude Code's own idle recap — a system transcript
// event written a few minutes after a turn ends, e.g.
//
//	{"type":"system","subtype":"away_summary","content":"Goal was X. Done: Y. Next: Z."}
//
// It is a passive, lower-priority alternative to TaskQuestion: a real
// self-report always wins when present, but a session that never emits one
// still gets upgraded from the deterministic fallback once the recap lands.
// See issue #979. Wall-clock independent (ObservedAt is the transcript
// event's own timestamp), so it survives replay.
type AwaySummary struct {
	Text string
	// ObservedAt is the unix-seconds timestamp of the transcript event the
	// recap appeared in (replay-deterministic), used for latest-wins.
	ObservedAt int64
}

// SessionTitle is an agent's own name for a session (issue #2210): for Claude
// Code, the title its VS Code tab, desktop app and `claude agents` show.
// Custom marks a title set for the session rather than generated by the agent
// (claudecode's readSessionTitle says where each kind comes from).
//
// The struct tags exist for LedgerState.SessionTitle, which persists it.
type SessionTitle struct {
	Text   string `json:"text"`
	Custom bool   `json:"custom,omitempty"`
}

// TokenSnapshot holds a token breakdown from a single event.
// Used for context-utilization display (latest-turn snapshot).
// For cost accumulation, adapters emit PerTurnContribution instead.
type TokenSnapshot struct {
	Input         int64
	Output        int64
	CacheRead     int64
	CacheCreation int64
	Total         int64
}

// UsageBreakdown is the format-neutral per-turn token count produced by each
// adapter after deduplication and provider-specific field mapping.
// Unused fields stay zero; the tailer sums them across turns per model.
type UsageBreakdown struct {
	Input           int64
	Output          int64
	CacheRead       int64 // Anthropic cache hit OR OpenAI cached_tokens
	CacheCreation5m int64 // Anthropic ephemeral 5-minute write
	CacheCreation1h int64 // Anthropic ephemeral 1-hour write
}

// Add accumulates o into u, bucket by bucket.
func (u *UsageBreakdown) Add(o UsageBreakdown) {
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheCreation5m += o.CacheCreation5m
	u.CacheCreation1h += o.CacheCreation1h
}

// Total is the sum of every bucket.
func (u UsageBreakdown) Total() int64 {
	return u.Input + u.Output + u.CacheRead + u.CacheCreation5m + u.CacheCreation1h
}

// PerTurnContribution is what an adapter emits for one completed billable turn.
// The tailer accumulates these into cumByModel for cost calculation.
type PerTurnContribution struct {
	Model           string
	Usage           UsageBreakdown
	ProviderCostUSD *float64 // set when the provider reports an authoritative cost (Pi)
	// Extra carries same-turn usage billed at a different model — Claude
	// Code's server-side advisor iteration (#2052). Each entry is accumulated
	// under its own Model; it is not part of Usage.
	Extra []PerTurnContribution
}

// TranscriptParser parses a single JSONL line from a specific transcript format
// and returns a normalized ParsedEvent. Implementations live in each agent
// adapter package (claudecode, codex, pi).
type TranscriptParser interface {
	// ParseLine parses a raw JSON map and returns a normalized event.
	// Returns nil for lines that should be silently ignored (no event emitted).
	ParseLine(raw map[string]interface{}) *ParsedEvent
}

// RawLineParser is implemented by parsers whose source format is not JSONL.
// When the tailer detects this capability it skips its JSON pre-parse and
// hands the trimmed line directly to ParseLineRaw. ParseLine is still part
// of the TranscriptParser contract; raw-line parsers should make it a no-op
// returning nil.
//
// The state classifier returns the session to ready only on
// EventType="turn_done"; an assistant_message alone leaves the session
// working. Parsers whose transcript carries an explicit end-of-turn marker
// emit turn_done from ParseLineRaw directly. Parsers whose transcript has
// no such marker (e.g. aider's `.aider.chat.history.md` — aider's idle TUI
// prompt is not written to the file) should additionally implement
// idleFlusher to synthesize turn_done when the file has been quiet long
// enough.
type RawLineParser interface {
	ParseLineRaw(line string) *ParsedEvent
}

// pendingContributor is an optional interface that stateful parsers implement
// (currently Claude Code) to expose the in-progress turn's cost contribution.
// The tailer queries this at metrics-computation time to include the latest
// streaming turn in the live cost display even before the turn is complete.
type pendingContributor interface {
	PendingContribution() *PerTurnContribution
}

// idleFlusher is an optional interface for a parser that needs a say at the
// end of every TailAndProcess pass, new lines or not. The tailer calls
// IdleFlush with the elapsed wall-clock time since the parser last saw a
// transcript line, and processes a returned event like any other; nil means
// nothing to add. Two uses today: aider's raw-line parser, whose format has
// no in-band end-of-turn marker, returns a synthesized turn_done once a turn
// has been idle past its threshold (aider/parser.go); kirov3's parser ignores
// idleFor and returns an event when the session.json status it reads beside
// the transcript changed (kirov3/parser.go).
type idleFlusher interface {
	IdleFlush(idleFor time.Duration) *ParsedEvent
}

// queuedTurnSplitter is an optional interface a parser implements when its
// adapter's queued-follow-up model genuinely starts a NEW, distinct turn
// once drained — not a mid-turn continuation/steering input folded into the
// turn already in progress. Mistral Vibe's in-memory message queue drains a
// follow-up prompt synchronously the instant the prior turn clears, with no
// observable ready gap (issue #988); without this signal the tailer would
// fold both turns into one working→ready span.
//
// Deliberately opt-in and adapter-specific: other adapters queue follow-ups
// differently and must NOT implement this. Pi's steering input, for
// example, is intentionally the SAME turn — its
// 2-10_mid-turn-message-queued fixture asserts a single contiguous working
// span with no intervening ready, and implementing this interface there
// would incorrectly split it.
type queuedTurnSplitter interface {
	SplitsQueuedFollowUpTurns() bool
}

// rotationResetter is an optional interface a parser implements when it
// holds session-scoped accumulated state derived from an upstream MONOTONIC
// counter — one that only ever increases across a session, so the parser
// tracks its own high-water mark to compute per-turn deltas. When the tailer
// detects a legitimate rotation/truncation (the file shrank below lastOffset,
// or the consumed bytes ending at lastOffset changed under it — an in-place
// rewrite, see issue #1104) it already zeroes its OWN cumulative accumulators
// (resetAccumulatorsForRotation) so a replay from byte 0 doesn't
// double-count; without this hook a parser's own
// high-water mark would stay stale, computing deltas against the PREVIOUS
// file's counters instead of the fresh one's — for a monotonic counter that
// resets lower after rotation, the delta clamps negative-to-zero and can
// flatline the parser's contribution forever. See issue #1063 (Mistral Vibe's
// ACP /rewind path overwrites messages.jsonl in place, unlike the TUI path
// which forks a new session directory instead).
//
// Deliberately opt-in and a no-op for every parser that doesn't implement
// it (the common case: claudecode, codex, pi, kirocli, aider, antigravity
// carry no such monotonic-counter state) — the tailer's type-assertion costs
// nothing for them.
type rotationResetter interface {
	ResetForRotation()
}

// ParserLedger holds the durable state a stateful parser checkpoints across
// daemon restarts. Fields are parser-specific; unused ones stay zero.
type ParserLedger struct {
	// LastRequestID is the last requestId seen by the Claude Code parser.
	// Restored so the dedup cursor resumes at the right turn boundary.
	LastRequestID string `json:"last_request_id,omitempty"`
	// CumCursor is the last committed total_token_usage seen by the Codex parser.
	// Restored so per-turn deltas after a restart are computed correctly.
	CumCursor *UsageBreakdown `json:"cum_cursor,omitempty"`
	// UnsupportedFormatVersion keeps a parser's terminal format refusal active
	// when the tailer resumes after the rejected header.
	UnsupportedFormatVersion string `json:"unsupported_format_version,omitempty"`
	// Billing is what the Copilot parser knows about who was charged for the
	// session (issue #2011). A ledger written before this field restores as nil,
	// which reads as "not established" until the transcript shows it again.
	Billing *BillingEvidence `json:"billing,omitempty"`
}

// BillingEvidence is a session-wide charge counter as last read, and what has
// happened since (issue #2011). See copilot's billing.go for the rules.
type BillingEvidence struct {
	// Total is the counter's last reading; Known says that there is one to
	// compare the next reading with.
	Total int64 `json:"total,omitempty"`
	Known bool  `json:"known,omitempty"`
	// Used says that a model call may have been made since that reading.
	Used bool `json:"used,omitempty"`
	// Charged says that the counter rose since the last model change, with no
	// subagent that may have caused it.
	Charged bool `json:"charged,omitempty"`
	// Subagent says that a subagent was at work since that reading, and
	// RunningSubagents how many have started and not reported their end.
	Subagent         bool `json:"subagent,omitempty"`
	RunningSubagents int  `json:"running_subagents,omitempty"`
}

// ParserStateProvider is an optional interface for stateful parsers that can
// checkpoint and restore their per-turn accumulation state across tailer restarts.
type ParserStateProvider interface {
	GetParserLedger() ParserLedger
	SetParserLedger(ParserLedger)
}

// TranscriptPathAware is an optional interface for parsers that need to know
// which transcript file they are parsing — e.g. to read a metadata sidecar
// living next to it (Kiro CLI's <uuid>.json, issue #599). The tailer injects
// the path once at construction; ParseLine itself stays path-free.
//
// Deliberately not renamed for godre:S8196 ("-er" suffix convention): this is
// an optional capability-marker interface (type-asserted with `x, ok :=
// p.(TranscriptPathAware)`), a well-established alternate Go idiom for that
// pattern, and it is implemented across three separate adapter packages
// (kirocli, antigravity) plus pkg/tailer itself — renaming would touch a wide,
// cross-package surface for a naming style that already reads clearly.
type TranscriptPathAware interface {
	SetTranscriptPath(path string)
}

// ReplayStoreStager is an optional interface for parsers whose live
// path-resolution reads a store that is NOT a transcript sibling — e.g.
// Antigravity's conversations/<conv>.db, which the parser finds by climbing the
// brain/<conv>/.system_generated/logs/ tree (issue #766). During replay the
// recorded transcript is materialized in a flat scratch dir, so that climb
// would miss the captured store. The replay engine gives such a parser a chance
// to rebuild its expected directory layout under tmpDir from a store captured
// next to the recorded transcript (recordingDir/store/…), and to return the
// transcript path the tailer should open instead of the flat default.
// Returning "" (or any error) means "no relocation — use the flat path", so a
// recording without a captured store replays exactly as before. Kiro's parser
// uses it for a sibling: a recording holds its session.json under another name
// (#2192).
type ReplayStoreStager interface {
	StageReplayStore(tmpDir, recordingDir string) (transcriptPath string, err error)
}

// LedgerSchemaVersion is the current ledger schema. A persisted ledger with a
// different version is discarded on load, forcing a full transcript re-scan
// under the current parser. Bump it whenever a LedgerState change (or a parser
// fix) makes previously persisted state misleading.
//
// ADDITIVE-FIELD IS NOT THE TEST, and reading it as one is the mistake #1815
// made. Versions 4 and 5 are BOTH plain additive `omitempty` fields
// (last_event_type, last_assistant_text) and both bumped; ResumeFingerprint,
// PendingWaitingCue and PendingBackgroundAgentCount are also additive
// `omitempty` fields and correctly did not. The discriminator is what the
// CURRENT parser would make of the bytes the old ledger already consumed:
//
//   - Same reading, missing shortcut → NO BUMP. The old parser classified the
//     consumed prefix exactly as this one would; the field only spares a
//     re-derivation. A pre-field ledger is degraded, not wrong, and discarding
//     every live session's accumulated cost to reclaim a shortcut is the
//     bigger hammer. (#1104, #1150, #1076.)
//   - Different reading → BUMP. A parser change makes the old summary a
//     verdict reached by a parser that could not see what this one sees. The
//     re-scan is not a cost, it is the point. (#649, #705, #1815.)
//
// TestLedgerState_FieldSetChangeRequiresASchemaDecision pins the field set so
// the next field added has to answer this question rather than inherit an
// answer by silence — which is exactly how #1815 shipped without one.
//
// History: 3 — #615 (authoritative task IDs + TaskSeq);
// 4 — #649 (LastEventType persisted; the bump also heals sessions stranded
// in `working` by pre-#642 parsers, since the re-scan reclassifies them);
// 5 — #705 (LastAssistantText persisted; the bump also heals sessions
// mis-demoted from `waiting` to `ready` on restart, since the re-scan
// recovers the question text IsWaitingForUserInput needs);
// 6 — #1815 (SessionError persisted; the bump also heals sessions that failed
// under a pre-#1796 parser, which had NO session-error concept at all — v0.6.0's
// parser.go contains no SessionError whatsoever — since the re-scan re-derives
// the failure from lines that parser read as ordinary and settles them `error`
// instead of leaving them permanently `ready`);
// 7 — #1982 (BackgroundDeadlines persisted; the bump also heals sessions with a
// Monitor task already in flight at upgrade time, whose launch line a pre-#1982
// parser consumed without registering — without the re-scan that line is never
// re-read, so a `persistent` Monitor, which carries timeoutMs 0 and therefore no
// deadline of its own, would keep flipping the session to `ready` for the whole
// remaining life of the task);
// 8 — #737 (ExecutionConfidence persisted; a pre-#737 parser consumed every
// assistant message without measuring its hedge language, so an old ledger
// resumed at LastOffset would score an in-flight session from its NEXT message
// only — the re-scan derives the score from the whole transcript instead);
// 9 — #2184 (OpenBackgroundAgents, BackgroundAgentLaunchedThisTurn and
// TurnEndCountSeen persisted; a pre-#2184 parser consumed every
// background Agent launch line without registering it, so an old ledger
// resumed at LastOffset would never re-read the launch of an agent already in
// flight at upgrade time, and that agent's child would stay exposed to the
// quiet-window promotion and the stale-transcript reap the open set exempts it
// from — the re-scan registers it).
const LedgerSchemaVersion = 9

// LedgerState is the durable portion of a tailer's accumulation state, written
// to disk after every TailAndProcess pass so that daemon restarts don't reset
// cumulative cost to zero for in-flight sessions.
type LedgerState struct {
	SchemaVersion int   `json:"schema_version"`
	LastOffset    int64 `json:"last_offset"`
	// ResumeFingerprint hashes the consumed bytes ending at LastOffset so an
	// in-place rewrite that lands while the daemon is down is still detected
	// on the next pass — without it, a restart would trust LastOffset blindly
	// and resume inside rewritten content. Deliberately added WITHOUT a schema
	// bump: a pre-#1104 ledger simply lacks the field, and a zero value means
	// "no fingerprint", which the tailer already reads as "can't tell — resume
	// at the offset", exactly the pre-#1104 behavior. Discarding every live
	// session's ledger to force a re-scan would be a far bigger hammer than
	// this latent gap warrants. See issue #1104.
	ResumeFingerprint  uint64                     `json:"resume_fingerprint,omitempty"`
	CumByModel         map[string]*UsageBreakdown `json:"cum_by_model,omitempty"`
	CumProviderCostUSD float64                    `json:"cum_provider_cost_usd,omitempty"`
	ParserState        *ParserLedger              `json:"parser_state,omitempty"`
	Tasks              []Task                     `json:"tasks,omitempty"`
	// TaskSeq persists the provisional-ID counter. Claude Code's task IDs are
	// monotonic per session while completed batches are pruned from Tasks, so
	// len(Tasks) understates the counter after a restart and every subsequent
	// TaskUpdate would miss its target. See issue #615.
	TaskSeq int `json:"task_seq,omitempty"`
	// ProviderCostSeen persists TranscriptTailer.providerCostSeen (#2061).
	// Added WITHOUT a schema bump, the #1104/#1982 trade-off: a bump would
	// discard every live session's ledger and re-scan it. A ledger written
	// before this field lacks it, so SetLedgerState also reads a positive
	// CumProviderCostUSD as "seen". What that leaves uncovered is a session
	// in flight at upgrade time whose provider-cost turns all reported
	// exactly $0, until its next provider-cost turn sets the flag again.
	ProviderCostSeen bool `json:"provider_cost_seen,omitempty"`
	// PendingTaskCreates persists in-flight TaskCreate calls (tool_use id →
	// provisional task ID) so a restart between a create's tool_use and its
	// result can still apply the authoritative ID. See issue #615.
	PendingTaskCreates map[string]string `json:"pending_task_creates,omitempty"`
	// BackgroundProcs persists the open-background-process set (background id
	// → output path) so a daemon restart keeps holding the session `working`
	// for processes still alive. See issue #445.
	BackgroundProcs map[string]string `json:"background_procs,omitempty"`
	// BackgroundDeadlines persists the clock-bound subset of BackgroundProcs —
	// Claude Code Monitor tasks, keyed the same way, valued by the entry's
	// deadline as Unix seconds — so a daemon restart keeps holding the session
	// `working` for a Monitor task whose deadline hasn't passed yet, the same
	// way BackgroundProcs does for a still-alive Bash process.
	//
	// Shipped WITH the bump to 7, in the same commit as this field (bf9c07a50;
	// see LedgerSchemaVersion's history entry 7): an already-consumed Monitor
	// launch line registers differently under the current parser (the #1815
	// case), so the re-scan re-registers a Monitor already in flight at
	// upgrade time.
	//
	// A ledger written before this field existed simply lacks it —
	// SetLedgerState's restoreBackgroundDeadlines seeds a fresh deadline for
	// any clock-bound entry that needs one rather than reading the zero value
	// as "already expired".
	BackgroundDeadlines map[string]int64 `json:"background_deadlines,omitempty"`
	// OpenBackgroundAgents persists the open background-agent launches (agent
	// ids, sorted) so a daemon restart that resumes at LastOffset keeps
	// exempting a still-running background agent's child from the orphan
	// promotion and the stale-transcript reap. Bumped the schema to 9: see
	// LedgerSchemaVersion. See issue #2184.
	OpenBackgroundAgents []string `json:"open_background_agents,omitempty"`
	// BackgroundAgentLaunchedThisTurn persists the tailer's mark that a launch
	// arrived since the last turn end, for the same restart reason. Added in
	// schema 9 with OpenBackgroundAgents. See issue #2184.
	BackgroundAgentLaunchedThisTurn bool `json:"background_agent_launched_this_turn,omitempty"`
	// TurnEndCountSeen persists that this transcript has shown a turn end
	// carrying the pending count, after which only such a turn end clears the
	// mark. A restart resumes at LastOffset and never re-reads that
	// turn_duration, so without it the first stop_hook_summary after a restart
	// would clear the mark again. Added in schema 9 with the two fields above.
	// See issue #2184.
	TurnEndCountSeen bool `json:"turn_end_count_seen,omitempty"`
	// PendingBashPolls persists in-flight BashOutput polls (poll tool_use id →
	// background id) so a restart between a poll's tool_use and its terminated
	// tool_result can still attribute the termination and clear the process.
	// See issue #445.
	PendingBashPolls map[string]string `json:"pending_bash_polls,omitempty"`
	// LastTaskEstimate / FirstTaskEstimate persist the agent's task-progress
	// marker and the current task's rate baseline (issue #558). MergeMetrics
	// no longer carries the estimate across markerless passes (so a
	// user-message reset propagates), which means a daemon restart would
	// otherwise blank the ETA chip and lose the baseline until the next
	// marker — persisting them here keeps both across restarts. A reset
	// stores nil, so the reset survives a restart too.
	LastTaskEstimate  *TaskEstimate `json:"last_task_estimate,omitempty"`
	FirstTaskEstimate *TaskEstimate `json:"first_task_estimate,omitempty"`
	// LastTaskSummary persists the agent's task-summary marker and
	// FirstUserText persists the heuristic-fallback first user message
	// (issue #738), both so a daemon restart keeps surfacing the summary
	// before the next marker/message arrives. A reset stores a nil summary.
	LastTaskSummary *TaskSummary `json:"last_task_summary,omitempty"`
	FirstUserText   string       `json:"first_user_text,omitempty"`
	// LastTaskQuestion persists the agent's task-question marker (issue #759)
	// so a daemon restart keeps surfacing the waiting headline before the next
	// marker/message arrives. A reset stores nil.
	LastTaskQuestion *TaskQuestion `json:"last_task_question,omitempty"`
	// ModelName is the last observed model for the session. Persisted so that
	// applyContribution's fallback (used when a contribution event carries no
	// model — codex token_count) still routes to the right pricing bucket
	// after a daemon restart, before the next model-bearing event arrives.
	ModelName string `json:"model_name,omitempty"`
	// AgentVersion persists the upstream agent CLI version parsed from the
	// transcript header so a daemon restart that resumes at LastOffset (zero
	// new lines, header never re-read) keeps it for the cache-bloat detector's
	// version attribution. See issue #374.
	AgentVersion string `json:"agent_version,omitempty"`
	// LastEventType persists the most recent substantive event type so a
	// daemon restart that resumes at LastOffset (zero new lines) can still
	// answer IsAgentDone. Without it, a session persisted as `working` whose
	// transcript never grows again is stranded: the recomputed metrics carry
	// an empty LastEventType, IsAgentDone can never fire, and no future
	// activity arrives to re-classify. See issue #649.
	LastEventType string `json:"last_event_type,omitempty"`
	// LastAssistantText persists the tail of the most recent assistant message
	// so a daemon restart that resumes at LastOffset (zero new lines) can still
	// answer IsWaitingForUserInput. Without it, a session persisted as `waiting`
	// (turn ended on a question) loses the question text on restart and the seed
	// re-classification demotes it to `ready`. See issue #705.
	LastAssistantText string `json:"last_assistant_text,omitempty"`
	// PendingWaitingCue persists the full-text waiting-cue signal (issue #1150)
	// so a daemon restart that resumes at LastOffset (zero new lines) keeps a
	// session whose turn ended on a cue/question beyond the 200-rune tail in
	// `waiting` instead of demoting it to `ready` — the cue analogue of the
	// LastAssistantText heal above (#705). Deliberately added WITHOUT a schema
	// bump: a ledger written before this field simply lacks it and rehydrates to
	// false, which falls back to the tail-truncated scan (the pre-fix behaviour),
	// so discarding every live session's ledger to force a re-scan would be a
	// bigger hammer than this narrow gap warrants.
	PendingWaitingCue bool `json:"pending_waiting_cue,omitempty"`
	// PendingBackgroundAgentCount persists Claude Code's last-reported
	// background-agent count so a daemon restart that resumes at LastOffset
	// (zero new lines) keeps holding the parent `working` while agents are
	// still running. Without it the #1037 guard goes inert on every restart
	// and the parent is free to flip `ready` mid-run. See issue #1076.
	//
	// omitempty is safe here: the value it drops is 0, which is also the zero
	// value the field rehydrates to — so a ledger written before this field
	// existed restores exactly the (inert-guard) behaviour it had when it was
	// written, and no schema bump is needed to read it.
	PendingBackgroundAgentCount int `json:"pending_background_agent_count,omitempty"`
	// SessionError persists the tailer's sticky session-level failure (#1798)
	// so a DAEMON RESTART keeps an errored session red instead of quietly
	// re-classifying it green (#1815).
	//
	// THIS IS THE FIELD THE RESTART CASE TURNS ON, and its absence was the whole
	// of the first of that issue's two mechanisms. The sticky error lived only in
	// TranscriptTailer.sessionError, so a restart rebuilt the tailer with nil;
	// the post-restart pass resumes at LastOffset and reads ZERO new lines, so
	// nothing re-derived the failure, and the session settled through agent_done
	// to `ready` off a transcript frozen at the moment it failed. Measured
	// against a real restarted daemon before the fix:
	//
	//	go test ./core/cmd/irrlichd/ -run TestErrorStateSurvivesDaemonRestart
	//	  -> reads "ready", want "error"
	//
	// Exactly the LastAssistantText (#705) and PendingBackgroundAgentCount
	// (#1076) heals above, on the same resume-at-EOF pass and for the same
	// reason: a verdict that cannot be re-derived from zero new bytes has to be
	// carried, not recomputed.
	//
	// SCHEMA BUMP TO 6. #1815 originally shipped this field WITHOUT one, reasoning
	// from ResumeFingerprint and PendingWaitingCue that an additive field never
	// needs a bump. That reasoning was wrong twice over, and both corrections are
	// worth keeping because each was load-bearing on its own:
	//
	//   - Additive is not the test. Versions 4 and 5 are additive `omitempty`
	//     fields that bumped. See LedgerSchemaVersion for the actual rule.
	//   - "A re-scan could not recover the verdict anyway, since
	//     clearSessionErrorOnRecovery would replay the same lines to the same
	//     result" — the original text — has the conclusion backwards. Replaying
	//     the same lines to the same result IS recovery: this sticky error has
	//     exactly one non-ledger writer, applySessionError, fed only by
	//     parsed.SessionError off the transcript, so it is a pure function of the
	//     consumed lines and a full re-scan re-derives it exactly.
	//
	// The bump is what makes the re-scan happen at all. Without it a session that
	// failed under a v0.6.0 daemon — whose parser.go has no SessionError anywhere,
	// so the failure was never derived once — keeps its v5 ledger, resumes at
	// LastOffset, reads ZERO new lines, and stays green forever under a daemon
	// that can now see the failure sitting in bytes it will never re-read.
	//
	// A CLEARED ERROR IS PERSISTED AS CLEARED. The field stores nil when the
	// tailer's sticky error is nil, so the clearing rule survives a restart too;
	// this is a snapshot of the verdict, never a carry-forward that could
	// resurrect one (see SessionMetrics.SessionError for why that distinction is
	// load-bearing).
	SessionError *SessionError `json:"session_error,omitempty"`
	// ExecutionConfidence persists the decayed hedge accumulator behind the
	// execution-confidence score (issue #737) so a daemon restart that resumes
	// at LastOffset keeps the score instead of starting it over from the
	// first new message. nil until an assistant message has been scored.
	ExecutionConfidence *session.ExecutionConfidenceAccumulator `json:"execution_confidence,omitempty"`
	// SessionTitle persists the tailer's session title together with its kind
	// (issue #2210). The kind is the part a restart cannot re-derive: a resume
	// at LastOffset reads only the bytes after it, so without the persisted
	// Custom flag the next `ai-title` would replace a custom title the
	// restarted tailer never saw.
	//
	// Added WITHOUT a schema bump although this is a different reading, not a
	// missing shortcut: a pre-field ledger has consumed title records that the
	// old parser skipped and this one reads. Declined because the field is a
	// display label and never a state verdict — a session in flight at upgrade
	// time shows its branch (the renderers' fallback) until its next title
	// record, while a bump would discard and re-scan every live session's
	// ledger. Claude Code 2.1.348 wrote no further `ai-title` in two turns after
	// a /rename (observed for #2210), so for a session renamed before the
	// upgrade that gap can last until its next /rename.
	SessionTitle *SessionTitle `json:"session_title,omitempty"`
}

// --- Shared helpers used by multiple parsers ---

// isUserEventType reports whether a ParsedEvent.EventType represents a user
// turn across any of the supported transcript formats.
func isUserEventType(eventType string) bool {
	switch eventType {
	case "user", "user_message", "user_input":
		return true
	}
	return false
}

// Normalized Claude model names referenced more than once by
// NormalizeModelName below (as both an alias target and a switch case).
const (
	modelClaudeOpus41   = "claude-opus-4-1"
	modelClaudeSonnet46 = "claude-sonnet-4-6"
	modelClaudeHaiku45  = "claude-haiku-4-5"
)

// NormalizeModelName normalizes model names by removing date suffixes, extended
// context markers, and handling aliases. Exported for use by adapter parsers.
func NormalizeModelName(rawModel string) string {
	if rawModel == "" {
		return ""
	}

	// Strip extended context suffix (e.g. "claude-opus-4-6[1m]")
	rawModel = strings.TrimSuffix(rawModel, "[1m]")

	// Handle common aliases first
	aliases := map[string]string{
		"opusplan": modelClaudeOpus41,
		"sonnet":   modelClaudeSonnet46,
		"haiku":    modelClaudeHaiku45,
	}
	if normalized, exists := aliases[rawModel]; exists {
		return normalized
	}

	// Remove date suffixes (e.g., "claude-opus-4-6-20250715" -> "claude-opus-4-6")
	datePattern := regexp.MustCompile(`-\d{8}$`)
	normalized := datePattern.ReplaceAllString(rawModel, "")

	// Match most-specific patterns first (longer model IDs before shorter)
	switch {
	case strings.Contains(normalized, "claude-opus-4-6"):
		return "claude-opus-4-6"
	case strings.Contains(normalized, modelClaudeSonnet46):
		return modelClaudeSonnet46
	case strings.Contains(normalized, "claude-sonnet-4-5"):
		return "claude-sonnet-4-5"
	case strings.Contains(normalized, modelClaudeHaiku45):
		return modelClaudeHaiku45
	case strings.Contains(normalized, modelClaudeOpus41):
		return modelClaudeOpus41
	case strings.Contains(normalized, "claude-sonnet-4"):
		return "claude-4-sonnet"
	case strings.Contains(normalized, "claude-3.5-sonnet"):
		return "claude-3.5-sonnet"
	case strings.Contains(normalized, "claude-3.5-haiku"):
		return "claude-3.5-haiku"
	}
	return normalized
}

// ExtractAssistantText extracts the assistant message's text blocks, truncated
// to ~200 runes for waiting-state display. It is the display form of
// ExtractAssistantFullText.
func ExtractAssistantText(raw map[string]interface{}) string {
	return TruncateAssistantText(ExtractAssistantFullText(raw))
}

// ExtractAssistantFullText concatenates the text blocks of an assistant message
// WITHOUT the ~200-rune display truncation ExtractAssistantText applies. Checks
// both Claude Code (message.content[].text) and Codex (content[].text /
// content[].output_text) formats. The prose waiting-state heuristics need the
// full text so a cue or question sitting before the trailing 200 runes is still
// visible; the truncated form is display-only. See issue #1150.
func ExtractAssistantFullText(raw map[string]interface{}) string {
	var parts []string

	// Claude Code: message.content[]
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if arr, ok := msg["content"].([]interface{}); ok {
			collectAssistantTextBlocks(arr, &parts)
		}
	}
	// Codex: top-level content[]
	if arr, ok := raw["content"].([]interface{}); ok {
		collectAssistantTextBlocks(arr, &parts)
	}

	return strings.Join(parts, " ")
}

// collectAssistantTextBlocks appends the text of each "text"/"output_text"
// content block in arr to *parts, in order. Shared by both content sources
// ExtractAssistantText scans (Claude Code's message.content[] and Codex's
// top-level content[]).
func collectAssistantTextBlocks(arr []interface{}, parts *[]string) {
	for _, item := range arr {
		if block, ok := item.(map[string]interface{}); ok {
			bt := block["type"]
			if bt == "text" || bt == "output_text" {
				if text, ok := block["text"].(string); ok && text != "" {
					*parts = append(*parts, text)
				}
			}
		}
	}
}

// ExtractUserText extracts the prose of a genuine user prompt from a parsed
// line, handling the common transcript shapes: a plain string content
// (message.content or top-level content) or an array of text blocks. It
// deliberately returns "" for a user line that carries only tool_result
// blocks (a tool response, not a prompt) so the heuristic-fallback summary
// (issue #738) is anchored on the real opening prompt, not on tool output.
// Untruncated — the caller (tailer) cleans and caps.
func ExtractUserText(raw map[string]interface{}) string {
	var parts []string
	// Claude Code: message.content (string or []block).
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		appendContentText(msg["content"], &parts)
	}
	// Codex / others: top-level content (string or []block).
	appendContentText(raw["content"], &parts)
	return strings.TrimSpace(strings.Join(parts, " "))
}

// appendContentText appends content's text to *parts: a plain non-empty
// string is appended directly; a []interface{} is scanned block-by-block via
// collectUserTextBlocks. Any other shape (nil, object, number) is ignored.
// Shared by the two content sources ExtractUserText scans.
func appendContentText(content interface{}, parts *[]string) {
	switch c := content.(type) {
	case string:
		if c != "" {
			*parts = append(*parts, c)
		}
	case []interface{}:
		collectUserTextBlocks(c, parts)
	}
}

// collectUserTextBlocks appends the text of each "text"/"input_text" content
// block in arr to *parts, in order.
func collectUserTextBlocks(arr []interface{}, parts *[]string) {
	for _, item := range arr {
		if block, ok := item.(map[string]interface{}); ok {
			switch block["type"] {
			case "text", "input_text":
				if text, ok := block["text"].(string); ok && text != "" {
					*parts = append(*parts, text)
				}
			}
		}
	}
}

// MaxAssistantTextRunes caps the assistant text kept for waiting-state display.
const MaxAssistantTextRunes = 200

// MaxWaitingScanRunes bounds how much of an assistant message's tail the prose
// waiting-state heuristics scan (issue #1150). It is deliberately larger than
// MaxAssistantTextRunes (the display cap) so a cue or question pushed past the
// 200-rune display tail by trailing text is still seen — but still bounded, so a
// long declarative or creative-writing turn can't manufacture a spurious cue
// from mid-message prose. ExtractWaitingCue's false-positive rate grows with
// scan length (see issue #381 and the 2-16 oversized-transcript-line fixture,
// an 18k-rune poem that reads as a cue once the whole message is scanned), so
// the detection window stays coupled to a bound — just a larger one than
// display. Twice the display cap.
const MaxWaitingScanRunes = 2 * MaxAssistantTextRunes

// WaitingScanWindow returns the trailing MaxWaitingScanRunes runes of s — the
// bounded input the prose waiting-state heuristics scan. Unlike
// TruncateAssistantText it adds no ellipsis: the result feeds the detectors, not
// the UI. See issue #1150.
func WaitingScanWindow(s string) string {
	tail, _ := tailRunes(s, MaxWaitingScanRunes)
	return tail
}

// tailRunes trims s and returns its trailing n runes (all of it when shorter),
// plus whether any leading runes were dropped. "Keep the tail, not the head"
// preserves the agent's most recent words — where a waiting question/cue lands.
// Shared by the two tail-keeping helpers: TruncateAssistantText (display) and
// WaitingScanWindow (detection).
func tailRunes(s string, n int) (tail string, truncated bool) {
	text := strings.TrimSpace(s)
	runes := []rune(text)
	if len(runes) > n {
		return string(runes[len(runes)-n:]), true
	}
	return text, false
}

// TruncateAssistantText reduces s to the assistant text kept for waiting-state
// display: trimmed, then at most the trailing MaxAssistantTextRunes runes with a
// leading ellipsis when it drops text. Keeping the tail (not the head) preserves
// the agent's most recent words — the part that signals whether it is waiting on
// the user, and where a trailing question mark lands.
//
// This is the single display-truncation rule shared by every agent adapter.
// Adapters MUST scan the full text for markers (ScanTaskEstimate) BEFORE calling
// this — the dropped head can carry a task-estimate marker.
func TruncateAssistantText(s string) string {
	tail, truncated := tailRunes(s, MaxAssistantTextRunes)
	if truncated {
		return "…" + tail
	}
	return tail
}

// ExtractUsage pulls token breakdown fields from a usage map.
// Handles both standard (Claude/Codex) and Pi field naming conventions.
func ExtractUsage(usage map[string]interface{}) *TokenSnapshot {
	snap := &TokenSnapshot{}
	hasBreakdown := false

	if v, ok := usage["input_tokens"].(float64); ok {
		snap.Input = int64(v)
		hasBreakdown = true
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		snap.Output = int64(v)
		hasBreakdown = true
	}
	// Pi uses shorter field names as fallback.
	if !hasBreakdown {
		if v, ok := usage["input"].(float64); ok {
			snap.Input = int64(v)
			hasBreakdown = true
		}
		if v, ok := usage["output"].(float64); ok {
			snap.Output = int64(v)
			hasBreakdown = true
		}
	}
	// Standard cache field names.
	if v, ok := usage["cache_read_input_tokens"].(float64); ok {
		snap.CacheRead = int64(v)
	}
	if v, ok := usage["cache_creation_input_tokens"].(float64); ok {
		snap.CacheCreation = int64(v)
	}
	// Pi cache field names.
	if v, ok := usage["cacheRead"].(float64); ok {
		snap.CacheRead = int64(v)
	}
	if v, ok := usage["cacheWrite"].(float64); ok {
		snap.CacheCreation = int64(v)
	}
	snap.Total = snap.Input + snap.Output + snap.CacheRead + snap.CacheCreation
	// total_tokens override
	if total, ok := usage["total_tokens"].(float64); ok {
		snap.Total = int64(total)
	}
	// Pi totalTokens field.
	if total, ok := usage["totalTokens"].(float64); ok {
		snap.Total = int64(total)
	}

	if !hasBreakdown && snap.Total == 0 {
		return nil
	}
	return snap
}

// ParseTimestamp extracts a timestamp from a raw JSON map, trying RFC3339
// and millisecond-precision formats, then numeric Unix timestamps.
func ParseTimestamp(raw map[string]interface{}) time.Time {
	if ts, ok := raw["timestamp"]; ok {
		if tsStr, ok := ts.(string); ok {
			if parsed, err := time.Parse(time.RFC3339, tsStr); err == nil {
				return parsed
			}
			if parsed, err := time.Parse("2006-01-02T15:04:05.000Z", tsStr); err == nil {
				return parsed
			}
		} else if tsNum, ok := ts.(float64); ok && tsNum > 0 {
			return time.Unix(int64(tsNum), 0)
		}
	}
	return time.Now()
}
