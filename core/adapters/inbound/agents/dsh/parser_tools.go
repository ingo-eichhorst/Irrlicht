package dsh

import (
	"encoding/json"
	"regexp"
	"strings"

	"irrlicht/core/pkg/tailer"
)

var backgroundJobNoticeRe = regexp.MustCompile(`^background job (bash-[[:alnum:]-]+)(?: .* )?finished \[status: ([^,\]]+)`)

func (p *Parser) parseToolCall(raw map[string]any, ev *tailer.ParsedEvent) {
	data := object(raw, "data")
	id := text(data, "callId")
	name := text(data, "name")
	if id == "" || name == "" {
		ev.Skip = true
		return
	}
	ev.EventType = "function_call"
	ev.ToolUses = []tailer.ToolUse{{ID: id, Name: name}}
	if name == "bash" && dshBackgroundBash(text(data, "arguments")) {
		if p.backgroundCalls == nil {
			p.backgroundCalls = make(map[string]struct{})
		}
		p.backgroundCalls[id] = struct{}{}
	}
}

func (p *Parser) parseToolResult(raw map[string]any, ev *tailer.ParsedEvent) {
	id, message := toolResultIDAndMessage(raw)
	if id == "" {
		ev.Skip = true
		return
	}
	ev.EventType = "function_call_output"
	ev.ToolResultIDs = []string{id}
	ev.IsError = toolResultHasError(message)
	p.completeBackgroundCall(id, message, ev)
}

func toolResultIDAndMessage(raw map[string]any) (string, map[string]any) {
	message := object(object(raw, "data"), "message")
	return text(object(message, "source"), "callId"), message
}

func toolResultHasError(message map[string]any) bool {
	for _, item := range array(message, "content") {
		block, _ := item.(map[string]any)
		if isError, _ := block["isError"].(bool); isError {
			return true
		}
	}
	return false
}

func (p *Parser) completeBackgroundCall(id string, message map[string]any, ev *tailer.ParsedEvent) {
	if _, background := p.backgroundCalls[id]; !background {
		return
	}
	delete(p.backgroundCalls, id)
	if ev.IsError {
		return
	}
	jobID := dshBackgroundJobID(toolResultText(message))
	if jobID == "" {
		return
	}
	ev.BackgroundSpawns = []tailer.BackgroundSpawn{{BashID: jobID, NoProbeHold: true}}
}

func dshBackgroundBash(arguments string) bool {
	var value struct {
		RunInBackground bool `json:"run_in_background"`
	}
	return json.Unmarshal([]byte(arguments), &value) == nil && value.RunInBackground
}

func dshBackgroundJobID(value string) string {
	prefix := "started background job bash-"
	if !strings.HasPrefix(value, prefix) {
		return ""
	}
	fields := strings.Fields(strings.TrimPrefix(value, "started background job "))
	if len(fields) == 0 {
		return ""
	}
	id := fields[0]
	if !regexp.MustCompile(`^bash-[[:alnum:]-]+$`).MatchString(id) {
		return ""
	}
	return id
}

func sourceIsTerminalBackgroundNotice(source map[string]any, value string, ev *tailer.ParsedEvent) bool {
	if !sourceIsToolJobsNotice(source) {
		return false
	}
	match := backgroundJobNoticeRe.FindStringSubmatch(value)
	if !backgroundJobNoticeIsTerminal(match) {
		return false
	}
	ev.Skip = true
	ev.TerminatedBackgroundTaskIDs = []string{match[1]}
	ev.OriginTaskNotification = true
	return true
}

func sourceIsToolJobsNotice(source map[string]any) bool {
	return text(source, "kind") == "plugin" &&
		text(source, "plugin") == "tool-jobs" &&
		text(source, "form") == "notice"
}

func backgroundJobNoticeIsTerminal(match []string) bool {
	return len(match) == 3 && !strings.EqualFold(match[2], "running")
}

func toolResultText(message map[string]any) string {
	var parts []string
	for _, item := range array(message, "content") {
		block, _ := item.(map[string]any)
		for _, nested := range array(block, "content") {
			textBlock, _ := nested.(map[string]any)
			if value := strings.TrimSpace(text(textBlock, "text")); value != "" {
				parts = append(parts, value)
			}
		}
	}
	return strings.Join(parts, " ")
}

// parseTodoWrite reconciles DSH's authoritative whole-list todo snapshot.
// Each durable todo/write record replaces the agent's visible list.
func (p *Parser) parseTodoWrite(raw map[string]any, ev *tailer.ParsedEvent) {
	rawTodos, ok := object(raw, "data")["todos"].([]any)
	if !ok {
		ev.Skip = true
		return
	}
	todos := make([]tailer.Todo, 0, len(rawTodos))
	for _, rawTodo := range rawTodos {
		todo, ok := rawTodo.(map[string]any)
		if !ok || text(todo, "content") == "" {
			ev.Skip = true
			return
		}
		todos = append(todos, tailer.Todo{
			Key:    text(todo, "content"),
			Status: text(todo, "status"),
		})
	}
	ev.EventType = "task_update"
	if len(rawTodos) == 0 {
		p.todos.ReconcileEmptySnapshot(ev)
		return
	}
	p.todos.Reconcile(todos, ev)
}
