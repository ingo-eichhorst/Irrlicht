package vibe

import (
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// applyEntries folds a projection_delta's entry ops into ev — message text and
// tool ids — and reports whether one of them appended the user's message.
func (p *Parser) applyEntries(payload map[string]any, ev *tailer.ParsedEvent) bool {
	user := false
	for _, op := range jsonObjects(payload, "delta") {
		name := jsonString(op, "op")
		if name != "append_entry" && name != "replace_entry" {
			continue
		}
		entry := jsonObject(op, "entry")
		switch jsonString(entry, "type") {
		case "message":
			user = applyMessageEntry(name, entry, ev) || user
		case "effect":
			applyEffectEntry(name, entry, ev)
		}
	}
	return user
}

// applyMessageEntry reads a message entry: the user's prompt (appended once at
// the turn start) or the assistant's answer. An answer Vibe discarded — the
// interrupted turn's, outcome.type "discarded" in the capture — is not the
// session's last answer and is left out. It reports whether the entry was the
// user's message.
func applyMessageEntry(op string, entry map[string]any, ev *tailer.ParsedEvent) bool {
	switch jsonString(entry, "role") {
	case "user":
		if op != "append_entry" {
			return false
		}
		ev.UserText = tailer.ExtractUserText(entry)
		return true
	case "assistant":
		body := tailer.ExtractAssistantFullText(entry)
		if jsonString(jsonObject(entry, "outcome"), "type") == "discarded" || strings.TrimSpace(body) == "" {
			return false
		}
		ev.AssistantText = tailer.TruncateAssistantText(body)
		ev.PendingWaitingCue = session.ProseIndicatesWaiting(tailer.WaitingScanWindow(body))
		// Execution-confidence sample (#737) from the FULL text, keyed on the
		// entry so a replace of the same message is scored once.
		ev.Hedge = session.MeasureHedging(body)
		ev.HedgeKey = jsonString(entry, "id")
		ev.TaskEstimate = tailer.ScanTaskEstimate(body, ev.Timestamp)
		ev.TaskSummary = tailer.ScanTaskSummary(body, ev.Timestamp)
	}
	return false
}

// applyEffectEntry reads a tool effect: appended with generationStatus
// in_progress when the tool starts (an open tool call), replaced with a
// settled status when it ends (measured: file_system.bash in the capture). An
// effect appended already settled opens and closes in one event.
func applyEffectEntry(op string, entry map[string]any, ev *tailer.ParsedEvent) {
	detail := jsonObject(entry, "detail")
	id := jsonString(entry, "id")
	if id == "" || jsonString(detail, "kind") != "tool" {
		return
	}
	if op == "append_entry" {
		ev.ToolUses = append(ev.ToolUses, tailer.ToolUse{ID: id, Name: jsonString(detail, "toolName")})
	}
	if jsonString(entry, "generationStatus") != "in_progress" {
		ev.ToolResultIDs = append(ev.ToolResultIDs, id)
	}
}

// applyEntriesOnly types a delta that carried no envelope (not seen in 3.1.5,
// where all 25 projection_delta records carried one): activity when its
// entries carried anything, and skipped otherwise.
func (p *Parser) applyEntriesOnly(user bool, ev *tailer.ParsedEvent) {
	carried := user || ev.AssistantText != "" || len(ev.ToolUses) > 0 || len(ev.ToolResultIDs) > 0
	if !carried {
		ev.Skip = true
		return
	}
	p.applyActivity(nil, user, ev)
}
