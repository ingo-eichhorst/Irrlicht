package vibe

import (
	"cmp"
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
// and the parser reads seven of its types; every other one (core_input,
// action_intent, action_result, process_*, session_relocated) is skipped:
//
//   - command_reserved with method turn/start: the user submitted a prompt.
//     It is the first record of every segment that opens a turn (both
//     captures), so reading it keeps a pass over the first line or two of
//     such a segment from being all-skipped, which would erase LastEventType
//     (#2191). A segment that rolls mid-turn starts with action_result,
//     core_input or action_intent instead (second capture); a pass over only
//     those reads no event, and the detector keeps the session's state —
//     working, then (TestUnifiedParser_MidTurnSegment).
//   - command_reserved with method app_server/session/compact: the user ran
//     /compact between turns. It is work until the command's receipt; see
//     unifiedState.compacting.
//   - receipt_succeeded / receipt_failed: a reserved command is over. Read only
//     for the /compact command.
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
	recordReceiptSucceeded   = "receipt_succeeded"
	recordReceiptFailed      = "receipt_failed"
	recordCoreInput          = "core_input"

	methodTurnStart = "turn/start"
	methodCompact   = "app_server/session/compact"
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
	cursor tailer.UsageBreakdown
	// lastTS is the newest record time read, stamped on records that carry
	// none of their own.
	lastTS time.Time
	// openCallbacks are the user prompts this parser has opened and not yet
	// seen resolved, so the turn end can close them (see closeOpen). Open
	// tool effects need no such set: the tailer sweeps them at turn_done
	// (sweepOpenToolCallsOnTurnDone).
	openCallbacks map[string]struct{}
	// compacting is the client_command_id of a /compact whose receipt has not
	// been read, and empty otherwise. Vibe reports the session idle in every
	// envelope while it writes the summary (measured on 3.2.9: three idle
	// envelopes over 6 s), so while this is set an idle envelope is activity
	// and the receipt is the turn end.
	//
	// The receipt ends it, not the history entry's settled status, because a
	// compaction Vibe refuses before it asks the model leaves no entry
	// (source-read, 3.2.9 session/transport.py SessionCompactionFailedError).
	// Measured on 3.2.9: receipt_succeeded after a success; Esc does not stop
	// the summary, which settles as usual; quitting Vibe leaves no receipt, and
	// the next Vibe to resume the session finishes the compaction and writes
	// receipt_failed. A failure also gets receipt_succeeded (source-read,
	// vibe/_runtime.py _receipted_command_locked). A failed or archived session
	// and the next prompt end it too.
	//
	// It is not saved in the ledger: a daemon restarted during a compaction
	// reads the idle envelope that settles the entry as the turn end.
	compacting string
	// compactionError is the error of the last idle envelope read while
	// compacting: the turn before /compact failed, and Vibe still names it the
	// latest turn. The receipt carries no envelope, so it reports this one.
	compactionError *tailer.SessionError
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
		p.parseCommandReserved(payload, ev)
	case recordProjectionDelta:
		if isTitleRecord(payload, env) {
			p.applyUsage(jsonObject(env, "session"), ev)
			p.applyUnifiedSidecar(ev)
			ev.Skip = true
			return ev
		}
		p.applyEnvelope(env, p.applyEntries(payload, ev), ev)
	case recordProjectionAdvanced:
		p.applyEnvelope(env, false, ev)
	case recordCallbackRegistered:
		p.parseCallbackRegistered(payload, ev)
	case recordCallbackResolved:
		p.parseCallbackResolved(payload, ev)
	case recordReceiptSucceeded, recordReceiptFailed:
		p.parseReceipt(payload, ev)
	default:
		ev.Skip = true
	}
	if !ev.Skip {
		p.applyUnifiedSidecar(ev)
	}
	return ev
}

// stamp returns a record's own time when it has one (t is not zero), and
// otherwise the newest record time already read — or now, for a segment's
// first record, which (command_reserved) carries none.
func (u *unifiedState) stamp(t time.Time) time.Time {
	if !t.IsZero() {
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
// record types carry none, and get the zero time.
func recordTime(typ string, payload, env map[string]any) time.Time {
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
		return time.Time{}
	}
	return time.UnixMilli(ms)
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

// isTitleRecord reports whether a projection_delta only gave a titled session a
// new title, or changed something else in its envelope after the last turn had
// ended (#2334). Vibe writes one within a few seconds of a session's first turn,
// when a model has named it. Its status is idle, so it would read as one more
// turn end, and without the answer: it is the first record of a new segment. It
// is skipped instead, which leaves the session's state alone. Its tokens and its
// model still count (tailer.applySkippedEvent).
//
// The time tells it from the envelope that ends a turn. At a turn end Vibe sets
// the turn's completedAt and the session's updatedAt from one clock reading; a
// new title moves only updatedAt (source-read, 3.2.9 vibe/_projection.py,
// renamed_session_state). TestTitleRecord_InEveryRecording holds every
// committed recording to that.
//
// Vibe has more writers of such a record: a rename, a second automatic title, a
// title when a compaction lands (vibe/app_server/_session_titles.py,
// TitleCadence), a settings change that voids the context reading
// (clear_context_measurement), and the note that /goal or a `!` command injects
// (TestTitleRecord_OnlyTheTimeMoved). None of them ends anything, so skipping
// them is right too, during a compaction as well
// (TestTitleRecord_CompactionInATitledSession). One from a session without a
// title still reads as a turn end; the only one recorded, 2-12's record 18, came
// during a compaction, where an idle envelope is activity.
//
// Everything else stays a turn end: a failed or archived session, a turn that
// failed, an envelope that names no title or no finished turn, and a record that
// brings a history entry too. The last is not always right: the output of a `!`
// command joins the history of an idle session that way, and no turn ends.
func isTitleRecord(payload, env map[string]any) bool {
	sess, turn := jsonObject(env, "session"), jsonObject(env, "latestTurn")
	ended := jsonInt(turn, "completedAt")
	return len(jsonObjects(payload, "delta")) == 1 &&
		jsonString(jsonObject(sess, "status"), "type") == "idle" &&
		jsonString(sess, "title") != "" &&
		jsonString(turn, "status") != "failed" &&
		ended > 0 && ended < jsonInt(sess, "updatedAt")
}

// parseCommandReserved reads a reserved client command. Two are events:
// turn/start — the user's prompt, written before Vibe does anything with it —
// and /compact, which opens a compaction.
func (p *Parser) parseCommandReserved(payload map[string]any, ev *tailer.ParsedEvent) {
	switch jsonString(payload, "method") {
	case methodTurnStart:
		p.endCompaction()
		ev.EventType = "turn_start"
	case methodCompact:
		p.unified.compacting = jsonString(payload, "client_command_id")
		ev.EventType = "assistant_message"
	default:
		ev.Skip = true
	}
}

// parseReceipt ends the open compaction when the receipt is its command's. Any
// other receipt is skipped.
func (p *Parser) parseReceipt(payload map[string]any, ev *tailer.ParsedEvent) {
	id := jsonString(payload, "client_command_id")
	if id == "" || id != p.unified.compacting {
		ev.Skip = true
		return
	}
	ev.EventType = "turn_done"
	ev.SessionError = p.unified.compactionError
	p.endCompaction()
}

// endCompaction forgets the open compaction, if there is one.
func (p *Parser) endCompaction() {
	p.unified.compacting = ""
	p.unified.compactionError = nil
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
			applyEffectEntry(name, entry, ev)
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
	switch jsonString(entry, "role") {
	case "user":
		if op != "append_entry" {
			return false
		}
		ev.UserText = tailer.ExtractUserText(entry)
		return true
	case "assistant":
		body := tailer.ExtractAssistantFullText(entry)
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

// applyEffectEntry reads a tool effect: appended with generationStatus
// in_progress when the tool starts (an open tool call), replaced with a
// settled status when it ends (measured: file_system.bash in the capture). An
// effect appended already settled opens and closes in one event.
func applyEffectEntry(op string, entry map[string]any, ev *tailer.ParsedEvent) {
	detail := jsonObject(entry, "detail")
	id := jsonString(entry, "id")
	if id == "" || jsonString(detail, "kind") != "tool" {
		return
	}
	if op == "append_entry" {
		ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: id, Name: jsonString(detail, "toolName")})
	}
	if jsonString(entry, "generationStatus") != "in_progress" {
		ev.ToolResultIDs = append(ev.ToolResultIDs, id)
	}
}

// applyEnvelope maps the public session state to the event: running is
// activity (or the user's prompt, when the delta appended it), blocked is an
// open prompt, and idle, failed and archived end the turn — except idle while a
// /compact runs, which is activity. It also reads the session's token usage. A
// delta without an envelope — not seen in 3.1.5 — is activity when its entries
// carried anything, and skipped otherwise.
func (p *Parser) applyEnvelope(env map[string]any, user bool, ev *tailer.ParsedEvent) {
	if env == nil {
		p.applyEntriesOnly(user, ev)
		return
	}
	sess := jsonObject(env, "session")
	p.applyUsage(sess, ev)
	status := jsonObject(sess, "status")
	typ := jsonString(status, "type")
	switch typ {
	case "blocked":
		p.openBlockedPrompt(status, ev)
	case "idle", "failed", "archived":
		sessionError := envelopeError(status, jsonObject(env, "latestTurn"))
		if typ == "idle" && p.unified.compacting != "" {
			p.unified.compactionError = sessionError
			p.applyActivity(sess, user, ev)
			return
		}
		p.endCompaction()
		ev.EventType = "turn_done"
		ev.SessionError = sessionError
		p.closeOpen(ev)
	default:
		p.applyActivity(sess, user, ev)
	}
}

// applyEntriesOnly types a delta that carried no envelope (not seen in 3.1.5,
// where all 25 projection_delta records carried one): activity when its
// entries carried anything, and skipped otherwise.
func (p *Parser) applyEntriesOnly(user bool, ev *tailer.ParsedEvent) {
	carried := user || ev.AssistantText != "" || len(ev.ToolUses) > 0 || len(ev.ToolResultIDs) > 0
	if !carried {
		ev.Skip = true
		return
	}
	p.applyActivity(nil, user, ev)
}

// openBlockedPrompt reads a blocked status. Source-read
// (session_protocol.py BlockedSessionStatus): it names the callback the
// session waits on. Not seen in the 3.1.5 journal.
func (p *Parser) openBlockedPrompt(status map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "permission_requested"
	p.openCallback(jsonString(status, "callbackId"), ev)
}

// openCallback opens the prompt id on ev, unless id is empty.
func (p *Parser) openCallback(id string, ev *tailer.ParsedEvent) {
	if id == "" {
		return
	}
	ev.PermissionRequestIDs = append(ev.PermissionRequestIDs, id)
	if p.unified.openCallbacks == nil {
		p.unified.openCallbacks = make(map[string]struct{})
	}
	p.unified.openCallbacks[id] = struct{}{}
}

// applyActivity reads a running session: the user's prompt when the delta
// appended it, and otherwise the turn's ongoing activity —
// "assistant_message", never "assistant", which IsAgentDone reads as a
// finished turn.
func (p *Parser) applyActivity(sess map[string]any, user bool, ev *tailer.ParsedEvent) {
	if user {
		p.startUserTurn(sess, ev)
		return
	}
	ev.EventType = "assistant_message"
}

// startUserTurn marks ev as the user's prompt, which starts a new turn.
//
// It is stamped with the session's createdAt (measured: the envelope carries
// it) rather than its own time. The tailer measures elapsed time from the
// earliest event it reads, and each segment gets a tailer of its own, so from
// journal times alone elapsed time would restart at every segment. With this
// stamp a segment that opens a turn measures from the session's creation
// (TestUnifiedParser_ElapsedTimeRunsFromSessionCreation). A segment that
// rolled mid-turn holds no user message, so its elapsed time still runs from
// its own first event: measured on the second capture's mid-turn segment
// 0042, 1 s where the session had run 16 s, and MergeMetrics keeps the newer
// pass's non-zero value (session/metrics_merge.go), so the session shows that until
// a later segment opens a turn. A known limitation; restamping other events
// would move times more readers use. Besides
// SessionStartAt, the tailer reads a user event's time only into its message
// history — LastMessageAt and the rate window (RecentEventCount,
// MessagesPerMinute), which move with it — and none of those three is copied
// out of core/pkg/tailer (grep for each finds no reader outside it).
func (p *Parser) startUserTurn(sess map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "user_message"
	ev.ClearToolNames = true
	// The tailer drops its open prompts on a user message; so does the parser,
	// so the turn end has nothing stale to close.
	p.unified.openCallbacks = nil
	if ms := jsonInt(sess, "createdAt"); ms > 0 {
		if created := time.UnixMilli(ms); created.Before(ev.Timestamp) {
			ev.Timestamp = created
		}
	}
}

// closeOpen releases, at the turn end, the prompts this parser still holds
// open. The tailer clears open prompts on a user message
// (applyPermissionDeltas) and on a rotation reset, never at turn_done —
// unlike open tools, which it sweeps there.
//
// ASSUMED, not measured: the capture's answered approval resolved before the
// idle envelope, but a denial, cancel_turn, or an interrupt during a prompt
// were not captured. The idle envelope's activeCallbacks was empty every time
// (measured) and an idle session waits on nothing, so leaving an id open
// would pin the session in waiting until the next segment's fresh tailer, for
// no evidence that anything is still open.
func (p *Parser) closeOpen(ev *tailer.ParsedEvent) {
	ev.PermissionResolvedIDs = append(ev.PermissionResolvedIDs, slices.Sorted(maps.Keys(p.unified.openCallbacks))...)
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
			Message: cmp.Or(jsonString(status, "message"), "Mistral Vibe session failed"),
		}
	}
	if jsonString(latestTurn, "status") != "failed" {
		return nil
	}
	e := jsonObject(latestTurn, "error")
	return &tailer.SessionError{
		Phase:   tailer.ErrorPhaseTerminal,
		Class:   cmp.Or(jsonString(e, "code"), "turn_failed"),
		Message: cmp.Or(jsonString(e, "message"), "Mistral Vibe turn failed"),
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
	prev := p.unified.cursor
	delta := tailer.UsageBreakdown{
		Input:     max(0, cum.Input-prev.Input),
		Output:    max(0, cum.Output-prev.Output),
		CacheRead: max(0, cum.CacheRead-prev.CacheRead),
	}
	if delta == (tailer.UsageBreakdown{}) {
		return
	}
	p.unified.cursor = cum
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
	p.openCallback(id, ev)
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
	if p.sidecarIdentity(ev) == nil || ev.Contribution == nil {
		return
	}
	ev.Contribution.Model = ev.ModelName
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
