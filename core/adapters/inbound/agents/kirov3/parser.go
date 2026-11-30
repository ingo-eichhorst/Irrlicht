// Package kirov3 reads Kiro's unified V3 session store: the on-disk format
// that Kiro IDE (1.x) and kiro-cli's V3 chat both write, one directory per
// session under <kiro-home>/sessions/<workspace-hash>/<session-id>/.
//
// It is format code with no adapter of its own. The kiroide adapter uses it
// today; it is kept free of anything IDE-specific (the client a session
// belongs to is an Attribution result, not an assumption) so the kirocli
// adapter can adopt the same store later without a second parser (#513).
//
// What is observed and what is not is stated per item, because the two are
// easy to confuse in a store two clients share:
//
//   - The row shapes come from ONE real session written by kiro-cli --v3 on
//     2026-07-15 (8 rows; testdata/). No IDE-written row has been observed:
//     no Kiro account is signed in on the machine the evidence came from, so
//     an IDE chat could not be run.
//   - session.json's shape comes from that session and from two real
//     launch-created sessions written by Kiro IDE 1.5.49 (2026-11-30).
//   - The lease shape comes from a live capture while Kiro IDE 1.5.49 ran.
//   - The session.json status vocabulary, parentSessionId and createdReason
//     were read statically from the 1.5.49 extension bundle, not observed.
package kirov3

import (
	"strings"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// Row payload types. Every messages.jsonl row is {id, timestamp, payload}
// with payload.type naming the row; the real kiro-cli V3 session wrote them
// in this order for one turn: user, turn_start, assistant, session_metadata,
// usage_summary, session_event, turn_end, session_start. session_start
// arrives LAST, after the turn it introduces.
const (
	rowUser            = "user"
	rowTurnStart       = "turn_start"
	rowAssistant       = "assistant"
	rowSessionMetadata = "session_metadata"
	rowTurnEnd         = "turn_end"
	rowSessionStart    = "session_start"
)

// metadataKeyContextUsage is the session_metadata key carrying
// value.usagePercentage, the context window's fill as a percentage.
const metadataKeyContextUsage = "contextUsage"

// waitingPermissionID is the synthetic permission id the parser opens while
// session.json reports status waiting_on_user. One id is enough: the status
// is a session-level flag, not a per-prompt one.
const waitingPermissionID = "kiro-v3-waiting-on-user"

// Parser implements tailer.TranscriptParser for a V3 messages.jsonl.
//
// Mapping (row shapes from the real session in testdata/):
//
//   - user → user_message; opens the turn.
//   - turn_start → turn_start (working).
//   - assistant → assistant_message carrying the text.
//   - turn_end → turn_done (ready). Every turn_end is the boundary, whatever
//     its stopReason; only end_turn has been observed.
//   - session_metadata/contextUsage → context fill, Skip=true bookkeeping.
//   - usage_summary, session_event, session_start → Skip=true. A
//     usage_summary carries Kiro credits and a per-turn elapsedTime, and no
//     token count; neither has a metric to land in (see the kiroide
//     adapter's usageCoverage).
//
// session.json, read beside the transcript, supplies the model, the working
// directory, the waiting flag and a failure (see applySessionMeta).
type Parser struct {
	// meta reads session.json next to the transcript, memoized on (mtime,
	// size). Zero value: no path injected, nothing is read.
	meta MetaReader
	// waiting is true while the parser holds waitingPermissionID open.
	waiting bool
	// failed is true once a status of failed has been reported, so the
	// error is raised once per failure rather than on every row.
	failed bool
}

// SetTranscriptPath implements tailer.TranscriptPathAware: session.json sits
// beside messages.jsonl in the session directory.
func (p *Parser) SetTranscriptPath(path string) { p.meta = NewMetaReader(path) }

// ParseLine maps one messages.jsonl row onto a ParsedEvent.
func (p *Parser) ParseLine(raw map[string]any) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{Timestamp: tailer.ParseTimestamp(raw)}
	payload, _ := raw["payload"].(map[string]any)
	switch str(payload, "type") {
	case rowUser:
		parseUser(payload, ev)
	case rowTurnStart:
		ev.EventType = "turn_start"
	case rowAssistant:
		parseAssistant(raw, payload, ev)
	case rowTurnEnd:
		ev.EventType = "turn_done"
	case rowSessionMetadata:
		parseSessionMetadata(payload, ev)
	default:
		// usage_summary, session_event, session_start, and every row type a
		// later Kiro adds: the store is unversioned at the row level, so a
		// row this parser cannot read must never stop the tail.
		ev.Skip = true
	}
	p.applySessionMeta(ev)
	return ev
}

// IdleFlush lets a session.json status change land without a new row: a
// flip to waiting_on_user is not known to come with a row of its own. The
// tailer calls it after every pass once a line has been seen
// (tailer.idleFlusher, tailer.go), and the daemon keeps one tailer per
// transcript (metrics adapter's tailers map) and re-tails a working session
// every 5s with or without new lines (staleWorkingRefreshInterval in
// services/session_detector.go). It returns an event only when the waiting
// flag changed; idleFor is unused.
func (p *Parser) IdleFlush(time.Duration) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{Timestamp: time.Now(), Skip: true}
	p.applyWaiting(p.meta.Read(), ev)
	if ev.Skip {
		return nil
	}
	return ev
}

// parseUser maps the user's prompt, the row that opens a turn.
func parseUser(payload map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "user_message"
	ev.ClearToolNames = true
	ev.UserText = strings.TrimSpace(str(payload, "content"))
}

// parseAssistant maps an assistant row. The observed row carries
// operationType Say and the reply text in content. Mid-turn and final
// replies share the row type; turn_end, not this row, settles the turn.
func parseAssistant(raw, payload map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "assistant_message"
	text := str(payload, "content")
	if strings.TrimSpace(text) == "" {
		return
	}
	ev.AssistantText = tailer.TruncateAssistantText(text)
	// Execution-confidence sample (#737) from the FULL text, never the tail.
	ev.Hedge = session.MeasureHedging(text)
	ev.HedgeKey = str(raw, "id")
	// The waiting verdict is computed over the full text (#1150).
	ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(text))
}

// parseSessionMetadata maps the contextUsage key; every other key is skipped.
// Kiro reports the fill only as a percentage, with no token count and no
// window, so it is passed through as one (ParsedEvent.ContextUtilizationPct)
// rather than turned into invented token and window figures that the
// dashboards would show as real.
func parseSessionMetadata(payload map[string]any, ev *tailer.ParsedEvent) {
	ev.Skip = true
	if str(payload, "key") != metadataKeyContextUsage {
		return
	}
	value, _ := payload["value"].(map[string]any)
	if pct, ok := value["usagePercentage"].(float64); ok && pct > 0 {
		ev.ContextUtilizationPct = pct
	}
}

// applySessionMeta folds session.json into the event: model and working
// directory on every row, and the waiting and failed status transitions.
//
// A transition is carried by a non-skipped event, because the tailer applies
// permission deltas only there (tailer.processParsedEvent). A bookkeeping row
// that carries one is therefore promoted to a permission event.
func (p *Parser) applySessionMeta(ev *tailer.ParsedEvent) {
	m := p.meta.Read()
	p.applyWaiting(m, ev)
	if m == nil {
		return
	}
	if m.ModelID != "" {
		ev.ModelName = tailer.NormalizeModelName(m.ModelID)
	}
	if len(m.WorkspacePaths) > 0 {
		ev.CWD = m.WorkspacePaths[0]
	}
	if m.Status == StatusFailed && !p.failed {
		p.failed = true
		ev.SessionError = &tailer.SessionError{
			Phase:   tailer.ErrorPhaseUnknown,
			Class:   "session_failed",
			Message: "Kiro session failed",
		}
	} else if m.Status != StatusFailed {
		p.failed = false
	}
}

// applyWaiting opens or resolves waitingPermissionID when session.json's
// waiting_on_user status changed since the parser last looked.
//
// A user row never opens it: the tailer clears every open permission on a
// row that resets tool state (tailer.applyPermissionDeltas), after inserting
// the row's own requests, so a request opened there would be wiped in the
// same call while the parser believed it open. The flag is reset on such a
// row instead, so the next row or idle flush opens it again if Kiro still
// reports waiting.
func (p *Parser) applyWaiting(m *Meta, ev *tailer.ParsedEvent) {
	if ev.ClearToolNames {
		p.waiting = false
		return
	}
	waiting := m != nil && m.Status == StatusWaitingOnUser
	switch {
	case waiting && !p.waiting:
		p.waiting = true
		promote(ev, "permission_requested")
		ev.PermissionRequestIDs = append(ev.PermissionRequestIDs, waitingPermissionID)
	case !waiting && p.waiting:
		p.waiting = false
		promote(ev, "permission_completed")
		ev.PermissionResolvedIDs = append(ev.PermissionResolvedIDs, waitingPermissionID)
	}
}

// promote turns a skipped bookkeeping row into an event of the given type so
// the deltas it carries reach the tailer. A row that already has a type keeps
// it.
func promote(ev *tailer.ParsedEvent, eventType string) {
	if ev.Skip || ev.EventType == "" {
		ev.Skip = false
		ev.EventType = eventType
	}
}

// str reads a string field from a decoded JSON object, returning "" when the
// map is nil, the key is absent, or the value is not a string.
func str(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}
