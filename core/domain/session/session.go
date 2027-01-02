// session.go holds the core lifecycle types: the four-state machine
// (working/waiting/ready/error — see events.md), the yield verdict recorded
// once a session goes ready, SessionState itself, and the background-agent
// metadata attached to it. The launcher metadata lives in launcher.go; per-pass
// computed metrics live in metrics*.go; the "is the agent waiting on me" text
// heuristics live in waiting_cue*.go.
package session

import (
	"slices"
	"time"
)

// State constants — four MECE states for session lifecycle.
// See events.md for the formal state machine specification.
const (
	StateWorking = "working" // Agent actively processing (tools, text generation, hooks, compaction, or a live Bash background process)
	StateWaiting = "waiting" // Agent finished turn, waiting for user input
	StateReady   = "ready"   // Session inactive (process exited, transcript removed, cancelled)
	// StateError is #1796's fourth state: the session's own machinery failed
	// — the provider refused or failed the call, credentials were rejected,
	// the agent process died mid-turn, or Irrlicht could not read the
	// session. It exists so such a session is visibly red instead of
	// silently green, which is what every one of those cases used to be.
	//
	// NOT a tool failure. A grep that matched nothing and a build that broke
	// are the agent working normally; see ParsedEvent.IsError for that half.
	//
	// Cleared by the next SUCCESSFUL turn and by nothing else. The rule and
	// its accepted cost live with the code that implements each half:
	// clearSessionErrorOnRecovery in the tailer, and graceFor in
	// state_dwell.go for why neither edge is debounced.
	StateError = "error"
)

// canonicalStates is the lifecycle-state vocabulary, declared exactly once.
//
// Order is the ladder's own: the three ordinary states in the sequence a
// session moves through them, then the failure state. Callers that render the
// list to a human (see the filesystem repository's unrecognized-state warning)
// get a stable, readable order for free, and a fifth state cannot desynchronise
// the check from the message the way a hand-typed "%s/%s/%s" did (#1798).
var canonicalStates = []string{StateWorking, StateWaiting, StateReady, StateError}

// CanonicalStates returns the lifecycle-state vocabulary, newest-state-last.
//
// It returns a copy: the backing array is package state, and a caller that
// sorted or truncated the slice in place would silently redefine what every
// other caller — IsCanonicalState included — considers a valid state.
func CanonicalStates() []string {
	return slices.Clone(canonicalStates)
}

// IsCanonicalState reports whether s is one of the valid lifecycle states.
// Anything else (empty, "cancelled", a typo) is a domain violation.
//
// Reads canonicalStates rather than spelling the values out again, so this
// predicate and every message that lists the vocabulary cannot drift apart.
func IsCanonicalState(s string) bool {
	return slices.Contains(canonicalStates, s)
}

// HasWorkInFlight reports whether more work is coming for this session, so
// that whatever is waiting on it must keep waiting.
//
// THIS IS ONE HALF OF A PARTITION, and the half that is NOT about concurrency.
// Seven call sites spell some variant of `state == StateWorking || state ==
// StateWaiting` inline; #1798 flagged that they had silently become an
// INCOMPLETE enumeration when the fourth state arrived, and #1801 settles the
// split here rather than leaving each site to drift:
//
//   - "Does this session occupy a concurrency slot?" — working or waiting, and
//     nothing else. `error` is excluded deliberately and permanently: nothing
//     clears an error until the next successful turn, so counting it would
//     inflate the active count for the whole remaining life of the session.
//     That half stays in the concurrency tracker's own `concurrencyActive`,
//     which reads a bare state string off a persisted timeline that carries no
//     error detail at all — which is itself why the two cannot be one
//     function. events.md records the rule.
//
//   - "Is more work coming?" — this one. A session in `error` whose Phase is
//     `retrying` has another attempt scheduled: it is still working, and
//     releasing its parent in that gap paints the parent green while its
//     subagent sits red mid-retry.
//
// A TERMINAL error is not work in flight — no further attempt is coming, and
// the thing waiting is free to finish. Neither is ErrorPhaseUnknown:
// IsRetrying is false for it on purpose (see its doc), and reading "probably
// still going" out of a transcript that said nothing is exactly the invented
// verdict every pointer field on SessionError exists to prevent.
//
// ONLY hasActiveChildren (parent-ready gating) consumes this today, because it
// is the only site whose answer actually changes. Every other site was checked;
// each is named here with its reason, so the next reader inherits the decision
// instead of the question:
//
//   - isOrphanedChild and findCompletionTarget gate PROMOTION to ready.
//     Admitting a retrying session there would CLEAR a live error rather than
//     preserve it — the opposite of what this predicate is for.
//   - isUserInterruptReady leaves an errored session red after an ESC, matching
//     "cleared by the next successful turn and by nothing else".
//   - aggregateSubagentEstimate is working-only by design: an errored child
//     contributes no estimate.
//   - refreshStaleSessions is not a three-state site at all any more — #1798
//     already widened it (session_detector_refresh.go's
//     `case StateWaiting, StateReady, StateError`), which is what makes
//     sessionErrorHoldTimeout reachable.
//   - pid_manager's liveness sweep keys off `== StateReady`, not off
//     working-or-waiting, so `error` behaves there exactly as `working` always
//     did. Nothing to change.
//
// ONE CAVEAT ON THE HOLD THIS CREATES, since a parent held forever would be a
// worse bug than the one being fixed. For transcript-backed children the hold
// is bounded well below the error's own 12h ceiling: reapStaleChild reaps any
// non-ready child whose transcript has been idle past orphanTranscriptAge (2
// minutes) and fires onChildDeleted, which releases the parent. The one child
// it spares is a background agent the parent still awaits
// (SessionMetrics.AwaitsBackgroundAgent, #2184): while Claude Code counts
// agents pending, which holds the parent working by itself in
// hasActiveChildren, or while the launched-this-turn mark is set. That mark
// is not bounded by the turn (see backgroundAgentsMayRun). After an interrupt,
// or in a Claude Desktop session whose turn-end line is missing, a spared
// child whose agent ended with no completion line holds the parent until a
// turn end clears the mark, Claude Code's agents_killed closes every launch,
// or the parent's process exits. DB-backed
// children (the `?session=` adapters — hermes, opencode, antigravity) are
// exempt from that sweep, so there a stuck Phase==retrying child holds its
// parent until the adapter's own maxAge or the 12h ceiling. That is latent
// rather than live: no inbound adapter emits SessionError yet, which is
// #1799/#1800's work, and it is theirs to bound.
func (s *SessionState) HasWorkInFlight() bool {
	if s == nil {
		return false
	}
	if s.State == StateWorking || s.State == StateWaiting {
		return true
	}
	if s.State != StateError || s.Metrics == nil {
		return false
	}
	return s.Metrics.SessionError.IsRetrying()
}

// Yield state constants — whether a finished session's work survived in the
// repo or was reverted (#373). An independent dimension from the lifecycle
// State above: a session is always in exactly one of the lifecycle states, and
// separately carries one of these yield verdicts once it has gone ready.
const (
	YieldUnknown    = "unknown"    // not git-tracked, or not yet evaluated
	YieldProductive = "productive" // shipped a commit that hasn't been reverted
	YieldReverted   = "reverted"   // its HEAD commit was later git-reverted
)

// MetricsTimelinePoint is one cumulative SessionMetrics snapshot tagged with
// the transcript-relative timestamp it was observed at. A MetricsCollector can
// return an ordered timeline of these so a replay viewer can show cost/tokens
// climbing turn-by-turn instead of jumping straight to the final total.
type MetricsTimelinePoint struct {
	VirtualTime time.Time
	Metrics     *SessionMetrics
}

// BackgroundAgent marks a session as a background agent spawned by the agent's
// own orchestration (Claude Code Agent View). Such an agent keeps running
// detached in the `claude daemon run` pool after its window/terminal is closed,
// so it shows up as a live session with no terminal the user can see (#744).
// Nil for normal interactive sessions. Clients render a "background" badge when
// present and emphasize "detached" when the agent has no controlling terminal.
type BackgroundAgent struct {
	// Name is Claude's human-readable label for the background job
	// (e.g. "Add guiding colors to quest cards"); may be empty.
	Name string `json:"name,omitempty"`
	// Detached is true when the agent has no controlling terminal — i.e. no
	// window/tab owns it. Derived by the daemon from the captured Launcher TTY,
	// and RE-derived whenever that TTY is repaired: an empty TTY may equally
	// mean the `ps` behind it never answered as that the process has no
	// terminal, so the first derivation can be a claim made on no evidence, and
	// freezing it made that claim permanent and persisted (#1546). The relative
	// frequency of the two is unmeasured — no such mis-stamp has been observed
	// in the wild. Name is set once; this is not.
	Detached bool `json:"detached,omitempty"`
}

// SessionState represents the current state of a Claude Code or Copilot session.
type SessionState struct {
	Version   int    `json:"version"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
	// Adapter identifies the source agent (e.g. "claude-code", "codex").
	// Empty means Claude Code (for backwards compatibility).
	Adapter        string `json:"adapter,omitempty"`
	Model          string `json:"model,omitempty"`
	CWD            string `json:"cwd,omitempty"`
	TranscriptPath string `json:"transcript_path,omitempty"`
	GitBranch      string `json:"git_branch,omitempty"`
	ProjectName    string `json:"project_name,omitempty"`

	// HeadCommit is the full SHA of the session's working-directory HEAD,
	// captured when the session transitions to ready. Empty when the CWD is
	// not a git repo. The yield sweep correlates `git revert` commits back to
	// the session that authored the reverted work via this SHA (#373).
	HeadCommit string `json:"head_commit,omitempty"`
	// YieldState records whether the session's work survived: one of
	// YieldProductive / YieldReverted / YieldUnknown (default unknown). Set on
	// the ready transition and flipped to reverted by the yield sweep (#373).
	YieldState string `json:"yield_state,omitempty"`

	FirstSeen   int64           `json:"first_seen"`
	UpdatedAt   int64           `json:"updated_at"`
	Confidence  string          `json:"confidence"`
	EventCount  int             `json:"event_count"`
	LastEvent   string          `json:"last_event"`
	LastMatcher string          `json:"last_matcher,omitempty"`
	Metrics     *SessionMetrics `json:"metrics,omitempty"`

	// AccountBinding is which account this session's quota readings may be
	// attributed to (#2095). It is serialized with the session (persistence
	// and the API) and only ever holds a ref the snapshot already published
	// while consent was granted; the daemon drops it when consent is withdrawn.
	AccountBinding *AccountBinding `json:"account_binding,omitempty"`

	// PlanUsage is the share of its subscription this session has used (issue
	// #2369). Set while AccountBinding names an account that has given a quota
	// reading; services.PlanUsageTracker owns the value.
	PlanUsage *PlanUsage `json:"plan_usage,omitempty"`

	// PID of the Claude Code process that owns this session (set on SessionStart).
	PID int `json:"pid,omitempty"`

	// Launcher identifies the terminal/IDE that spawned the agent process.
	// Captured once when PID is first assigned; nil if env capture failed
	// or no recognized env vars were present.
	Launcher *Launcher `json:"launcher,omitempty"`

	// Route is the last-observed provider-endpoint evidence for this
	// session (issue #2002), captured once when PID is first assigned —
	// the same point Launcher is. Nil only for a session that predates this
	// field or was never reached by PID assignment; once captured it is
	// always non-nil, since RouteObservation.Status names even a denied or
	// unreadable attempt rather than leaving the field empty.
	Route *RouteObservation `json:"route,omitempty"`

	// Background marks a detached background agent (e.g. a Claude Code Agent
	// View bg agent living in the daemon pool). Nil for normal sessions (#744).
	Background *BackgroundAgent `json:"background,omitempty"`

	// NumbersOnly says that Irrlicht keeps no text of this session's
	// conversation, and why: one of the NumbersOnly* reasons (#2372). Empty for
	// every other session. Written by the services package's NumbersOnlyGate.
	NumbersOnly string `json:"numbers_only,omitempty"`

	// ParentSessionID links a subagent session to its spawning parent session.
	// Derived from file path or heuristic matching in SessionDetector.
	ParentSessionID string `json:"parent_session_id,omitempty"`

	// Subagents holds the aggregate state of all child sessions.
	// Nil when this session has no children.
	Subagents *subagentSummary `json:"subagents,omitempty"`

	// Refs are labels another program put on the session, such as the agent or
	// the run that owns it (#2373). A subagent has those of its parent. Left
	// out when there are none.
	Refs Refs `json:"refs,omitempty"`

	// DaemonVersion records which irrlichd version created this session,
	// enabling future data migrations when the schema evolves.
	DaemonVersion string `json:"daemon_version,omitempty"`

	// Transcript monitoring for waiting-state recovery.
	LastTranscriptSize int64  `json:"last_transcript_size,omitempty"`
	WaitingStartTime   *int64 `json:"waiting_start_time,omitempty"`

	// AutonomySpanStart is when the session's current unbroken stretch of
	// `working` began — the OPEN autonomy span (#1905). Nil when no span is
	// open. Follows WaitingStartTime's precedent exactly: a "when did this
	// begin" clock lives on the session, and only the CLOSED span is
	// persisted to the span log.
	AutonomySpanStart *int64 `json:"autonomy_span_start,omitempty"`

	// AutonomySpanPendingEnd is when an open span provisionally ended by
	// reaching `ready`, held back by the flicker grace (#1905, design
	// decision 1). A `ready` that is followed by `working` again within
	// services.AutonomySpanGrace is tool-call flicker, not the end of a run,
	// so the row is not written until the grace has passed. Nil whenever
	// AutonomySpanStart is nil.
	AutonomySpanPendingEnd *int64 `json:"autonomy_span_pending_end,omitempty"`

	// AutonomySpanStartLowerBound marks an open span whose start Irrlicht did
	// not measure: the session was ALREADY working when it was discovered, so
	// the run began at or before AutonomySpanStart (#1905 recording).
	//
	// It rides on the session next to the start it qualifies, rather than
	// being recomputed at close time, because by then the only thing that
	// remembers how the span opened is the span itself. Cleared with the span.
	AutonomySpanStartLowerBound bool `json:"autonomy_span_start_lower_bound,omitempty"`
}

// IsStale reports whether the session's last update is older than maxAge.
// A zero or negative maxAge disables the check (always returns false).
func (s *SessionState) IsStale(maxAge time.Duration) bool {
	if maxAge <= 0 {
		return false
	}
	return time.Since(time.Unix(s.UpdatedAt, 0)) > maxAge
}
