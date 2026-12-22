package claudecode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"irrlicht/core/pkg/tailer"
)

// The open set of background Agent launches (issue #2184). The daemon exempts
// a child from the 90s orphan promotion and the 2-minute stale reap while its
// agent id is open here and Claude Code still counts pending agents, so the
// set has to open on exactly the launches that run in the background and
// close on every shape Claude Code reports their completion in.

// agentLaunchResult builds the user event Claude Code writes for an Agent
// tool_result: the tool_result block plus the structured top-level
// toolUseResult carrying status and agentId.
func agentLaunchResult(toolUseID, agentID, status string) map[string]interface{} {
	ev := toolResult(toolUseID, "Async agent launched successfully.\nagentId: "+agentID+" (internal ID)")
	ev["toolUseResult"] = map[string]interface{}{"isAsync": true, "status": status, "agentId": agentID}
	return ev
}

func TestParser_AsyncAgentLaunch_RegistersAgentID(t *testing.T) {
	ev := (&Parser{}).ParseLine(agentLaunchResult("toolu_1", "a89eb8e68921c4d2b", "async_launched"))
	if !slices.Equal(ev.BackgroundAgentLaunches, []string{"a89eb8e68921c4d2b"}) {
		t.Errorf("BackgroundAgentLaunches = %v, want [a89eb8e68921c4d2b]", ev.BackgroundAgentLaunches)
	}
}

// TestParser_AsyncAgentLaunch_CompletedResultRegistersNothing is the status
// gate's test. A synchronous Agent result carries an agentId with
// status "completed": that agent has already finished, and registering it
// would exempt a finished child from both reaps until the parent's count
// drops. tools/lib/bg-subagent-reap-mutations_test.sh drops the gate and
// requires this test to go red.
func TestParser_AsyncAgentLaunch_CompletedResultRegistersNothing(t *testing.T) {
	ev := toolResult("toolu_1", "the agent's final report")
	ev["toolUseResult"] = map[string]interface{}{"status": "completed", "agentId": "a5fe1c2d3b4a59687", "totalDurationMs": float64(4210)}
	got := (&Parser{}).ParseLine(ev)
	if len(got.BackgroundAgentLaunches) != 0 {
		t.Errorf("BackgroundAgentLaunches = %v, want none: a completed (synchronous) Agent result is not a background launch",
			got.BackgroundAgentLaunches)
	}
}

// The Workflow tool writes status "async_launched" too, keyed by taskId and
// runId with no agentId (replaydata claudecode 3-5_workflow-fanout). There is
// no agent-<id>.jsonl to match it to, so it must not register an empty id.
func TestParser_AsyncAgentLaunch_WorkflowLaunchRegistersNothing(t *testing.T) {
	ev := toolResult("toolu_1", "Workflow started")
	ev["toolUseResult"] = map[string]interface{}{"status": "async_launched", "taskId": "w8mi56013", "runId": "wf_1"}
	got := (&Parser{}).ParseLine(ev)
	if len(got.BackgroundAgentLaunches) != 0 {
		t.Errorf("BackgroundAgentLaunches = %v, want none for a Workflow launch", got.BackgroundAgentLaunches)
	}
}

// tailOpenAgents runs tl one pass and returns the published open set.
func tailOpenAgents(t *testing.T, tl *tailer.TranscriptTailer) []string {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("TailAndProcess: %v", err)
	}
	return m.OpenBackgroundAgentIDs
}

// TestTailer_BackgroundAgent_ClosedByTaskNotification drives the real
// Skip=true task-notification line, the path a live completion takes
// (applySkippedEvent, not processParsedEvent). It asserts the entry was open
// first, so a launch that never registered cannot pass as a close, and that a
// notification for one agent leaves the other open.
func TestTailer_BackgroundAgent_ClosedByTaskNotification(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		agentLaunchResult("toolu_1", "aaaa1111", "async_launched"),
		agentLaunchResult("toolu_2", "bbbb2222", "async_launched"),
	})
	tl := newCCTailer(path)
	if got := tailOpenAgents(t, tl); !slices.Equal(got, []string{"aaaa1111", "bbbb2222"}) {
		t.Fatalf("open after two launches = %v, want [aaaa1111 bbbb2222]", got)
	}

	appendTranscriptLine(t, path, taskNotifOriginEvent("aaaa1111", "completed"))
	if got := tailOpenAgents(t, tl); !slices.Equal(got, []string{"bbbb2222"}) {
		t.Errorf("open after aaaa1111's task-notification = %v, want [bbbb2222]", got)
	}
}

// A task-notification line without a <status> still closes the agent: the
// SubagentCompletion it yields is the close, since no terminal status means no
// TerminatedBackgroundTaskIDs entry. tools/lib/bg-subagent-reap-mutations_test.sh
// removes that close and requires this test to go red.
func TestTailer_BackgroundAgent_ClosedByStatuslessTaskNotification(t *testing.T) {
	path, tl := tailOneOpenLaunch(t)
	appendTranscriptLine(t, path, map[string]interface{}{
		"type":   "user",
		"origin": map[string]interface{}{"kind": "task-notification"},
		"message": map[string]interface{}{
			"role":    "user",
			"content": "<task-notification><task-id>aaaa1111</task-id><tool-use-id>toolu_1</tool-use-id></task-notification>",
		},
	})
	if got := tailOpenAgents(t, tl); len(got) != 0 {
		t.Errorf("open after a status-less task-notification = %v, want none", got)
	}
}

// A queued_command attachment carries only TerminatedBackgroundTaskIDs, never
// a SubagentCompletion. tools/lib/bg-subagent-reap-mutations_test.sh removes
// that close and requires this test to go red.
func TestTailer_BackgroundAgent_ClosedByQueuedCommandAttachment(t *testing.T) {
	path, tl := tailOneOpenLaunch(t)
	appendTranscriptLine(t, path, taskNotifAttachmentEvent("aaaa1111", "completed"))
	if got := tailOpenAgents(t, tl); len(got) != 0 {
		t.Errorf("open after a queued_command completion = %v, want none", got)
	}
}

// tailLaunchedThisTurn runs tl one pass and returns the published
// BackgroundAgentLaunchedThisTurn.
func tailLaunchedThisTurn(t *testing.T, tl *tailer.TranscriptTailer) bool {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatalf("TailAndProcess: %v", err)
	}
	return m.BackgroundAgentLaunchedThisTurn
}

// A launch marks the turn until the transcript's next turn end. In a
// transcript that has not shown a count yet, either line ends it:
// stop_hook_summary carries no count (and is the only turn end a Claude
// Desktop session writes), turn_duration carries the count. This is the lock
// for that case; TestTailer_BackgroundAgent_CountlessTurnEndKeepsTheMarkOnceCountsArrive
// is the case after the first count.
func TestTailer_BackgroundAgent_LaunchedThisTurnUntilTurnEnd(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		agentLaunchResult("toolu_1", "aaaa1111", "async_launched"),
	})
	tl := newCCTailer(path)
	if !tailLaunchedThisTurn(t, tl) {
		t.Fatal("after a launch BackgroundAgentLaunchedThisTurn = false, want true")
	}
	appendTranscriptLine(t, path, map[string]interface{}{"type": "system", "subtype": "stop_hook_summary"})
	if tailLaunchedThisTurn(t, tl) {
		t.Error("after stop_hook_summary BackgroundAgentLaunchedThisTurn = true, want false: the turn ended")
	}
	appendTranscriptLine(t, path, agentLaunchResult("toolu_2", "bbbb2222", "async_launched"))
	if !tailLaunchedThisTurn(t, tl) {
		t.Fatal("after a second launch BackgroundAgentLaunchedThisTurn = false, want true")
	}
	appendTranscriptLine(t, path, map[string]interface{}{"type": "system", "subtype": "turn_duration", "pendingBackgroundAgentCount": float64(2)})
	if tailLaunchedThisTurn(t, tl) {
		t.Error("after turn_duration BackgroundAgentLaunchedThisTurn = true, want false: the count now covers the launch")
	}
}

// TestLedger_PersistsOpenBackgroundAgents is the restart case. A restarted
// tailer resumes at LastOffset and reads no lines, so the open set has to come
// from the ledger and be published on that empty pass.
func TestLedger_PersistsOpenBackgroundAgents(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		agentLaunchResult("toolu_1", "bbbb2222", "async_launched"),
		agentLaunchResult("toolu_2", "aaaa1111", "async_launched"),
	})
	tl1 := newCCTailer(path)
	if got := tailOpenAgents(t, tl1); len(got) != 2 {
		t.Fatalf("pre-restart open = %v, want two", got)
	}
	ledger := tl1.GetLedgerState()
	if !slices.Equal(ledger.OpenBackgroundAgents, []string{"aaaa1111", "bbbb2222"}) {
		t.Fatalf("ledger OpenBackgroundAgents = %v, want [aaaa1111 bbbb2222] (sorted)", ledger.OpenBackgroundAgents)
	}
	if !ledger.BackgroundAgentLaunchedThisTurn {
		t.Fatal("ledger BackgroundAgentLaunchedThisTurn = false, want true: no turn end followed the launches")
	}

	tl2 := newCCTailer(path)
	tl2.SetLedgerState(ledger)
	m, err := tl2.TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.OpenBackgroundAgentIDs, []string{"aaaa1111", "bbbb2222"}) {
		t.Errorf("post-restart open = %v, want [aaaa1111 bbbb2222]: a resume-at-EOF pass must publish the restored set", m.OpenBackgroundAgentIDs)
	}
	if !m.BackgroundAgentLaunchedThisTurn {
		t.Error("post-restart BackgroundAgentLaunchedThisTurn = false, want the restored true")
	}
}

// TestTailer_BackgroundAgent_RecordedQueuedCommandCompletion replays the one
// recording whose agent completes only through a queued_command attachment:
// regression 13-full-lifecycle-continue-8a525d27, agent a0ecfa598b8d3e4cb
// (launch on one line, completion as an attachment further down; no
// task-notification user line names it). The agent must be open after the
// launch line and closed once the rest of the transcript is read.
func TestTailer_BackgroundAgent_RecordedQueuedCommandCompletion(t *testing.T) {
	const agentID = "a0ecfa598b8d3e4cb"
	matches, err := filepath.Glob("../../../../../replaydata/agents/claudecode/regressions/13-full-lifecycle-continue-8a525d27/recordings/*/transcript.jsonl")
	if err != nil || len(matches) != 1 {
		t.Fatalf("want exactly one regression-13 recording, got %v (err %v)", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	launch := slices.IndexFunc(lines, func(l string) bool {
		return strings.Contains(l, `"async_launched"`) && strings.Contains(l, agentID)
	})
	if launch < 0 {
		t.Fatalf("no async_launched line for %s in %s", agentID, matches[0])
	}

	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	appendRaw(t, path, lines[:launch+1])
	tl := newCCTailer(path)
	if got := tailOpenAgents(t, tl); !slices.Contains(got, agentID) {
		t.Fatalf("open after the launch line = %v, want it to contain %s", got, agentID)
	}
	appendRaw(t, path, lines[launch+1:])
	if got := tailOpenAgents(t, tl); slices.Contains(got, agentID) {
		t.Errorf("open after the whole transcript = %v, still contains %s: its queued_command completion did not close it", got, agentID)
	}
}

// tailOneOpenLaunch writes a transcript holding one background launch of agent
// aaaa1111, tails it, and asserts the launch is open, so a close test cannot
// pass on a launch that never registered.
func tailOneOpenLaunch(t *testing.T) (string, *tailer.TranscriptTailer) {
	t.Helper()
	path := writeBgTranscript(t, []map[string]interface{}{
		agentLaunchResult("toolu_1", "aaaa1111", "async_launched"),
	})
	tl := newCCTailer(path)
	if got := tailOpenAgents(t, tl); !slices.Equal(got, []string{"aaaa1111"}) {
		t.Fatalf("open after launch = %v, want [aaaa1111]", got)
	}
	return path, tl
}

// appendRaw appends recorded lines verbatim, creating the file if needed.
func appendRaw(t *testing.T, path string, lines []string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}
