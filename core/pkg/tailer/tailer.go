package tailer

import (
	"fmt"
	"os"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/capacity"
)

// eventTypeAgentContinuation is the lifecycle anchor written when an adapter
// reports that a machine event started a new inference turn. It is not a user
// event, so it cannot trigger genuine-user-turn cleanup. See issue #1899.
const eventTypeAgentContinuation = "agent_continuation"

// TranscriptTailer monitors transcript files and computes metrics.
// Format-specific parsing is delegated to a TranscriptParser.
type TranscriptTailer struct {
	path        string
	lastOffset  int64
	metrics     *SessionMetrics
	windowSize  time.Duration // Default 60 seconds
	capacityMgr *capacity.CapacityManager

	// parser handles format-specific line parsing (Claude Code, Codex, Pi).
	parser TranscriptParser

	// adapter name for model config fallback.
	adapter string

	// disableModelConfigFallback turns off the getDefaultModelFromConfig
	// lookup. The daemon leaves it false so a live session with no in-band
	// model still surfaces the operator's configured default. The replay
	// path sets it true (DisableModelConfigFallback) so a committed fixture's
	// output reflects only the transcript — never the operator's local
	// ~/.claude/settings.json — keeping byte-identity goldens reproducible
	// across machines and CI (issue #440).
	disableModelConfigFallback bool

	// Context window override from transcript or extended context model suffix.
	contextWindowOverride int64

	// reportedContextPct is the latest ParsedEvent.ContextUtilizationPct, the
	// fill an agent reports as a bare percentage. Used only while
	// metrics.TotalTokens is zero (computeContextUtilization).
	reportedContextPct float64

	// openToolCalls is the single source of truth for currently-open tool
	// calls. Keyed by tool call ID; value is the tool name. Tool uses
	// insert by ID (idempotent — duplicate IDs overwrite), tool results
	// delete by ID (orphan IDs are harmless no-ops). HasOpenToolCall and
	// OpenToolCallCount are derived from len(openToolCalls).
	//
	// Historical note: this was originally paired integer counters
	// (toolUseCount/toolResultCount, see #102), then a []string FIFO
	// (lastOpenToolNames, see #114). Both had the same structural weakness:
	// no correlation between a tool_result and the tool_use it pertains to.
	// The id-keyed map eliminates phantom entries from orphan results,
	// duplicate tool_use events (multi-line splits), and out-of-order
	// parallel tool closures. See issue #117.
	openToolCalls map[string]string

	// openPermissions is the id-keyed set of permission prompts the
	// transcript has opened and not yet resolved, following exactly the
	// openToolCalls pattern for the same reason: a bare counter or bool
	// cannot tell which of several outstanding prompts a resolution closed.
	// TranscriptPermissionPending is derived from len(openPermissions).
	openPermissions map[string]struct{}

	// Token breakdown accumulators (latest snapshot, not cumulative).
	// Used for context utilization — always reflects the most recent API turn.
	inputTokens         int64
	outputTokens        int64
	cacheReadTokens     int64
	cacheCreationTokens int64

	// Cumulative token accumulators for cost calculation.
	// These sum the FINAL usage from each unique API turn (requestId).
	// Preserved for the legacy fallback path (testParser, non-Contribution events).
	cumInputTokens         int64
	cumOutputTokens        int64
	cumCacheReadTokens     int64
	cumCacheCreationTokens int64

	// Deduplication: track requestId to avoid double-counting streaming events
	// within a single API turn. Used by the legacy fallback path.
	lastRequestID   string
	pendingSnapshot *TokenSnapshot // latest snapshot for current requestId; flushed on ID change

	// New accumulation path: per-model usage breakdown from PerTurnContribution.
	// Populated when adapters emit Contribution on ParsedEvent (Phase 2+).
	cumByModel         map[string]*UsageBreakdown
	cumProviderCostUSD float64 // sum of provider-reported per-turn costs (Pi)
	// providerCostSeen is true once any turn carried a provider-reported cost.
	// applyContribution takes that cost INSTEAD of the turn's tokens, so it is
	// also the record that some tokens went uncounted (#2061). Not derivable
	// from cumProviderCostUSD alone: aider reports "$0.00" for a free model.
	providerCostSeen bool

	// userTurns backs SessionMetrics.UserTurns.
	userTurns int

	// lastWasUserInterrupt tracks whether the most recent user event was
	// an ESC cancellation (the exact "[Request interrupted by user]" text
	// marker — NOT the "for tool use" suffix variant).
	lastWasUserInterrupt bool

	// lastWasToolDenial tracks whether the most recent user event was a
	// tool denial ("[Request interrupted by user for tool use]" marker).
	// Kept distinct from lastWasUserInterrupt so the cancellation rule
	// only fires on real ESC, not on denials (which don't end the turn).
	lastWasToolDenial bool

	// sessionError is the session's current UNRECOVERED session-level failure
	// (issue #1798), or nil. Sticky across passes by design: the clearing rule
	// settled in #1796 is "the next successful turn clears the error", so it
	// must survive every intervening poll — unlike the per-pass transients
	// above, and like lastWasUserInterrupt, which it is modelled on.
	//
	// THE TAILER OWNS THE CLEARING RULE because the tailer is the only layer
	// that sees event ORDER. "The next successful turn" means a turn boundary
	// that arrives AFTER the error, and by the time metrics reach the
	// classifier the whole pass has collapsed into a single snapshot in which
	// "turn_done then error" and "error then turn_done" are indistinguishable.
	// Those two orderings mean opposite things — a turn that failed after
	// finishing versus a turn that recovered — so the discrimination has to
	// happen here, while the events are still in sequence.
	//
	// See clearSessionErrorOnRecovery for the two events that clear it.
	sessionError *SessionError

	// lastCWD tracks the most recent working directory seen in transcript lines.
	lastCWD string

	// lastAssistantText holds the text content of the most recent assistant
	// message, truncated to ~200 characters.
	lastAssistantText string

	// lastPendingWaitingCue holds the full-text waiting-cue signal derived from
	// the most recent assistant message (issue #1150), kept in lockstep with
	// lastAssistantText: set from the parsed event's PendingWaitingCue whenever
	// the assistant text updates, cleared when a user message clears the text.
	lastPendingWaitingCue bool

	// executionConfidence folds every assistant message's hedge sample
	// (ParsedEvent.Hedge) into the decayed state behind the
	// execution-confidence score (issue #737). Sticky for the session's life
	// and persisted in the ledger.
	executionConfidence session.ExecutionConfidenceAccumulator

	// hedgeSeen is the last sample observed per ParsedEvent.HedgeKey, so a
	// re-emitted message with an identical sample is not observed twice.
	// Cleared at each new user turn (which bounds it) and on rotation. This
	// assumes re-emissions stay within their user turn — gemini-cli rewrites
	// in place and junie replays its block set when the task finalizes, both
	// before the next prompt (read from the parsers' format docs). Not
	// persisted: only a re-emission straddling a daemon restart counts twice.
	hedgeSeen map[string]session.HedgeSample

	// lastTaskEstimate holds the most recent agent-emitted task-progress
	// marker. Markers are sporadic (model-discretion, every few turns), so
	// the last one seen persists across passes that carry no fresh marker.
	// See issue #558.
	lastTaskEstimate *TaskEstimate

	// firstTaskEstimate is the first marker of the CURRENT task — the rate
	// baseline. Measuring perRound from marker deltas (latest − first)
	// instead of session elapsed keeps multi-task sessions honest: after a
	// reset, session elapsed includes all previous tasks and idle gaps and
	// inflated projections ~2×. Re-anchored when completed_rounds goes
	// backwards (agent started a new count without a user prompt).
	firstTaskEstimate *TaskEstimate

	// lastTaskSummary holds the most recent agent-emitted task-summary marker
	// (issue #738). Sporadic like lastTaskEstimate — the last one seen
	// persists across markerless passes; cleared on a real user message.
	lastTaskSummary *TaskSummary

	// firstUserText holds the first user message of the session, captured
	// once and never overwritten — the heuristic fallback for the surfaced
	// task summary when no marker is present (issue #738).
	firstUserText string

	// lastTaskQuestion holds the most recent agent-emitted task-question marker
	// (issue #759). Sporadic like lastTaskSummary — the last one seen persists
	// across markerless passes; cleared on a real user message.
	lastTaskQuestion *TaskQuestion

	// lastAwaySummary holds Claude Code's own idle recap, once it has arrived
	// (issue #979). Sporadic and lower-priority than lastTaskQuestion — the
	// last one seen persists across passes; cleared on a real user message.
	lastAwaySummary *AwaySummary

	// sessionTitle holds the agent's own name for the session (issue #2210).
	// Sticky across passes and NOT cleared on a user message: it names the
	// session, not the current turn. See applySessionTitle for precedence.
	sessionTitle *SessionTitle

	// lastPendingBackgroundAgentCount holds Claude Code's own last-reported
	// count of still-running background subagents, from the turn_duration
	// system event's pendingBackgroundAgentCount field (issue #1036).
	// Sticky like lastAwaySummary — persists across passes that carry no
	// fresh turn_duration event.
	lastPendingBackgroundAgentCount int

	// tasks accumulates the session's task list from TaskCreate / TaskUpdate
	// tool_use events parsed by the Claude Code adapter.
	tasks []Task
	// taskSeq is the provisional ID counter for TaskCreate. The authoritative
	// ID arrives one line later in the create's tool_result (assign_id delta)
	// and replaces the provisional one; the counter is only the fallback for
	// transcripts that never carry toolUseResult.task.id. NOT len(tasks):
	// completed batches are pruned by reconcileTaskSnapshot while Claude's
	// numbering keeps climbing. See issue #615.
	taskSeq int
	// pendingTaskCreates maps a TaskCreate's tool_use id to the provisional
	// task ID it was assigned, so the tool_result's authoritative ID
	// (assign_id delta) can be applied to the right task. Entries resolve on
	// the result line either way. See issue #615.
	pendingTaskCreates map[string]string

	// openBackgroundProcs is the set of agent-spawned background processes
	// still believed running, keyed by background id with the output-file
	// path as value. A BackgroundSpawn inserts; a matched terminated
	// BashOutput poll or a KillShell removes. BackgroundProcessCount and
	// BackgroundProcessOutputs are derived from it. See issue #445.
	openBackgroundProcs map[string]string
	// openBackgroundDeadlines holds the deadline for the clock-bound subset of
	// openBackgroundProcs — Claude Code Monitor tasks, which report no output
	// file or PID for the daemon's lsof/PID probe to check, so their liveness
	// is bounded by a deadline instead: MonitorTimeoutMs past the launch, or
	// monitorPersistentHoldCeiling for a persistent Monitor. Every key here is
	// also a key in openBackgroundProcs (with an empty OutputPath); not every
	// key in openBackgroundProcs has a deadline — a Bash/PID entry never does.
	// computeBackgroundProcessMetrics purges an elapsed deadline from both maps
	// each pass. See issue #1982.
	openBackgroundDeadlines map[string]time.Time
	// pendingBashPolls maps a BashOutput poll's tool_use id to the background
	// id it targets, so a later tool_result reporting a terminated status can
	// be attributed to the right background process. See issue #445.
	pendingBashPolls map[string]string
	// openBackgroundAgents is the set of background Agent launches (agent id)
	// whose completion has not been seen yet. A BackgroundAgentLaunches entry
	// inserts; a SubagentCompletion or a TerminatedBackgroundTaskIDs entry with
	// the same id removes. Published as OpenBackgroundAgentIDs. See issue #2184.
	openBackgroundAgents map[string]struct{}
	// backgroundAgentLaunchedThisTurn: a launch arrived since the last turn
	// end that clears it (see applyBackgroundAgentDeltas). Published as
	// BackgroundAgentLaunchedThisTurn.
	backgroundAgentLaunchedThisTurn bool
	// turnEndCountSeen: a line of this transcript has carried a
	// PendingBackgroundAgentCount (a Claude Code CLI turn_duration). From then
	// on only such a line clears backgroundAgentLaunchedThisTurn. See issue
	// #2184.
	turnEndCountSeen bool

	// lastLineSeenAt is the wall-clock time at which the parser last consumed
	// a transcript line. Used by idleFlusher-implementing parsers (aider) to
	// synthesize turn_done when the file has been quiet long enough. Zero
	// means no line has been seen yet.
	lastLineSeenAt time.Time

	// rateLimit is the most recent snapshot observed; rateLimitHistory holds
	// the rolling sample-on-change buffer (capped at rateLimitHistoryCap).
	// In-memory only — after a daemon restart, the next few token_count or
	// statusline events repopulate the history before forecasting resumes.
	rateLimit        *RateLimitSnapshot
	rateLimitHistory []RateLimitSnapshot

	// resumeFingerprint hashes the bytes immediately preceding lastOffset —
	// the tail of the content this tailer has already consumed. Re-hashing
	// that window on the next pass is what lets the tailer notice an in-place
	// rewrite whose new size is >= lastOffset, which the size-shrink check
	// alone cannot see. See issue #1104.
	//
	// Zero means "unknown": no pass has anchored it yet, the window was
	// unreadable, or the ledger predates #1104. Every such case resumes at
	// lastOffset exactly as the tailer always has. A window that genuinely
	// hashes to zero (1-in-2^64) reads as unknown too and costs a single pass
	// of that same pre-#1104 behavior — cheaper than a second field to tell
	// the two apart, especially since the ledger would have to collapse them
	// back into one number anyway.
	resumeFingerprint uint64
}

// rateLimitHistoryCap caps the rolling history at a small number of changed
// samples. Larger windows blur the slope across burn-rate regime changes; a
// 5-sample window is responsive to recent activity without being thrown off
// by a single jumpy reading.
const rateLimitHistoryCap = 5

// NewTranscriptTailer creates a new tailer for the given transcript path.
// The parser handles format-specific line parsing; adapter is used for model
// config fallback.
func NewTranscriptTailer(path string, parser TranscriptParser, adapter string) *TranscriptTailer {
	if pa, ok := parser.(TranscriptPathAware); ok {
		pa.SetTranscriptPath(path)
	}
	return &TranscriptTailer{
		path:                    path,
		lastOffset:              0,
		capacityMgr:             capacity.DefaultCapacityManager(),
		parser:                  parser,
		adapter:                 adapter,
		openToolCalls:           make(map[string]string),
		openPermissions:         make(map[string]struct{}),
		openBackgroundProcs:     make(map[string]string),
		openBackgroundDeadlines: make(map[string]time.Time),
		pendingBashPolls:        make(map[string]string),
		openBackgroundAgents:    make(map[string]struct{}),
		pendingTaskCreates:      make(map[string]string),
		cumByModel:              make(map[string]*UsageBreakdown),
		metrics: &SessionMetrics{
			MessageHistory: make([]MessageEvent, 0),
			SessionStartAt: time.Time{},
		},
		windowSize: 60 * time.Second,
	}
}

// DisableModelConfigFallback stops the tailer from reading the operator's
// per-agent config (~/.claude/settings.json and friends) to fill in a missing
// model name. The replay tool calls this so committed fixtures replay
// identically regardless of the machine's local config (issue #440).
func (t *TranscriptTailer) DisableModelConfigFallback() {
	t.disableModelConfigFallback = true
}

// TailAndProcess reads new transcript content from the last offset (or from the
// beginning on first open) and processes each JSONL line via the parser.
func (t *TranscriptTailer) TailAndProcess() (*SessionMetrics, error) {
	file, err := os.Open(t.path)
	if err != nil {
		return nil, fmt.Errorf("failed to open transcript: %w", err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to stat transcript: %w", err)
	}
	fileSize := stat.Size()

	// Per-pass signals must be cleared so the detector only drains events
	// discovered in this scan (see issue #134).
	t.metrics.SubagentCompletions = nil
	t.metrics.AppliedTaskDeltas = nil
	t.metrics.TranscriptPermissionResolvedThisPass = false
	t.metrics.PassEventTypes = nil
	t.metrics.PassEventCount = 0

	// Where to resume, and whether the previous contents' accumulators survive
	// this pass. See rotation_detect.go.
	startPos := t.resolveStartPos(file, fileSize)

	scan, err := t.scanTranscript(file, startPos, fileSize)
	if err != nil {
		return nil, err
	}
	t.lastOffset = scan.endOffset
	// Re-anchor the rewrite detector at the new resume point. Safe to read
	// after the scan even against a live writer: an append only adds bytes at
	// or beyond lastOffset, so the window ending at lastOffset is stable.
	//
	// Skipped when the scan advanced nothing and we already hold an anchor —
	// the window is then the very one resumePrefixChanged just verified, so
	// re-reading it would recompute a value already in hand. That is the
	// common case: the unconditional 5s sweep over an idle session.
	if scan.endOffset != startPos || t.resumeFingerprint == 0 {
		t.captureResumeFingerprint(file)
	}

	// Idle-flush hook: a parser gets the last word on every pass (see
	// idleFlusher). aider synthesizes turn_done when its file has been quiet
	// long enough; kirov3 reports a session.json status change. The parser
	// decides whether to return an event; the tailer just routes it through
	// the normal processing path so tool sweeps and LastEventType update the
	// same way they do for an in-band event.
	if flusher, ok := t.parser.(idleFlusher); ok && !t.lastLineSeenAt.IsZero() {
		if ev := flusher.IdleFlush(time.Since(t.lastLineSeenAt)); ev != nil {
			t.processParsedEvent(ev, &scan.sawUserBlockingClosed)
			scan.substantive = true
		}
	}

	// Compute current metrics.
	t.computeMetrics()
	t.trimPassEventTypes()
	t.metrics.SawUserBlockingToolClosedThisPass = scan.sawUserBlockingClosed
	t.metrics.SawMidPassTurnBoundary = scan.sawMidPassTurnBoundary
	t.metrics.UserTurns = t.userTurns
	// NoSubstantiveActivity is set only when at least one parsed line was seen
	// AND none of them produced substantive output (no processParsedEvent
	// call, no subagent completion, no task snapshot). An empty pass (zero
	// parsed lines, e.g. fswatcher fired on an unchanged file) leaves the flag
	// false so the detector's classifier still runs — needed for hook-driven
	// synthetic activity events that re-classify against stale metrics. See
	// issue #329.
	t.metrics.NoSubstantiveActivity = scan.linesParsed > 0 && !scan.substantive
	t.metrics.SawManualCompactBoundary = scan.sawManualCompact

	// Model config fallback. Skipped on the replay path (see
	// disableModelConfigFallback) so fixture output stays hermetic.
	if t.metrics.ModelName == "" && !t.disableModelConfigFallback {
		if defaultModel := getDefaultModelFromConfig(t.adapter); defaultModel != "" {
			t.metrics.ModelName = defaultModel
		}
	}

	t.computeContextUtilization()

	return t.metrics, scan.err
}
