package copilot

import (
	"strings"

	"irrlicht/core/pkg/tailer"
)

// parseSessionError maps copilot's `session.error` onto a session-level failure
// (#1799). Two shapes are recorded, and they differ in whether statusCode
// exists at all: errorType "rate_limit" carries 429, errorType "query" carries
// no code — which is why HTTPStatus is a pointer and why num() (which returns 0
// for an absent key) must not be used for it.
//
// PHASE STAYS UNKNOWN, deliberately. copilot's payload says nothing about
// whether another attempt is coming: there is no retry counter, no phase field,
// and copilot emits no per-attempt error event at all — its retry ladder is
// invisible on disk. session.ErrorPhaseUnknown is documented as exactly this
// case ("a copilot session.error with errorType 'query' is exactly this"), and
// claiming "terminal" would mean deriving a verdict from the message prose.
//
// What IS observed, in both recordings, is that assistant.turn_end lands ~6ms
// BEFORE this event and session.shutdown after it. That ordering is what makes
// the error survive: the turn boundary finds nothing to clear, and shutdown
// carries no boundary of its own. It is a property of these two recordings, not
// a guarantee the payload states, so it informs the tests rather than the phase.
//
// Class is copilot's own errorType verbatim. session.SessionError.Class is
// free-form precisely so an adapter can pass through the vocabulary its agent
// already uses instead of inventing a mapping.
//
// IsError is not touched: that channel is a failed tool result, which is the
// agent working normally.
//
// Skip=true with no EventType — see the table arm for why. A skipped event's
// EventType is never applied to the session, so naming one here would be a
// value no reader could act on.
func parseSessionError(data map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	ev.SessionError = &tailer.SessionError{
		Phase:      tailer.ErrorPhaseUnknown,
		Class:      str(data, "errorType"),
		Message:    strings.TrimSpace(str(data, "message")),
		HTTPStatus: tailer.OptInt(data, "statusCode"),
	}
}
