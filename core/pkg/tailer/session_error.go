package tailer

import "time"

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
