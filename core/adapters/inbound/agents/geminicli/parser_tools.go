package geminicli

import (
	"regexp"

	"irrlicht/core/pkg/tailer"
)

// backgroundPIDRe pulls the PID out of the run_shell_command result text for a
// backgrounded launch, e.g. "Command moved to background (PID: 33701). Output
// hidden. Press Ctrl+B to view." The PID is Gemini's background-process handle.
var backgroundPIDRe = regexp.MustCompile(`\(PID:\s*(\d+)\)`)

// backgroundSpawnFromToolCall recognizes a `run_shell_command` toolCall launched
// with `is_background: true` and returns the spawn keyed on its reported PID, so
// the shared tailer increments BackgroundProcessCount (issue #661, the Gemini
// parallel of #445). Detection is gated on the structured is_background arg —
// not on the result text alone — so prose echoing the launch phrase can't
// fabricate a phantom process.
//
// Unlike Claude Code, Gemini hides the backgrounded command's output (viewable
// only via Ctrl+B) and writes no `tasks/<id>.output` file, so OutputPath is
// empty. Because the spawn is keyed on the PID, the tailer surfaces it in
// BackgroundProcessPIDs and the daemon's PID-liveness probe (kill(pid, 0))
// holds the session `working` until the process exits — the second half of
// #661 (the lsof-on-output-file probe has nothing to inspect for Gemini).
func backgroundSpawnFromToolCall(tcm map[string]interface{}) *tailer.BackgroundSpawn {
	if name, _ := tcm["name"].(string); name != "run_shell_command" {
		return nil
	}
	args, _ := tcm["args"].(map[string]interface{})
	if bg, _ := args["is_background"].(bool); !bg {
		return nil
	}
	m := backgroundPIDRe.FindStringSubmatch(shellResultOutput(tcm))
	if m == nil {
		return nil
	}
	return &tailer.BackgroundSpawn{BashID: m[1]}
}

// shellResultOutput pulls the result's response.output text out of a finished
// Gemini toolCall (toolCalls[].result[].functionResponse.response.output).
func shellResultOutput(tcm map[string]interface{}) string {
	res, _ := tcm["result"].([]interface{})
	for _, r := range res {
		rm, ok := r.(map[string]interface{})
		if !ok {
			continue
		}
		fr, ok := rm["functionResponse"].(map[string]interface{})
		if !ok {
			continue
		}
		resp, ok := fr["response"].(map[string]interface{})
		if !ok {
			continue
		}
		if out, _ := resp["output"].(string); out != "" {
			return out
		}
	}
	return ""
}

// applyGeminiToolCall folds one toolCalls[] entry into ev: the tool-use
// record, write_todos delta reconciliation, background-spawn detection, and
// terminal-status result closing. Split out of parseAssistant (go:S3776).
func (p *Parser) applyGeminiToolCall(tcm map[string]interface{}, ev *tailer.ParsedEvent) {
	callID, _ := tcm["id"].(string)
	name, _ := tcm["name"].(string)
	if callID != "" || name != "" {
		ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: callID, Name: name})
	}
	// write_todos carries a full-list snapshot of the session's todos;
	// reconcile it into TaskDeltas so the dashboard's task dots populate.
	if name == "write_todos" {
		p.appendWriteTodosDeltas(tcm, ev)
	}
	if sp := backgroundSpawnFromToolCall(tcm); sp != nil {
		ev.BackgroundSpawns = append(ev.BackgroundSpawns, *sp)
	}
	// Gemini persists a finished toolCall with a terminal status and an
	// embedded result, so close it here too — a session the daemon only
	// observes after the fact still balances. A duplicate close from the
	// later functionResponse line is harmless.
	switch status, _ := tcm["status"].(string); status {
	case "success":
		if callID != "" {
			ev.ToolResultIDs = append(ev.ToolResultIDs, callID)
		}
	case "error", "cancelled":
		if callID != "" {
			ev.ToolResultIDs = append(ev.ToolResultIDs, callID)
		}
		ev.IsError = true
	}
}

// appendWriteTodosDeltas reads the write_todos snapshot from toolCall.args.todos
// and (a) appends the minimal TaskCreate/TaskUpdate sequence that brings the
// accumulator in line with the snapshot, and (b) emits a TaskSnapshot listing
// every todo currently tracked. The snapshot is what the tailer's
// reconcileTaskSnapshot consumes to prune entries that vanished from a later
// call and to honour status reversions the Update path skips by design.
//
// Mirrors opencode's todowrite handling — Gemini's todos likewise carry no
// stable ID, so they're keyed by their `description` text. Two todos sharing
// the same description collapse into one tracked task (a silent, acceptable
// trade-off, as in opencode).
func (p *Parser) appendWriteTodosDeltas(tcm map[string]interface{}, ev *tailer.ParsedEvent) {
	args, _ := tcm["args"].(map[string]interface{})
	if args == nil {
		return
	}
	rawTodos, _ := args["todos"].([]interface{})
	todos := make([]tailer.Todo, 0, len(rawTodos))
	for _, raw := range rawTodos {
		todo, _ := raw.(map[string]interface{})
		if todo == nil {
			continue
		}
		desc, _ := todo["description"].(string)
		status, _ := todo["status"].(string)
		todos = append(todos, tailer.Todo{Key: desc, Status: status})
	}
	p.todos.Reconcile(todos, ev)
}
