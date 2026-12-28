package claudecode

import (
	"regexp"
	"strings"

	"irrlicht/core/pkg/tailer"
)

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
