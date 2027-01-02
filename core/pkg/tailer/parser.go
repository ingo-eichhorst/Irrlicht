// Package tailer provides transcript tailing and metrics computation.
// Format-specific parsing is delegated to TranscriptParser implementations
// that live in each agent adapter package.
package tailer

import (
	"time"

	"irrlicht/core/domain/access"
	"irrlicht/core/domain/session"
)

// ParsedEvent is the normalized output from a format-specific transcript parser.
// Each parser maps its native event structure into these fields.
type ParsedEvent struct {
	EventType string    // normalized: "assistant_message", "user_message", "turn_done", etc.
	Timestamp time.Time // event timestamp
	Skip      bool      // true → ignore this line entirely

	// Tool tracking — parser reports deltas, tailer accumulates.
	ToolUses      []ToolUse // tool invocations from this event (id + name)
	ToolResultIDs []string  // IDs of completed tool results in this event

	// AccessCalls is what the tool calls in this event touch, and AccessDecisions
	// what became of calls whose results are in it (#2375). Set by the parser of
	// an adapter that declares agent.Agent.ReadsAccess, also on a skipped event.
	AccessCalls     []access.Call
	AccessDecisions []access.Decision

	IsError        bool // true if the tool result had is_error=true
	ClearToolNames bool // true → reset open tool state (on user messages)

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
	// session_metadata/contextUsage {usagePercentage} with no token count
	// (#513). The tailer uses it only while the session has no token
	// snapshot, so an agent that reports tokens is unaffected. Zero means
	// "not reported".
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
	// Contribution and the old 3-way branch in tailer_tokens.go is deleted.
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
// Note tailer_events.go's assistant-text reset deliberately does NOT use this: it
// clears on a bare ClearToolNames, tool results included. That is an exception
// on purpose, and it reads as one now that the shared rule has a name.
func (e *ParsedEvent) StartsNewUserTurn() bool {
	return e.ClearToolNames && len(e.ToolResultIDs) == 0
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
// path-resolution reads a file that the flat scratch dir does not hold under its
// live name: Kiro's session.json, recorded as transcript.json (#2192), or
// Antigravity's conversations/<conv>.db, which the parser finds by climbing the
// brain/<conv>/.system_generated/logs/ tree (issue #766). During replay the
// recorded transcript is materialized in a flat scratch dir, so that climb
// would miss the captured store. The replay engine gives such a parser a chance
// to rebuild its expected directory layout under tmpDir from a store captured
// next to the recorded transcript (recordingDir/store/…), and to return the
// transcript path the tailer should open instead of the flat default.
// Returning "" (or any error) means "no relocation — use the flat path", so a
// recording without a captured store replays exactly as before.
type ReplayStoreStager interface {
	StageReplayStore(tmpDir, recordingDir string) (transcriptPath string, err error)
}
