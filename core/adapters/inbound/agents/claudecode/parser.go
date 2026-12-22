package claudecode

import (
	"regexp"
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/pkg/transcript"
)

// eventTypeAssistantStreaming is emitted for intermediate Claude Code assistant
// messages (thinking blocks, partial text) that should not trigger IsAgentDone().
const eventTypeAssistantStreaming = "assistant_streaming"

// xmlFieldTaskID is the <task-id> XML field name background-task markers
// carry in prompt/tool-result text.
const xmlFieldTaskID = "task-id"

// backgroundSpawnRe matches the output-path clause Claude Code writes in a
// `Bash` tool_result for either way a shell ends up backgrounded:
//
//   - a real `run_in_background: true` launch:
//     Command running in background with ID: bc1h56v8v. Output is being written to: /private/tmp/.../tasks/bc1h56v8v.output. You will be notified when it completes. To check interim output, use Read on that file path.
//   - the harness's own auto-background on the 120s foreground timeout (issue
//     #2028), a differently-worded sentence carrying the same clause:
//     Command did not complete within its 120s timeout and was moved to the background (ID: b5d7261fo). Output is being written to: /private/tmp/.../tasks/b5d7261fo.output. You will be notified when it completes. To check interim output, use Read on that file path.
//
// Group 1 is the output-file path. The background id is never read from this
// text — it comes only from the structured toolUseResult.backgroundTaskId
// (see backgroundTaskIDOf and collectToolResult's bgTaskID gate), which both
// shapes above set identically. Anchoring the regex on "Output is being
// written to:" rather than on either launch sentence lets one pattern cover
// both current shapes and survive a future wording change before the path,
// as long as that clause and the structured id stay put. See issue #445.
//
// The path is a single whitespace-delimited token, but Claude writes it
// mid-sentence ("…output. You will be notified…"), so `(\S+)` captures the
// sentence-ending period as a trailing ".". collectToolResult strips that one
// trailing period; leaving it in yields a non-existent "…output." path on which
// the daemon's lsof liveness probe finds no writer, wrongly settling a
// still-running background session to `ready`. Matching the whole token (rather
// than anchoring on a `.output` suffix) keeps detection working even if Claude
// ever names the file differently.
var backgroundSpawnRe = regexp.MustCompile(`Output is being written to:\s+(\S+)`)

// monitorLaunchPrefix is the text Claude Code writes at the start of a
// Monitor tool_result when a Monitor background task starts:
//
//	Monitor started (task bhqmawaqk, timeout 1500000ms). You will be notified on each event. Keep working — do not poll or sleep. Events may arrive while you are waiting for the user — an event is not their reply.
//
// Gates registration the same way backgroundSpawnRe gates a Bash launch:
// monitorLaunchOf's structured `toolUseResult.taskId` is necessary but not
// sufficient on its own — collectToolResult also requires this prefix so an
// unrelated tool_result cannot fabricate an entry merely by carrying a
// same-shaped toolUseResult. See issue #1982.
const monitorLaunchPrefix = "Monitor started (task "

// Parser implements tailer.TranscriptParser for Claude Code transcripts.
// Claude Code events use top-level "type" fields ("user", "assistant", "system")
// and embed tool calls inside message.content[] arrays.
//
// The parser is stateful: it tracks the last requestId to deduplicate streaming
// events within one API turn and expose the pending contribution to the tailer.
type Parser struct {
	// Cost deduplication state: Claude Code emits multiple streaming events with
	// the same requestId per turn (partial output, then final with full tokens).
	// We keep the latest usage for the current requestId as pendingContrib;
	// when the requestId changes we emit it as a completed Contribution.
	lastRequestID  string
	pendingContrib *tailer.PerTurnContribution
}

// ParseLine parses a Claude Code JSONL line into a normalized ParsedEvent.
func (p *Parser) ParseLine(raw map[string]interface{}) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{
		Timestamp: tailer.ParseTimestamp(raw),
	}
	if cwd := transcript.ExtractCWDFromLine(raw); cwd != "" {
		ev.CWD = cwd
	}
	// The Claude Code CLI stamps its own version on every user/assistant line
	// (e.g. "2.1.186"). Read it before the early-return paths so it is captured
	// even from system/user events. The tailer keeps the first non-empty value.
	if v, ok := raw["version"].(string); ok {
		ev.AgentVersion = v
	}

	eventType := resolveEventType(raw)

	if handleEarlyReturn(eventType, raw, ev) {
		return ev
	}

	ev.ModelName, ev.ContextWindow = extractClaudeCodeModel(raw)
	ev.Tokens = extractClaudeCodeTokens(raw)
	p.applyRequestIDContribution(raw, ev)

	eventType = resolveAssistantStreaming(raw, eventType)

	if !isClaudeCodeMessageEvent(eventType) {
		ev.Skip = true
		return ev
	}
	ev.EventType = eventType

	askUserQuestion := scanMessageContent(raw, ev)
	applyAssistantText(raw, ev, eventType, askUserQuestion)
	// The second of claudecode's two failure shapes (#1799): a terminal API
	// error arrives as an ordinary assistant message, so it reaches here rather
	// than handleSystemEvent. Gated on the flag's VALUE — see terminalAPIError.
	ev.SessionError = terminalAPIError(raw)
	return ev
}

// resolveEventType reads the event discriminator, falling back to field shape
// for legacy transcript flavours that don't set "type" explicitly.
func resolveEventType(raw map[string]interface{}) string {
	if et, ok := raw["type"].(string); ok {
		return et
	}
	if _, ok := raw["user_input"]; ok {
		return "user_message"
	}
	if _, ok := raw["assistant_output"]; ok {
		return "assistant_message"
	}
	if _, ok := raw["tool_call"]; ok {
		return "tool_call"
	}
	return "unknown"
}

// handleEarlyReturn processes event types that never reach the message-content
// pipeline (system/turn_done, user meta/interrupts, permission-mode, session
// titles). Returns true when the caller should return ev immediately.
func handleEarlyReturn(eventType string, raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	switch eventType {
	case "system":
		handleSystemEvent(raw, ev)
		return true
	case "user":
		return handleUserEvent(raw, ev)
	case "permission-mode":
		if mode, ok := raw["permissionMode"].(string); ok {
			ev.PermissionMode = mode
		}
		ev.Skip = true
		return true
	case "custom-title":
		readSessionTitle(raw, "customTitle", true, ev)
		return true
	case "ai-title":
		readSessionTitle(raw, "aiTitle", false, ev)
		return true
	case "attachment":
		handleAttachmentEvent(raw, ev)
		return true
	}
	return false
}

// readSessionTitle reads a session-title record (issue #2210) onto ev:
//
//	{"type":"custom-title","customTitle":"…","sessionId":"…"}  — a title set for the session
//	{"type":"ai-title","aiTitle":"…","sessionId":"…"}          — Claude Code's generated title
//
// A custom-title is not only a /rename. The CLI writes one for /rename (seen
// on 2.1.348 for #2210), and Claude Desktop writes one on its own: 21 of the
// 24 committed recordings carrying one are Desktop sessions with no /rename
// (`rg -l '"type":"custom-title"' replaydata/agents/claudecode`, then each
// file's "entrypoint"). Neither record carries a timestamp, so the tailer
// decides by file order. The event is always skipped: a title is never turn
// activity.
func readSessionTitle(raw map[string]interface{}, key string, custom bool, ev *tailer.ParsedEvent) {
	ev.Skip = true
	if text, _ := raw[key].(string); text != "" {
		ev.SessionTitle = &tailer.SessionTitle{Text: text, Custom: custom}
	}
}

// handleAttachmentEvent extracts task_reminder snapshots into ev.TaskSnapshot
// and skips the event from the message-content pipeline. Other attachment
// kinds are ignored. The reminder is Claude Code's authoritative view of which
// task IDs it's currently tracking; the tailer uses it to reconcile drift
// from stale TaskUpdate deltas that never get a `completed` follow-up
// (issue #282).
func handleAttachmentEvent(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	ev.Skip = true
	att, ok := raw["attachment"].(map[string]interface{})
	if !ok {
		return
	}
	kind, _ := att["type"].(string)
	cmdMode, _ := att["commandMode"].(string)
	// A queued_command "task-notification" attachment carries a
	// <task-notification> XML blob — the headless-shape sibling of the
	// origin.kind task-notification in handleTaskNotification. A terminal one
	// ends a tracked Bash background process by its <task-id>. See issue #445.
	if kind == "queued_command" || cmdMode == "task-notification" {
		recordTerminatedQueuedCommand(att, ev)
		return
	}
	if kind != "task_reminder" {
		return
	}
	contentArr, ok := att["content"].([]interface{})
	if !ok {
		// Defensive: an absent content field is not a snapshot. An explicit
		// `content: []` decodes to a non-nil empty slice and DOES count
		// (Claude is telling us nothing is active).
		return
	}
	snap := buildTaskSnapshot(contentArr)
	ev.TaskSnapshot = &snap
}

// recordTerminatedQueuedCommand extracts a terminated background-task id from
// a queued_command / task-notification attachment's prompt text, appending it
// to ev when found. See issue #445.
func recordTerminatedQueuedCommand(att map[string]interface{}, ev *tailer.ParsedEvent) {
	if prompt, _ := att["prompt"].(string); prompt != "" {
		if id := extractXMLField(prompt, xmlFieldTaskID); id != "" && backgroundStatusTerminated(prompt) {
			ev.TerminatedBackgroundTaskIDs = append(ev.TerminatedBackgroundTaskIDs, id)
		}
	}
}

// buildTaskSnapshot converts a task_reminder attachment's content array into
// TaskSnapshotEntry values, skipping malformed or id-less entries.
func buildTaskSnapshot(contentArr []interface{}) []tailer.TaskSnapshotEntry {
	snap := make([]tailer.TaskSnapshotEntry, 0, len(contentArr))
	for _, item := range contentArr {
		entry, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		id, _ := entry["id"].(string)
		if id == "" {
			continue
		}
		subject, _ := entry["subject"].(string)
		activeForm, _ := entry["activeForm"].(string)
		status, _ := entry["status"].(string)
		snap = append(snap, tailer.TaskSnapshotEntry{
			ID:         id,
			Subject:    subject,
			ActiveForm: activeForm,
			Status:     status,
		})
	}
	return snap
}

// handleSystemEvent maps turn_duration / stop_hook_summary and the manual
// compact_boundary subtypes to turn_done; everything else is skipped.
//
// The skip branch covers purely informational subtypes that Claude Code
// writes after a turn has already ended — most notably `away_summary`,
// the idle recap emitted ~3 minutes after end_turn. These must NOT be
// promoted to turn_done: they describe what happened, they aren't a turn
// completion themselves. The tailer's per-pass NoSubstantiveActivity flag
// then lets the detector ignore the resulting mtime touch (issue #329).
// away_summary's content is still worth reading, though (issue #979) — it's
// extracted onto ev.AwaySummary as a passive upgrade for the surfaced waiting
// headline, even though the event itself keeps skipping the turn-done path.
//
// A manual /compact is the exception: its compact_boundary replaces the
// context and definitively ends the prior turn — even one stranded mid
// tool-use with no turn_done of its own. Promoting it to turn_done sweeps any
// lingering open tool call so the session releases working → ready (#656), and
// flags IsManualCompactBoundary so the detector can clear its force-working
// hold (#657). Auto-compaction fires mid-turn and continues, so it stays
// skipped — promoting it would emit a spurious ready-blip.
func handleSystemEvent(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	switch subtype, _ := raw["subtype"].(string); subtype {
	case "turn_duration", "stop_hook_summary":
		ev.EventType = "turn_done"
		applyPendingBackgroundAgentCount(raw, ev, subtype)
		return
	case "compact_boundary":
		if isManualCompactBoundary(raw) {
			ev.EventType = "turn_done"
			ev.IsManualCompactBoundary = true
			return
		}
	case "away_summary":
		applyAwaySummary(raw, ev)
	case "agents_killed":
		// Still skipped below: it is not a turn boundary. Ctrl+C writes it
		// only when no turn is running, and the ctrl+x ctrl+k chord's handler
		// checks no turn state in Claude Code 2.1.283's source, so it can
		// come mid-turn. See BackgroundAgentsKilled for what it does say.
		ev.BackgroundAgentsKilled = true
	case systemSubtypeAPIError:
		// Still skipped below — an api_error is not a turn boundary and must
		// not be promoted to one — but the failure it describes is read off it
		// first (#1799). The tailer folds SessionError in applyMetadata, which
		// runs on the skipped path too; that is the whole reason the fold lives
		// there rather than in processParsedEvent.
		ev.SessionError = apiErrorFromSystemEvent(raw)
	}
	ev.Skip = true
}

// isManualCompactBoundary reports whether a compact_boundary event describes a
// user-invoked /compact rather than an automatic mid-turn compaction. Only the
// manual one ends the prior turn; see handleSystemEvent.
func isManualCompactBoundary(raw map[string]interface{}) bool {
	meta, ok := raw["compactMetadata"].(map[string]interface{})
	if !ok {
		return false
	}
	trigger, _ := meta["trigger"].(string)
	return trigger == "manual"
}

// applyAwaySummary extracts an away_summary's recap text onto ev (#979). The
// event itself stays skipped — see handleSystemEvent for why it must never be
// promoted to a turn boundary.
func applyAwaySummary(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	content, ok := raw["content"].(string)
	if !ok {
		return
	}
	if text := strings.TrimSpace(content); text != "" {
		ev.AwaySummary = &tailer.AwaySummary{Text: text, ObservedAt: ev.Timestamp.Unix()}
	}
}

// applyPendingBackgroundAgentCount reads Claude Code's background-agent count
// off a turn-boundary event onto ev, resolving what an *absent* field means —
// which differs by subtype, and is the whole point of this function.
//
// On turn_duration, absence means zero. Claude Code serializes the count with
// omitempty: zero is written as absence, never as an explicit 0 (verified
// across 1,698 turn_duration lines — the value 0 never appears, and the same
// CC version emits the field only when it is > 0). A turn_duration is an
// authoritative end-of-turn snapshot, so absence is a real "none pending"
// verdict and is normalized to an explicit 0 — otherwise the tailer's sticky
// counter can never fall back to 0 and the #1037 hold never releases.
//
// On stop_hook_summary, absence means nothing at all: it shares the turn_done
// branch but never carries the field (0 of 88 observed lines). Leaving the
// pointer nil keeps the tailer's last known count intact; normalizing it to 0
// here would clobber a live count on every stop-hook event and re-open #1036.
//
// See issue #1076.
func applyPendingBackgroundAgentCount(raw map[string]interface{}, ev *tailer.ParsedEvent, subtype string) {
	if v, ok := raw["pendingBackgroundAgentCount"].(float64); ok {
		n := int(v)
		ev.PendingBackgroundAgentCount = &n
		return
	}
	if subtype == "turn_duration" {
		n := 0
		ev.PendingBackgroundAgentCount = &n
	}
}

// handleUserEvent handles the user event variants that should short-circuit
// the parser (isMeta, compact summary, task-notification, local-command
// wrappers). Returns true when caller should return ev immediately.
// Interrupts are recorded on ev but do NOT short-circuit.
func handleUserEvent(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	if isMeta, ok := raw["isMeta"].(bool); ok && isMeta {
		ev.Skip = true
		// Most isMeta lines are ordinary noise the pipeline must ignore
		// (Stop-hook feedback, local-command caveats, tool results — #1858's
		// census found 19 of these in the catalog, none carrying an origin at
		// all). Two shapes are different: Claude Code's own resume of a
		// stalled or failed session, carried on this SAME isMeta:true line
		// rather than a typed prompt. See isAgentResumeOrigin.
		ev.IsAgentResume = isAgentResumeOrigin(raw)
		return true
	}
	// The synthetic continuation summary written when the conversation is
	// compacted ("This session is being continued from a previous
	// conversation…") is not a real user turn. A manual /compact writes it
	// with no assistant event or turn_done following, so letting it through
	// flipped ready → working with nothing to transition back (issue #641).
	if isCompact, ok := raw["isCompactSummary"].(bool); ok && isCompact {
		ev.Skip = true
		return true
	}
	if handleTaskNotification(raw, ev) {
		return true
	}
	msg, ok := raw["message"].(map[string]interface{})
	if !ok {
		return false
	}
	if isLocalCommandContent(msg) {
		ev.Skip = true
		return true
	}
	recordUserInterruptFlags(msg, ev)
	return false
}

// originKind reads a transcript line's `origin.kind` string, or "" when the
// line carries no origin object at all (most lines) or a malformed one.
// Shared by every origin.kind-keyed check in this file (isAgentResumeOrigin,
// handleTaskNotification) so the two-level type assertion over `raw` is
// written once rather than once per caller.
func originKind(raw map[string]interface{}) string {
	origin, ok := raw["origin"].(map[string]interface{})
	if !ok {
		return ""
	}
	kind, _ := origin["kind"].(string)
	return kind
}

// isAgentResumeOrigin reports whether an isMeta:true user line's origin.kind
// is one of the two shapes Claude Code uses to resume a stalled or failed
// session rather than to relay something the user typed (#1858):
//
//   - "auto-continuation" — the top-level session's own resume, written once
//     Claude Code detects the usage-limit reset it was waiting on. Zero
//     occurrences anywhere in the catalog before #1858's capture landed
//     (`find replaydata/agents/claudecode -name '*.jsonl' | xargs cat | jq
//     -rc 'select(.type=="user")|.origin.kind' | sort | uniq -c`), so
//     nothing exercises this kind for any other purpose today.
//   - "human" — the SAME wrapper Claude Code uses to inject "the user sent a
//     new message while you were working" for a genuine mid-turn
//     interjection. The recorded subagent resume in #1858 is delivered this
//     way instead of auto-continuation, and its transcript slice carries no
//     turn_duration/stop_hook_summary at all across the whole recovery, so a
//     rule keyed on turn boundaries alone cannot reach it. Because this kind
//     is not exclusive to a resume, the caller must never treat it as
//     equivalent to a real StartsNewUserTurn (ClearToolNames, task-estimate
//     reset, tool-call sweep) — see IsAgentResume's doc and
//     ClearedByAgentResume's phase gate, which is what keeps an ordinary
//     interjection from being misread as one.
func isAgentResumeOrigin(raw map[string]interface{}) bool {
	switch originKind(raw) {
	case "auto-continuation", "human":
		return true
	}
	return false
}

// handleTaskNotification captures subagent-completion signals from the parent
// transcript's task-notification events. Returns true when the event was a
// task-notification and the caller should skip its message content.
//
// OriginTaskNotification preserves the structural difference from the passive
// queued_command attachment handled above. The tailer uses it only when the
// notification terminates an entry in its background-process ledger; plain
// subagent notifications remain passive. See issues #134 and #1899.
func handleTaskNotification(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	if originKind(raw) != "task-notification" {
		return false
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if content, ok := msg["content"].(string); ok {
			ev.SubagentCompletions = append(ev.SubagentCompletions, tailer.SubagentCompletion{
				AgentID:   extractXMLField(content, xmlFieldTaskID),
				ToolUseID: extractXMLField(content, "tool-use-id"),
				Status:    extractXMLField(content, "status"),
			})
			// A terminal task-notification also ends a Bash background process
			// when its <task-id> matches a tracked backgroundTaskId — the
			// completion path orchestrated/SDK claude uses instead of a
			// BashOutput poll. Dropping a non-matching id (a subagent's) is a
			// harmless no-op in the tailer. See issue #445.
			if id := extractXMLField(content, xmlFieldTaskID); id != "" && backgroundStatusTerminated(content) {
				ev.TerminatedBackgroundTaskIDs = append(ev.TerminatedBackgroundTaskIDs, id)
			}
		}
	}
	ev.OriginTaskNotification = true
	ev.Skip = true
	return true
}

// isLocalCommandContent returns true when the user message is one of the
// shell-escape / command wrappers that Claude Code writes for /context,
// <bash-input>, etc. These don't represent real user turns.
func isLocalCommandContent(msg map[string]interface{}) bool {
	content, ok := msg["content"].(string)
	if !ok {
		return false
	}
	return strings.HasPrefix(content, "<local-command") ||
		strings.HasPrefix(content, "<command-name>") ||
		strings.HasPrefix(content, "<bash-input>") ||
		strings.HasPrefix(content, "<bash-stdout>")
}

// recordUserInterruptFlags scans a user message's content blocks for the two
// interrupt flavours (ESC cancel vs tool-use denial) and sets the matching
// flag on ev. Neither sets IsError — that's reserved for tool_result.is_error.
// See issue #102 Bug B and the follow-up split for the denial flicker.
func recordUserInterruptFlags(msg map[string]interface{}, ev *tailer.ParsedEvent) {
	contentArr, ok := msg["content"].([]interface{})
	if !ok {
		return
	}
	for _, item := range contentArr {
		block, ok := item.(map[string]interface{})
		if !ok || block["type"] != "text" {
			continue
		}
		text, ok := block["text"].(string)
		if !ok {
			continue
		}
		if strings.HasPrefix(text, "[Request interrupted by user for tool use") {
			ev.IsToolDenial = true
			return
		}
		if strings.HasPrefix(text, "[Request interrupted by user") {
			ev.IsUserInterrupt = true
			return
		}
	}
}

// applyRequestIDContribution implements the request-ID-scoped deduplication.
// Claude Code streams multiple events per API turn with the same requestId;
// only the final event carries authoritative token counts. We emit the prior
// turn's contribution once a new requestId arrives.
func (p *Parser) applyRequestIDContribution(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	reqID, ok := raw["requestId"].(string)
	if !ok || reqID == "" {
		return
	}
	ev.RequestID = reqID
	if reqID != p.lastRequestID {
		if p.lastRequestID != "" && p.pendingContrib != nil {
			ev.Contribution = p.pendingContrib
		}
		p.lastRequestID = reqID
		p.pendingContrib = nil
	}
	if ev.Tokens != nil {
		p.pendingContrib = extractAnthropicContribution(raw, ev.ModelName)
	}
}

// resolveAssistantStreaming downgrades an assistant event to the streaming
// marker when its stop_reason is not known-terminal, preventing IsAgentDone()
// from firing between tool calls. Uses an allow-list so unknown future stop
// reasons default to "assume streaming" — the safe side of Bug D (#102).
//
// Terminal stop_reasons: end_turn, stop_sequence, refusal, tool_use.
// Everything else (nil, max_tokens, pause_turn, unknown) maps to streaming.
func resolveAssistantStreaming(raw map[string]interface{}, eventType string) string {
	if eventType != "assistant" {
		return eventType
	}
	msg, ok := raw["message"].(map[string]interface{})
	if !ok {
		return eventType
	}
	stopReason, _ := msg["stop_reason"].(string)
	switch stopReason {
	case "end_turn", "stop_sequence", "refusal", "tool_use":
		return eventType
	default:
		return eventTypeAssistantStreaming
	}
}

// scanMessageContent walks message.content[] collecting tool_use / tool_result
// deltas onto ev. Returns the latest AskUserQuestion prompt text so the caller
// can surface it as the waiting-state header when no text block is present.
func scanMessageContent(raw map[string]interface{}, ev *tailer.ParsedEvent) string {
	msg, ok := raw["message"].(map[string]interface{})
	if !ok {
		return ""
	}
	contentArr, ok := msg["content"].([]interface{})
	if !ok {
		return ""
	}
	// Claude Code's authoritative marker that this tool_result is a Bash
	// run_in_background launch: a sibling `toolUseResult.backgroundTaskId`.
	// Gating spawn detection on this (rather than regexing arbitrary result
	// prose) prevents a foreground tool that merely echoes "running in
	// background with ID: …" from creating a phantom background process.
	// See issue #445.
	bgTaskID := backgroundTaskIDOf(raw)
	createdTaskID := createdTaskIDOf(raw)
	monitor := monitorLaunchOf(raw)
	recordAsyncAgentLaunch(raw, ev)
	var askUserQuestion string
	for _, item := range contentArr {
		block, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		switch block["type"] {
		case "tool_use":
			if q := handleToolUseBlock(block, ev); q != "" {
				askUserQuestion = q
			}
		case "tool_result":
			collectToolResult(block, ev, bgTaskID, createdTaskID, monitor)
		case "text":
			handleTextBlock(block, ev)
		}
	}
	return askUserQuestion
}

// handleToolUseBlock records a tool_use content block onto ev via
// collectToolUse and, for assistant events, scans the tool input for
// task-summary/question markers. The task-summary marker rides in the Bash
// tool's `description` (a tool_use input field), not in assistant prose —
// issue #617's mandatory-carrier instruction, since pre-tool-call text blocks
// can vanish. Scan the input so the summary is parsed from the transcript and
// survives replay, mirroring the hook path's scanToolInput. Assistant events
// only (a user echoing a marker must not feed it). ETA stays prose/hook-only,
// so apply only the summary. Returns the AskUserQuestion prompt text, if any.
func handleToolUseBlock(block map[string]interface{}, ev *tailer.ParsedEvent) string {
	askUserQuestion := collectToolUse(block, ev)
	if isAssistantEventType(ev.EventType) {
		if _, s, q := scanValueForMarkers(block["input"], ev.Timestamp); s != nil || q != nil {
			if s != nil {
				ev.TaskSummary = s
			}
			if q != nil {
				ev.TaskQuestion = q
			}
		}
	}
	return askUserQuestion
}

// handleTextBlock scans an assistant text content block for task-estimate,
// task-summary, and task-question markers riding in prose. Only assistant
// events qualify (a user pasting a marker must not feed the ETA). Scans the
// full block text — ev.AssistantText is tail-truncated to 200 runes and would
// lose early markers.
func handleTextBlock(block map[string]interface{}, ev *tailer.ParsedEvent) {
	if !isAssistantEventType(ev.EventType) {
		return
	}
	text, ok := block["text"].(string)
	if !ok {
		return
	}
	if est := tailer.ScanTaskEstimate(text, ev.Timestamp); est != nil {
		ev.TaskEstimate = est
	}
	if s := tailer.ScanTaskSummary(text, ev.Timestamp); s != nil {
		ev.TaskSummary = s
	}
	// The question marker rode end-of-turn prose (#759) until #1944 retired
	// the instruction block that asked for it — that carrier is the text the
	// user reads, and this surface renders it verbatim. Irrlicht no longer
	// asks any agent to emit it, so this scan is now a tolerance path only:
	// a live session still running a pre-#1944 ~/.claude/CLAUDE.md, and every
	// frozen replaydata transcript, still parse exactly as before.
	if q := tailer.ScanTaskQuestion(text, ev.Timestamp); q != nil {
		ev.TaskQuestion = q
	}
}

// collectToolUse records a tool_use block onto ev and extracts task/question
// metadata for the known Claude Code tool kinds. Returns the AskUserQuestion
// prompt text when this block was one.
func collectToolUse(block map[string]interface{}, ev *tailer.ParsedEvent) string {
	id, _ := block["id"].(string)
	name, _ := block["name"].(string)
	if name != "" {
		ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: id, Name: name})
	}
	input, _ := block["input"].(map[string]interface{})
	if input == nil {
		return ""
	}
	switch name {
	case "TaskCreate":
		recordTaskCreate(input, id, ev)
	case "TaskUpdate":
		recordTaskUpdate(input, ev)
	case "AskUserQuestion":
		return firstAskUserQuestionText(input)
	case "BashOutput":
		recordBashOutputPoll(input, id, ev)
	case "KillShell":
		recordKillShell(input, ev)
	}
	return ""
}

// recordTaskCreate appends a TaskOpCreate delta for a TaskCreate tool_use.
// The authoritative task ID only exists in the tool_result
// (`toolUseResult.task.id`); toolUseID carries the tool_use id so the tailer
// can pair the later assign_id delta with this create. See #615.
func recordTaskCreate(input map[string]interface{}, toolUseID string, ev *tailer.ParsedEvent) {
	subject, _ := input["subject"].(string)
	desc, _ := input["description"].(string)
	activeForm, _ := input["activeForm"].(string)
	ev.TaskDeltas = append(ev.TaskDeltas, tailer.TaskDelta{
		Op:          tailer.TaskOpCreate,
		Subject:     subject,
		Description: desc,
		ActiveForm:  activeForm,
		ToolUseID:   toolUseID,
	})
}

// recordTaskUpdate appends a TaskOpUpdate delta for a TaskUpdate tool_use.
func recordTaskUpdate(input map[string]interface{}, ev *tailer.ParsedEvent) {
	taskID, _ := input["taskId"].(string)
	status, _ := input["status"].(string)
	ev.TaskDeltas = append(ev.TaskDeltas, tailer.TaskDelta{
		Op:     tailer.TaskOpUpdate,
		ID:     taskID,
		Status: status,
	})
}

// firstAskUserQuestionText returns an AskUserQuestion tool_use's first
// question text, or "" if the input is malformed or has no questions.
func firstAskUserQuestionText(input map[string]interface{}) string {
	qs, ok := input["questions"].([]interface{})
	if !ok || len(qs) == 0 {
		return ""
	}
	q, ok := qs[0].(map[string]interface{})
	if !ok {
		return ""
	}
	text, _ := q["question"].(string)
	return text
}

// recordBashOutputPoll remembers the pairing between a BashOutput tool_use
// and the background process id it's polling, so a terminated status on the
// matching tool_result can be attributed to the right background process.
// See issue #445.
func recordBashOutputPoll(input map[string]interface{}, toolUseID string, ev *tailer.ParsedEvent) {
	if bashID := backgroundID(input); bashID != "" && toolUseID != "" {
		ev.BashOutputPolls = append(ev.BashOutputPolls, tailer.BashOutputPoll{
			ToolUseID: toolUseID,
			BashID:    bashID,
		})
	}
}

// recordKillShell records the explicit, single-event termination of a
// background process.
func recordKillShell(input map[string]interface{}, ev *tailer.ParsedEvent) {
	if bashID := backgroundID(input); bashID != "" {
		ev.KilledShellIDs = append(ev.KilledShellIDs, bashID)
	}
}

// backgroundID reads the background-process id from a BashOutput / KillShell
// tool input. Claude Code names the field `bash_id` on BashOutput and
// `shell_id` on KillShell; accept either so one helper covers both.
func backgroundID(input map[string]interface{}) string {
	if v, _ := input["bash_id"].(string); v != "" {
		return v
	}
	if v, _ := input["shell_id"].(string); v != "" {
		return v
	}
	return ""
}

// collectToolResult records a tool_result's matching id and the is_error flag,
// and mines the result text for background-process signals: a Bash
// run_in_background launch (spawn) and a BashOutput poll reporting a
// terminated status. bgTaskID is the event's structured
// `toolUseResult.backgroundTaskId` ("" when absent) — a spawn is recorded only
// when it is present, so arbitrary tool output echoing the launch phrase can't
// fabricate a background process. See issue #445.
// createdTaskID is the event's structured `toolUseResult.task.id` ("" when
// absent) — the authoritative ID of a task created by the matching TaskCreate
// tool_use; forwarded to the tailer as an assign_id delta. See issue #615.
// monitor is monitorLaunchOf's reading of the event's structured
// `toolUseResult.taskId`/`timeoutMs`/`persistent` (the zero value when
// absent) — gates Monitor-task registration the same way bgTaskID gates a
// Bash spawn. See issue #1982.
func collectToolResult(block map[string]interface{}, ev *tailer.ParsedEvent, bgTaskID, createdTaskID string, monitor monitorLaunch) {
	toolUseID, _ := block["tool_use_id"].(string)
	if toolUseID != "" {
		ev.ToolResultIDs = append(ev.ToolResultIDs, toolUseID)
	}
	if isErr, ok := block["is_error"].(bool); ok && isErr {
		ev.IsError = true
	}
	if createdTaskID != "" && toolUseID != "" {
		ev.TaskDeltas = append(ev.TaskDeltas, tailer.TaskDelta{
			Op:        tailer.TaskOpAssignID,
			ID:        createdTaskID,
			ToolUseID: toolUseID,
		})
	}

	text := toolResultText(block)
	if text == "" {
		return
	}
	// A Bash background launch — either a real run_in_background: true launch
	// or the harness's own 120s-timeout auto-background (#2028) — gated on the
	// structured backgroundTaskId. The output path comes from the result text;
	// we record the spawn only when both the id and a path are known, so the
	// transcript-derived count never includes a process the daemon can't probe.
	if bgTaskID != "" {
		if m := backgroundSpawnRe.FindStringSubmatch(text); m != nil {
			ev.BackgroundSpawns = append(ev.BackgroundSpawns, tailer.BackgroundSpawn{
				BashID: bgTaskID,
				// Strip the sentence-ending period the launch text places after
				// the path ("…output. You will be notified…") so the recorded
				// path is the real file the lsof liveness probe must check.
				OutputPath: strings.TrimSuffix(m[1], "."),
			})
		}
	}
	// A Claude Code Monitor launch (gated on the structured taskId, mirroring
	// the Bash branch above). Registered into the same open-background-process
	// ledger with no OutputPath — a Monitor task carries no output file or PID
	// for the daemon's probe to check, so the tailer bounds it by
	// MonitorTimeoutMs/MonitorPersistent instead. See issue #1982.
	if monitor.ID != "" && strings.HasPrefix(text, monitorLaunchPrefix) {
		ev.BackgroundSpawns = append(ev.BackgroundSpawns, tailer.BackgroundSpawn{
			BashID:            monitor.ID,
			IsMonitor:         true,
			MonitorTimeoutMs:  monitor.TimeoutMs,
			MonitorPersistent: monitor.Persistent,
		})
	}
	// A BashOutput poll reports the process status. Any status other than
	// "running" (e.g. completed / killed / failed) means the background
	// process has terminated; the tailer attributes it to the polled id (and
	// acts only when that id is a tracked poll, so a stray <status> elsewhere
	// is a no-op).
	if toolUseID != "" && backgroundStatusTerminated(text) {
		ev.TerminatedBashOutputIDs = append(ev.TerminatedBashOutputIDs, toolUseID)
	}
}

// backgroundTaskIDOf returns the structured `toolUseResult.backgroundTaskId`
// from a Claude Code event, or "" when absent. This top-level field (sibling
// to `message`) is Claude Code's authoritative marker that a Bash tool_result
// was a run_in_background launch. See issue #445.
func backgroundTaskIDOf(raw map[string]interface{}) string {
	tur, ok := raw["toolUseResult"].(map[string]interface{})
	if !ok {
		return ""
	}
	id, _ := tur["backgroundTaskId"].(string)
	return id
}

// monitorLaunch is monitorLaunchOf's reading of a Monitor tool_result's
// structured `toolUseResult` fields, bundled into one value rather than
// threaded through collectToolResult as three separate parameters. ID == ""
// is the zero value's "absent" reading, matching monitorLaunchOf's contract.
type monitorLaunch struct {
	ID         string
	TimeoutMs  int64
	Persistent bool
}

// monitorLaunchOf returns the structured `toolUseResult.taskId`,
// `toolUseResult.timeoutMs` and `toolUseResult.persistent` from a Claude Code
// event, or the zero value when toolUseResult is absent or carries no taskId.
// Claude Code's Monitor tool reports these as siblings of `message`, the same
// shape backgroundTaskIDOf reads for a Bash run_in_background launch — but
// under a different field name (`taskId`, not `backgroundTaskId`), which is
// why it needs its own reader rather than widening backgroundTaskIDOf and
// risking a TaskCreate/TaskUpdate `taskId` (an unrelated field, issue #615's
// task list) being misread as a background spawn. See issue #1982.
func monitorLaunchOf(raw map[string]interface{}) monitorLaunch {
	tur, ok := raw["toolUseResult"].(map[string]interface{})
	if !ok {
		return monitorLaunch{}
	}
	id, _ := tur["taskId"].(string)
	if id == "" {
		return monitorLaunch{}
	}
	var timeoutMs int64
	// JSON numbers decode to float64 in a map[string]interface{}.
	if v, ok := tur["timeoutMs"].(float64); ok {
		timeoutMs = int64(v)
	}
	persistent, _ := tur["persistent"].(bool)
	return monitorLaunch{ID: id, TimeoutMs: timeoutMs, Persistent: persistent}
}

// recordAsyncAgentLaunch appends the line's background Agent launch, if it has
// one, to ev.BackgroundAgentLaunches (#2184). The structured toolUseResult
// alone identifies it, so it is recorded once per line, not per result block.
func recordAsyncAgentLaunch(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	if id := asyncAgentLaunchOf(raw); id != "" {
		ev.BackgroundAgentLaunches = append(ev.BackgroundAgentLaunches, id)
	}
}

// asyncAgentLaunchOf returns the structured `toolUseResult.agentId` of an Agent
// tool_result that launched a background agent, or "" for anything else.
//
// The gate is `toolUseResult.status == "async_launched"`. A synchronous Agent
// result carries an agentId too, with `status: "completed"`, and must not
// register: that agent has already finished. agentId is also required,
// because the Workflow tool writes `status: "async_launched"` with a taskId
// and a runId but no agentId (replaydata claudecode 3-5_workflow-fanout).
// Its runs are not Agent launches and have no agent-<id>.jsonl child to key on.
//
// Measured on the factory host on 2026-12-12 by a one-off scan (not
// committed) of every toolUseResult carrying an agentId in
// ~/.claude/projects/*/*.jsonl and */*/subagents/*.jsonl: 493 had status
// "async_launched" and 9 had status "completed", the latter with the
// synchronous result's totalDurationMs/usage keys. The `run_in_background:
// true` tool_use input is not a usable signal: in #2184's triage scan, 205 of
// the 317 launches that could be matched to their child had no such flag.
func asyncAgentLaunchOf(raw map[string]interface{}) string {
	tur, ok := raw["toolUseResult"].(map[string]interface{})
	if !ok {
		return ""
	}
	if status, _ := tur["status"].(string); status != "async_launched" {
		return ""
	}
	id, _ := tur["agentId"].(string)
	return id
}

// createdTaskIDOf returns the structured `toolUseResult.task.id` from a Claude
// Code event, or "" when absent. This top-level field is Claude Code's
// authoritative record of the ID assigned by a TaskCreate — the tool_use input
// carries no ID, and reconstructing it by counting creates desyncs whenever a
// tailer starts mid-session (issue #615).
func createdTaskIDOf(raw map[string]interface{}) string {
	tur, ok := raw["toolUseResult"].(map[string]interface{})
	if !ok {
		return ""
	}
	task, ok := tur["task"].(map[string]interface{})
	if !ok {
		return ""
	}
	id, _ := task["id"].(string)
	return id
}

// toolResultText flattens a tool_result's content into plain text. Claude Code
// writes the content either as a bare string or as an array of
// {type:"text", text:…} blocks.
func toolResultText(block map[string]interface{}) string {
	switch c := block["content"].(type) {
	case string:
		return c
	case []interface{}:
		var parts []string
		for _, item := range c {
			if b, ok := item.(map[string]interface{}); ok {
				if t, _ := b["text"].(string); t != "" {
					parts = append(parts, t)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// backgroundStatusTerminated reports whether a BashOutput tool_result's text
// indicates the background process is no longer running. Claude Code surfaces
// the process state in a `<status>…</status>` field; only "running" means
// alive, so any other present value is treated as terminated. Matching on
// "not running" rather than a specific terminal word keeps this robust to the
// exact wording (completed / killed / failed). See issue #445.
func backgroundStatusTerminated(text string) bool {
	status := strings.ToLower(strings.TrimSpace(extractXMLField(text, "status")))
	return status != "" && status != "running"
}

// isAssistantEventType reports whether eventType is one of the assistant
// message flavours (matching applyAssistantText's assistant case).
func isAssistantEventType(eventType string) bool {
	switch eventType {
	case "assistant", eventTypeAssistantStreaming, "assistant_message", "assistant_output":
		return true
	}
	return false
}

// applyAssistantText fills AssistantText for assistant/streaming events,
// falling back to the tail of an AskUserQuestion prompt when the message
// carries no text block. For user events it just signals the tool-name reset.
func applyAssistantText(raw map[string]interface{}, ev *tailer.ParsedEvent, eventType, askUserQuestion string) {
	switch eventType {
	case "assistant", eventTypeAssistantStreaming, "assistant_message", "assistant_output":
		full := tailer.ExtractAssistantFullText(raw)
		// Execution-confidence sample (#737), measured before the
		// AskUserQuestion fallback below can swap in tool input — that is
		// the agent's question, not its prose.
		ev.Hedge = session.MeasureHedging(full)
		ev.AssistantText = tailer.TruncateAssistantText(full)
		if ev.AssistantText == "" && askUserQuestion != "" {
			full = askUserQuestion
			ev.AssistantText = tailer.TruncateAssistantText(askUserQuestion)
		}
		// issue #1150: the prose waiting heuristics see only the tail-truncated
		// AssistantText, so a cue or question sitting before the trailing 200
		// runes is invisible to them. Scan a larger (but bounded) tail window
		// here and carry the verdict as a boolean — the prose analogue of the
		// TaskQuestion marker path. Bounded, not full text: ExtractWaitingCue
		// over-fires on very long turns (see MaxWaitingScanRunes). Kept a boolean
		// (not the string) so the tailer/domain metrics and ledger stay lean.
		//
		// Wired for Claude Code only (the adapter #1150 was filed against). Other
		// adapters that set AssistantText via the same ExtractAssistantText
		// truncation (e.g. codex) share this beyond-tail blind spot; the plumbing
		// (ParsedEvent.PendingWaitingCue → tailer → domain) is adapter-agnostic,
		// so each can adopt it by computing PendingWaitingCue the same way here.
		ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(full))
	case "user", "user_message", "user_input":
		ev.ClearToolNames = true
		ev.UserText = tailer.ExtractUserText(raw)
	}
}

// extractClaudeCodeModel extracts model name and context window from a Claude Code event.
func extractClaudeCodeModel(raw map[string]interface{}) (string, int64) {
	modelName := modelNameFromDirectFields(raw)
	if modelName == "" {
		modelName = modelNameFromMessage(raw)
	}

	// Extended context detection.
	var contextWindow int64
	if strings.Contains(modelName, "[1m]") {
		contextWindow = 1000000
	}
	// context_management.context_window is the most accurate source, so it
	// overrides the [1m] guess when present.
	if cw := contextWindowFromMetadata(raw); cw > 0 {
		contextWindow = cw
	}

	if modelName != "" {
		modelName = tailer.NormalizeModelName(modelName)
	}
	return modelName, contextWindow
}

// modelNameFromDirectFields checks the top-level "model", "request.model",
// and "metadata.model" fields Claude Code uses for non-assistant events.
func modelNameFromDirectFields(raw map[string]interface{}) string {
	if model, ok := raw["model"].(string); ok {
		return model
	}
	if request, ok := raw["request"].(map[string]interface{}); ok {
		if model, ok := request["model"].(string); ok {
			return model
		}
	}
	if metadata, ok := raw["metadata"].(map[string]interface{}); ok {
		if model, ok := metadata["model"].(string); ok {
			return model
		}
	}
	return ""
}

// modelNameFromMessage checks message.model, the field assistant messages use.
func modelNameFromMessage(raw map[string]interface{}) string {
	message, ok := raw["message"].(map[string]interface{})
	if !ok {
		return ""
	}
	model, _ := message["model"].(string)
	return model
}

// contextWindowFromMetadata reads context_management.context_window, or 0
// when absent or non-positive.
func contextWindowFromMetadata(raw map[string]interface{}) int64 {
	cm, ok := raw["context_management"].(map[string]interface{})
	if !ok {
		return 0
	}
	cw, ok := cm["context_window"].(float64)
	if !ok || cw <= 0 {
		return 0
	}
	return int64(cw)
}

// findUsageMap returns the first usage block found in a Claude Code event.
// Claude Code places it at raw["usage"], raw["message"]["usage"], or
// raw["response"]["usage"] depending on event type.
func findUsageMap(raw map[string]interface{}) map[string]interface{} {
	if u, ok := raw["usage"].(map[string]interface{}); ok {
		return u
	}
	if msg, ok := raw["message"].(map[string]interface{}); ok {
		if u, ok := msg["usage"].(map[string]interface{}); ok {
			return u
		}
	}
	if resp, ok := raw["response"].(map[string]interface{}); ok {
		if u, ok := resp["usage"].(map[string]interface{}); ok {
			return u
		}
	}
	return nil
}

// extractClaudeCodeTokens extracts token info from a Claude Code event.
// Used for context-utilization display (Tokens field on ParsedEvent).
//
// A turn that called a server-side tool (the advisor) carries several model
// iterations in usage.iterations, and its top-level usage sums the "message"
// iterations — reading that as the context size doubles it (#2052). The
// context is the last "message" iteration; without iterations the top-level
// usage is used as before.
func extractClaudeCodeTokens(raw map[string]interface{}) *tailer.TokenSnapshot {
	usage := findUsageMap(raw)
	if usage == nil {
		return nil
	}
	if msgs, _ := splitUsageIterations(usage); len(msgs) > 0 {
		return tailer.ExtractUsage(msgs[len(msgs)-1])
	}
	return tailer.ExtractUsage(usage)
}

// splitUsageIterations partitions usage.iterations into the "message"
// iterations (billed at the turn's own model) and the "advisor_message"
// iterations (billed at the model each one names). Iterations of any other
// type are dropped from both. Both results are nil when the array is absent.
func splitUsageIterations(usage map[string]interface{}) (msgs, advisors []map[string]interface{}) {
	iters, _ := usage["iterations"].([]interface{})
	for _, it := range iters {
		m, ok := it.(map[string]interface{})
		if !ok {
			continue
		}
		switch m["type"] {
		case "message":
			msgs = append(msgs, m)
		case "advisor_message":
			advisors = append(advisors, m)
		}
	}
	return msgs, advisors
}

// PendingContribution returns the in-progress turn's contribution so the tailer
// can include it in the live cost display before the next turn begins.
func (p *Parser) PendingContribution() *tailer.PerTurnContribution {
	return p.pendingContrib
}

// GetParserLedger implements tailer.ParserStateProvider. Saves lastRequestID so
// the dedup cursor resumes at the correct turn boundary after a daemon restart.
func (p *Parser) GetParserLedger() tailer.ParserLedger {
	return tailer.ParserLedger{LastRequestID: p.lastRequestID}
}

// SetParserLedger implements tailer.ParserStateProvider. Restores the dedup
// cursor; pendingContrib is intentionally not restored because the partial turn
// will be re-emitted as a new Contribution when the next requestId arrives.
func (p *Parser) SetParserLedger(l tailer.ParserLedger) {
	p.lastRequestID = l.LastRequestID
}

// extractAnthropicContribution builds the turn's cost contribution from a
// Claude Code event. With usage.iterations present, Usage sums the "message"
// iterations, because the top-level nested cache_creation 5m/1h split covers
// only the first one (testdata/advisor-iterations.jsonl: top-level 1h=1553,
// flat 3081 = 1553+1528). Each "advisor_message" iteration becomes an Extra
// contribution at its own model, since the top-level usage omits it (#2052).
func extractAnthropicContribution(raw map[string]interface{}, model string) *tailer.PerTurnContribution {
	c := &tailer.PerTurnContribution{Model: model}
	usage := findUsageMap(raw)
	if usage == nil {
		return c
	}
	msgs, advisors := splitUsageIterations(usage)
	if len(msgs) == 0 {
		c.Usage = anthropicUsageBreakdown(usage)
	}
	for _, m := range msgs {
		c.Usage.Add(anthropicUsageBreakdown(m))
	}
	for _, a := range advisors {
		advModel, _ := a["model"].(string)
		c.Extra = append(c.Extra, tailer.PerTurnContribution{
			Model: tailer.NormalizeModelName(advModel),
			Usage: anthropicUsageBreakdown(a),
		})
	}
	return c
}

// anthropicUsageBreakdown builds a UsageBreakdown from one Anthropic usage map
// (top-level or a single iteration), including the nested 5m/1h cache-write
// sub-rates when present.
func anthropicUsageBreakdown(usage map[string]interface{}) tailer.UsageBreakdown {
	bd := tailer.UsageBreakdown{}
	if v, ok := usage["input_tokens"].(float64); ok {
		bd.Input = int64(v)
	}
	if v, ok := usage["output_tokens"].(float64); ok {
		bd.Output = int64(v)
	}
	if v, ok := usage["cache_read_input_tokens"].(float64); ok {
		bd.CacheRead = int64(v)
	}

	// Anthropic ephemeral cache writes come in two formats:
	//   New: usage.cache_creation.ephemeral_5m_input_tokens / ephemeral_1h_input_tokens
	//   Old: usage.cache_creation_input_tokens (flat, treated as 5m)
	// The nested path wins when present; the flat fallback only fires when both
	// nested buckets are absent, so there is no double-counting.
	if cc, ok := usage["cache_creation"].(map[string]interface{}); ok {
		if v, ok := cc["ephemeral_5m_input_tokens"].(float64); ok {
			bd.CacheCreation5m = int64(v)
		}
		if v, ok := cc["ephemeral_1h_input_tokens"].(float64); ok {
			bd.CacheCreation1h = int64(v)
		}
	}
	if bd.CacheCreation5m == 0 && bd.CacheCreation1h == 0 {
		if v, ok := usage["cache_creation_input_tokens"].(float64); ok {
			bd.CacheCreation5m = int64(v)
		}
	}
	return bd
}

// CountOpenSubagents returns the number of in-process Claude Code sub-agents
// that are NOT already tracked as file-based child sessions. Current Claude
// Code writes an isSidechain transcript under `<parent>/subagents/agent-*.jsonl`
// for every Agent tool call (including Explore/Plan), so the fswatcher picks
// them up as child SessionStates and the file-based path alone is the single
// source of truth. Counting open Agent tool_use entries in LastOpenToolNames
// as well would double-count each running subagent.
//
// We keep this function as the seam the adapter exposes to the metrics layer
// so that if a future Claude Code revision reintroduces truly in-process
// subagents that don't create transcripts, we only need to change this file.
func CountOpenSubagents(m *tailer.SessionMetrics) int {
	return 0
}

// extractXMLField pulls the inner text of <tag>...</tag> from a flat XML blob.
// Used to read task-id, tool-use-id, and status from task-notification events.
// Returns "" if the tag is missing or malformed.
func extractXMLField(xml, tag string) string {
	open := "<" + tag + ">"
	close := "</" + tag + ">"
	start := strings.Index(xml, open)
	if start < 0 {
		return ""
	}
	start += len(open)
	end := strings.Index(xml[start:], close)
	if end < 0 {
		return ""
	}
	return xml[start : start+end]
}

// isClaudeCodeMessageEvent returns true for event types that count as messages.
func isClaudeCodeMessageEvent(eventType string) bool {
	switch eventType {
	case "user_message", "assistant_message", "tool_call", "tool_result",
		"user_input", "assistant_output", "user", "assistant", "tool_use", "message",
		eventTypeAssistantStreaming:
		return true
	}
	return false
}

// usageCoverage declares what this parser counts (#2061).
//
// Token types: anthropicUsageBreakdown reads all four from the message's own
// usage block — input_tokens, output_tokens, cache_read_input_tokens, and the
// cache_creation.ephemeral_5m/1h_input_tokens pair (or its flat
// cache_creation_input_tokens fallback) as cache_write.
//
// Subagents: each subagent writes its own subagents/agent-*.jsonl transcript,
// a separate session. The parent transcript carries a finished Agent call's
// toolUseResult.usage summary, and the parent does not count it: that line has
// no requestId, which applyRequestIDContribution requires, and findUsageMap
// does not read toolUseResult. TestUsageCoverage_ParentIgnoresSubagentUsageSummary
// pins this on the 3-1_foreground-subagent recording (2026-09-06-23-53-54),
// whose line 26 carries such a summary.
func usageCoverage() *session.UsageCoverage {
	return &session.UsageCoverage{
		TokenTypes: []session.TokenType{
			session.TokenInput, session.TokenOutput, session.TokenCacheRead, session.TokenCacheWrite,
		},
		ExcludesSubagents: true,
	}
}
