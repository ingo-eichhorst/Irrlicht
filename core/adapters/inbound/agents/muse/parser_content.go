package muse

import (
	"encoding/json"
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// parseToolBatchEffectTerminal reads ONLY
// payload.record.outcome.task_completion.kind — see the package doc's
// FOLLOW-UP note for why this single nested field is a narrow exception to
// "tool_batch.effect.* is deliberately not used". A "pending" completion
// means the tool call itself returned but payload.record.task_id keeps
// running as a detached background process (muse's own equivalent of Claude
// Code's Bash tool_result "Command running in background with ID: …" text);
// every other value ("terminal", "complete", or absent on a cancelled
// outcome — all three live-confirmed) is an ordinary synchronous close with
// nothing more to extract here, since ToolUses/ToolResultIDs already come
// from assistant_tool_calls_committed/tool_result_batch_committed.
//
// No output-file path exists in this shape, so the recorded BackgroundSpawn
// carries only the task_id (BashID) — that's sufficient for
// BackgroundProcessCount; see parseInboxItemQueued for why no lsof/PID
// liveness probe is needed on top of it.
//
// EventType is set to a value distinct from every string
// session.SessionMetrics.IsAgentDone treats as a turn boundary ("turn_done",
// "assistant", "assistant_output") — this is mid-turn bookkeeping about a
// tool call, never the turn itself ending, even when it happens to be the
// last line a scan pass reads.
func parseToolBatchEffectTerminal(payload map[string]any, ev *tailer.ParsedEvent) {
	record, _ := payload["record"].(map[string]any)
	outcome, _ := record["outcome"].(map[string]any)
	taskCompletion, _ := outcome["task_completion"].(map[string]any)
	if str(taskCompletion, "kind") != taskCompletionPending {
		ev.Skip = true
		return
	}
	taskID := str(record, "task_id")
	if taskID == "" {
		ev.Skip = true
		return
	}
	ev.EventType = "background_task_pending"
	ev.BackgroundSpawns = append(ev.BackgroundSpawns, tailer.BackgroundSpawn{BashID: taskID})
}

// parseInboxItemQueued reads ONLY event.source.source=="background_task_terminal"
// notifications (see inboxSourceBackgroundTaskTerminal) — muse's own
// definitive termination signal for a background bash task begun via
// parseToolBatchEffectTerminal's "pending" case. Every other source
// (live-confirmed in this corpus: "subagent_result", "user_steer") is
// unrelated inbox bookkeeping and stays Skip=true, same as
// inbox_item_drained/inbox_delivery_anomaly in parseRunEvent's default arm (parser_runs.go).
//
// Skip=true + OriginTaskNotification mirrors Claude Code's own
// handleTaskNotification (claudecode/parser_events.go): the tailer's
// applyBackgroundProcessTerminations (the Skip=true path) is what actually
// drops the id from the open set, and OriginTaskNotification tells it that
// this notification's arrival also starts the model's next inference turn —
// matching muse's own on-disk ordering, where this inbox drain is what wakes
// the run to process the completed background task (verified directly:
// session 01a09c47-506a-7763-b82a-9ab89a9e195a/subagent/
// 01a09c6d-9715-7113-b7f7-733681139140/session.jsonl, this inbox_item_queued
// record precedes that run's next model_completed).
func parseInboxItemQueued(event map[string]any, ev *tailer.ParsedEvent) {
	source, _ := event["source"].(map[string]any)
	if str(source, "source") != inboxSourceBackgroundTaskTerminal {
		ev.Skip = true
		return
	}
	taskID := str(source, "task_id")
	if taskID == "" {
		ev.Skip = true
		return
	}
	ev.Skip = true
	ev.OriginTaskNotification = true
	ev.TerminatedBackgroundTaskIDs = append(ev.TerminatedBackgroundTaskIDs, taskID)
}

// parseTaskEvent dispatches on payload.event.kind for kind:"task" —
// narrowly, for exactly one shape: a provider-retry status (see
// parseTaskStatus). Every other kind:"task" event (proposed/accepted/
// scheduled/started/side_effect_intent/output/completed/rejected/cancelled/
// timed_out/tool_delta/tool_output_ref, and any "status" event whose phase
// isn't retry_scheduled) stays Skip=true — see the package doc for why this
// parser otherwise reads tool calls off assistant_tool_calls_committed/
// tool_result_batch_committed instead of kind:"task".
// TestParseLine_TaskKindEvents_Skipped locks this for a side_effect_intent
// example; that lock is unaffected, since its fixture's event.kind is
// "side_effect_intent", never "status".
func parseTaskEvent(payload map[string]any, ev *tailer.ParsedEvent) {
	event, _ := payload["event"].(map[string]any)
	if str(event, "kind") != taskEventStatus {
		ev.Skip = true
		return
	}
	parseTaskStatus(event, ev)
}

// parseTaskStatus reads ONLY details.phase=="retry_scheduled" — muse's
// provider-retry bookkeeping (issue #1960's 2-22_provider-overloaded-retry
// fix). Every other status phase (live-confirmed: "opening_stream",
// "stream_succeeded") stays Skip=true.
//
// Live-confirmed (~/.local/share/muse/sessions, this machine: 86
// retry_scheduled status events across the corpus — rate_limited/429 (68),
// transport (9, no http_status), server/503 (5), decode (4, no http_status),
// server/504 (2) — every one carrying a details.facets[] entry with
// kind:"external_attempt"), so this generalizes across transient-failure
// kinds, not just 429. That facet's fields map onto tailer.SessionError:
//
//	attempt        -> Attempt
//	max_attempts   -> MaxAttempts
//	retry_delay_ms -> RetryIn (OptDurationFromMillis)
//	http_status    -> HTTPStatus (OptInt — absent for transport/decode kinds)
//	error_kind     -> Class
//
// tailer.OptInt/OptDurationFromMillis (not a bare int/time.Duration read) is
// the same choice claudecode's apiErrorFromSystemEvent makes for the
// identical shape: absence and zero are different facts here (a
// "transport"/"decode" error_kind genuinely carries no http_status).
//
// Phase is ErrorPhaseRetrying, deliberately — NOT ErrorPhaseUnknown, the
// choice parseRunTerminal's terminal:"failed" case makes for muse's OTHER
// error shape. The two are genuinely different: terminal:"failed" IS the run
// ending with no further attempt promised, so there is nothing left for
// ErrorPhaseRetrying's "clears on the next turn_done" exit to guard.
// retry_scheduled is the opposite — explicitly non-terminal, with the SAME
// task's own next status going on to "opening_stream" for the next attempt,
// then either "stream_succeeded" or another "retry_scheduled" (verified
// directly against the real task lifecycle this comment cites below) — so
// tailer.SessionError.ClearedByTurnBoundary() is correct: the run's own
// eventual terminal event, once the retries resolve, is a genuine recovery
// signal. See core/domain/session/session_error.go's ErrorPhaseRetrying doc
// for why that specific phase is what makes this scenario end green rather
// than sitting red forever. Example lifecycle (session
// 01a09c47-506a-7763-b82a-9ab89a9e195a, task_id
// 01a09c50-27eb-7e83-ac0e-d19d69bdade4): proposed(task_kind:
// "model.meta.response") -> ... -> started -> status(opening_stream,
// attempt 1) -> status(retry_scheduled, attempt 1->2, rate_limited/429) ->
// status(opening_stream, attempt 2) -> status(stream_succeeded) ->
// completed.
func parseTaskStatus(event map[string]any, ev *tailer.ParsedEvent) {
	details, _ := event["details"].(map[string]any)
	if str(details, "phase") != taskStatusPhaseRetryScheduled {
		ev.Skip = true
		return
	}
	facets, _ := details["facets"].([]any)
	var attempt map[string]any
	for _, f := range facets {
		if facet, ok := f.(map[string]any); ok && str(facet, "kind") == taskStatusFacetExternalAttempt {
			attempt = facet
			break
		}
	}
	if attempt == nil {
		ev.Skip = true
		return
	}
	// Skip=true: bookkeeping the tailer folds through applySkippedEvent
	// (applyMetadata -> applySessionError) regardless — the same routing
	// claudecode's api_error retry ladder uses (sessionerror.go's own doc:
	// "It is Skip=true ... so it reaches the tailer through applySkippedEvent
	// rather than processParsedEvent"). applySkippedEvent's own explicit
	// `if parsed.SessionError != nil { substantive = true }` check is what
	// keeps this pass from reading as NoSubstantiveActivity.
	ev.Skip = true
	ev.SessionError = &tailer.SessionError{
		Phase:       tailer.ErrorPhaseRetrying,
		Class:       str(attempt, "error_kind"),
		Message:     strings.TrimSpace(str(event, "message")),
		HTTPStatus:  tailer.OptInt(attempt, "http_status"),
		Attempt:     tailer.OptInt(attempt, "attempt"),
		MaxAttempts: tailer.OptInt(attempt, "max_attempts"),
		RetryIn:     tailer.OptDurationFromMillis(attempt, "retry_delay_ms"),
	}
}

// parseAssistantMessageCommitted surfaces the assistant's reply text for
// waiting-state display and the prose waiting-cue scan. Non-settling — the
// run's own "terminal" event is the turn boundary (format-spec §3) — so a
// reply followed by more tool calls correctly leaves the session working.
func parseAssistantMessageCommitted(event map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "assistant_message"
	text := str(event, "text")
	if strings.TrimSpace(text) == "" {
		return
	}
	// Scan the FULL text for the task-estimate marker (issue #558) before the
	// truncation below drops all but the last 200 runes — the same ordering
	// every other adapter's parser uses (aider/codex/opencode/pi).
	if est := tailer.ScanTaskEstimate(text, ev.Timestamp); est != nil {
		ev.TaskEstimate = est
	}
	ev.AssistantText = tailer.TruncateAssistantText(text)
	// Execution-confidence sample (#737) from the FULL text, never the display tail.
	ev.Hedge = session.MeasureHedging(text)
	// Scan the FULL text, not the truncated display tail — a question
	// sitting before the trailing 200 runes would otherwise settle the turn
	// (issue #1150), the same computation every other adapter performs.
	ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(text))
}

// parseAssistantToolCallsCommitted opens one or more tool calls (format-spec
// §4's real capture: event.tool_calls[] carries call_id + name + args
// directly — see the package doc for why this, not task/tool_batch.effect.*,
// is the tracking source).
func parseAssistantToolCallsCommitted(event map[string]any, ev *tailer.ParsedEvent) {
	calls, _ := event["tool_calls"].([]any)
	ev.EventType = "function_call"
	for _, c := range calls {
		call, ok := c.(map[string]any)
		if !ok {
			continue
		}
		id := str(call, "call_id")
		name := str(call, "name")
		if id == "" || name == "" {
			continue
		}
		ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: id, Name: name})
	}
	if len(ev.ToolUses) == 0 {
		ev.Skip = true
	}
}

// parseToolResultBatchCommitted closes one or more tool calls, pairing on
// tool_call_id (format-spec §4).
func parseToolResultBatchCommitted(event map[string]any, ev *tailer.ParsedEvent) {
	results, _ := event["results"].([]any)
	ev.EventType = "function_call_output"
	for _, r := range results {
		result, ok := r.(map[string]any)
		if !ok {
			continue
		}
		id := str(result, "tool_call_id")
		if id == "" {
			continue
		}
		ev.ToolResultIDs = append(ev.ToolResultIDs, id)
		if resultTextReportsNonZeroExit(str(result, "text")) {
			ev.IsError = true
		}
	}
	if len(ev.ToolResultIDs) == 0 {
		ev.Skip = true
	}
}

// resultTextReportsNonZeroExit best-effort-sniffs a tool result's text for an
// embedded exit_code field. Verified live: a real bash tool_result_batch
// entry's text is literally the same JSON chunk the underlying task's own
// "output" event carries — {"chunk_id":...,"command":...,"exit_code":0,
// "terminal_status":"completed","output":...} — confirmed by direct
// byte-for-byte comparison of the two in a captured session. No sample
// anywhere in the available corpus ever captured a NONZERO exit_code (every
// observed command succeeded, and the one non-"completed" tool_batch.effect
// outcome in the corpus was "cancelled", not a failure) — so whether a real
// command failure reaches muse's tool result text in exactly this shape, and
// whether every non-bash tool reports failure the same way at all, is
// UNVERIFIED. Returns false for any text that doesn't parse as this exact
// shape, which is the safe default: an unrecognized shape must never be read
// as a failure.
func resultTextReportsNonZeroExit(text string) bool {
	if !strings.Contains(text, `"exit_code"`) {
		return false
	}
	var chunk struct {
		ExitCode *int `json:"exit_code"`
	}
	if err := json.Unmarshal([]byte(text), &chunk); err != nil {
		return false
	}
	return chunk.ExitCode != nil && *chunk.ExitCode != 0
}

// parseTodoSnapshotUpdated folds muse's write_todos tool into
// TaskCreate/TaskUpdate deltas via the shared tailer.TodoReconciler — the
// same mechanism opencode's appendTodowriteDeltas and gemini-cli's
// appendWriteTodosDeltas use for their own full-snapshot-replace todo tools
// (todo_reconciler.go's own doc names all three as the intended callers).
//
// event.items[] is the whole current list re-sent every call — verified live
// (~/.local/share/muse/sessions, session
// 01a09c47-506a-7763-b82a-9ab89a9e195a/session.jsonl, 4 revisions): each item
// is {"text":..., "status":...} with no stable id, so items are keyed by
// their literal text, same as opencode's `content` key. status is spelled
// "pending"/"in_progress"/"completed" in every one of those revisions —
// exactly tailer.TaskStatusPending/InProgress/Completed's own vocabulary —
// so it is passed straight through with no remapping.
//
// EventType is deliberately a value that matches none of the strings
// session.SessionMetrics.IsAgentDone treats as a turn boundary ("turn_done",
// "assistant", "assistant_output"): muse's own turn boundary is exclusively
// kind:"run" event.kind:"terminal" (parseRunTerminal), and this is pure
// mid-turn task-list bookkeeping that must never itself look like the turn
// ending, even when it happens to be the last line a scan pass reads.
func (p *Parser) parseTodoSnapshotUpdated(event map[string]any, ev *tailer.ParsedEvent) {
	rawItems, _ := event["items"].([]any)
	todos := make([]tailer.Todo, 0, len(rawItems))
	for _, ri := range rawItems {
		item, ok := ri.(map[string]any)
		if !ok {
			continue
		}
		text := str(item, "text")
		if text == "" {
			continue
		}
		todos = append(todos, tailer.Todo{Key: text, Status: str(item, "status")})
	}
	if len(todos) == 0 {
		ev.Skip = true
		return
	}
	ev.EventType = "task_snapshot"
	p.todos.Reconcile(todos, ev)
}
