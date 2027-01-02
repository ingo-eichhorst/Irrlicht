package codex

import (
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/pkg/transcript"
)

// Parser implements tailer.TranscriptParser for OpenAI Codex transcripts.
// Codex uses top-level "role" fields on "message" events and separate
// "function_call" / "function_call_output" events for tool calls.
//
// The parser is stateful: it tracks the last seen total_token_usage so it can
// emit per-turn delta contributions rather than cumulative totals.
type Parser struct {
	// cursor tracks the last committed cumulative total from total_token_usage.
	// Deltas (current − cursor) are emitted as PerTurnContribution.
	cursor tailer.UsageBreakdown
	// gaps is what the usage read so far did not count (usage_coverage.go).
	gaps tailer.UsageGaps
}

// ParseLine parses a Codex JSONL line into a normalized ParsedEvent.
func (p *Parser) ParseLine(raw map[string]interface{}) *tailer.ParsedEvent {
	ev := &tailer.ParsedEvent{
		Timestamp: tailer.ParseTimestamp(raw),
	}

	eventType := ""
	if et, ok := raw["type"].(string); ok {
		eventType = et
	}

	// Session header: {"id": "...", "timestamp": "..."} — no type field.
	if eventType == "" {
		ev.Skip = true
		return ev
	}

	// State records: {"record_type": "state"} — skip.
	if _, ok := raw["record_type"]; ok && eventType != "message" {
		ev.Skip = true
		return ev
	}

	// Reasoning events — skip but extract nothing.
	if eventType == "reasoning" {
		ev.Skip = true
		return ev
	}

	ev.CWD = transcript.ExtractCWDFromLine(raw)

	// Model/token extraction from payload-wrapped events.
	var cumBreakdown *tailer.UsageBreakdown
	ev.ModelName, ev.ContextWindow, ev.Tokens, cumBreakdown = extractCodexMetadata(raw)

	applyCodexRateLimit(eventType, raw, ev)
	p.noteGaps(raw, ev.Tokens, cumBreakdown)
	p.applyCumulativeContribution(cumBreakdown, ev)

	// Map event types to normalized forms.
	applyCodexEventType(eventType, raw, ev)

	return ev
}

// applyCodexEventType dispatches on the event's top-level "type" and mutates
// ev accordingly, setting ev.Skip for anything that carries no observable
// signal. Split out of ParseLine so each case's own nested lookups don't
// compound that function's cognitive complexity.
func applyCodexEventType(eventType string, raw map[string]interface{}, ev *tailer.ParsedEvent) {
	switch eventType {
	case "message":
		if !parseCodexMessage(raw, ev) {
			ev.Skip = true
		}

	case "response_item":
		applyCodexResponseItem(raw, ev)

	case "function_call":
		if !parseCodexFunctionCall(raw, ev) {
			ev.Skip = true
		}

	case "function_call_output":
		parseCodexFunctionCallOutput(raw, ev)

	case "event_msg":
		// Most event_msg payloads are metadata (token_count, task_started,
		// exec_command_*) that we skip. Two payloads signal a turn boundary
		// and must be emitted as `turn_done` so IsAgentDone() fires via the
		// primary path: `task_complete` (the canonical "turn finished" signal)
		// and `turn_aborted` (the turn was cancelled via ESC or errored
		// mid-flight — Codex emits it *instead of* task_complete, so without
		// it an interrupted turn never settles and the session sticks in
		// `working` until the process exits or an idle sweep fires).
		//
		// Treating task_complete as terminal also prevents flicker: codex
		// falls into the assistant_message fallback otherwise and
		// flickers working→ready→working every time the agent writes an
		// intermediate assistant message before calling a tool (typical at
		// the start of a turn).
		//
		// #1800 reads turn_aborted's `reason`, which the parser previously
		// ignored entirely: an errored abort and a user ESC produced a
		// byte-identical event, so a failed turn settled green. The turn
		// boundary itself is unchanged — both still emit `turn_done` — and
		// only the failure detail is added.
		if codexEventMsgIsTurnDone(raw) {
			ev.EventType = "turn_done"
			ev.SessionError = codexAbortError(raw)
		} else {
			ev.Skip = true
		}

	case "session_meta", "turn_context":
		// session_meta.payload.cli_version carries the Codex CLI version (e.g.
		// "0.137.0"). Capture it before skipping — the tailer applies metadata
		// from Skip=true events too.
		if v, ok := codexAgentVersion(raw); ok {
			ev.AgentVersion = v
		}
		ev.Skip = true

	default:
		ev.Skip = true
	}
}

// applyCodexResponseItem handles the "response_item" case: unlike
// function_call/message, its payload is nested one level down, so the lookup
// is split out of applyCodexEventType's switch (go:S3776).
func applyCodexResponseItem(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok || !parseCodexResponseItem(payload, ev) {
		ev.Skip = true
	}
}

// codexEventMsgIsTurnDone reports whether an event_msg payload signals a turn
// boundary (task_complete or turn_aborted) — see applyCodexEventType's
// "event_msg" case for the full rationale.
func codexEventMsgIsTurnDone(raw map[string]interface{}) bool {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return false
	}
	pt, _ := payload["type"].(string)
	return pt == "task_complete" || pt == "turn_aborted"
}

// codexAgentVersion extracts payload.cli_version from a session_meta /
// turn_context event, if present.
func codexAgentVersion(raw map[string]interface{}) (string, bool) {
	payload, ok := raw["payload"].(map[string]interface{})
	if !ok {
		return "", false
	}
	v, ok := payload["cli_version"].(string)
	return v, ok
}

func parseCodexMessage(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	role, _ := raw["role"].(string)
	switch role {
	case "assistant":
		ev.EventType = "assistant_message"
		full := tailer.ExtractAssistantFullText(raw)
		ev.AssistantText = tailer.TruncateAssistantText(full)
		// Execution-confidence sample (#737) from the FULL text, never the display tail.
		ev.Hedge = session.MeasureHedging(full)
		// issue #1159: mirror the claudecode fix (#1150). The prose waiting
		// heuristics see only the tail-truncated AssistantText, so a cue or
		// question sitting before the trailing 200 runes is invisible to them.
		// Scan a larger (but bounded) tail window of the FULL text and carry the
		// verdict as PendingWaitingCue — the prose analogue of the TaskQuestion
		// marker path. The plumbing (ParsedEvent.PendingWaitingCue → tailer →
		// domain) is adapter-agnostic; codex only had to compute the flag here.
		//
		// Codex-specific: this fires on the preliminary assistant_message codex
		// emits before tool calls too, but IsAgentDone() excludes
		// assistant_message from its fallback (codex settles only on the
		// turn_done primary path from task_complete), so a mid-turn cue can't
		// route to waiting — only the last assistant text before turn_done does.
		ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(full))
		scanCodexTaskEstimate(raw, ev)
		// Codex's `<proposed_plan>` block has no structured tool-use; map
		// it to ExitPlanMode so the classifier treats it as user-blocking.
		if assistantContentContainsBlock(raw, "<proposed_plan>", "</proposed_plan>") {
			ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{
				ID:   "codex-proposed-plan",
				Name: "ExitPlanMode",
			})
		}
	case "user", "developer":
		ev.EventType = "user_message"
		ev.ClearToolNames = true
		// Only a real user prompt feeds the heuristic summary (#738). The
		// "developer" role carries system instructions, and Codex injects its
		// AGENTS.md / <INSTRUCTIONS> preamble as the FIRST user-role message —
		// neither is a prompt, and the summary is captured set-once, so skip
		// both or the summary becomes the preamble.
		if role == "user" {
			if text := tailer.ExtractUserText(raw); !isCodexInjectedContext(text) {
				ev.UserText = text
			}
		}
	default:
		return false
	}
	return true
}

// isCodexInjectedContext reports whether a user-role message is Codex's
// injected instructions/environment preamble rather than a real prompt. Codex
// prepends an "# AGENTS.md instructions for …" / <INSTRUCTIONS> block as the
// first user message; it must not become the heuristic task summary (#738),
// mirroring the gemini parser's <session_context> guard.
func isCodexInjectedContext(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, "# AGENTS.md instructions for ") ||
		strings.Contains(t, "<INSTRUCTIONS>") ||
		strings.Contains(t, "<environment_context>") ||
		strings.Contains(t, "<user_instructions>")
}

func parseCodexResponseItem(payload map[string]interface{}, ev *tailer.ParsedEvent) bool {
	payloadType, _ := payload["type"].(string)
	switch payloadType {
	case "message":
		return parseCodexMessage(payload, ev)
	case "function_call", "custom_tool_call":
		return parseCodexFunctionCall(payload, ev)
	case "function_call_output", "custom_tool_call_output":
		parseCodexFunctionCallOutput(payload, ev)
		return true
	case "web_search_call":
		// Self-closing tool: both opens and closes in the same event.
		ev.EventType = "function_call_output"
		id, _ := payload["id"].(string)
		ev.ToolUses = []tailer.ToolUse{{ID: id, Name: "web_search"}}
		ev.ToolResultIDs = []string{id}
		return true
	default:
		return false
	}
}

func parseCodexFunctionCall(raw map[string]interface{}, ev *tailer.ParsedEvent) bool {
	name, _ := raw["name"].(string)
	callID, _ := raw["call_id"].(string)
	ev.EventType = "function_call"
	if name != "" || callID != "" {
		ev.ToolUses = []tailer.ToolUse{{ID: callID, Name: name}}
	}
	return true
}

func parseCodexFunctionCallOutput(raw map[string]interface{}, ev *tailer.ParsedEvent) {
	ev.EventType = "function_call_output"
	if callID, ok := raw["call_id"].(string); ok && callID != "" {
		ev.ToolResultIDs = []string{callID}
	}
}
