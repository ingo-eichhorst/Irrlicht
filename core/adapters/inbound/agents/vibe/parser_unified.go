package vibe

import (
	"time"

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
