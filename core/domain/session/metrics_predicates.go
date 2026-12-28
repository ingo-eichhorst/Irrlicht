package session

import (
	"path/filepath"
	"slices"
	"strings"
)

// NeedsUserAttention returns true when a user-blocking tool is open — one
// that always requires user input regardless of permission settings.
// Most tools auto-execute (Bash, Read, Write, Agent, MCP, etc.) and should
// NOT trigger a waiting state; only explicit user-interaction tools do.
func (m *SessionMetrics) NeedsUserAttention() bool {
	if m == nil || !m.HasOpenToolCall {
		return false
	}
	for _, name := range m.LastOpenToolNames {
		if isUserBlockingTool(name) {
			return true
		}
	}
	return false
}

// isUserBlockingTool returns true for tools that always block for user input,
// regardless of permission settings. These are the only tools that should
// trigger the "waiting" state.
//
// Adapters spell the same tool differently: claudecode emits PascalCase
// (AskUserQuestion/ExitPlanMode), vibe emits snake_case (ask_user_question —
// see its live tools_available). The match is exact rather than case-folded or
// substring, so near-miss names that are NOT user-blocking stay out.
//
// This list is duplicated at tailer.isUserBlockingToolName, which is kept local
// to that package to avoid a domain-package import. KEEP THE TWO IN SYNC — a
// tool added here must be added there too, and vice versa. Their twin tests
// (TestNeedsUserAttention_UserBlockingToolNames here, TestIsUserBlockingToolName
// in pkg/tailer) pin both sets, and TestUserBlockingListsAgree in each package
// (userblocking_contract_test.go) drives BOTH predicates against the same
// canonical table (core/internal/contracttesting/userblocking) so a tool added
// to only one copy fails a test, rather than relying on a human keeping two
// hand-written test files in lockstep.
func isUserBlockingTool(name string) bool {
	return name == "AskUserQuestion" || name == "ExitPlanMode" ||
		name == "question" || name == "ask_user_question" ||
		// GitHub Copilot's spellings (#1256): exit_plan_mode is its plan-mode
		// gate — the same concept as ExitPlanMode above, in snake_case — and
		// ask_user is its clarifying-question tool. Both hold a persisted
		// tool.execution_start open while the user decides.
		name == "exit_plan_mode" || name == "ask_user" ||
		// Muse's own dedicated ask-tool (issue #1960 stage 3): its system
		// prompt tells the model to "Prefer `request_user_input` when
		// available. Ask one blocking outcome question" (verified via
		// `strings` on the live muse-bin-1.2.1-R2847.1 binary — see
		// replaydata/agents/muse/scenarios/2-17_user-blocking-question/
		// metadata.json). Without this, an open request_user_input call had
		// no fallback at all: signal_policy.go's OpenToolStalled duration
		// heuristic covers only the five isPermissionGatedEditTool names, not
		// this one, so the session would read working (or eventually a
		// generic idle heuristic) instead of waiting.
		name == "request_user_input"
}

// HasOpenEditPermissionTool reports whether an open tool call is a
// permission-gated file-edit tool (Edit/Write/MultiEdit/NotebookEdit). These
// are usually fast, and while a minority run long their duration tail is
// bounded (~16s observed), so an open one that has lingered well past that
// tail (stalledEditToolThreshold) is a reasonable signal the agent is blocked
// on a permission prompt — the basis for the OpenToolStalled fallback (#488,
// #1130). Bash/WebFetch/MCP are deliberately excluded: they can run for
// minutes, so no fixed duration distinguishes "blocked" from "executing" for
// them (they rely on the hook).
func (m *SessionMetrics) HasOpenEditPermissionTool() bool {
	if m == nil || !m.HasOpenToolCall {
		return false
	}
	for _, name := range m.LastOpenToolNames {
		if isPermissionGatedEditTool(name) {
			return true
		}
	}
	return false
}

// isPermissionGatedEditTool reports whether name is a fast, in-process
// file-edit tool that prompts for permission by default.
//
// The match is case-insensitive because adapters name the same tool
// differently: claudecode emits PascalCase (Edit/Write/MultiEdit/
// NotebookEdit) while kiro-cli and pi emit lowercase (write/edit). All
// are fast in-process file edits, so an open one that lingers is the same
// "blocked on a permission prompt" signal regardless of casing (#588).
//
// write_file is the snake_case spelling emitted by vibe, gemini-cli and
// antigravity; each is a fast, permission-gated disk write, the same class as
// Write (#1087). Adding it kept vibe from being half-in: upstream's v2.14.0
// search_replace→edit rename had silently opted "edit" into this heuristic
// while "write_file" still fell through.
//
// No adapter names a long-running tool (bash/read/web_search/MCP) with one of
// these spellings, so case-folding introduces no false positives. That claim
// rests on the match being exact equality on the folded name, never a prefix
// or substring: codex's write_stdin is an interactive PTY session that can
// stream for seconds, and gemini-cli's write_todos is a todo list — both would  // NOSONAR (go:S1135) — "todo" is a tool name here, not a task marker
// be false positives under substring matching, and both are excluded here.
func isPermissionGatedEditTool(name string) bool {
	switch strings.ToLower(name) {
	case "edit", "write", "multiedit", "notebookedit", "write_file":
		return true
	default:
		return false
	}
}

// IsAgentDone returns true when the agent finished its turn. The primary
// signal is Claude Code's "turn_duration" system event which fires exactly
// once at the end of each turn. Legacy formats (Codex) fall back to the
// heuristic of "last event is assistant and no open tool calls".
//
// Open tool calls (e.g. the Agent tool waiting for a sub-agent) override
// turn_done: the turn isn't truly complete until all tool results arrive.
func (m *SessionMetrics) IsAgentDone() bool {
	if m == nil {
		return false
	}
	// Open tool calls mean the agent is still processing — a sub-agent
	// spawned via the Agent tool fires turn_done before the tool result
	// comes back, but the session is NOT idle.
	if m.HasOpenToolCall {
		return false
	}
	// A live background process outlives the turn that spawned it: Claude
	// Code writes end_turn the instant the launching tool call returns, but
	// the process/task keeps running. For a Bash run_in_background process
	// the daemon's liveness probe confirms it is still alive; for a Monitor
	// task (#1982) there is nothing to probe, so HasLiveBackgroundProcess is
	// asserted directly from its transcript-derived deadline instead. Either
	// way the session is NOT idle. See issues #445 and #1982.
	if m.HasLiveBackgroundProcess {
		return false
	}
	// Authoritative: Claude Code's Stop hook fired at true turn end (#1161),
	// overlaid by the detector for claudecode. It takes precedence over the
	// transcript-tail signals below — a clean, per-adapter turn-done push that
	// doesn't depend on the "assistant"/"assistant_output" heuristic (and its
	// codex carve-out). Set live, and — since #1695 — under replay too, from a
	// recorded hook_received{Stop} via hookSignalEffects. Checked after
	// the open-tool / live-background guards so a Stop that fires while a
	// sub-agent tool or Bash run_in_background is still outstanding does not
	// prematurely flip the session to ready.
	if m.HookTurnDone {
		return true
	}
	// Primary: Claude Code writes a system/turn_duration event at end of turn.
	if m.LastEventType == "turn_done" {
		return true
	}
	// Fallback: Claude Code pre-stop_hook transcripts lack turn_duration.
	// Claude Code's "assistant" event is safe because HasOpenToolCall is
	// checked first — mid-turn tool calls block this, and streaming chunks
	// use "assistant_streaming" which isn't matched.
	//
	// Codex is NOT in this fallback: codex agents routinely emit a
	// preliminary `assistant_message` BEFORE calling a tool, so matching it
	// here would flip the session ready→working→ready on every turn. Codex
	// must rely on the `turn_done` primary path (emitted from task_complete).
	switch m.LastEventType {
	case "assistant", "assistant_output":
		return true
	}
	return false
}

// AwaitsBackgroundAgent reports whether the child whose transcript is at
// childTranscriptPath is a background agent this session launched and still
// waits on (issue #2184): the transcript is Claude Code's agent-<id>.jsonl,
// <id> is in OpenBackgroundAgentIDs, and backgroundAgentsMayRun holds.
//
// Such a child is treated as running however long its transcript has been
// quiet. A long model call writes nothing until the response lands, so #2184's
// background agents went 184–288s without a write, past both the 90s orphan
// promotion and the 2-minute stale reap that this predicate exempts them from.
// The exemption ends when the parent's completion line closes the open entry,
// when Claude Code's agents_killed line closes every entry, when
// backgroundAgentsMayRun stops holding, or when the parent's process exits and
// takes its children with it. Closing the entry
// does not end the child by itself. A task-notification user line also
// promotes it (applySubagentCompletions). A queued_command attachment only
// closes the entry, after which the ordinary orphan promotion and stale reap
// end it as they did before #2184. The attachment is the common shape: it
// closed 247 of 335 launches in a one-off scan of the factory host's
// transcripts on 2026-12-12 (not committed).
//
// Both the open set and backgroundAgentsMayRun are required. The open set
// alone could hold a child whose completion the parser never saw; the second
// condition alone would exempt every foreground subagent of a parent that also
// has a background one running. Nil-safe: a session with no metrics awaits
// nothing.
func (m *SessionMetrics) AwaitsBackgroundAgent(childTranscriptPath string) bool {
	if m == nil || !m.backgroundAgentsMayRun() {
		return false
	}
	id, ok := strings.CutPrefix(filepath.Base(childTranscriptPath), "agent-")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, ".jsonl")
	return ok && slices.Contains(m.OpenBackgroundAgentIDs, id)
}

// backgroundAgentsMayRun reports whether this session can still have a
// background agent running: Claude Code counts agents pending, or a launch
// arrived that no count has covered yet (#2184).
//
// The second term exists because Claude Code reports the count only at a turn
// boundary: applyPendingBackgroundAgentCount reads it off turn_duration. Until
// then the count is the previous turn's value, 0 for a first launch. In #2184's
// own session the agents were launched at 19:44:15–19:44:59Z and first counted
// at 19:48:26Z, longer than the 2-minute stale reap. The gap also outlasts the
// turn itself: the parent reads as done on its final reply and on its Stop
// hook, both before turn_duration (at most 0.441s later across 433 turn ends
// with agents pending, in a one-off scan of the factory host on 2026-12-12, not
// committed), and the orphan promotion runs on exactly such a pass. So the term
// is read off the transcript's lines, never off the parent's turn state.
//
// The mark is NOT bounded by the launching turn. The tailer clears it at a
// turn end that carries a count, at any turn end before the transcript has
// shown one (Claude Desktop never writes one), and on agents_killed, which
// Claude Code writes after stopping every background agent
// (applyBackgroundAgentDeltas). An interrupt writes no turn end, and in Claude
// Code 2.1.283's source Esc or Ctrl+C during a turn leave the agents running,
// so the mark rightly stays.
// Claude Desktop writes its turn end late or not at all (PR #2214's acceptance
// review counted 94 end_turn replies followed by the end of the file). While
// the mark is set and the count is 0, an exempt child holds the parent working
// through HasWorkInFlight, so a launch whose agent ended with neither a
// completion line nor agents_killed holds both until a turn end clears the
// mark or the parent's process exits. On the factory host on 2026-12-12 (a
// one-off scan, not committed), each of the 15 async launches in the 5 Desktop
// transcripts was followed by a stop_hook_summary, and 6 of 339 launches in
// all had no turn end after them. Once the mark clears, only the count keeps
// the exemption, and a count above zero already holds the parent working in
// hasActiveChildren.
func (m *SessionMetrics) backgroundAgentsMayRun() bool {
	return m.PendingBackgroundAgentCount > 0 || m.BackgroundAgentLaunchedThisTurn
}
