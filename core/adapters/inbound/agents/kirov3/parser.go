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
//   - The row shapes come from one real session written by kiro-cli --v3 on
//     2026-07-15 (8 rows; testdata/kirohome/) and from three real Kiro IDE
//     chats that each asked to approve a shell command, run live on
//     2026-11-30 under Kiro IDE 1.5.49 and 1.6.2 (testdata/approval/).
//   - session.json's shape comes from those sessions and from two real
//     launch-created sessions written by Kiro IDE 1.5.49 (2026-11-30).
//   - The lease shape comes from a live capture while Kiro IDE 1.5.49 ran.
//   - Of session.json's status values, in_progress (in the copy taken during
//     each tool-approval wait) and idle (in the copy taken after the turn)
//     were observed in the approval sessions. The rest of the vocabulary, parentSessionId and createdReason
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
// arrives LAST, after the turn it introduces (and the cancelled IDE session
// in testdata/approval/ has none). The real IDE sessions open with an
// agent_note row before the first user row, and a turn that asks to approve a
// tool call writes tool_call, pending_interaction, interaction_resolved and
// tool_result, in that order, after turn_start and before turn_end.
const (
	rowUser                = "user"
	rowTurnStart           = "turn_start"
	rowAssistant           = "assistant"
	rowSessionMetadata     = "session_metadata"
	rowPendingInteraction  = "pending_interaction"
	rowInteractionResolved = "interaction_resolved"
	rowTurnEnd             = "turn_end"
	rowSessionStart        = "session_start"
)

// metadataKeyContextUsage is the session_metadata key carrying
// value.usagePercentage, the context window's fill as a percentage.
const metadataKeyContextUsage = "contextUsage"

// waitingPermissionID is the synthetic permission id the parser opens while
// session.json reports status waiting_on_user. One id is enough: the status
// is a session-level flag, not a per-prompt one. That status has never been
// observed: through each real tool-approval wait in testdata/approval/
// session.json said in_progress, and the wait was reported by a
// pending_interaction row instead (parsePendingInteraction).
const waitingPermissionID = "kiro-v3-waiting-on-user"

// Parser implements tailer.TranscriptParser for a V3 messages.jsonl.
//
// Mapping (row shapes from the real sessions in testdata/):
//
//   - user → user_message; opens the turn.
//   - turn_start → turn_start (working).
//   - assistant → assistant_message carrying the text.
//   - pending_interaction → permission_requested, opening a prompt keyed on
//     its toolCallId (waiting); interaction_resolved → permission_completed,
//     closing it whatever the outcome (see parsePendingInteraction).
//   - turn_end → turn_done (ready). Every turn_end is the boundary, whatever
//     its stopReason; end_turn and cancelled have been observed. It also
//     closes any prompt its turn left open (drainOpenInteractions).
//   - session_metadata/contextUsage → context fill, Skip=true bookkeeping.
//   - usage_summary, session_event, session_start, agent_note, tool_call and
//     tool_result → Skip=true. A usage_summary carries Kiro credits and a
//     per-turn elapsedTime, and no token count; neither has a metric to land
//     in (see the kiroide adapter's usageCoverage).
//
// session.json, read beside the transcript, supplies the model, its context
// window, the working directory, a waiting_on_user flag that has never been
// observed, and a failure (see applySessionMeta).
type Parser struct {
	// meta reads session.json next to the transcript, memoized on (mtime,
	// size). Zero value: no path injected, nothing is read.
	meta metaReader
	// waiting is true while the parser holds waitingPermissionID open.
	waiting bool
	// failed is true while the session error for a failed status stands in
	// the tailer, so it is raised once rather than on every row. It is reset
	// on a user row, where the tailer clears an unknown-phase error
	// (tailer.clearSessionErrorOnRecovery), so a status still saying failed
	// raises it again on the next row.
	failed bool
	// turnType is the type of the last event a row produced (every row that
	// is not skipped: user_message, turn_start, assistant_message,
	// permission_requested, permission_completed or turn_done). An event that
	// only carries a status change is typed after it, because the tailer
	// takes every processed event's type as LastEventType: a status change
	// typed anything else would move a finished turn off turn_done.
	turnType string
	// openInteractions holds the toolCallIds of the pending_interaction rows
	// this parser has opened and not yet seen resolved (the junie
	// openInputRequests precedent). A turn_end closes whatever its turn left
	// open, and an interaction_resolved naming no open prompt is skipped. A
	// user row empties it without resolving anything, because the tailer
	// clears every open permission on that row itself.
	openInteractions map[string]struct{}
}

// SetTranscriptPath implements tailer.TranscriptPathAware: session.json sits
// beside messages.jsonl in the session directory.
func (p *Parser) SetTranscriptPath(path string) { p.meta = newMetaReader(path) }

// ParseLine maps one messages.jsonl row onto a ParsedEvent. The rows that
// open or close a prompt go through parseInteractionRow, every other row
// through parseRow.
func (p *Parser) ParseLine(raw map[string]any) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{Timestamp: tailer.ParseTimestamp(raw)}
	payload, _ := raw["payload"].(map[string]any)
	rowType := str(payload, "type")
	if !p.parseInteractionRow(rowType, payload, ev) {
		parseRow(rowType, raw, payload, ev)
	}
	if !ev.Skip {
		p.turnType = ev.EventType
	}
	p.applySessionMeta(ev)
	return ev
}

// parseInteractionRow maps the rows that change which prompts are open
// (openInteractions): pending_interaction opens one, interaction_resolved
// closes one, turn_end closes whatever its turn left open, and a user row
// forgets them all. It reports false for any other row.
func (p *Parser) parseInteractionRow(rowType string, payload map[string]any, ev *tailer.ParsedEvent) bool {
	switch rowType {
	case rowUser:
		parseUser(payload, ev)
		p.openInteractions = nil
	case rowPendingInteraction:
		p.parsePendingInteraction(payload, ev)
	case rowInteractionResolved:
		p.parseInteractionResolved(payload, ev)
	case rowTurnEnd:
		ev.EventType = "turn_done"
		ev.PermissionResolvedIDs = p.drainOpenInteractions()
	default:
		return false
	}
	return true
}

// parseRow maps every row that leaves the open prompts alone.
func parseRow(rowType string, raw, payload map[string]any, ev *tailer.ParsedEvent) {
	switch rowType {
	case rowTurnStart:
		ev.EventType = "turn_start"
	case rowAssistant:
		parseAssistant(raw, payload, ev)
	case rowSessionMetadata:
		parseSessionMetadata(payload, ev)
	default:
		// usage_summary, session_event, session_start, agent_note, tool_call,
		// tool_result, and every row type a later Kiro adds: the store is
		// unversioned at the row level, so a row this parser cannot read must
		// never stop the tail.
		ev.Skip = true
	}
}

// IdleFlush applies session.json's status at the end of a pass, so the
// status a backfill ends on is the session's current one and a status change
// with no row of its own still lands. The tailer calls it after every pass
// once a line has been seen (tailer.idleFlusher, tailer.go). It returns an
// event only when the waiting or failed status changed; idleFor is unused.
//
// Reach, from reading the scheduler (services/session_detector_refresh.go):
// with no new row, the daemon re-tails a session only from
// refreshStaleSessions, which takes every working session each 5s
// (staleWorkingRefreshInterval) but a waiting or ready one only under a
// signal hold or a pending dwell, and a session.json write triggers nothing
// (kiroide's sessionIDFromPath skips it). So working→waiting lands within
// one refresh; a waiting or ready session picks up a status change on its
// next row. The tailer also calls it only once it has consumed a line in this
// process (lastLineSeenAt, set only by the line scan in tailer_scan.go), so after
// a daemon restart that resumes a transcript at its end, the status is
// re-read on the next row.
func (p *Parser) IdleFlush(time.Duration) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{Timestamp: time.Now(), Skip: true}
	m := p.meta.Read()
	p.applyWaiting(m, ev)
	p.applyFailed(m, ev)
	if ev.SessionError != nil {
		p.promoteStatus(ev)
	}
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

// parsePendingInteraction opens a prompt the user has to answer. Kiro wrote
// this row when it asked the user to approve a tool call (interactionType
// tool_approval, the only type seen), and wrote no row that ends the wait
// until the user answered (1.6.2 wrote creditSplit and contextUsage
// session_metadata rows right after it, which are bookkeeping). The copy of
// session.json taken during each wait said in_progress. Source: live Kiro
// IDE 1.5.49 and 1.6.2 on 2026-11-30, testdata/approval/.
//
// The prompt is keyed on the row's own toolCallId, which its
// interaction_resolved row repeats (run_command_tooluse_… on both rows in all
// three captures). The tool_call row's toolCallId lacks the run_command_
// prefix, so the prompt is not paired with the tool call. A row without a
// toolCallId is skipped, as dsh skips an approval without an id; none has
// been seen.
func (p *Parser) parsePendingInteraction(payload map[string]any, ev *tailer.ParsedEvent) {
	id := str(payload, "toolCallId")
	if id == "" {
		ev.Skip = true
		return
	}
	if p.openInteractions == nil {
		p.openInteractions = make(map[string]struct{})
	}
	p.openInteractions[id] = struct{}{}
	ev.EventType = "permission_requested"
	ev.PermissionRequestIDs = []string{id}
}

// parseInteractionResolved closes the prompt its toolCallId names, whatever
// the outcome. All three seen end the wait: allowed (outcome selected,
// selectedOption accept), denied (selected, reject) and cancelled. After an
// allow or a deny the turn goes on, so the session reads working until its
// turn_end; a cancel was followed by a turn_end with stopReason cancelled.
//
// A row naming no open prompt is skipped, so it cannot move a finished turn
// off turn_done: a resolution written after its turn_end (never seen; the
// turn_end already closed the prompt), or one read after a restart that
// resumed the transcript mid-wait.
func (p *Parser) parseInteractionResolved(payload map[string]any, ev *tailer.ParsedEvent) {
	id := str(payload, "toolCallId")
	if _, open := p.openInteractions[id]; !open {
		ev.Skip = true
		return
	}
	delete(p.openInteractions, id)
	ev.EventType = "permission_completed"
	ev.PermissionResolvedIDs = []string{id}
}

// drainOpenInteractions returns the open prompts' ids and forgets them. A
// turn_end carries them as resolutions: once the turn has ended nothing in it
// is still waiting on the user, so a turn_end with a prompt still open (never
// seen; every real approval was resolved before its turn_end) reads ready
// rather than waiting.
func (p *Parser) drainOpenInteractions() []string {
	if len(p.openInteractions) == 0 {
		return nil
	}
	ids := make([]string, 0, len(p.openInteractions))
	for id := range p.openInteractions {
		ids = append(ids, id)
	}
	p.openInteractions = nil
	return ids
}

// parseSessionMetadata maps the contextUsage key; every other key is skipped.
// Kiro reports the fill only as a percentage, with no token count, so it is
// passed through as one (ParsedEvent.ContextUtilizationPct) rather than turned
// into a token figure. The window comes from session.json (applySessionMeta).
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

// applySessionMeta folds session.json into the event: model, context window
// and working directory on every row, and the waiting and failed status
// transitions.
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
	ev.ContextWindow = m.ContextWindow()
	if len(m.WorkspacePaths) > 0 {
		ev.CWD = m.WorkspacePaths[0]
	}
	p.applyFailed(m, ev)
}

// applyFailed raises a session error while session.json says failed. Not on
// a user row: the tailer clears the error on that very row, so the latch is
// reset there instead and the next row raises it again. An error raised on a
// skipped bookkeeping row still lands (the tailer folds SessionError from
// skipped events); IdleFlush carries one on a status event.
func (p *Parser) applyFailed(m *Meta, ev *tailer.ParsedEvent) {
	if ev.ClearToolNames {
		p.failed = false
		return
	}
	if m == nil {
		return
	}
	if m.Status != StatusFailed {
		p.failed = false
		return
	}
	if p.failed {
		return
	}
	p.failed = true
	ev.SessionError = &tailer.SessionError{
		Phase:   tailer.ErrorPhaseUnknown,
		Class:   "session_failed",
		Message: "Kiro session failed",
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
//
// An unreadable session.json (nil: absent, or caught half-rewritten) is no
// information and changes nothing.
func (p *Parser) applyWaiting(m *Meta, ev *tailer.ParsedEvent) {
	if ev.ClearToolNames {
		p.waiting = false
		return
	}
	if m == nil {
		return
	}
	waiting := m.Status == StatusWaitingOnUser
	switch {
	case waiting && !p.waiting:
		p.waiting = true
		promote(ev, "permission_requested")
		ev.PermissionRequestIDs = append(ev.PermissionRequestIDs, waitingPermissionID)
	case !waiting && p.waiting:
		p.waiting = false
		p.promoteStatus(ev)
		ev.PermissionResolvedIDs = append(ev.PermissionResolvedIDs, waitingPermissionID)
	}
}

// promoteStatus promotes a status-only event, typed after the last
// turn-shaping event so it leaves the session's turn state as it was: a
// release after turn_end stays turn_done (ready), a release mid-turn keeps
// the turn's working type.
func (p *Parser) promoteStatus(ev *tailer.ParsedEvent) {
	t := p.turnType
	if t == "" {
		t = "permission_completed"
	}
	promote(ev, t)
}

// promote turns a skipped bookkeeping row into an event of the given type so
// the deltas it carries reach the tailer. A row that already has a type (every
// non-skipped row does) keeps it.
func promote(ev *tailer.ParsedEvent, eventType string) {
	if ev.Skip {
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
