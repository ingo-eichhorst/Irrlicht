package outbound

import (
	"context"
	"encoding/json"
	"time"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/permission"
	"irrlicht/core/domain/session"
)

// PushMessage is a typed WebSocket envelope for session state fan-out.
// Session-state messages populate Session; history messages use SessionID +
// the History/Granularity/Buckets/Priority fields (see PushTypeHistory*).
type PushMessage struct {
	Type    string                `json:"type"`
	Session *session.SessionState `json:"session,omitempty"`

	// Input carries the payload for a PushTypeInputRequested message — the
	// daemon asking the macOS app to inject text/interrupt into a session
	// hosted by an AppleScript-only backend (iTerm2/Terminal.app), which the
	// daemon cannot script directly (no Automation TCC grant). nil for every
	// other message type.
	Input *InputRequest `json:"input,omitempty"`

	// Seq is a daemon-global monotonic sequence number stamped by
	// pushService.Broadcast before fan-out — every subscriber sees the same
	// Seq for a given message, so a gap in received Seq tells a client it
	// missed a drop (slow-subscriber skip) and should re-hydrate (#593).
	// 0 = unstamped: connect-time hub snapshots, or an older daemon.
	Seq uint64 `json:"seq,omitempty"`

	// History-message fields. SessionID identifies the target row for
	// snapshot/upgrade messages; tick messages use the per-session entries
	// in Buckets instead. History maps granularity ("1"/"10"/"60") → 80-char
	// base64 of 60 buckets, one byte each (#1805).
	SessionID      string            `json:"session_id,omitempty"`
	History        map[string]string `json:"history,omitempty"`
	GranularitySec int               `json:"granularity_sec,omitempty"`
	Buckets        map[string]uint8  `json:"buckets,omitempty"`
	Priority       *uint8            `json:"priority,omitempty"`

	// Tick generations let the client dedupe a tick that's already
	// reflected in its snapshot. Captured under the session lock together
	// with the bucket state, so a snapshot's Generations always match the
	// History it ships, and a tick's BucketGenerations always match the
	// post-roll state. Keys: granularity for snapshots ("1"/"10"/"60"),
	// session_id for ticks (parallel to Buckets).
	Generations       map[string]uint64 `json:"generations,omitempty"`
	BucketGenerations map[string]uint64 `json:"bucket_generations,omitempty"`
}

// MarshalJSON omits task-progress metrics from ready session updates without
// changing the in-memory session used to resume a later working update.
func (m PushMessage) MarshalJSON() ([]byte, error) {
	type wireMessage PushMessage
	wire := wireMessage(m)
	wire.Session = wire.Session.ClientCopy()
	return json.Marshal(wire)
}

// InputRequest is the payload of a PushTypeInputRequested message: the action
// to perform on the session's terminal and (for input) the bytes to inject.
type InputRequest struct {
	Action string `json:"action"`         // "input" | "interrupt"
	Data   string `json:"data,omitempty"` // bytes to inject for the input action
}

// InputAction values for InputRequest.Action.
const (
	InputActionInput     = "input"
	InputActionInterrupt = "interrupt"
)

// Valid PushMessage type constants.
const (
	PushTypeCreated        = "session_created"
	PushTypeUpdated        = "session_updated"
	PushTypeDeleted        = "session_deleted"
	PushTypeFocusRequested = "focus_requested"
	// PushTypeInputRequested asks the macOS app to inject input/interrupt
	// into a session whose terminal backend the daemon can't script directly
	// (iTerm2/Terminal.app via AppleScript). Carries Session + Input.
	PushTypeInputRequested = "input_requested"

	// The three history types carry a "_v2" suffix, and the suffix is the
	// entire compatibility mechanism (#1805). It is not decoration: renaming
	// them is what lets the wire format change at all.
	//
	// #1805 widened a bucket from 2 bits to a byte and gave `error` code 3 —
	// but 3 is what a PRE-#1805 daemon sends for NO-DATA, and it sends it
	// continuously (tick() maps its negative sentinel through wireCode for
	// every unfilled bucket). So a new client reading an old daemon would read
	// "nothing happened" as "the session failed" and paint a red bucket for an
	// error that never occurred. Moving `error` to 4 instead only swaps which
	// side breaks: an old web client masked incoming codes with `& 0x3`, so 4
	// arrived as 0 = ready = GREEN, which is the bug #1807 removed. EVERY code
	// assignment breaks one direction while the names stay put.
	//
	// A rename removes the collision instead of dodging it. Both clients ignore
	// an unknown message type — the web dashboard through its `msg.type ===`
	// chain, the macOS app through `default: break` — so an old client and a
	// new daemon, or a new client and an old daemon, each render a blank strip
	// and neither invents a colour. The blank self-heals within one ring (60 s
	// at 1 s granularity, 1 h at 60 s), or immediately on a browser reload.
	//
	// PushTypeHistorySnapshot delivers the encoded 60-bucket history
	// for one session across all three granularities. Sent on WebSocket
	// connect, on session creation, and after a client reconnects.
	PushTypeHistorySnapshot = "history_snapshot_v2"
	// PushTypeHistoryTick is a bulk per-granularity delta: one entry per
	// session with the wire code of the bucket that just rolled. Emitted
	// once per granularity-second by the daemon.
	PushTypeHistoryTick = "history_tick_v2"
	// PushTypeHistoryUpgrade fires on a state transition mid-bucket. The
	// client merges the code into the current bucket of all three
	// rings using max-priority aggregation.
	PushTypeHistoryUpgrade = "history_upgrade_v2"

	// PushTypePermissionsUpdated signals that consent state changed
	// (agent detected, answer applied, or new permission declared). The
	// envelope carries no payload: clients re-fetch GET /api/v1/permissions
	// and show or dismiss the wizard accordingly — which is also how the
	// surface that answered second dismisses live (issue #570).
	PushTypePermissionsUpdated = "permissions_updated"

	// PushTypeOrchestratorUpdated signals that an orchestrator's state
	// changed in a way the dashboard shows (#2145), such as a worker that
	// turned waiting. Like PushTypePermissionsUpdated it carries no payload:
	// clients re-fetch GET /api/v1/sessions, the only surface orchestrator
	// state rides. Host-local: the relay carries no orchestrator state, so
	// its forwarder drops this type.
	PushTypeOrchestratorUpdated = "orchestrator_updated"
)

// PermissionStore persists the user's per-agent consent answers for the
// permission wizard (issue #570).
type PermissionStore interface {
	// Load returns the persisted set; a missing file yields an empty set
	// (every declared permission pending).
	Load() (permission.Set, error)
	Save(permission.Set) error
}

// SessionRepository loads, saves, and deletes session state files.
type SessionRepository interface {
	Load(sessionID string) (*session.SessionState, error)
	Save(state *session.SessionState) error
	Delete(sessionID string) error
	ListAll() ([]*session.SessionState, error)
}

// Logger provides structured, levelled logging.
type Logger interface {
	LogInfo(eventType, sessionID, message string)
	LogError(eventType, sessionID, errorMsg string)
	LogProcessingTime(eventType, sessionID string, processingTimeMs int64, payloadSize int, result string)
	Close() error
}

// GitResolver resolves git metadata from a working directory.
//
// Four methods here return a second value, answered, which is false when git
// could not be RUN at all — killed by the adapter's ceiling, never started
// (including a dir that no longer exists, which fails at chdir and is therefore
// PERMANENT, not transient), or output past its cap. Three of them shell out
// directly; GetProjectName starts no child of its own and forwards GetGitRoot's
// verdict, which matters because its one caching consumer must not memoise a
// guess.
//
// answered is TRUE for every case where git RAN, whatever it found. For three
// of the four that also means a zero first value when there was nothing to give
// — not a repo, a detached or unborn HEAD. GetProjectName is the exception and
// the sentence has to say so: it answers with a non-empty directory-basename
// fallback for a perfectly ordinary non-repo directory, so "answered" there
// means "this name is a resolution, not a guess", never "the name is empty".
//
// The distinction is the whole of #1543, and it has the polarity of #1492
// rather than #1513: nothing behind this port gates admission, so a non-answer
// degrades an enrichment to "unknown" and must never be written over a value
// the caller already holds. The two transcript readers carry no such value —
// they read files, they start no child process.
//
// The ctx parameter is #1563, and the rule it draws is the one a reviewer can
// check: EVERY method here that starts a child process takes one, and the two
// that only read files do not. It is the caller's AGGREGATE budget over a whole
// operation, not a per-call ceiling — the adapter keeps its own ceilings and
// derives each call under whichever is shorter — and it exists because the
// ceiling bounded one call while callers stacked several with nothing bounding
// the sum. An operation that stacks (services.ComputeDoraMetrics,
// YieldSweeper.Sweep) derives one deadline and checks it at each loop head
// itself, because an aggregate only INHERITED by the children is one no caller
// can observe as a bound and it produces the wrong fact — "everything was
// unreadable" where the truth is "I stopped looking".
//
// A caller that deliberately has no aggregate passes services.noGitBudget()
// (or its filesystem twin) rather than a bare context, so the absence is a name
// a reviewer can see instead of one they have to infer — the shape
// processlifecycle's noAggregateBudget established in #1529.
type GitResolver interface {
	GetBranch(ctx context.Context, dir string) (branch string, answered bool)
	GetProjectName(ctx context.Context, dir string) (name string, answered bool)
	// GetGitRoot returns the absolute path of the git repo root for the given
	// directory, or "" if the directory is not inside a git repository.
	GetGitRoot(ctx context.Context, dir string) (root string, answered bool)
	// GetHeadCommit returns the full SHA of the current HEAD commit for the
	// given directory, or "" if it is not inside a git repository (#373).
	GetHeadCommit(ctx context.Context, dir string) (sha string, answered bool)
	GetBranchFromTranscript(transcriptPath string) string
	// GetCWDFromTranscript extracts the working directory from a transcript
	// file by scanning the first few lines for a "cwd" field.
	GetCWDFromTranscript(transcriptPath string) string
}

// MetricsCollector computes session metrics from a transcript file.
// The adapter parameter identifies the transcript format (e.g. "claude-code",
// "codex", "pi") so the correct parser is used.
type MetricsCollector interface {
	ComputeMetrics(transcriptPath, adapter string) (*session.SessionMetrics, error)
	// ComputeMetricsTimeline returns cumulative metrics snapshots (ascending by
	// VirtualTime), one per transcript turn, so a replay viewer can animate
	// cost/tokens across the playhead. Returns nil for transcripts that can't
	// be accumulated turn-by-turn (absent/empty, or provider-backed adapters);
	// callers fall back to ComputeMetrics.
	ComputeMetricsTimeline(transcriptPath, adapter string) ([]session.MetricsTimelinePoint, error)
	// PruneEntry releases per-session state — both the in-memory tailer
	// cache and the on-disk ledger file — when a session ends. Idempotent
	// on a missing or already-removed entry.
	PruneEntry(transcriptPath string)
	// IngestRateLimit attaches a subscription-quota snapshot to the session
	// associated with transcriptPath, when a tailer already exists for it.
	// Used by the Claude Code statusline hook, which delivers rate-limit
	// data out-of-band from the transcript stream. No-op when the tailer
	// hasn't been created yet — the next ComputeMetrics will create one
	// and the next statusline tick will populate it.
	IngestRateLimit(transcriptPath string, snap *session.RateLimitSnapshot)
	// IngestTaskEstimate attaches an out-of-band task-progress estimate to
	// the session associated with transcriptPath (#604). Used by the Claude
	// Code hook receiver for markers carried in PreToolUse tool inputs —
	// they bypass the transcript writer, which drops mid-task text blocks
	// on claude ≥2.1.162. Same no-op-without-tailer semantics as
	// IngestRateLimit.
	IngestTaskEstimate(transcriptPath string, est *session.TaskEstimate)
	// IngestTaskSummary attaches an out-of-band task-summary marker to the
	// session associated with transcriptPath (#738). Used by the Claude Code
	// hook receiver for the one-line summary carried in a PreToolUse tool
	// input (e.g. a Bash description), which bypasses the dropped-text-block
	// path. observedAt is the marker's unix-seconds timestamp. Same
	// no-op-without-tailer semantics as IngestRateLimit.
	IngestTaskSummary(transcriptPath, text string, observedAt int64)
	// IngestTurnBoundary records that a hook delivered an authoritative turn
	// boundary for the session at transcriptPath (#1799). Called by the
	// detector's Stop-hook path.
	//
	// It retires a standing session error under the SAME rule a transcript
	// `turn_done` line applies — recoverable failures only; see
	// tailer.SessionError.ClearedByTurnBoundary. Both channels describe one
	// event, so a rule that differed between them would be decided by which
	// arrived first. It is needed at all because the classifier's session_error
	// rule only SUPPRESSES itself for the single pass that consumed the hook's
	// consume-once hold, which would otherwise leave a recoverable error
	// reappearing on the next pass.
	//
	// Same no-op-without-tailer semantics as IngestRateLimit.
	IngestTurnBoundary(transcriptPath string)
	// PurgeDeadBackgroundProcs drops the session's tracked background
	// processes whose output path is in outputs, after the detector's
	// liveness probe verdicts them dead — they died without a
	// transcript-observable termination, and the ledger would otherwise
	// resurrect them on every restart (#649). Scoped to the probed outputs
	// so a process spawned after the probe's snapshot survives. Same
	// no-op-without-tailer semantics as IngestRateLimit.
	PurgeDeadBackgroundProcs(transcriptPath string, outputs []string)
	// PurgeDeadBackgroundPIDs is the PID-keyed counterpart for adapters that
	// track a backgrounded command by its PID rather than an output file
	// (Gemini CLI). The detector calls it when the PID-liveness probe verdicts
	// them dead — Gemini writes no transcript termination, so the ledger would
	// otherwise resurrect them as phantom open processes on every restart.
	// Scoped to the probed PIDs; same no-op-without-tailer semantics. See #661.
	PurgeDeadBackgroundPIDs(transcriptPath string, pids []string)
}

// PushBroadcaster fans out session state changes to subscribers (e.g. WebSocket clients).
type PushBroadcaster interface {
	Broadcast(msg PushMessage)
	Subscribe() chan PushMessage
	Unsubscribe(ch chan PushMessage)
}

// GTBinResolver resolves the path to the gt binary.
type GTBinResolver interface {
	// Path returns the resolved absolute path to the gt binary,
	// or "" if the binary could not be found.
	Path() string
}

// EventRecorder captures lifecycle events for offline replay.
// Implementations must be safe for concurrent use.
type EventRecorder interface {
	Record(ev lifecycle.Event)
	Close() error
}

// DecisionTracer receives the per-pass decision trace (issue #2222): one
// lifecycle.PassTrace for every evaluation pass of every session, including the
// passes that publish nothing, plus one for every state transition authored
// outside the classify pass. It is wired only under --record, beside the
// EventRecorder. Without one the detector builds no trace lines, though the
// tailer still keeps each pass's newest event types (see its
// notePassEventType).
// Implementations must be safe for concurrent use.
type DecisionTracer interface {
	// Trace writes one line. Best-effort: it never blocks the pass on a
	// failed write.
	Trace(line lifecycle.PassTrace)
	Close() error
}

// TokenTypeKeys are the four token-kind keys used when grouping the tokens
// metric by token_type (one stacked band each) and as the vocabulary of the
// token_type cross-filter. Order is the natural input→output→cache reading.
var TokenTypeKeys = []string{"input", "output", "cache_read", "cache_creation"}

// SeriesQuery parameterizes CostTracker.CostSeries (issue #750). It carries the
// window + bucket width, which group axis to key the matrix by, which metric to
// measure, and an optional scope filter (only rows whose ScopeField equals
// ScopeValue are counted — the drilldown primitive). Group "project" preserves
// Phase 1 behavior (the filename is the fallback key); the other axes read the
// matching snapshot column, with an empty value bucketed under "" (the unknown
// key, surfaced or dropped by the handler's ≥10% rule). Group "token_type"
// (tokens metric only) keys by token kind, splitting each row's token deltas
// into the four TokenTypeKeys bands.
//
// Projects/Providers/TokenTypes are orthogonal cross-filters (faceted History):
// each is an OR-set within its dimension, AND across dimensions, and an empty
// slice means no constraint. Projects/Providers skip non-matching rows (like
// the scope drilldown); TokenTypes restricts which token counters the tokens
// metric sums (a no-op for cost). The handler clears whichever filter matches
// the active Group — a dimension is never both grouped and filtered.
type SeriesQuery struct {
	Start         int64
	End           int64
	BucketSeconds int64
	Group         string // project|branch|provider|model|session|token_type
	Metric        string // cost|tokens|co2 ("" defaults to cost)
	ScopeField    string // "" = unscoped; else project|branch|provider|model|session
	ScopeValue    string
	Projects      []string // cross-filter: keep only these projects (empty = all)
	Providers     []string // cross-filter: keep only these providers (empty = all)
	TokenTypes    []string // cross-filter: sum only these token kinds (empty = all)
}

// TokenSplit holds the window's aggregate token throughput broken down by kind,
// populated only when SeriesQuery.Metric is "tokens" (nil otherwise). It drives
// the History tab's tokens side panel (in/out/cache).
type TokenSplit struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
	Cache  float64 `json:"cache"` // cache-read + cache-creation tokens
}

// CostSeriesResult is the downsampled incremental time series returned by
// CostTracker.CostSeries. BucketStarts holds each bucket's start timestamp
// (unix seconds); ByKey maps a group key (project/branch/provider/model/session
// per the query) to its per-bucket increment — USD for the cost metric, token
// counts for the tokens metric (each slice has len == len(BucketStarts));
// Totals is each key's sum over [Start, End). TokenSplit is set only for the
// tokens metric.
type CostSeriesResult struct {
	Start         int64                `json:"start"`
	End           int64                `json:"end"`
	BucketSeconds int64                `json:"bucket_seconds"`
	BucketStarts  []int64              `json:"bucket_starts"`
	ByKey         map[string][]float64 `json:"by_key"`
	Totals        map[string]float64   `json:"totals"`
	TokenSplit    *TokenSplit          `json:"token_split,omitempty"`
}

// ConcurrencyResult is the reconstruction of concurrent-agent counts over time
// from lifecycle recordings, returned by ConcurrencyReader.AgentsSeries (issue
// #751, History tab Phase 3). It parallels CostSeriesResult: BucketStarts holds
// each bucket's start (unix seconds) and ByKey maps a project to its per-bucket
// peak concurrency (each slice has len == len(BucketStarts)). PeakByKey is each
// project's peak concurrency over the whole window (drives the top-projects
// list). Peak/Average/Current summarize the exact total concurrency across all
// projects: the window maximum, the time-weighted mean, and the count of
// sessions still active at End ("now").
type ConcurrencyResult struct {
	Start         int64                `json:"start"`
	End           int64                `json:"end"`
	BucketSeconds int64                `json:"bucket_seconds"`
	BucketStarts  []int64              `json:"bucket_starts"`
	ByKey         map[string][]float64 `json:"by_key"`
	PeakByKey     map[string]float64   `json:"peak_by_key"`
	Peak          float64              `json:"peak"`
	Average       float64              `json:"average"`
	Current       float64              `json:"current"`
}

// StateSeriesResult is the reconstruction of per-project, per-state agent
// counts over time, returned by ConcurrencyReader.StateSeries (issue #981,
// the optional "time-in-state" second half of #751). It parallels
// ConcurrencyResult: BucketStarts holds each bucket's start (unix seconds).
// ByState maps each state in session.CanonicalStates() to a project ->
// per-bucket slice (each slice has len == len(BucketStarts)); every canonical
// state is always a key, so a client tells "nothing happened in this window"
// from "this daemon does not know that state" by whether the key exists.
// Working/waiting counts are per-bucket peak concurrency in that specific
// state — the same semantics as ConcurrencyResult.ByKey, just split by state
// instead of merged into one "active" count. Ready and error counts are the
// number of sessions that transitioned into that state within the bucket:
// neither is concurrency-active, so neither has a duration to be concurrent
// in, and a transition histogram is what is left (see stateReconstruction for
// why the split follows concurrencyActive rather than a second list).
// Peak/Average/Current mirror ConcurrencyResult's working+waiting summary (the
// "how busy" headline), computed over the same reconstructed intervals — an
// errored session contributes to none of the three, by the same settled rule.
type StateSeriesResult struct {
	Start         int64                           `json:"start"`
	End           int64                           `json:"end"`
	BucketSeconds int64                           `json:"bucket_seconds"`
	BucketStarts  []int64                         `json:"bucket_starts"`
	ByState       map[string]map[string][]float64 `json:"by_state"`
	Peak          float64                         `json:"peak"`
	Average       float64                         `json:"average"`
	Current       float64                         `json:"current"`
}

// NewStateBuckets returns an empty StateSeriesResult.ByState with one bucket
// per canonical lifecycle state.
//
// Derived from session.CanonicalStates() rather than typed out (#1801). The
// key list existed as a literal in THREE places — StateSeries,
// emptyStateSeriesResult, and handlers.go's nil-reader fallback — and all
// three said working/waiting/ready, so #1798's fourth state was missing from
// the wire in three places at once and no client could have drawn a red
// segment even once a producer existed. It lives here, beside the type whose
// field it builds, because the three callers span the adapter, the daemon
// command, and this package's own tests.
func NewStateBuckets() map[string]map[string][]float64 {
	states := session.CanonicalStates()
	out := make(map[string]map[string][]float64, len(states))
	for _, s := range states {
		out[s] = map[string][]float64{}
	}
	return out
}

// ConcurrencyReader reconstructs a concurrent-agents time series from the
// lifecycle recordings irrlichd writes under <dataDir>/recordings when started
// with --record (issue #751). It is the read-side counterpart to EventRecorder
// and the recordings analog of CostTracker.CostSeries. Implementations must be
// safe for concurrent use. AgentsSeries/StateSeries honor SeriesQuery's window,
// bucket width, and scope filter; the group axis is always project (the only
// axis recordings carry), so Group is ignored.
type ConcurrencyReader interface {
	AgentsSeries(q SeriesQuery) (*ConcurrencyResult, error)
	// StateSeries is AgentsSeries' per-state counterpart (issue #981): where
	// AgentsSeries merges working+waiting into one "active" count, StateSeries
	// keeps one bucket per canonical state — see StateSeriesResult, whose key
	// set NewStateBuckets derives from session.CanonicalStates().
	StateSeries(q SeriesQuery) (*StateSeriesResult, error)
}

// CostTracker persists per-session cost/token snapshots so clients can query
// project-level cost totals over a trailing time window (last day/week/…).
// Implementations must be safe for concurrent use.
type CostTracker interface {
	// RecordSnapshot appends a snapshot row for the session if either
	// estimated cost or any cumulative token count has changed since the
	// last stored row for that session, and at least a minimum debounce
	// interval has elapsed. Implementations may no-op when state lacks
	// metrics or a project name.
	RecordSnapshot(state *session.SessionState) error

	// CostsInWindows returns per-timeframe cost maps in a single pass over
	// each cost file. The returned map keys mirror the caller-supplied
	// windowSeconds keys. byProject keys each inner map by projectName;
	// byProvider keys by billing provider ("anthropic"/"openai"), excluding
	// rows with no known provider. Both axes come from one scan.
	CostsInWindows(windowSeconds map[string]int64) (byProject, byProvider map[string]map[string]float64, err error)

	// CostSeries returns a downsampled incremental time series over the query's
	// [Start, End) window, bucketed into BucketSeconds-wide buckets and keyed by
	// the requested group axis, plus per-key totals. Each interval's increment
	// is attributed to the group value active at the interval's end row, so a
	// session that changes branch/model/provider mid-flight splits cleanly. One
	// pass over every cost file, reusing the same baseline/delta model as
	// CostsInWindows so a cost series' sum matches the corresponding
	// trailing-window total.
	CostSeries(q SeriesQuery) (*CostSeriesResult, error)

	// Prune drops snapshot rows older than the given number of days.
	// Safe to call periodically (e.g. daemon startup).
	Prune(olderThanDays int) error
}

// AutonomySpan is one CLOSED autonomy span (#1905): an unbroken stretch of
// `working` for one session, plus the state it left `working` for.
//
// Start/End are unix seconds. Reason is one of session.AutonomyEndReasons().
type AutonomySpan struct {
	Start   int64
	End     int64
	Project string
	Session string
	Adapter string
	Model   string
	Reason  string

	// Source is empty for a span the daemon MEASURED live, and one of
	// session.AutonomySources() for a span reconstructed after the fact by
	// tools/autonomy-backfill. Absence is the live case, so every row written
	// before the back-fill existed keeps its meaning without being rewritten.
	//
	// A span with Source == session.AutonomySourceCost carries
	// session.AutonomyReasonUnknown, because its source records when a
	// session was working and never why it stopped.
	Source string

	// Kind is one of session.AutonomyKinds(): whether this run belonged to a
	// top-level session or to a subagent, or that its producer could not say.
	//
	// WRITTEN EXPLICITLY, including session.AutonomyKindUnknown — never left
	// blank to be inferred. Blank still RESOLVES to unknown
	// (session.AutonomyKindOrUnknown), because rows written before this field
	// existed have to mean something, and "top-level" is the one thing they
	// must not silently mean.
	Kind string

	// Parent is the parent session's id for a subagent run, and "" otherwise.
	// It is what makes a nested interval attributable rather than merely
	// excludable — a subagent run can be shown against the run that contains
	// it. Empty on a subagent run whose source knew it was a child but never
	// named the parent.
	Parent string

	// Running marks a run that HAS NOT ENDED. End is then the instant the run
	// was last observed still going, so Duration() is how long it has lasted
	// SO FAR — a lower bound on its own length, not a measurement of it.
	//
	// Recording only finished runs is how the feature lost the long ones
	// (#1905 recording): a three-hour run that is still going contributes
	// nothing at all, and it is exactly the run the section exists to report.
	// So it is carried, marked, and kept OUT of every percentile — see
	// buildAutonomyDurationResponse, where that choice is made and stated.
	Running bool

	// StartLowerBound marks a run whose START was not measured: Irrlicht began
	// watching a session that was already working, so the run began at or
	// BEFORE the recorded Start and Duration() is a lower bound.
	//
	// The alternative to carrying such runs is dropping them, and dropping
	// them is what produced the under-count this field exists to end: a
	// restart re-discovers every live session as "already working", so on a
	// day with ten restarts nearly every long run is one of these.
	//
	// Never set on a run whose opening transition the daemon actually saw, and
	// never set on a run recovered from the open-run journal — that start was
	// measured by the daemon that died, which is why the journal exists.
	StartLowerBound bool
}

// Duration is the span's length in seconds, floored at 0 so a clock that
// stepped backwards can never contribute a negative sample to a percentile.
func (s AutonomySpan) Duration() int64 {
	if s.End <= s.Start {
		return 0
	}
	return s.End - s.Start
}

// AutonomySpanQuery is a trailing-window read over the span log.
type AutonomySpanQuery struct {
	// Start/End bound the returned spans (unix seconds). A span is included
	// when it ENDED inside [Start, End) — a span is only recorded once it has
	// ended, so its end is the only timestamp guaranteed to exist.
	Start, End int64

	// Limit caps how many spans are returned (0 = no cap). The result's
	// Truncated flag says whether the cap bit, so a clipped strip can say so
	// instead of quietly drawing a partial window as if it were whole.
	Limit int

	// There is deliberately NO subagent filter here (#1905 recording). Every
	// run is counted, subagent runs included, because they are recorded by
	// Irrlicht itself and are part of what it did. The `Kind` and `Parent`
	// fields stay on every row — a subagent run is still identifiable as one,
	// and can still be shown against the run that contains it — but which runs
	// a window HOLDS is no longer a question the caller gets to answer
	// differently from one request to the next.
}

// AutonomySpanResult carries one window read plus the two facts the "no data"
// states need: how far back the log actually goes, and whether the read was
// clipped.
type AutonomySpanResult struct {
	// Spans are the matching spans, ordered by Start ascending.
	Spans []AutonomySpan

	// EarliestStart is the earliest start over EVERY recorded span, not just
	// the ones in the window — 0 when the log is empty. It answers "this
	// feature started collecting on <date>", which is what keeps an empty
	// 12-month view from reading as "you did nothing" (#1905).
	EarliestStart int64

	// TotalRecorded is how many spans the log holds in total, across every
	// project and every date.
	TotalRecorded int

	// Truncated reports that Limit clipped the result.
	Truncated bool

	// Provenance says how much of THIS window was reconstructed rather than
	// measured — the fact both clients need to mark a back-filled view.
	Provenance AutonomySpanProvenance

	// Kinds counts the window by run kind. Nothing is dropped for its kind any
	// more (#1905 recording), so these three now add up to the returned rows —
	// they say what the window is MADE OF rather than what was left out of it.
	Kinds AutonomySpanKinds

	// Measurement says how much of this window is not a finished, fully
	// measured run — the two facts a percentile cannot carry on its own.
	Measurement AutonomySpanMeasurement
}

// AutonomySpanMeasurement counts the runs in one window whose duration is a
// LOWER BOUND rather than a measurement (#1905 recording).
//
// Both kinds are returned, always: dropping them is what produced the
// under-count. What they must never do is pass as measured, which is why they
// are counted separately and said out loud by both clients.
type AutonomySpanMeasurement struct {
	// Running is how many of the returned runs have not ended yet.
	Running int

	// LowerBoundStart is how many of the returned runs began before Irrlicht
	// was watching, so their recorded start is the moment it started watching
	// and not the moment the run began.
	LowerBoundStart int
}

// Any reports whether the window holds a run whose duration is a lower bound —
// the single condition under which a client has something extra to say.
func (m AutonomySpanMeasurement) Any() bool { return m.Running > 0 || m.LowerBoundStart > 0 }

// AutonomySpanKinds is one window's census by run kind (#1905 subagents).
//
// Counted over every span whose end falls in the window, whatever the query
// asked for — so the same three numbers describe the window under either mode
// and a client can state what the active one leaves out.
type AutonomySpanKinds struct {
	// TopLevel is runs of sessions with no parent.
	TopLevel int

	// Subagent is runs of child sessions. Always counted and always returned
	// (#1905 recording) — they are runs Irrlicht recorded, and which ones a
	// window holds is not a per-request choice.
	Subagent int

	// Unknown is runs whose kind nothing established: rows written before the
	// classification existed, and rows the back-fill rebuilt from a source
	// carrying no parent information. ALWAYS included in Spans, and always
	// worth saying out loud, because a view that quietly folded them into
	// either of the other two would report a number nobody could check.
	Unknown int
}

// Total is every run the window holds, of any kind.
func (k AutonomySpanKinds) Total() int { return k.TopLevel + k.Subagent + k.Unknown }

// AutonomySpanProvenance summarizes how much of one window read came from
// tools/autonomy-backfill rather than from live measurement (#1905).
//
// It is computed on the same pass that reads the window, because the
// alternative — a client counting sources itself — cannot work for the
// duration chart, whose payload deliberately carries no individual spans.
type AutonomySpanProvenance struct {
	// Reconstructed is how many of the window's spans carry any source at
	// all (session.IsAutonomyReconstructed).
	Reconstructed int

	// CostDerived is the subset of Reconstructed whose source is
	// session.AutonomySourceCost — the spans whose end reason is unknown and
	// can never become known.
	CostDerived int

	// EraStarts is the earliest start on record for each PROVENANCE, keyed by
	// the row's own `source` value — so "" is the measured era, and
	// session.AutonomySources() name the reconstructed ones. Computed over the
	// WHOLE log, not the window: "everything before this date came from a
	// different source" is a claim about the log.
	//
	// Keyed by the raw field rather than by a translated label so a source
	// this build has never heard of still gets an era, and so nothing has to
	// be special-cased per source (#1905 back-fill). A source with no span on
	// record simply has no key; the map is never nil.
	EraStarts map[string]int64
}

// LiveSince is the earliest start of a MEASURED span across the whole log: the
// date before which everything on record is reconstructed.
//
// 0 when the log holds no measured span at all — a different claim from "the
// beginning of time", which is why every reader tests it for zero before
// formatting a date.
func (p AutonomySpanProvenance) LiveSince() int64 { return p.EraStarts[""] }

// FinishedSubagentStore keeps the final usage of child sessions the daemon
// has removed (#2061), so a usage answer can still list a subagent after its
// session is gone. The store, not the parent's session state, owns these
// records: nothing else writes them, so they cannot race the detector's own
// saves of the parent.
type FinishedSubagentStore interface {
	// Retain records one removed child, replacing any earlier record for the
	// same SessionID.
	Retain(rec session.FinishedSubagent) error
	// PruneOrphans drops the records of every root session that has been
	// absent for the store's retention window. rootExists answers whether a
	// root is still in the session list. A root that is present keeps its
	// records however long it runs.
	PruneOrphans(rootExists func(rootSessionID string) bool) error
	// List returns a copy of every record held.
	List() []session.FinishedSubagent
}

// AutonomySpanStore persists closed autonomy spans and reads them back over a
// trailing window. Implementations must be safe for concurrent use.
//
// Deliberately NOT served by the lifecycle recordings that back
// ConcurrencyReader: those are opt-in (--record / IRRLICHT_RECORD=1) and the
// packaged app runs without them, so a recordings-derived autonomy chart shows
// a normal user nothing while looking exactly like a chart of "you did
// nothing". This store follows the cost log instead — written unconditionally,
// pruned on the same schedule (#1905).
// It also keeps the OPEN-RUN JOURNAL — the runs that have started and not
// finished. That journal is not a convenience: it is the only thing that
// survives the daemon process, and a run's whole life is inside one daemon's
// process lifetime only for the short runs. A restart used to end every open
// run silently, so the longer a run was, the likelier it was never recorded at
// all (#1905 recording).
type AutonomySpanStore interface {
	// RecordSpan appends one closed span, and clears whatever open-run entry
	// that session had. Implementations may no-op on a span with no project or
	// a non-positive duration — but the open-run entry is cleared either way,
	// because the run is over whether or not it was worth filing.
	RecordSpan(span AutonomySpan) error

	// RecordOpenSpan records (or refreshes) ONE run that is currently under
	// way, keyed by its session. Called the instant a run opens, so a daemon
	// that dies seconds later still leaves the run recoverable.
	//
	// span.End is the instant the run was last observed alive; it moves
	// forward on every refresh and is where an unrecovered run is finally
	// closed.
	RecordOpenSpan(span AutonomySpan) error

	// SyncOpenSpans replaces the whole journal with exactly these runs.
	//
	// The authoritative reconciliation, run on the detector's refresh ticker:
	// it refreshes every live run's last-seen instant AND drops entries for
	// sessions that no longer exist, in one write, so the journal cannot
	// accumulate runs nothing will ever close.
	SyncOpenSpans(spans []AutonomySpan) error

	// OpenSpans returns every run in the journal, each with Running set and
	// End at the instant it was last observed alive.
	OpenSpans() ([]AutonomySpan, error)

	// SpansInWindow returns the spans that ended inside the query window —
	// plus the runs still in progress that overlap it — with the log-wide
	// earliest start and total count.
	SpansInWindow(q AutonomySpanQuery) (*AutonomySpanResult, error)

	// Prune drops span rows older than the given number of days.
	// Safe to call periodically (e.g. daemon startup).
	Prune(olderThanDays int) error
}

// HistoryTracker maintains per-session rolling state buffers for three
// granularities (1s, 10s, 60s), using priority aggregation waiting>working>ready.
// Implementations must be safe for concurrent use.
type HistoryTracker interface {
	// OnTransition records a state transition for a session, upgrading the
	// current bucket's priority if the new state outranks the stored one.
	OnTransition(sessionID, newState string, ts time.Time)
	// Remove drops all buffers for a session.
	Remove(sessionID string)
	// EmitSnapshot ships the current encoded history for one session
	// through the configured emit callback. Used to hydrate newly-created
	// sessions on the WebSocket without waiting for the next tick.
	EmitSnapshot(sessionID string)
}

// ProcessWatcher monitors process PIDs via kqueue EVFILT_PROC NOTE_EXIT and
// invokes a callback when a watched process exits.
type ProcessWatcher interface {
	// Watch registers a PID for exit monitoring associated with a sessionID.
	// If the process is already dead, the exit handler fires immediately.
	Watch(pid int, sessionID string) error
	// Unwatch stops monitoring the given PID.
	Unwatch(pid int)
	// Run starts the kqueue event loop. Blocks until ctx is cancelled.
	Run(ctx context.Context) error
	// Close releases kqueue resources.
	Close() error
}

// ProcessObserver concentrates the OS coupling of process observation behind
// one seam. Agent adapters declare *what* to observe (a process name, a
// command-line pattern, a transcript path); the observer fulfils *how* per
// platform — pgrep/lsof/sysctl on darwin, /proc on linux. A new OS is "add
// one file that implements this interface," with no change to adapters or to
// the discovery/scanner orchestration that routes every OS primitive through
// it. The concrete implementation is selected at compile time by build tag.
type ProcessObserver interface {
	// ParentPIDOf reads one parent link. A failed or incomplete read returns
	// an error, so callers cannot treat unknown ancestry as a match.
	ParentPIDOf(ctx context.Context, pid int) (int, error)
	// FindByName returns the PIDs of processes whose executable base name
	// exactly matches name. Returns nil, nil when none match.
	FindByName(name string) ([]int, error)
	// FindByCmdline returns the PIDs whose full command line matches the
	// given pattern. Returns nil, nil when none match.
	FindByCmdline(pattern string) ([]int, error)
	// ArgvOf returns the argument vector of pid (argv[0] is the executable
	// as invoked). Returns nil, nil when the argv is unreadable (e.g. a
	// hardened-runtime process that strips it) — an empty argv is not an
	// error. WriterOf draws the same can't-look-vs-found-nothing line
	// (#1537); EnvOf below draws it too, but as an actual error rather than
	// a nil/empty collapse, because a caller filtering on a small key set
	// needs to tell "unreadable" from "readable, key absent" apart (#2002).
	ArgvOf(pid int) ([]string, error)
	// CWDOf returns the working directory of pid.
	CWDOf(pid int) (string, error)
	// WriterOf returns the PID that currently has path open for writing, or
	// 0 when no process is writing it. A missing/unopened file is not an
	// error — it returns 0, nil. A probe that could not RUN is: 0, nil means
	// the implementation looked and found nobody, never that it could not
	// look (#1537).
	WriterOf(path string) (int, error)
	// HoldsForWriting is WriterOf asked of ONE named pid: does pid hold path
	// open with write access (write-only or read/write)? It exists because
	// that per-pid question answered through WriterOf costs a scan of every
	// process's descriptor table (#2079). Three answers, kept apart on the
	// line WriterOf draws (#1537):
	//
	//   - (true, nil): pid holds path open for writing;
	//   - (false, nil): the probe ran and pid does not — including when path
	//     or pid does not exist, and for a non-positive pid or an empty path,
	//     which name nothing that could hold a file;
	//   - non-nil error: the probe could not run, so nothing is known.
	//
	// Unlike WriterOf, the calling process is not excluded: the caller names
	// the pid, so there is no candidate set to filter it out of.
	HoldsForWriting(pid int, path string) (bool, error)
	// EnvOf returns pid's environment values for keys, and only for keys —
	// there is no unscoped read. keys is a permission's own extraction set
	// (e.g. processlifecycle's launcherEnvKeys or endpointEnvKeys); every
	// caller passes the set its own consent covers, so a caller holding one
	// permission cannot receive another permission's values (#2002 — before
	// this, the single package-level launcherEnvKeys whitelist filtered
	// every caller alike, with no way for a second permission to declare a
	// narrower or different set). A nil or empty keys returns an empty map.
	//
	// Returns a non-nil error when the environment itself could not be
	// read (process gone, permission denied, or — on darwin — a
	// hardened-runtime binary that hides its env from the kernel query
	// entirely). That is "unreadable", distinct from a successful read that
	// simply found none of keys present ("absent", reported as an empty,
	// non-nil map with a nil error). Collapsing the two was exactly the
	// defect: an EnvOf that swallows the read error can't tell an operator
	// who denied every reader from one who is running a session with no
	// matching key set at all.
	EnvOf(pid int, keys map[string]struct{}) (map[string]string, error)
}
