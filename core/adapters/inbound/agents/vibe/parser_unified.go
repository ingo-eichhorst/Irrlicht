package vibe

import (
	"maps"
	"slices"
	"strings"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// Vibe 3.x journal records (#2188). Each line of a unified session's journal
// segment is one hash-chained record,
//
//	{recovery_journal_record_version, sequence, type, payload,
//	 previous_record_sha256, record_sha256}
//
// and the parser reads five of its types; every other one (core_input,
// action_intent, action_result, receipt_*, process_*, session_relocated) is
// skipped:
//
//   - command_reserved with method turn/start: the user submitted a prompt.
//     It is the first record of every segment in the capture, so reading it
//     keeps a pass over the first line or two of a new segment from being
//     all-skipped, which would erase LastEventType (#2191).
//   - projection_delta: ops on the session's public projection. append_entry
//     and replace_entry carry the user's and the assistant's messages and the
//     tool effects; set_envelope carries the public session state, whose
//     session.status.type decides the event (measured: every projection_delta
//     in the capture had one).
//   - projection_advanced: the whole public state as a snapshot, read like an
//     envelope (source-read; not in the capture).
//   - callback_registered / callback_resolved: a prompt the user must answer
//     opens and closes. The journal never showed a `blocked` status while the
//     capture's approval prompt was open (measured); this record was the only
//     trace of it.
//
// The envelope's keys are camelCase on disk (measured), unlike the records'.
const (
	unifiedRecordVersionKey = "recovery_journal_record_version"

	recordCommandReserved    = "command_reserved"
	recordProjectionDelta    = "projection_delta"
	recordProjectionAdvanced = "projection_advanced"
	recordCallbackRegistered = "callback_registered"
	recordCallbackResolved   = "callback_resolved"
	recordCoreInput          = "core_input"
)

// waitingCallbackKinds are the callback kinds that block on the user. approval
// is measured (the capture's touch prompt). user_input — a question waiting
// for an answer — is source-read: 3.1.5 session_protocol.py declares
// PublicCallbackKind = Literal["approval", "user_input"] and
// vibe/_session.py registers a question as "user_input". The stored kind is a
// free string, and BlockedSessionStatus's docstring says a private client tool
// or hook wait keeps the session running, so any other kind opens nothing.
var waitingCallbackKinds = map[string]bool{"approval": true, "user_input": true}

// unifiedState is the Parser's state for 3.x records. Each segment gets a
// fresh parser (the tailer is per file), so it lives for one segment.
type unifiedState struct {
	// cursor is the session.tokenUsage already emitted as contributions: the
	// high-water mark of a session-cumulative counter. A fresh parser starts
	// it at zero, so its first contribution is the whole session's use and
	// each segment reports SESSION totals on its own — #2191's metrics
	// contract (agent.CurrentTranscriptFunc). It is never seeded from the
	// generation's projection-state.json, which would report only the
	// segment's own use. A daemon restart restores it with the tailer's
	// ledger (GetParserLedger), as codex's cursor is.
	cursor *tailer.UsageBreakdown
	// lastTS is the newest record time read, stamped on records that carry
	// none of their own.
	lastTS time.Time
	// openEffects and openCallbacks are the tool effects and user prompts this
	// parser has opened and not yet seen settle, so the turn end can close
	// them (see closeOpen).
	openEffects   map[string]struct{}
	openCallbacks map[string]struct{}
}

func isUnifiedRecord(raw map[string]any) bool {
	_, ok := raw[unifiedRecordVersionKey]
	return ok
}

// parseUnifiedRecord normalizes one 3.x journal record.
func (p *Parser) parseUnifiedRecord(raw map[string]any) *tailer.ParsedEvent {
	typ := jsonString(raw, "type")
	payload := jsonObject(raw, "payload")
	env := envelopeOf(typ, payload)
	ev := &tailer.ParsedEvent{Timestamp: p.unified.stamp(recordTime(typ, payload, env))}

	switch typ {
	case recordCommandReserved:
		parseCommandReserved(payload, ev)
	case recordProjectionDelta:
		p.applyEnvelope(env, p.applyEntries(payload, ev), ev)
	case recordProjectionAdvanced:
		p.applyEnvelope(env, false, ev)
	case recordCallbackRegistered:
		p.parseCallbackRegistered(payload, ev)
	case recordCallbackResolved:
		p.parseCallbackResolved(payload, ev)
	default:
		ev.Skip = true
	}
	if !ev.Skip {
		p.applyUnifiedSidecar(ev)
	}
	return ev
}

// stamp returns a record's own time when it has one, and otherwise the newest
// record time already read — or now, for a segment's first record, which
// (command_reserved) carries none.
func (u *unifiedState) stamp(t time.Time, ok bool) time.Time {
	if ok {
		if t.After(u.lastTS) {
			u.lastTS = t
		}
		return t
	}
	if !u.lastTS.IsZero() {
		return u.lastTS
	}
	return time.Now()
}

// recordTime reads the time a record carries (milliseconds since the epoch on
// disk): the envelope's session.updatedAt, a core_input's
// input.determinism.time_unix_ms, a callback's routing.createdAt. The other
// record types carry none.
func recordTime(typ string, payload, env map[string]any) (time.Time, bool) {
	var ms int64
	switch {
	case env != nil:
		ms = jsonInt(jsonObject(env, "session"), "updatedAt")
	case typ == recordCoreInput:
		ms = jsonInt(jsonObject(jsonObject(payload, "input"), "determinism"), "time_unix_ms")
	case typ == recordCallbackRegistered:
		ms = jsonInt(jsonObject(payload, "routing"), "createdAt")
	}
	if ms <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

// envelopeOf returns the public session state a record carries: a
// projection_delta's last set_envelope, or a projection_advanced snapshot.
func envelopeOf(typ string, payload map[string]any) map[string]any {
	switch typ {
	case recordProjectionAdvanced:
		return jsonObject(payload, "snapshot")
	case recordProjectionDelta:
		var env map[string]any
		for _, op := range jsonObjects(payload, "delta") {
			if jsonString(op, "op") == "set_envelope" {
				env = jsonObject(op, "state")
			}
		}
		return env
	}
	return nil
}

// parseCommandReserved reads a reserved client command. Only turn/start — the
// user's prompt, written before Vibe does anything with it — is an event.
func parseCommandReserved(payload map[string]any, ev *tailer.ParsedEvent) {
	if jsonString(payload, "method") != "turn/start" {
		ev.Skip = true
		return
	}
	ev.EventType = "turn_start"
}

// applyEntries folds a projection_delta's entry ops into ev — message text and
// tool ids — and reports whether one of them appended the user's message.
func (p *Parser) applyEntries(payload map[string]any, ev *tailer.ParsedEvent) bool {
	user := false
	for _, op := range jsonObjects(payload, "delta") {
		name := jsonString(op, "op")
		if name != "append_entry" && name != "replace_entry" {
			continue
		}
		entry := jsonObject(op, "entry")
		switch jsonString(entry, "type") {
		case "message":
			user = applyMessageEntry(name, entry, ev) || user
		case "effect":
			p.applyEffectEntry(name, entry, ev)
		}
	}
	return user
}

// applyMessageEntry reads a message entry: the user's prompt (appended once at
// the turn start) or the assistant's answer. An answer Vibe discarded — the
// interrupted turn's, outcome.type "discarded" in the capture — is not the
// session's last answer and is left out. It reports whether the entry was the
// user's message.
func applyMessageEntry(op string, entry map[string]any, ev *tailer.ParsedEvent) bool {
	body := entryText(entry)
	switch jsonString(entry, "role") {
	case "user":
		if op != "append_entry" {
			return false
		}
		ev.UserText = strings.TrimSpace(body)
		return true
	case "assistant":
		if jsonString(jsonObject(entry, "outcome"), "type") == "discarded" || strings.TrimSpace(body) == "" {
			return false
		}
		ev.AssistantText = tailer.TruncateAssistantText(body)
		ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(body))
		// Execution-confidence sample (#737) from the FULL text, keyed on the
		// entry so a replace of the same message is scored once.
		ev.Hedge = session.MeasureHedging(body)
		ev.HedgeKey = jsonString(entry, "id")
		ev.TaskEstimate = tailer.ScanTaskEstimate(body, ev.Timestamp)
		ev.TaskSummary = tailer.ScanTaskSummary(body, ev.Timestamp)
	}
	return false
}

// entryText joins a message entry's text parts (content[].text).
func entryText(entry map[string]any) string {
	var parts []string
	for _, c := range jsonObjects(entry, "content") {
		if t := jsonString(c, "text"); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n")
}

// applyEffectEntry reads a tool effect: appended with generationStatus
// in_progress when the tool starts (an open tool call), replaced with a
// settled status when it ends (measured: file_system.bash in the capture). An
// effect appended already settled opens and closes in one event.
func (p *Parser) applyEffectEntry(op string, entry map[string]any, ev *tailer.ParsedEvent) {
	detail := jsonObject(entry, "detail")
	id := jsonString(entry, "id")
	if id == "" || jsonString(detail, "kind") != "tool" {
		return
	}
	if op == "append_entry" {
		ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: id, Name: jsonString(detail, "toolName")})
		p.unified.openEffects = addID(p.unified.openEffects, id)
	}
	if jsonString(entry, "generationStatus") != "in_progress" {
		ev.ToolResultIDs = append(ev.ToolResultIDs, id)
		delete(p.unified.openEffects, id)
	}
}

// applyEnvelope maps the public session state to the event: running is
// activity (or the user's prompt, when the delta appended it), blocked is an
// open prompt, and idle, failed and archived end the turn. It also reads the
// session's token usage. A delta without an envelope — not seen in 3.1.5 — is
// activity when its entries carried anything, and skipped otherwise.
func (p *Parser) applyEnvelope(env map[string]any, user bool, ev *tailer.ParsedEvent) {
	if env == nil {
		switch {
		case user:
			p.startUserTurn(nil, ev)
		case ev.AssistantText != "" || len(ev.ToolUses) > 0 || len(ev.ToolResultIDs) > 0:
			ev.EventType = "assistant_message"
		default:
			ev.Skip = true
		}
		return
	}
	sess := jsonObject(env, "session")
	p.applyUsage(sess, ev)
	status := jsonObject(sess, "status")
	switch jsonString(status, "type") {
	case "blocked":
		// Source-read (session_protocol.py BlockedSessionStatus): the
		// callback the session waits on. Not seen in the 3.1.5 journal.
		ev.EventType = "permission_requested"
		if id := jsonString(status, "callbackId"); id != "" {
			ev.PermissionRequestIDs = append(ev.PermissionRequestIDs, id)
			p.unified.openCallbacks = addID(p.unified.openCallbacks, id)
		}
	case "idle", "failed", "archived":
		ev.EventType = "turn_done"
		ev.SessionError = envelopeError(status, jsonObject(env, "latestTurn"))
		p.closeOpen(ev)
	default:
		if user {
			p.startUserTurn(sess, ev)
			return
		}
		// "assistant_message", never "assistant": IsAgentDone reads the
		// latter as a finished turn.
		ev.EventType = "assistant_message"
	}
}

// startUserTurn marks ev as the user's prompt, which starts a new turn.
//
// It is stamped with the session's createdAt (measured: the envelope carries
// it) rather than its own time. The tailer measures elapsed time from the
// earliest event it reads, and each segment — one turn, for Vibe — gets a
// tailer of its own, so from journal times alone elapsed time would restart
// at every turn. With this stamp it runs from the session's creation
// (TestUnifiedParser_ElapsedTimeRunsFromSessionCreation). Besides
// SessionStartAt, the tailer reads a user event's time only into its message
// history — LastMessageAt and the rate window (RecentEventCount,
// MessagesPerMinute), which move with it — and none of those three is copied
// out of core/pkg/tailer (grep for each finds no reader outside it).
func (p *Parser) startUserTurn(sess map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "user_message"
	ev.ClearToolNames = true
	// The tailer drops its open tools and prompts on a user message; so does
	// the parser, so the turn end has nothing stale to close.
	p.unified.openEffects = nil
	p.unified.openCallbacks = nil
	if ms := jsonInt(sess, "createdAt"); ms > 0 {
		if created := time.UnixMilli(ms); created.Before(ev.Timestamp) {
			ev.Timestamp = created
		}
	}
}

// closeOpen closes, at the turn end, the tool effects and prompts this parser
// still holds open.
//
// ASSUMED, not measured: the capture's settled tool and answered approval both
// closed before the idle envelope, but a denial, cancel_turn, or an interrupt
// during a tool were not captured. The idle envelope's activeCallbacks was
// empty every time (measured) and an idle session waits on nothing, so
// leaving an id open would pin the session in working or waiting until the
// next segment's fresh tailer, for no evidence that anything is still open.
func (p *Parser) closeOpen(ev *tailer.ParsedEvent) {
	ev.ToolResultIDs = append(ev.ToolResultIDs, slices.Sorted(maps.Keys(p.unified.openEffects))...)
	ev.PermissionResolvedIDs = append(ev.PermissionResolvedIDs, slices.Sorted(maps.Keys(p.unified.openCallbacks))...)
	p.unified.openEffects = nil
	p.unified.openCallbacks = nil
}

// envelopeError is the session error a turn end carries: a failed session
// (status.type "failed" with its message) or an idle session whose latest turn
// failed (latestTurn.status "failed" with its error). Both are source-read
// (session_protocol.py FailedSessionStatus, FailedPublicTurn) — the capture
// had no failure — and both are terminal: Vibe stopped, and only the next
// turn the user starts clears it. An interrupted turn is not a failure
// (measured: idle, latestTurn.status "interrupted").
func envelopeError(status, latestTurn map[string]any) *tailer.SessionError {
	if jsonString(status, "type") == "failed" {
		return &tailer.SessionError{
			Phase:   tailer.ErrorPhaseTerminal,
			Class:   "session_failed",
			Message: orDefault(jsonString(status, "message"), "Mistral Vibe session failed"),
		}
	}
	if jsonString(latestTurn, "status") != "failed" {
		return nil
	}
	e := jsonObject(latestTurn, "error")
	return &tailer.SessionError{
		Phase:   tailer.ErrorPhaseTerminal,
		Class:   orDefault(jsonString(e, "code"), "turn_failed"),
		Message: orDefault(jsonString(e, "message"), "Mistral Vibe turn failed"),
	}
}

// applyUsage reads the envelope's token counters. contextUsage is the current
// context, a snapshot (Total only, as for 2.x: a snapshot with input or output
// set and no contribution would be summed by the tailer as a delta).
// tokenUsage is cumulative for the session (measured: it only grows, and its
// final 54694 matched Vibe's own exit line); its growth past the cursor is
// this event's contribution. Cached input is part of inputTokens (every
// envelope has totalTokens = inputTokens + outputTokens), so it is split out
// as cache reads, as codex's cached_tokens are.
func (p *Parser) applyUsage(sess map[string]any, ev *tailer.ParsedEvent) {
	if total := jsonInt(jsonObject(sess, "contextUsage"), "totalTokens"); total > 0 {
		ev.Tokens = &tailer.TokenSnapshot{Total: total}
	}
	usage := jsonObject(sess, "tokenUsage")
	if usage == nil {
		return
	}
	cached := jsonInt(usage, "cachedInputTokens")
	cum := tailer.UsageBreakdown{
		Input:     max(0, jsonInt(usage, "inputTokens")-cached),
		Output:    jsonInt(usage, "outputTokens"),
		CacheRead: cached,
	}
	var prev tailer.UsageBreakdown
	if p.unified.cursor != nil {
		prev = *p.unified.cursor
	}
	delta := tailer.UsageBreakdown{
		Input:     max(0, cum.Input-prev.Input),
		Output:    max(0, cum.Output-prev.Output),
		CacheRead: max(0, cum.CacheRead-prev.CacheRead),
	}
	if delta == (tailer.UsageBreakdown{}) {
		return
	}
	p.unified.cursor = &cum
	ev.Contribution = &tailer.PerTurnContribution{Usage: delta}
}

// parseCallbackRegistered opens a prompt the user must answer.
func (p *Parser) parseCallbackRegistered(payload map[string]any, ev *tailer.ParsedEvent) {
	id := jsonString(payload, "callback_id")
	if id == "" || !waitingCallbackKinds[jsonString(payload, "kind")] {
		ev.Skip = true
		return
	}
	ev.EventType = "permission_requested"
	ev.PermissionRequestIDs = []string{id}
	p.unified.openCallbacks = addID(p.unified.openCallbacks, id)
}

// parseCallbackResolved closes a prompt this parser opened, whatever the
// answer: approve (measured) and deny both mean the user is no longer being
// waited on. A callback it never opened (another kind) is skipped.
func (p *Parser) parseCallbackResolved(payload map[string]any, ev *tailer.ParsedEvent) {
	id := jsonString(payload, "callback_id")
	if _, open := p.unified.openCallbacks[id]; !open {
		ev.Skip = true
		return
	}
	delete(p.unified.openCallbacks, id)
	ev.EventType = "permission_completed"
	ev.PermissionResolvedIDs = []string{id}
}

// applyUnifiedSidecar enriches an event with the session's working directory
// and active model from unified/<id>/meta.json (measured: 3.x meta.json holds
// environment.working_directory and config.active_model, and no token counts
// or compaction threshold — tokens come from the journal, and no context
// window is read).
func (p *Parser) applyUnifiedSidecar(ev *tailer.ParsedEvent) {
	if p.path == "" {
		return
	}
	st := readSidecar(p.path, &p.sidecar)
	if st == nil {
		return
	}
	ev.CWD = st.cwd
	if st.model == "" {
		return
	}
	ev.ModelName = tailer.NormalizeModelName(st.model)
	if ev.Contribution != nil {
		ev.Contribution.Model = ev.ModelName
	}
}

func addID(set map[string]struct{}, id string) map[string]struct{} {
	if set == nil {
		set = make(map[string]struct{})
	}
	set[id] = struct{}{}
	return set
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func jsonObject(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func jsonObjects(m map[string]any, key string) []map[string]any {
	items, _ := m[key].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if o, ok := it.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

func jsonString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func jsonInt(m map[string]any, key string) int64 {
	v, _ := m[key].(float64)
	return int64(v)
}
