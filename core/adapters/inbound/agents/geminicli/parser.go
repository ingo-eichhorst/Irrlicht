package geminicli

import (
	"regexp"
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// Parser implements tailer.TranscriptParser for Gemini CLI session
// transcripts. Each transcript line is one of:
//
//   - a session header — {"sessionId","projectHash","startTime","kind"}; no
//     "type" and no "$set". Skipped.
//   - a "$set" mutation envelope — {"$set":{"messages":[…]}} seeds the initial
//     messages array (the bootstrap <session_context>, which carries the
//     workspace cwd), while {"$set":{"lastUpdated":…}} is a bare heartbeat.
//     Both are skipped; the cwd is harvested into parser state.
//   - a bare message — {"id","type","content",…} appended (or rewritten in
//     place under the same id) as the conversation advances. type "user"
//     carries either a text prompt or functionResponse tool results; type
//     "gemini" is an assistant message that may carry toolCalls and a per-
//     message token block.
//
// Statefulness:
//   - cwd: harvested from the bootstrap <session_context> and attached to every
//     emitted event so PID discovery (pid.go) can match the owning process by
//     working directory — the transcript path itself encodes only the project
//     name, not the cwd.
//   - committed: per assistant-message-id billable usage already contributed.
//     Gemini rewrites a streaming assistant message in place under one id, so
//     contributions are deduped by id to avoid double-billing a re-emission.
//
// Restart note: the tailer resumes each file from its persisted offset, so a
// fresh Parser only ever sees post-offset lines and never re-bills the history.
// The lone residual edge — a daemon restart landing mid-stream of a single
// assistant message — could re-bill that one message; negligible, and not
// worth a ParserStateProvider (ParserLedger has no per-id field).
type Parser struct {
	cwd       string
	committed map[string]tailer.UsageBreakdown

	// todos reconciles the `write_todos` snapshot Gemini-2 models emit (a
	// full-list-replace tool, like codex `update_plan` / opencode
	// `todowrite`) into task-progress deltas. Todos carry no stable ID, so
	// they're keyed by their `description` text.
	todos tailer.TodoReconciler

	// lastError is the failure the most recent type:"error" line reported,
	// carried so the "This request failed…" info notice that follows it can
	// re-report the SAME error rather than a poorer one built from its own
	// prose. See failureNotice for why that matters and what nil means.
	lastError *tailer.SessionError
}

// workspaceRe pulls the first workspace directory out of the bootstrap
// <session_context> block, whose relevant lines read:
//
//   - **Workspace Directories:**
//   - /private/tmp/foo
var workspaceRe = regexp.MustCompile(`(?s)Workspace Directories:[^\n]*\n\s*-\s*([^\n]+)`)

// ParseLine normalizes one Gemini CLI transcript line.
func (p *Parser) ParseLine(raw map[string]interface{}) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{Timestamp: tailer.ParseTimestamp(raw)}

	switch {
	case raw["$set"] != nil:
		p.harvestSet(raw)
		ev.Skip = true
	case raw["type"] != nil:
		if !p.parseMessage(raw, ev) {
			ev.Skip = true
		}
	default:
		ev.Skip = true // session header or anything unrecognised
	}

	// Carry the known cwd on every emitted event; the first non-skip event
	// (the opening user prompt) is what lands it in state.CWD for PID binding.
	if p.cwd != "" {
		ev.CWD = p.cwd
	}
	return ev
}

// harvestSet pulls the workspace cwd out of a {"$set":{"messages":[…]}}
// envelope. A {"$set":{"lastUpdated":…}} heartbeat carries no messages and is
// a no-op.
func (p *Parser) harvestSet(raw map[string]interface{}) {
	set, ok := raw["$set"].(map[string]interface{})
	if !ok {
		return
	}
	msgs, ok := set["messages"].([]interface{})
	if !ok {
		return
	}
	for _, m := range msgs {
		msg, ok := m.(map[string]interface{})
		if !ok {
			continue
		}
		if cwd := workspaceFromContent(msg["content"]); cwd != "" {
			p.cwd = cwd
		}
	}
}

// parseMessage dispatches a bare message by its "type". Returns false for
// messages that carry no observable signal (unknown types, empty user turns).
func (p *Parser) parseMessage(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	kind, _ := raw["type"].(string) // "" for a type that is no text
	switch kind {
	case "user":
		return p.parseUser(raw, ev)
	case "gemini":
		return p.parseAssistant(raw, ev)
	case "error":
		return p.parseError(raw, ev)
	case "info":
		return p.parseInfo(raw, ev)
	default:
		return false // system / compression / unknown / not text
	}
}

// collectGeminiUserParts walks a user-role message's parts, collecting any
// functionResponse ids (tool results) and the first non-empty text part.
// Split out of parseUser (go:S3776).
func collectGeminiUserParts(parts []interface{}) (toolResultIDs []string, firstText string) {
	for _, part := range parts {
		pm, ok := part.(map[string]interface{})
		if !ok {
			continue
		}
		if fr, ok := pm["functionResponse"].(map[string]interface{}); ok {
			if id, _ := fr["id"].(string); id != "" {
				toolResultIDs = append(toolResultIDs, id)
			}
			continue
		}
		if text, _ := pm["text"].(string); text != "" && firstText == "" {
			firstText = text
		}
	}
	return toolResultIDs, firstText
}

// parseUser handles a user-role message: a real text prompt, or the model's
// tool outputs recorded as functionResponse parts.
func (p *Parser) parseUser(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	parts, _ := raw["content"].([]interface{})
	toolResultIDs, firstText := collectGeminiUserParts(parts)

	// Tool results: Gemini records the model's tool outputs as a user-role
	// message of functionResponse parts. This closes the matching open tools
	// but is NOT a new user turn — it must not ClearToolNames or settle state.
	if len(toolResultIDs) > 0 {
		ev.EventType = "function_call_output"
		ev.ToolResultIDs = toolResultIDs
		return true
	}

	if firstText == "" {
		return false
	}

	// The bootstrap <session_context> is normally delivered via "$set", but
	// guard the bare-message path too: harvest its cwd, don't open a turn.
	if strings.HasPrefix(strings.TrimSpace(firstText), "<session_context>") {
		if m := workspaceRe.FindStringSubmatch(firstText); m != nil {
			p.cwd = strings.TrimSpace(m[1])
		}
		return false
	}

	// A `!cmd` shell-escape runs in a local shell with no LLM round-trip, but
	// Gemini still persists it as an ordinary user text message that opens with
	// this preamble (gemini-cli's useExecutionLifecycle.ts). It is not a real
	// user turn, and no terminal `gemini` message follows to settle it — so
	// treating it as a prompt would stick the session in working. Skip it, the
	// way claudecode skips its <bash-input>/<bash-stdout> wrappers.
	if strings.HasPrefix(strings.TrimSpace(firstText), "I ran the following shell command:") {
		return false
	}

	ev.EventType = "user_message"
	ev.ClearToolNames = true
	ev.UserText = firstText // post-filtered prompt — heuristic summary (#738)
	return true
}

// parseAssistant handles a "gemini" assistant message: its text, model, per-
// message token usage, tool calls, and the inferred end-of-turn.
func (p *Parser) parseAssistant(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	ev.EventType = "assistant_message"

	content, _ := raw["content"].(string)
	ev.AssistantText = tailer.TruncateAssistantText(content)
	// Execution-confidence sample (#737) from the FULL text, never the display tail.
	ev.Hedge = session.MeasureHedging(content)
	// Keyed by message id: Gemini rewrites a streaming message in place under
	// one id, and the tailer observes an identical re-emission only once.
	ev.HedgeKey, _ = raw["id"].(string)
	if est := tailer.ScanTaskEstimate(content, ev.Timestamp); est != nil {
		ev.TaskEstimate = est
	}
	if s := tailer.ScanTaskSummary(content, ev.Timestamp); s != nil {
		ev.TaskSummary = s
	}
	if model, _ := raw["model"].(string); model != "" {
		ev.ModelName = tailer.NormalizeModelName(model)
	}

	id, _ := raw["id"].(string)
	p.applyTokens(id, raw, ev)

	toolCalls, _ := raw["toolCalls"].([]interface{})
	for _, tc := range toolCalls {
		tcm, ok := tc.(map[string]interface{})
		if !ok {
			continue
		}
		p.applyGeminiToolCall(tcm, ev)
	}

	// Gemini emits no explicit end-of-turn marker. An assistant message that
	// carries final text and opens no further tool calls is the turn's last
	// word — settle to ready. A streaming placeholder (empty content) or a
	// tool-calling message keeps the session working.
	if strings.TrimSpace(content) != "" && len(toolCalls) == 0 {
		ev.EventType = "turn_done"
	}
	return true
}

// workspaceFromContent finds the first workspace directory inside a message's
// content parts (the bootstrap <session_context> text block).
func workspaceFromContent(content interface{}) string {
	parts, ok := content.([]interface{})
	if !ok {
		return ""
	}
	for _, part := range parts {
		pm, ok := part.(map[string]interface{})
		if !ok {
			continue
		}
		text, _ := pm["text"].(string)
		if text == "" {
			continue
		}
		if m := workspaceRe.FindStringSubmatch(text); m != nil {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}
