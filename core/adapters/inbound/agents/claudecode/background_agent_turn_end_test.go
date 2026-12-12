package claudecode

import (
	"slices"
	"testing"

	"irrlicht/core/pkg/tailer"
)

// How the open background-agent set and the launched-this-turn mark end
// (issue #2184, PR #2214's acceptance review). The daemon exempts a child from
// the 90s orphan promotion and the 2-minute stale reap while the parent still
// awaits it (session.SessionMetrics.AwaitsBackgroundAgent), so a mark or an
// open entry that outlives its agent holds a stopped child working, and
// hasActiveChildren then holds the parent working with it.

// tailBgMetrics runs tl one pass and returns the published metrics.
func tailBgMetrics(t *testing.T, tl *tailer.TranscriptTailer) *tailer.SessionMetrics {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("TailAndProcess: %v", err)
	}
	return m
}

// turnDurationLine is Claude Code's turn_duration system line. A count of 0
// is written as absence, as Claude Code does (applyPendingBackgroundAgentCount).
func turnDurationLine(pending int) map[string]interface{} {
	line := map[string]interface{}{"type": "system", "subtype": "turn_duration"}
	if pending > 0 {
		line["pendingBackgroundAgentCount"] = float64(pending)
	}
	return line
}

func stopHookSummaryLine() map[string]interface{} {
	return map[string]interface{}{"type": "system", "subtype": "stop_hook_summary"}
}

// TestTailer_BackgroundAgent_AgentsKilledStopsEveryLaunch is finding 1 of the
// acceptance review: Claude Code stops every running background agent and
// writes system/agents_killed, with no agent id on it and no turn_duration
// after it, and before the fix the tailer kept both launches open, the mark
// set and the count at 1, so the stopped children stayed exempt and the parent
// stayed working.
//
// The line sequence is the one Claude Code 2.1.283 writes, read from its
// bundled source: Ctrl+C while a turn runs only cancels the turn, and a Ctrl+C
// with no turn running (or the ctrl+x ctrl+k chord pressed twice) stops every
// running background agent, enqueues a plain-text "... stopped by the user"
// notice that names descriptions rather than ids, and appends agents_killed.
// The notice and the agents_killed line match the one agents_killed line on the
// factory host (2.1.282, after a /clear).
func TestTailer_BackgroundAgent_AgentsKilledStopsEveryLaunch(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		agentLaunchResult("toolu_1", "aaaa1111", "async_launched"),
		turnDurationLine(1),
		agentLaunchResult("toolu_2", "bbbb2222", "async_launched"),
	})
	tl := newCCTailer(path)
	m := tailBgMetrics(t, tl)
	if !slices.Equal(m.OpenBackgroundAgentIDs, []string{"aaaa1111", "bbbb2222"}) || !m.BackgroundAgentLaunchedThisTurn || m.PendingBackgroundAgentCount != 1 {
		t.Fatalf("setup: open = %v, launched this turn = %v, count = %d; want [aaaa1111 bbbb2222], true, 1",
			m.OpenBackgroundAgentIDs, m.BackgroundAgentLaunchedThisTurn, m.PendingBackgroundAgentCount)
	}

	appendTranscriptLine(t, path, map[string]interface{}{
		"type": "user",
		"message": map[string]interface{}{"role": "user", "content": []interface{}{
			map[string]interface{}{"type": "text", "text": "[Request interrupted by user]"},
		}},
	})
	appendTranscriptLine(t, path, map[string]interface{}{
		"type": "queue-operation", "operation": "enqueue",
		"content": `2 background agents were stopped by the user: "first", "second".`,
	})
	appendTranscriptLine(t, path, map[string]interface{}{"type": "system", "subtype": "agents_killed", "isMeta": false})
	m = tailBgMetrics(t, tl)

	if len(m.OpenBackgroundAgentIDs) != 0 {
		t.Errorf("open after agents_killed = %v, want none: Claude Code stopped every running background agent", m.OpenBackgroundAgentIDs)
	}
	if m.BackgroundAgentLaunchedThisTurn {
		t.Error("after agents_killed BackgroundAgentLaunchedThisTurn = true, want false: no launch of this turn is still running")
	}
	if m.PendingBackgroundAgentCount != 0 {
		t.Errorf("after agents_killed PendingBackgroundAgentCount = %d, want 0: none is pending once all are stopped", m.PendingBackgroundAgentCount)
	}
}

// TestTailer_BackgroundAgent_CountlessTurnEndKeepsTheMarkOnceCountsArrive is
// finding 2 of the acceptance review. Once the transcript has shown a turn end
// that carries the pending count (a CLI session's turn_duration), a turn end
// without one (stop_hook_summary, written just before turn_duration) no longer
// clears the mark: only the next count can cover the launch. Before the fix
// stop_hook_summary cleared it, so a pass that ran between the two lines read
// mark false and the previous count, and promoted a child quiet for 90s or
// more. A Stop hook that takes longer than the 2s activity debounce makes that
// pass run on stop_hook_summary's own write, which is how the review hit it.
//
// TestTailer_BackgroundAgent_LaunchedThisTurnUntilTurnEnd is the other half:
// a transcript that has never shown a count (Claude Desktop, or a CLI session
// before its first turn_duration) still clears on stop_hook_summary.
func TestTailer_BackgroundAgent_CountlessTurnEndKeepsTheMarkOnceCountsArrive(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		turnDurationLine(0),
		agentLaunchResult("toolu_1", "aaaa1111", "async_launched"),
	})
	tl := newCCTailer(path)
	if !tailLaunchedThisTurn(t, tl) {
		t.Fatal("setup: after a launch BackgroundAgentLaunchedThisTurn = false, want true")
	}

	appendTranscriptLine(t, path, stopHookSummaryLine())
	if !tailLaunchedThisTurn(t, tl) {
		t.Error("after stop_hook_summary BackgroundAgentLaunchedThisTurn = false, want true: this transcript reports the count on turn_duration, which has not come yet")
	}

	appendTranscriptLine(t, path, turnDurationLine(1))
	if tailLaunchedThisTurn(t, tl) {
		t.Error("after turn_duration BackgroundAgentLaunchedThisTurn = true, want false: the count now covers the launch")
	}
}

// TestLedger_CountBearingTurnEndSurvivesRestart is finding 2 across a daemon
// restart. A restarted tailer resumes at LastOffset and never re-reads the
// earlier turn_duration, so whether this transcript reports counts has to come
// from the ledger. Without it, the first stop_hook_summary after a restart
// clears the mark again.
func TestLedger_CountBearingTurnEndSurvivesRestart(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		turnDurationLine(0),
		agentLaunchResult("toolu_1", "aaaa1111", "async_launched"),
	})
	tl1 := newCCTailer(path)
	if !tailLaunchedThisTurn(t, tl1) {
		t.Fatal("setup: pre-restart BackgroundAgentLaunchedThisTurn = false, want true")
	}

	tl2 := newCCTailer(path)
	tl2.SetLedgerState(tl1.GetLedgerState())
	if !tailLaunchedThisTurn(t, tl2) {
		t.Fatal("setup: post-restart BackgroundAgentLaunchedThisTurn = false, want the restored true")
	}
	appendTranscriptLine(t, path, stopHookSummaryLine())
	if !tailLaunchedThisTurn(t, tl2) {
		t.Error("after a restart, stop_hook_summary cleared BackgroundAgentLaunchedThisTurn: the restored tailer forgot that this transcript reports counts")
	}
}

// TestParser_AgentsKilled_SignalsWithoutEndingTheTurn pins the parser's half
// of the agents_killed close: the line raises BackgroundAgentsKilled and stays
// a skipped, non-turn_done event. Ctrl+C writes it with no turn running, and
// the ctrl+x ctrl+k chord can write it mid-turn, so a turn_done here would
// invent a turn end either way.
// tools/lib/bg-subagent-reap-mutations_test.sh drops the signal and requires
// the tailer test above to go red.
func TestParser_AgentsKilled_SignalsWithoutEndingTheTurn(t *testing.T) {
	ev := (&Parser{}).ParseLine(map[string]interface{}{"type": "system", "subtype": "agents_killed", "isMeta": false})
	if !ev.BackgroundAgentsKilled {
		t.Error("BackgroundAgentsKilled = false on system/agents_killed, want true")
	}
	if !ev.Skip || ev.EventType == "turn_done" {
		t.Errorf("Skip = %v, EventType = %q; want a skipped event that is not turn_done", ev.Skip, ev.EventType)
	}
}
