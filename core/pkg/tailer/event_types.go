package tailer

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

// RateLimitSnapshot mirrors session.RateLimitSnapshot inside the tailer
// package so parsers can emit snapshots without importing the domain. The
// adapter glue (core/adapters/outbound/metrics) converts to the domain type
// at the same boundary it converts Task and SubagentCompletion.
//
// Only the identity-stamp subset of session.RateLimitSnapshot's issue #1994
// additive fields is mirrored here — Provider, ObservationSource,
// AttributionEvidence, AttributionQuality, QuotaScope and QuotaID — because
// those are the only ones a parser in this package stamps today
// (codex/parser_ratelimit.go). The rest (Product, ConfirmedAccountRef,
// LastSuccessAt, LastAttemptAt, RetrievalFailure) have no producer on this side
// of the boundary yet; add them here when one exists rather than mirroring
// unused fields speculatively.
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
	QuotaScope          string
	QuotaID             string
}

// ProviderAnthropic and ProviderOpenAI mirror session.ProviderAnthropic and
// session.ProviderOpenAI (core/domain/session/billing_provider.go) — duplicated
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
	// TextDropped is set in the ledger of a numbers-only session (#2372): a
	// question was asked and still stands, and its text was not kept.
	TextDropped bool `json:",omitempty"`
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
