package tailer

import "irrlicht/core/domain/session"

// processParsedEvent applies a single non-skipped ParsedEvent to the tailer's
// running state: tool tracking, task deltas, background-process tracking,
// turn_done sweep, interrupt/denial flags, metadata, assistant-text and
// marker bookkeeping, and message-event recording. Called once per non-Skip
// event from TailAndProcess — both for events parsed from a transcript line
// and for events synthesized post-scan via the idleFlusher hook. Caller must
// have already drained SubagentCompletions if applicable.
//
// The steps below run in a fixed order for a reason: applyTaskDeltas' trailing
// cleanup relies on ToolResultIDs from the same event as any assign_id delta;
// sweepOpenToolCallsOnTurnDone must see openToolCalls after
// applyToolCallDeltas has fully applied this event's tool_use/tool_result
// pairs.
func (t *TranscriptTailer) processParsedEvent(parsed *ParsedEvent, sawUserBlockingClosed *bool) {
	if len(parsed.SubagentCompletions) > 0 {
		t.metrics.SubagentCompletions = append(t.metrics.SubagentCompletions, parsed.SubagentCompletions...)
	}

	t.applyToolCallDeltas(parsed, sawUserBlockingClosed)
	t.applyPermissionDeltas(parsed)
	t.applyTaskDeltas(parsed)
	t.applyBackgroundProcessDeltas(parsed)
	t.reconcileTaskSnapshot(parsed)
	t.sweepOpenToolCallsOnTurnDone(parsed)
	t.updateInterruptAndDenialFlags(parsed)
	t.applyMetadata(parsed)
	t.applyAssistantTextAndMarkers(parsed)

	t.addMessageEvent(MessageEvent{
		Timestamp: parsed.Timestamp,
		EventType: parsed.EventType,
	})
	t.notePassEventType(parsed.EventType)
}

// notePassEventType appends one applied event's type to this pass's list. It
// runs on every pass, traced or not, so it costs amortised O(1) per event:
// the list grows to twice session.MaxPassEventTypes and is then compacted in place to
// the newest session.MaxPassEventTypes, never copied per event. trimPassEventTypes
// cuts it to the bound when the pass hands its metrics out.
func (t *TranscriptTailer) notePassEventType(eventType string) {
	t.metrics.PassEventCount++
	types := append(t.metrics.PassEventTypes, eventType)
	if len(types) >= 2*session.MaxPassEventTypes {
		types = types[:copy(types, types[len(types)-session.MaxPassEventTypes:])]
	}
	t.metrics.PassEventTypes = types
}

// trimPassEventTypes leaves the newest session.MaxPassEventTypes event types, in a
// slice of their own: the metrics are handed out, and MergeMetrics copies the
// slice into the session verbatim.
func (t *TranscriptTailer) trimPassEventTypes() {
	if over := len(t.metrics.PassEventTypes) - session.MaxPassEventTypes; over > 0 {
		t.metrics.PassEventTypes = append([]string(nil), t.metrics.PassEventTypes[over:]...)
	}
}

// applyToolCallDeltas applies the parser's tool tracking deltas to
// openToolCalls, the id-keyed single source of truth for currently-open tool
// calls. tool_use events insert by ID (idempotent: duplicate IDs from
// multi-line splits overwrite), tool_result events delete by ID (orphan IDs
// with no matching entry are harmless no-ops). This eliminates the old
// FIFO's structural weakness where out-of-order or orphan results could pop
// unrelated entries. See issue #117.
func (t *TranscriptTailer) applyToolCallDeltas(parsed *ParsedEvent, sawUserBlockingClosed *bool) {
	for _, tu := range parsed.ToolUses {
		if tu.ID != "" {
			t.openToolCalls[tu.ID] = tu.Name
		}
	}
	for _, id := range parsed.ToolResultIDs {
		if name, ok := t.openToolCalls[id]; ok && isUserBlockingToolName(name) {
			*sawUserBlockingClosed = true
		}
		delete(t.openToolCalls, id)
	}
	if parsed.StartsNewUserTurn() {
		t.openToolCalls = make(map[string]string)
	}
}

// applyPermissionDeltas applies the parser's transcript-borne permission
// deltas to openPermissions. Requests insert by id (idempotent — a re-read of
// the same line overwrites rather than double-counting), resolutions delete by
// id (an orphan resolution with no matching request is a harmless no-op, which
// is what a backfill starting mid-prompt produces). A resolution that closes an
// open prompt also marks the pass (TranscriptPermissionResolvedThisPass).
//
// A user message also clears the set: some agents abandon an outstanding
// prompt when the user types something else instead of answering it, and a
// stuck permission would otherwise pin the session in waiting forever. This
// mirrors applyToolCallDeltas' ClearToolNames handling, and is guarded the
// same way so an event that both answers a prompt and carries the next user
// message still resolves precisely.
func (t *TranscriptTailer) applyPermissionDeltas(parsed *ParsedEvent) {
	for _, id := range parsed.PermissionRequestIDs {
		if id != "" {
			t.openPermissions[id] = struct{}{}
		}
	}
	for _, id := range parsed.PermissionResolvedIDs {
		t.resolvePermission(id)
	}
	if parsed.ClearToolNames && len(parsed.PermissionResolvedIDs) == 0 {
		t.openPermissions = make(map[string]struct{})
	}
}

// resolvePermission closes prompt id and marks the pass
// (TranscriptPermissionResolvedThisPass) when id is open; an id naming no open
// prompt changes nothing.
func (t *TranscriptTailer) resolvePermission(id string) {
	if _, open := t.openPermissions[id]; !open {
		return
	}
	delete(t.openPermissions, id)
	t.metrics.TranscriptPermissionResolvedThisPass = true
}

// sweepOpenToolCallsOnTurnDone drops stale entries from openToolCalls when
// parsed is the authoritative end-of-turn signal. By definition most
// tool_use events opened during the turn have already received their
// tool_result, so anything still open is a stale leak. Sweeping here lets the
// classifier see HasOpenToolCall=false and transition working → ready.
//
// Some tools survive the sweep (see surviveTurnDone): Agent (sub-agent still
// running), AskUserQuestion, and ExitPlanMode (user-blocking tools whose
// result arrives only after the user responds). Preserving them ensures
// NeedsUserAttention() returns true so the classifier transitions to
// "waiting" instead of "ready".
func (t *TranscriptTailer) sweepOpenToolCallsOnTurnDone(parsed *ParsedEvent) {
	if parsed.EventType != "turn_done" || len(t.openToolCalls) == 0 {
		return
	}
	for id, name := range t.openToolCalls {
		if !surviveTurnDone(name) {
			delete(t.openToolCalls, id)
		}
	}
}

// updateInterruptAndDenialFlags maintains the sticky lastWasUserInterrupt and
// lastWasToolDenial flags. Each is cleared by any subsequent user event that
// isn't itself the same kind. The two flags are tracked independently
// because only ESC feeds the classifier's cancellation rule — denials are
// recorded for observability but don't end the agent's turn. parsed.IsError
// is for tool_result errors — not used by the classifier, so it isn't
// tracked here.
func (t *TranscriptTailer) updateInterruptAndDenialFlags(parsed *ParsedEvent) {
	if parsed.IsUserInterrupt {
		t.lastWasUserInterrupt = true
	} else if isUserEventType(parsed.EventType) {
		t.lastWasUserInterrupt = false
	}
	if parsed.IsToolDenial {
		t.lastWasToolDenial = true
	} else if isUserEventType(parsed.EventType) {
		t.lastWasToolDenial = false
	}
}

// observeHedge folds the event's execution-confidence sample into the
// accumulator, skipping a keyed message already observed with an identical
// sample. A keyed message whose sample CHANGED (a streaming message rewritten
// with more text) is observed again — an accepted over-count, smaller than
// dropping the final text.
func (t *TranscriptTailer) observeHedge(parsed *ParsedEvent) {
	if parsed.Hedge == nil {
		return
	}
	if parsed.HedgeKey != "" {
		if prev, ok := t.hedgeSeen[parsed.HedgeKey]; ok && prev == *parsed.Hedge {
			return
		}
		if t.hedgeSeen == nil {
			t.hedgeSeen = make(map[string]session.HedgeSample)
		}
		t.hedgeSeen[parsed.HedgeKey] = *parsed.Hedge
	}
	t.executionConfidence.Observe(parsed.Hedge)
}

// applyAssistantTextAndMarkers updates the assistant-text and
// agent-emitted-marker state (task estimate, summary, question) that a
// waiting/ready session's surfaced headline is derived from, and captures
// the session's first user prompt as the heuristic-fallback summary.
func (t *TranscriptTailer) applyAssistantTextAndMarkers(parsed *ParsedEvent) {
	if parsed.AssistantText != "" {
		t.lastAssistantText = parsed.AssistantText
		// Kept in lockstep with the text it was derived from (issue #1150).
		t.lastPendingWaitingCue = parsed.PendingWaitingCue
	}
	if parsed.ClearToolNames {
		t.lastAssistantText = ""
		t.lastPendingWaitingCue = false
	}
	t.observeHedge(parsed)
	if parsed.TaskEstimate != nil {
		t.applyTaskEstimate(parsed.TaskEstimate)
	}
	if parsed.TaskSummary != nil {
		t.applyTaskSummary(parsed.TaskSummary)
	}
	if parsed.TaskQuestion != nil {
		t.applyTaskQuestion(parsed.TaskQuestion)
	}
	// AwaySummary is applied in applySkippedEvent, not here: it is only ever
	// set by handleSystemEvent, which always sets Skip=true, so it never
	// reaches this function — the two paths are mutually exclusive per event
	// (scanParsedLine routes Skip=true events to applySkippedEvent only).
	// Capture the first user prompt once as the heuristic-fallback summary
	// (issue #738) — never overwritten, so it describes what the session was
	// originally about even after many turns.
	if t.firstUserText == "" && parsed.UserText != "" {
		t.firstUserText = cleanSummaryText(parsed.UserText)
	}
	if parsed.StartsNewUserTurn() {
		// Counted here, beside the resets below, so it uses the same
		// definition of a user turn: a tool result does not count (#2109).
		t.userTurns++
		// A REAL user message (new prompt, ESC, answer) starts a new task or
		// redirects the current one — the previous estimate no longer
		// describes what the agent is doing, so reset it like
		// lastAssistantText above. The ToolResultIDs guard matters: Claude
		// Code delivers tool results as user-role lines that also raise
		// ClearToolNames, and resetting on those wiped the estimate on every
		// tool call — the chip vanished mid-task until the next marker (#558).
		t.lastTaskEstimate = nil
		t.firstTaskEstimate = nil
		// The re-emission keys belong to the previous turn's messages; dropping
		// them here bounds hedgeSeen to one user turn.
		t.hedgeSeen = nil
		// The summary describes the now-superseded task; clear it so the next
		// task re-anchors (the agent re-emits, or the heuristic takes over).
		t.lastTaskSummary = nil
		// The question was answered by this very user message — clear it so the
		// next waiting turn re-derives from the new last-assistant text.
		t.lastTaskQuestion = nil
		// The recap described the now-superseded turn; clear it so a later
		// away_summary arriving for a stale turn can't leak into the new one.
		t.lastAwaySummary = nil
	}
}
