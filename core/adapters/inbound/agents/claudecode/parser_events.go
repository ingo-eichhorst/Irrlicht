package claudecode

import (
	"strings"

	"irrlicht/core/pkg/tailer"
)

// xmlFieldTaskID is the <task-id> XML field name background-task markers
// carry in prompt/tool-result text.
const xmlFieldTaskID = "task-id"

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

// extractXMLField pulls the inner text of <tag>...</tag> from a flat XML blob.
// Used to read task-id, tool-use-id, and status from task-notification events.
// Returns "" if the tag is missing or malformed.
func extractXMLField(xml, tag string) string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	start := strings.Index(xml, openTag)
	if start < 0 {
		return ""
	}
	start += len(openTag)
	end := strings.Index(xml[start:], closeTag)
	if end < 0 {
		return ""
	}
	return xml[start : start+end]
}
