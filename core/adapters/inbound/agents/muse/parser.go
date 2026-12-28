package muse

import (
	"time"

	"irrlicht/core/pkg/tailer"
)

// Stage 2 of the adapter (issue #1960): the real session.jsonl parser.
// Records are payload_type-discriminated envelopes; the interesting ones
// wrap a "runtime.session" envelope whose own payload.kind ("run", "task",
// "approval") further discriminates, and payload.event.kind discriminates a
// third level for "run" and "approval". All shapes below are quoted from
// live captures under ~/.local/share/muse/sessions/ on this machine
// (muse-format-spec.md), cross-checked directly against the raw JSONL a
// second time while writing this file — every payload_type/event.kind named
// here was read off a real record, not inferred from the spec doc alone.
//
// # The retained_frame structural trap
//
// Most lines are one flat record. Some lines are instead an OUTER FRAME that
// batches several inner records, each independently JSON-encoded a second
// time as a "record_json" string:
//
//	{"retained_frame":"session_permission_transaction","frame_schema_version":1,
//	 "outer_log_ordinal":1,"transaction_id":"...",
//	 "children":[{"child_index":0,"record_json":"{...}"},{"child_index":1,"record_json":"{...}"}]}
//
// agent.LineParser is a ONE-EVENT-PER-LINE contract
// (core/domain/agent/file_parser.go) and the tailer applies exactly one
// ParsedEvent per parseTranscriptLine call (core/pkg/tailer/tailer_scan.go), so a
// multi-record line has to fold into a single verdict. ParseLine does this by
// decoding each child and routing it through decodeAndRoute — the SAME
// dispatcher an ordinary top-level line uses — then merging the per-child
// results with mergeChildEvents. This means a retained_frame's children are
// never silently dropped: whatever decodeAndRoute would do with a child's
// record as a top-level line is exactly what happens to it here too.
//
// Verified against every retained_frame in a local 16-session corpus (43
// occurrences, including nested subagent copies, via a recursive scan of
// every session.jsonl under ~/.local/share/muse/sessions): the frame is
// ALWAYS named "session_permission_transaction", ALWAYS carries exactly 2
// children in the same order — runtime.session.permission_format_declared
// then runtime.session.permission_profile_committed — and ALWAYS sits at
// outer_log_ordinal 1 (the very first line of the stream). Both inner
// payload types are permission-PROFILE bookkeeping (which filesystem/network
// rules and approval mode apply to the session), carry no run/task/approval
// content, and are unhandled by route() below (its default arm), so in
// every observed case the merged result is Skip=true with zero deltas. The
// code does not special-case that outcome, though — a future muse release
// that ever nests something else inside a retained_frame (or uses a
// different frame name this corpus never produced) still gets parsed.
//
// # Tool-call tracking: assistant_tool_calls_committed / tool_result_batch_committed
//
// The task/tool_batch.effect.* families (kind:"task" proposed/accepted/
// started/side_effect_intent/status/output/completed/..., plus the top-level
// tool_batch.effect.started/terminal payload_types) describe the SAME tool
// calls as a lower-level "effect execution" view, correlated by the identical
// call_id. Direct inspection of real captures found a materially SIMPLER,
// equally authoritative pairing living directly under kind:"run":
// assistant_tool_calls_committed (event.tool_calls[].call_id/name — opens)
// and tool_result_batch_committed (event.results[].tool_call_id — closes).
// This parser uses ONLY that pair for ToolUses/ToolResultIDs. Also wiring
// task/tool_batch.effect.* would track the identical call_id twice from two
// parallel views of one lifecycle — harmless in itself (the tailer's
// openToolCalls is an idempotent id-keyed map) but pure duplication with no
// additional signal, since tool_batch.effect.terminal's outcome.kind never
// showed a genuine "failed" example in this corpus (489 "completed", 1
// "cancelled" — see IsError in parser_content.go) and side_effect_intent's
// policy_decision is not needed either: kind:"approval" already reports
// blocking directly.
//
// FOLLOW-UP (issue #1960's 3-3_background-process fix): the "pure
// duplication, no additional signal" conclusion above was reached by scanning
// the OUTER outcome.kind field only ("completed"/"cancelled") and is correct
// for THAT field. It does not extend to outcome.task_completion.kind, a
// DIFFERENT field nested one level deeper inside tool_batch.effect.terminal's
// same record, which the scan above never examined. A corpus-wide scan (527
// tool_batch.effect.terminal records under ~/.local/share/muse/sessions on
// this machine) found task_completion.kind is "terminal" (399, ordinary
// synchronous close) or "complete" (126, a simpler synchronous-close shape
// some tool kinds use) in every case but one, where it is "pending" — the
// tool call returned but its task_id keeps running as a detached background
// process, muse's own equivalent of Claude Code's Bash tool_result "Command
// running in background with ID: …" text. parseToolBatchEffectTerminal reads
// ONLY this one nested field for exactly that "pending" signal — a narrow,
// additive carve-out, not a re-wiring of the family this doc still argues
// against above.
//
// # Waiting: kind:"approval" only, not approval_wait.effect.*
//
// approval_wait.effect.started/terminal pair 1:1 with kind:"approval"
// "requested"/"decision_applied" on the identical pending_action_id in every
// example found (format-spec §5) — a second, lower-level view of the same
// open/close, the same relationship as the tool-call pair above. Only the
// "runtime.session"/"approval" family is used here, since "requested" alone
// (unlike approval_wait.effect.started) also carries tool_name for context.
//
// # requested's presentation_phase: not every "requested" is the user's wait (issue #1978)
//
// "requested" carries a presentation_phase field this parser used to ignore
// entirely, opening a user-visible permission prompt unconditionally. A
// corpus scan of every top-level session.jsonl under
// ~/.local/share/muse/sessions on this machine (148 files, subagent nested
// copies excluded — those are the SAME approval records folded into the
// parent session, see the "Resolved (issue #1960 stage 3)" section below)
// found presentation_phase takes exactly two values: "automated_reviewing"
// (68 occurrences) — muse's own ":auto-review" LLM judge decides first, no
// user involved yet — and "human_pending" (9 occurrences) — the user must
// decide right now, the case this parser always assumed. Reading the
// reporter's own already-on-disk session (no live drive) measured the
// practical cost from its recorded_at stamps:
// requested{automated_reviewing} at seq 1157, automated_review_started one
// line later, then 18.73s before automated_review_completed{status:
// escalated} — 18.73s the LLM judge was still deciding, wrongly reported as
// waiting, followed by a genuine 22.16s of the user's own wait before
// decision_applied at seq 1269. parseApprovalRequested now reads
// presentation_phase: "automated_reviewing" opens nothing (the judge is
// deciding, not the user); "human_pending" opens exactly as before; a
// missing or any future unrecognized value also opens, fail-safe — a wait
// this parser cannot classify is shown as waiting rather than hidden.
//
// automated_review_completed carries the judge's own verdict and is no
// longer unconditional bookkeeping either: parseApprovalReviewCompleted
// re-opens the prompt when the review did NOT cleanly auto-approve — any of
// status != "approved", timed_out true, or a present, non-null failure. A
// clean auto-approval (status "approved", timed_out false, failure
// absent/null) stays Skip=true, exactly as every automated_review_completed
// record was treated before this fix. automated_review_started and
// stage_requirement_resolved remain pure bookkeeping either way — see
// parseApprovalEvent's default branch.
//
// # Why presentation_phase is an identity, not a heuristic
//
// The same corpus scan pairs each "requested" with its own
// decision_applied.decision_source.kind — muse's own record of WHO decided.
// The two agree:
//
//	requested.presentation_phase   decision_source.kind    n
//	automated_reviewing            llm_judge               62
//	human_pending                  human_approval           9
//	automated_reviewing            human_approval           4
//	automated_reviewing            (never closed in-file)   2
//
// "human_pending" resolved to a human in 9 of 9 and never once to the judge,
// so opening on it is right in every observed case. The 4 rows where an
// "automated_reviewing" request did reach a human are the ones the re-open
// branch above exists for — and it covers all 4: each emits an
// automated_review_completed whose outcome is not a clean auto-approval
// (three status "escalated", one status "timed_out" carrying timed_out true
// AND a non-null failure). So status is not always "escalated" when a human
// is needed, which is why the check is status != "approved" rather than an
// equality test against "escalated", and why timed_out and failure are
// checked at all rather than assumed redundant.
//
// Net effect measured over the same 148 files: 67 windows totalling 865.3s
// (median 8.19s, max 90.01s) stop being reported as waiting, every one of
// them longer than services.activityDebounceWindow (2s) and therefore
// certainly visible before this fix; the 9 genuine human waits are
// untouched; no observed user prompt is hidden.
//
// # Resolved (issue #1960 stage 3): stage 2's original worry here read
//
// This section used to state, correctly at the time, that every single
// kind:"approval" record found in this corpus (all 11 occurrences) lived in
// a file with ZERO run/task content — the "top-level approval-only shadow"
// adapter.go documents — and that sessionIDFromPath's suppression of that
// shadow (as it worked then) meant the approval mapping (parser_approvals.go),
// though correctly implemented, never actually reached the daemon's watcher.
// That was a real, measured gap, not a false alarm: direct comparison confirmed
// the nested <parent>/subagent/<id>/session.jsonl copy carries none of those
// 11 approval records either — the two files are disjoint, not duplicates.
// sessionIDFromPath and parentSessionIDFromPath (adapter.go) were narrowed
// to stop discarding the shadow and instead fold it into the SAME session
// the nested copy already establishes, so the approval mapping now does reach
// the watcher — see adapter.go's doc for the fix and the ordering
// evidence that makes it safe. Separately, a live-driven probe on this
// machine confirmed a session's OWN top-level session.jsonl (never anyone's
// subagent, so never shadowed) carries its approval events directly and
// unconditionally — a real tool-approval prompt, triggered live, produced
// requested/automated_review_started/automated_review_completed/
// decision_applied inline in that session's own file, no shadow involved.
// So this path was never broken for a plain top-level session; the gap was
// specific to a SUBAGENT's own approval-wait, and only while the shadow was
// suppressed.
//
// # Token accounting: model_completed only, not goal_usage_attribution
//
// kind:"run" carries token usage twice per LLM call: event.kind
// "model_completed" (usage + the calling model) and "goal_usage_attribution"
// (the SAME usage re-emitted with ownership/attribution metadata, e.g. main
// vs. subagent). Direct comparison of paired real records (same run_id,
// adjacent sequence numbers) confirmed the usage numbers are byte-identical
// between the two events every time checked. goal_usage_attribution also
// never carries a model id, so it can't stand alone as a pricing source
// either way. This parser accumulates ONLY model_completed and marks
// goal_usage_attribution Skip=true with no Contribution, so the two are never
// both counted.
type Parser struct {
	// todos reconciles muse's write_todos snapshots (event.kind
	// "todo_snapshot_updated") into task-progress deltas — the same
	// full-snapshot-replace shape and reconciler opencode's todowrite and
	// gemini-cli's write_todos already use. See parseTodoSnapshotUpdated.
	todos tailer.TodoReconciler
	// lastErrorClass is the error_class from the most recent
	// run_fatal_error_classified event not yet consumed by a
	// terminal:"failed" event in the SAME run. Verified live: a captured
	// run_fatal_error_classified{"error_class":"config_error"} sits exactly
	// one line before that run's own terminal{"terminal":"failed",
	// "reason":"invalid run configuration: provider does not support base
	// instructions"} in four separate subagent transcripts. Not every
	// failure has one, though — the corpus's other real failure (terminal
	// reason "model stream idle timeout after 30000ms") is preceded by
	// task{"kind":"timed_out"}, no run_fatal_error_classified at all — so
	// parseRunTerminal falls back to a generic class when this is empty.
	// Reset on "started" too, so a stale class from an earlier run in the
	// same multi-turn session file can never attach to a later run's
	// failure.
	lastErrorClass string
}

// payload_type values this parser reads directly (top-level line field, or
// an inner record's own field once unwrapped from a retained_frame).
const (
	payloadTypeSession                   = "runtime.session"
	payloadTypeMetadata                  = "runtime.session.metadata"
	payloadTypeRouteFacts                = "runtime.session.route_facts"
	payloadTypeRunModelConfigured        = "run.model.configured"
	payloadTypeModelReconfigureCompleted = "runtime.model_reconfigure.completed"
	payloadTypeSessionEnd                = "session.end"
	payloadTypeCommandInvoked            = "command.invoked"
	// payloadTypeToolBatchEffectTerminal is the ONLY tool_batch.effect.*
	// family member this parser reads, and only for one nested field — see
	// the package doc's FOLLOW-UP note and parseToolBatchEffectTerminal.
	payloadTypeToolBatchEffectTerminal = "tool_batch.effect.terminal"
)

// payload.kind values carried under the "runtime.session" envelope.
const (
	sessionKindRun      = "run"
	sessionKindApproval = "approval"
	sessionKindTask     = "task"
)

// payload.event.kind / event.details.phase / facet.kind values read under
// sessionKindTask — narrowly, for the provider-retry shape only. See
// parseTaskEvent and parseTaskStatus.
const (
	taskEventStatus                = "status"
	taskStatusPhaseRetryScheduled  = "retry_scheduled"
	taskStatusFacetExternalAttempt = "external_attempt"
)

// payload.event.kind values under sessionKindRun.
const (
	runEventStarted              = "started"
	runEventTerminal             = "terminal"
	runEventModelCompleted       = "model_completed"
	runEventGoalUsageAttribution = "goal_usage_attribution"
	runEventAssistantMessage     = "assistant_message_committed"
	runEventAssistantToolCalls   = "assistant_tool_calls_committed"
	runEventToolResultBatch      = "tool_result_batch_committed"
	runEventFatalErrorClassified = "run_fatal_error_classified"
	runEventTodoSnapshotUpdated  = "todo_snapshot_updated"
	runEventInboxItemQueued      = "inbox_item_queued"
)

// task_completion.kind values nested inside
// tool_batch.effect.terminal's payload.record.outcome (see
// payloadTypeToolBatchEffectTerminal and parseToolBatchEffectTerminal).
const taskCompletionPending = "pending"

// event.source.source values on a kind:"run" event.kind:"inbox_item_queued"
// record (see parseInboxItemQueued). Live-confirmed
// (~/.local/share/muse/sessions, this machine): "subagent_result" and
// "user_steer" also occur and are deliberately left unhandled — only a
// background-task termination notice changes BackgroundProcessCount.
const inboxSourceBackgroundTaskTerminal = "background_task_terminal"

// payload.event.terminal values (only meaningful on runEventTerminal).
const (
	terminalCompleted = "completed"
	terminalFailed    = "failed"
	terminalCancelled = "cancelled"
)

// payload.event.kind values under sessionKindApproval.
const (
	approvalRequested       = "requested"
	approvalDecisionApplied = "decision_applied"
	approvalReviewCompleted = "automated_review_completed"
)

// requested's presentation_phase values (issue #1978) — see the "requested's
// presentation_phase" doc section above.
const (
	presentationPhaseAutomatedReviewing = "automated_reviewing"
)

// automated_review_completed's own clean-approval status value (issue
// #1978) — see the same doc section.
const approvalReviewStatusApproved = "approved"

// ParseLine implements agent.LineParser.
func (p *Parser) ParseLine(raw map[string]any) *tailer.ParsedEvent {
	if _, ok := raw["retained_frame"]; ok {
		return p.parseRetainedFrame(raw)
	}
	return p.decodeAndRoute(raw)
}

// decodeAndRoute is the single per-record dispatcher shared by ParseLine (for
// an ordinary top-level line) and parseRetainedFrame (for each of a frame's
// children), so a record nested inside a retained_frame is interpreted
// identically to the same record appearing on its own line.
func (p *Parser) decodeAndRoute(raw map[string]any) *tailer.ParsedEvent {
	payloadType, _ := raw["payload_type"].(string)
	if payloadType == "" {
		return &tailer.ParsedEvent{Skip: true}
	}
	ev := &tailer.ParsedEvent{Timestamp: parseRecordedAt(raw)}
	payload, _ := raw["payload"].(map[string]any)
	p.route(payloadType, payload, ev)
	return ev
}

// route dispatches on the record's top-level payload_type.
func (p *Parser) route(payloadType string, payload map[string]any, ev *tailer.ParsedEvent) {
	switch payloadType {
	case payloadTypeSession:
		p.parseSessionEnvelope(payload, ev)
	case payloadTypeMetadata:
		parseMetadata(payload, ev)
	case payloadTypeRouteFacts:
		parseRouteFacts(payload, ev)
	case payloadTypeRunModelConfigured:
		parseRunModelConfigured(payload, ev)
	case payloadTypeModelReconfigureCompleted:
		parseModelReconfigure(payload, ev)
	case payloadTypeSessionEnd:
		// session.end (format-spec §8): a clean /exit or a captured
		// exit_reason, never written at all on SIGKILL. No transcript-state
		// signal is derived from it — process liveness (DiscoverPID finding
		// no running process) is what the daemon already uses to notice a
		// session ended, and treating this as "activity" would be wrong for
		// a session that has genuinely finished.
		ev.Skip = true
	case payloadTypeCommandInvoked:
		// A slash command (/model, /usage, /exit — format-spec §10). /usage
		// leaves no other durable record at all (verified: 8 consecutive
		// invocations in one real session produced no other payload_type).
		// Bookkeeping, not a turn boundary.
		ev.Skip = true
	case payloadTypeToolBatchEffectTerminal:
		parseToolBatchEffectTerminal(payload, ev)
	default:
		// subagent.control.*, tool_batch.effect.started, approval_wait.effect.*,
		// runtime.session.task, runtime.retained_fact,
		// runtime.command_intake.*, session.login.completed,
		// session.opened.observed, session.startup_phases.observed,
		// session.workspace_branch.observed, runtime.user_intent.*,
		// session.name.changed, async.owner.attempt_admitted,
		// reminder.cleanup_effect.*, and any payload_type a future muse
		// release adds. See the package doc for why tool_batch.effect.* and
		// approval_wait.effect.* are deliberately not (otherwise) used even
		// though they exist — payloadTypeToolBatchEffectTerminal above is the
		// one narrow, documented exception.
		ev.Skip = true
	}
}

// parseSessionEnvelope dispatches on payload.kind for the "runtime.session"
// envelope.
func (p *Parser) parseSessionEnvelope(payload map[string]any, ev *tailer.ParsedEvent) {
	switch str(payload, "kind") {
	case sessionKindRun:
		p.parseRunEvent(payload, ev)
	case sessionKindApproval:
		p.parseApprovalEvent(payload, ev)
	case sessionKindTask:
		parseTaskEvent(payload, ev)
	default:
		// kind "agent_tree_initialized", any future kind.
		ev.Skip = true
	}
}

// parseRecordedAt reads a record's "recorded_at" stamp — Unix MICROSECONDS
// (verified: a captured value of 1789327863265453 divided by 1e6 lands on
// 2026-09-13, the day these sessions were recorded), falling back to the
// shared ParseTimestamp heuristics for a record without one.
func parseRecordedAt(raw map[string]any) time.Time {
	if v, ok := raw["recorded_at"].(float64); ok && v > 0 {
		return time.UnixMicro(int64(v))
	}
	return tailer.ParseTimestamp(raw)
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

// boolField reads a bool field from a decoded JSON object, returning false
// when the map is nil, the key is absent, or the value is not a bool.
func boolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}

// hasNonNilField reports whether key is present in m with a non-null JSON
// value. A missing key and an explicit JSON null are indistinguishable once
// decoded (both give the map lookup's zero value, nil), so this also covers
// "absent" — exactly the "present and non-null" check automated_review_
// completed's failure field needs (issue #1978).
func hasNonNilField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	return m[key] != nil
}

// i64 reads a numeric field from a decoded JSON object as int64
// (encoding/json decodes all JSON numbers to float64), returning 0 when
// absent, nil-map, or non-numeric.
func i64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	v, _ := m[key].(float64)
	return int64(v)
}

// nonNegative clamps a computed delta to zero.
func nonNegative(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
