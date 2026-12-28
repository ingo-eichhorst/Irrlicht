package claudecode

import (
	"regexp"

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
