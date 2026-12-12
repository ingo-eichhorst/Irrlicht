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
func (t *TranscriptTailer) applyBackgroundAgentDeltas(parsed *ParsedEvent) {
	t.addOpenBackgroundAgents(parsed.BackgroundAgentLaunches)
	for _, c := range parsed.SubagentCompletions {
		delete(t.openBackgroundAgents, c.AgentID)
	}
	for _, id := range parsed.TerminatedBackgroundTaskIDs {
		delete(t.openBackgroundAgents, id)
	}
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
