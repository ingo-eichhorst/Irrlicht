package copilot

import "irrlicht/core/pkg/tailer"

// parseToolStart opens a tool call. Copilot supplies a real toolCallId, so
// unlike antigravity no synthetic ID has to be minted to pair the completion.
func parseToolStart(data map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "function_call"
	id := str(data, "toolCallId")
	name := str(data, "toolName")
	if name == "" {
		return
	}
	ev.ToolUses = []tailer.ToolUse{{ID: id, Name: name}}
}

// parseToolComplete closes the tool call its toolCallId names, and flags a
// failed execution so the timeline can show it as an error.
func parseToolComplete(data map[string]any, ev *tailer.ParsedEvent) {
	// A user-requested run is Copilot's `!` shell escape — the user ran a
	// command locally and the model was never called (the CLI's own credit
	// counter stays at zero). It is NOT agent activity, and crucially it is
	// followed by no assistant.turn_end: mapping it to function_call_output
	// bounces a settled session ready -> working with nothing left to close
	// the turn, stranding it in working for the rest of the session. Skipping
	// it is the same fix mistral-vibe applies to its own `!` escape.
	if requested, _ := data["isUserRequested"].(bool); requested {
		ev.Skip = true
		return
	}
	ev.EventType = "function_call_output"
	if id := str(data, "toolCallId"); id != "" {
		ev.ToolResultIDs = []string{id}
	}
	if success, ok := data["success"].(bool); ok && !success {
		ev.IsError = true
	}
}

// parsePermissionRequested opens a permission prompt: the agent has stopped
// and is waiting for the user to approve or deny a tool call. This is the
// signal that makes `waiting` reachable from the transcript alone — verified
// live by leaving CLI 1.0.77 sitting on its confirmation prompt and reading
// what had already been written to events.jsonl.
//
// Pairing is on requestId, not the toolCallId that also appears in the
// payload: the tool call and the prompt are different things, and a single
// tool call can be re-prompted.
func parsePermissionRequested(data map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "permission_requested"
	if id := str(data, "requestId"); id != "" {
		ev.PermissionRequestIDs = []string{id}
	}
}

// parsePermissionCompleted closes the prompt its requestId names. The
// resolution is recorded regardless of result.kind: an approval and a denial
// both mean the agent is no longer blocked on the user. Denials are not
// mapped to IsToolDenial — that flag is Claude Code's turn-ending
// cancellation marker, whereas Copilot carries on after a denial, and
// borrowing it would push the session to ready mid-turn.
func parsePermissionCompleted(data map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "permission_completed"
	if id := str(data, "requestId"); id != "" {
		ev.PermissionResolvedIDs = []string{id}
	}
}

// trackSubagent opens or closes an in-process subagent. Copilot's subagents
// (the built-in task/explore/research/code-review agents) run inside the
// parent session and write no session directory of their own, so they are
// counted here rather than linked through ParentSessionID the way codex's and
// pi's file-backed children are. Pairing is on toolCallId.
//
// Both events are Skip=true: a subagent starting or finishing is not itself a
// state change for the parent, which stays working across the whole span.
func (p *Parser) trackSubagent(data map[string]any, started bool, ev *tailer.ParsedEvent) {
	ev.Skip = true
	id := str(data, "toolCallId")
	if id == "" {
		return
	}
	if p.openSubagents == nil {
		p.openSubagents = make(map[string]struct{})
	}
	if started {
		p.openSubagents[id] = struct{}{}
		return
	}
	delete(p.openSubagents, id)
}

// OpenSubagents implements agent.SubagentCounter so the metrics collector
// surfaces Copilot's in-process children. The tailer's own metrics carry no
// signal for them, so the parser's open set is the whole answer.
func (p *Parser) OpenSubagents(_ *tailer.SessionMetrics) int {
	return len(p.openSubagents)
}
