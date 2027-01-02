package outbound

import (
	"context"
	"encoding/json"
	"time"

	"irrlicht/core/domain/access"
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
	// and the next statusline tick will populate it. A nil snap says that the
	// agent reported without any quota (issue #2369).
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

// FinishedSessionStore keeps the final usage of sessions that ended in a herdr
// pane (#2374), so the herdr usage action still has an answer just after the
// agent's process ended.
type FinishedSessionStore interface {
	// Retain records a session that just ended.
	Retain(rec session.FinishedSession) error
	// List returns the records to answer with beside live, the sessions of the
	// same answer. A record whose pane another live session runs in is dropped
	// for good.
	List(live []*session.SessionState) ([]session.FinishedSession, error)
	// Expire drops what is older than the store keeps it.
	Expire() error
}

// AccessStore keeps what the tool calls of each session touched (#2375), one
// record per session, for the user of this machine only.
type AccessStore interface {
	// Load returns the record of a session, nil when there is none.
	Load(sessionID string) (*access.Record, error)
	Save(rec *access.Record) error
	// All returns every record. One that cannot be read is left out and is in err.
	All() ([]*access.Record, error)
	// DeleteAll removes every record, also those that cannot be read.
	DeleteAll() error
	// Expire removes the records whose last access was earlier than before.
	Expire(before time.Time) error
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
	// StartedAt returns the time pid started.
	StartedAt(pid int) (time.Time, error)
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
