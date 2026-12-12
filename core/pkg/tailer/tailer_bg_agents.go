package tailer

import (
	"maps"
	"slices"
)

// The open background-agent set (issue #2184): which background Agent launches
// this transcript has made and not yet seen complete. applyMetadata feeds it,
// surfaceSporadicMetrics publishes it as SessionMetrics.OpenBackgroundAgentIDs,
// and the ledger persists it.

// applyBackgroundAgentDeltas opens a background Agent launch and closes it when
// its completion arrives (issue #2184).
//
// It runs from applyMetadata for the reason applySessionError does: the launch
// is a tool_result (a non-skipped event) while both closing shapes below are
// Skip=true in the claudecode parser (handleTaskNotification and
// handleAttachmentEvent set it), and applyMetadata is the one step both of
// scanParsedLine's paths run. Calling it from processParsedEvent alone would
// open every launch and close none.
//
// Two producers close an entry, because Claude Code reports a completion in
// two shapes. A task-notification user line yields a SubagentCompletion
// whatever its status, plus a TerminatedBackgroundTaskIDs entry when the
// status is terminal. A queued_command attachment yields only the latter:
// replaydata's claudecode regression 13-full-lifecycle-continue-8a525d27 ends
// agent a0ecfa598b8d3e4cb that way and no other. On the factory host on
// 2026-12-12 every task-notification line naming an async-launched agent
// carried a terminal status (108 completed, 12 failed; a one-off scan, not
// committed), so the SubagentCompletion close only decides the outcome for a
// line with no status, which that scan found only for non-agent tasks. An id
// that is not open (a Bash or Monitor task's) is a no-op. Launches are applied
// before completions, so an event carrying both ends with the agent closed.
//
// It also tracks whether a launch arrived since the last turn end. Claude Code
// reports PendingBackgroundAgentCount only at turn end (turn_duration), so
// until then the count does not include this turn's launches. Which turn end
// clears the mark depends on whether this transcript has ever shown a count:
//
//   - Once a turn end has carried one (a CLI session's turn_duration), only a
//     turn end that carries one clears the mark. stop_hook_summary comes just
//     before turn_duration (at most 0.036s earlier across 318 launches in a
//     one-off scan of the factory host on 2026-12-12, not committed), and a
//     pass between the two used to read mark false with the previous count.
//     A Stop hook slower than the 2s activity debounce makes that pass run on
//     stop_hook_summary's own write: PR #2214's acceptance review counted 7
//     of 1,670 turn ends with more than 2s from the final reply to
//     stop_hook_summary. The same rule makes a Stop hook that blocks the stop
//     harmless here: it writes stop_hook_summary mid-turn, and the mark now
//     waits for the turn_duration that really ends the turn.
//   - Before any count, any turn end clears it. Claude Desktop never writes
//     turn_duration (5 of the 8 async-launch transcripts without one in the
//     same scan were Desktop sessions), and a mark that only a count could
//     clear would hold a Desktop launch exempt forever. A CLI session's turns
//     before its first turn_duration fall under this rule too, so both gaps
//     the first bullet closes stay open for them: the pass between
//     stop_hook_summary and turn_duration, and a Stop hook that blocks the
//     stop, after which the launch is unexempt for the rest of that turn. No
//     field of stop_hook_summary tells a blocked stop from a real one
//     (hookErrors is set on 15 real turn ends too). On the factory host 79 of
//     the 330 async launches in CLI transcripts came before that transcript's
//     first turn_duration, and 1 of 1,657 stop_hook_summary lines was a
//     blocked stop, in a test session with no launch (one-off scans on
//     2026-12-12, not committed).
//
// Neither turn end follows an interrupt: on the factory host 0 of 11
// interrupts had a turn_duration before the next prompt (the acceptance
// review's count). In Claude Code 2.1.283's source (below), Esc, and Ctrl+C
// while a turn runs, cancel the turn and leave background agents running, so
// the mark rightly stays until the next count. What stops them is
// agents_killed.
//
// BackgroundAgentsKilled (system/agents_killed) closes every open launch,
// clears the mark and sets the count to 0. In Claude Code 2.1.283's bundled
// source (read on the factory host; 2.1.346's is not readable as text) the
// line is written by the function that stops every running background agent,
// right after it has stopped them. Ctrl+C with no turn running and the
// ctrl+x ctrl+k chord pressed twice call that function. The chord handler
// also writes the line itself when the function found no agent to stop but
// the chord stopped an observer agent, so then there was nothing open to
// close anyway. The function sets each stopped agent's `notified` flag
// (read as "its completion notice is spent", not traced further), and its own
// notice is plain text naming descriptions, not ids. Observed once: the one
// agents_killed line on the factory host (2.1.282, after a /clear, agent
// a2af5c4487641b727) has no line naming that agent after it, in either the
// pre- or the post-/clear transcript. So "close every launch" is the only
// granularity the transcript offers. Without it the stopped children stayed
// exempt and working, and hasActiveChildren held the parent working until
// another turn ended. Caveats: the host has no interrupt with a launch open,
// so the sequence is read from the source, not observed; and 2.1.283 has a
// flag-gated mode (tengu_zinc_harbor, off by default) in which Ctrl+C parks
// the agents instead and writes no agents_killed. Its notice ("interrupted by
// the user and parked") appears in no transcript on the factory host.
func (t *TranscriptTailer) applyBackgroundAgentDeltas(parsed *ParsedEvent) {
	carriesCount := parsed.PendingBackgroundAgentCount != nil
	if parsed.EventType == "turn_done" && (carriesCount || !t.turnEndCountSeen) {
		t.backgroundAgentLaunchedThisTurn = false
	}
	if carriesCount {
		t.turnEndCountSeen = true
	}
	if slices.ContainsFunc(parsed.BackgroundAgentLaunches, func(id string) bool { return id != "" }) {
		t.backgroundAgentLaunchedThisTurn = true
	}
	t.addOpenBackgroundAgents(parsed.BackgroundAgentLaunches)
	for _, c := range parsed.SubagentCompletions {
		delete(t.openBackgroundAgents, c.AgentID)
	}
	for _, id := range parsed.TerminatedBackgroundTaskIDs {
		delete(t.openBackgroundAgents, id)
	}
	if parsed.BackgroundAgentsKilled {
		t.stopAllBackgroundAgents()
	}
}

// stopAllBackgroundAgents records Claude Code's agents_killed line: no
// background agent is open, launched this turn, or pending any more.
func (t *TranscriptTailer) stopAllBackgroundAgents() {
	clear(t.openBackgroundAgents)
	t.backgroundAgentLaunchedThisTurn = false
	t.lastPendingBackgroundAgentCount = 0
}

// openBackgroundAgentIDs returns the open background-agent launches sorted, or
// nil when there are none, so a published or persisted value never depends on
// map iteration order.
func (t *TranscriptTailer) openBackgroundAgentIDs() []string {
	return slices.Sorted(maps.Keys(t.openBackgroundAgents))
}

// addOpenBackgroundAgents inserts ids into the open set, skipping empty ones.
// Called for a pass's launches and for a ledger restore.
func (t *TranscriptTailer) addOpenBackgroundAgents(ids []string) {
	for _, id := range ids {
		if id != "" {
			t.openBackgroundAgents[id] = struct{}{}
		}
	}
}
