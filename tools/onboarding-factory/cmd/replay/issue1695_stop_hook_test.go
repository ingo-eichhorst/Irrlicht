package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

// Issue #1695: before this file, a `hook_received{Stop}` in a committed sidecar
// changed no byte of any golden. HookStop was absent from session's
// hookSignalEffects, so applyHookEvent returned at its first line — and even
// once a row was added the transition was still swallowed, by a stale per-pass
// NoSubstantiveActivity carried in from the last transcript batch. Both are
// fixed; what is easy to lose again is the KNOWLEDGE that the fix reaches
// anything, because the shape of losing it is silence: a catalog whose only
// gradeable Stop is retired, or a harness that stops reaching applyHookEvent,
// looks exactly like a catalog that is fine.
//
// So the population is measured every run rather than described. Two things
// come out of it:
//
//   - stopHookCensus, machine-printed and committed, the idiom #1503 and #1480
//     use. It moves when a Stop-bearing recording is added or retired, and the
//     failure names what moved.
//   - a hard floor: at least one Stop in the catalog must be REPRODUCED, and a
//     catalog carrying no Stop at all is a refusal rather than a pass.
//
// A Stop is counted as reproduced only when a replayed transition sits at the
// hook's OWN virtual time. That is exact rather than approximate: applyHookEvent
// stamps transitionCtx.virtTime with hookEv.Timestamp, so a transition at that
// instant came from that hook and from nothing else. Matching on `cause:
// "hook"` alone would not attribute it — 5 of the catalog's hook-bearing
// sidecars carry a PermissionRequest or a PreToolUse, which produce the same
// cause.

// stopRecording is one committed recording's Stop standing.
type stopRecording struct {
	// Stops is how many hook_received{Stop} events the sidecar carries, for
	// ANY session — including sessions the replay does not drive.
	Stops int
	// Reproduced is how many of them produced a replayed transition at the
	// hook's own virtual time.
	Reproduced int
	// Why records, for a recording where Reproduced < Stops, what the walk
	// could tell about the shortfall. It is prose, but it is DERIVED prose:
	// the walk writes it from what it observed, so it cannot describe a
	// recording that has changed underneath it.
	Why string
}

// stopHookCensus is every recording in replaydata/ whose sidecar carries a
// Stop hook, with how many of those Stops the replay reproduces.
//
// The two zero rows are the finding this file exists to keep visible, and they
// correct the claim #1695 was filed with ("affects both hook adapters equally —
// claudecode's Stop-bearing recordings have the same property"). Measured at
// #1695: replaydata/agents/claudecode/ carried NO Stop-bearing sidecar at all —
// its 15 hook-bearing recordings were PermissionRequest / PreToolUse /
// PostToolUse / PostToolUseFailure only. The catalog's two zero rows are
// co-resident claude-code sessions inside another adapter's multi-agent
// recording, and neither is gradeable for a reason that has nothing to do with
// Stop handling.
//
// #1699 closed the claudecode gap by RECORDING one, which is the only thing
// that could: those two zero rows carry a real, correctly-handled claudecode
// Stop and are ungradeable for reasons a harness change cannot reach. Note what
// the two Reproduced:1 rows do NOT have in common, because it is the reason the
// claudecode row is worth its own recording rather than a duplicate of codex's:
// in codex's, the DAEMON flipped 0.8ms after the POST, so replay and daemon
// agree; in claudecode's, the daemon's own flip landed 2.1s later at the next
// debounce boundary (still decided_by_tier "hook", sidecar seq 187) while replay
// flips at the hook's own timestamp. Same channel, opposite side of the debounce
// — see knownFirstTransitionDrift's neighbours in issue1480_timing_test.go.
//
// Regenerate by pasting the literal the test prints.
var stopHookCensus = map[string]stopRecording{
	"claudecode/scenarios/1-1_session-start/recordings/2026-09-06-03-08-46_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/1-3_long-idle-live-session/recordings/2026-09-06-05-20-24_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_new event names a real session",
	},
	"claudecode/scenarios/1-8_model-context-display/recordings/2026-09-06-05-17-35_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/2-12_context-compaction/recordings/2026-09-07-19-58-09_irrlichd-0.6.2+e286fcf/transcript.jsonl": {
		Stops: 2, Reproduced: 2,
	},
	"claudecode/scenarios/2-13_turn-end-terminal-text/recordings/2026-08-19-19-59-30_irrlichd-0.5.10+ae85182/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/2-13_turn-end-terminal-text/recordings/2026-09-06-04-31-05_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/2-17_user-blocking-question/recordings/2026-09-06-23-47-16_irrlichd-0.6.2+388aba0.dirty/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"claudecode/scenarios/2-1_basic-turn/recordings/2026-09-06-03-09-52_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/2-21_streaming-partial-writes/recordings/2026-09-06-03-38-24_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/2-2_auto-executed-tool-call/recordings/2026-09-06-05-16-45_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/2-4_self-correction-iteration/recordings/2026-09-06-05-15-59_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"claudecode/scenarios/2-6_long-agentic-session-stress/recordings/2026-09-07-00-53-07_irrlichd-0.6.2+8e837de.dirty/transcript.jsonl": {
		Stops: 4, Reproduced: 4,
	},
	"claudecode/scenarios/2-8_autonomous-loop-iteration-limit/recordings/2026-09-07-22-36-31_irrlichd-0.6.2+c858d61/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/3-1_foreground-subagent/recordings/2026-09-06-23-53-54_irrlichd-0.6.2+388aba0.dirty/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"claudecode/scenarios/3-2_background-subagent/recordings/2026-09-07-01-18-12_irrlichd-0.6.2+31a628a/transcript.jsonl": {
		Stops: 4, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"claudecode/scenarios/3-3_background-process/recordings/2026-09-06-03-50-56_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/5-1_token-accounting/recordings/2026-09-06-16-27-05_irrlichd-0.6.2+6a19827/transcript.jsonl": {
		Stops: 3, Reproduced: 3,
	},
	"claudecode/scenarios/5-2_model-identification/recordings/2026-09-06-04-31-52_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"claudecode/scenarios/5-6_subscription-detection/recordings/2026-09-06-05-10-46_irrlichd-0.6.2+e19d325/transcript.jsonl": {
		Stops: 2, Reproduced: 2,
	},
	"claudecode/scenarios/5-8_task-estimate-marker/recordings/2026-09-06-16-28-18_irrlichd-0.6.2+7a9e813/transcript.jsonl": {
		Stops: 4, Reproduced: 4,
	},
	"codex/scenarios/2-13_turn-end-terminal-text/recordings/2026-08-18-00-42-27_irrlichd-0.5.10+1869727/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"copilot/scenarios/4-2_multiple-agents-same-workspace/recordings/2026-08-05-17-26-52_irrlichd-0.5.9+5b580ea/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"deepseek-harness/scenarios/4-2_multiple-agents-same-workspace/recordings/2026-09-19-04-09-53_irrlichd-0.6.4+02298d8/transcript.jsonl.zstd": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"hermes/scenarios/4-2_multiple-agents-same-workspace/recordings/2026-08-03-01-11-06_irrlichd-0.5.9+aef737b/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session 20260803_011105_d40f63",
	},
	"kiro-cli/scenarios/2-2_auto-executed-tool-call/recordings/2026-08-22-03-52-01_irrlichd-0.5.10+1f26512/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/1-1_session-start/recordings/2026-12-01-21-14-11_irrlichd-0.6.10+e610ec3/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/1-2_session-end/recordings/2026-12-27-12-46-38_irrlichd-0.6.12+5d1a7dc/transcript.jsonl": {
		Stops: 2, Reproduced: 1,
		Why: "some Stops name a session the replay does not drive",
	},
	"mistral-vibe-v3/scenarios/1-3_long-idle-live-session/recordings/2026-12-01-22-11-40_irrlichd-0.6.10+d423ad5/transcript.jsonl": {
		Stops: 2, Reproduced: 2,
	},
	"mistral-vibe-v3/scenarios/1-4_session-resume/recordings/2026-12-27-12-51-30_irrlichd-0.6.12+5d1a7dc/transcript.jsonl": {
		Stops: 2, Reproduced: 2,
	},
	"mistral-vibe-v3/scenarios/1-6_checkpoint-rewind/recordings/2026-12-27-15-52-35_irrlichd-0.6.12+03d0c93/transcript.jsonl": {
		Stops: 3, Reproduced: 3,
	},
	"mistral-vibe-v3/scenarios/2-10_mid-turn-message-queued/recordings/2026-12-25-00-43-12_irrlichd-0.6.11+8bcb342/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		// Written by hand: the generated text ("every Stop names a session the
		// replay does not drive") is gradeStops' catch-all and is wrong here.
		// The hooks name the driven session. Printing r.lastMetrics in
		// applyHookEvent showed HasOpenToolCall true at each of them, and false
		// in 2-11 and 2-5, whose Stops do reproduce.
		Why: "the replay judges the Stop on its last read, which falls inside a tool call; the daemon rereads the journal",
	},
	"mistral-vibe-v3/scenarios/2-11_auto-classified-permission/recordings/2026-12-25-00-40-06_irrlichd-0.6.11+8bcb342/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-12_context-compaction/recordings/2026-12-25-12-46-43_irrlichd-0.6.11+8748367/transcript.jsonl": {
		Stops: 2, Reproduced: 2,
	},
	"mistral-vibe-v3/scenarios/2-13_turn-end-terminal-text/recordings/2026-12-01-21-14-40_irrlichd-0.6.10+e610ec3/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-15_shell-escape-command/recordings/2026-12-27-17-45-00_irrlichd-0.6.12+806cd69/transcript.jsonl": {
		Stops: 2, Reproduced: 2,
	},
	"mistral-vibe-v3/scenarios/2-16_oversized-transcript-line/recordings/2026-12-01-21-19-30_irrlichd-0.6.10+e610ec3/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-17_user-blocking-question/recordings/2026-12-27-17-41-49_irrlichd-0.6.12+806cd69/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		// Written by hand, as for 2-7, and checked the same way: the hook names
		// the driven session, and the replay still had a tool open at it. The shell
		// command had ended 0.54 s before.
		Why: "at the hook the replay's last metrics still have the turn's shell command open",
	},
	"mistral-vibe-v3/scenarios/2-1_basic-turn/recordings/2026-11-30-22-43-10_irrlichd-0.6.10+4030afc/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-21_streaming-partial-writes/recordings/2026-12-01-21-16-31_irrlichd-0.6.10+e610ec3/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-2_auto-executed-tool-call/recordings/2026-12-01-21-18-34_irrlichd-0.6.10+e610ec3/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-4_self-correction-iteration/recordings/2026-12-01-21-20-43_irrlichd-0.6.10+e610ec3/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-5_synchronous-slash-command/recordings/2026-12-25-00-39-35_irrlichd-0.6.11+8bcb342/transcript.jsonl": {
		Stops: 1, Reproduced: 1,
	},
	"mistral-vibe-v3/scenarios/2-6_long-agentic-session-stress/recordings/2026-12-27-17-43-59_irrlichd-0.6.12+806cd69/transcript.jsonl": {
		Stops: 4, Reproduced: 1,
		// Written by hand, as for 2-7, and checked the same way: all four hooks
		// name the driven session, and the replay still had a tool open at the
		// first three. Their last shell commands had ended 0.54, 0.83 and 0.40 s
		// before. The fourth turn uses no tool.
		Why: "at three hooks the replay's last metrics still have the turn's last shell command open",
	},
	"mistral-vibe-v3/scenarios/2-7_autonomous-loop/recordings/2026-12-27-16-01-23_irrlichd-0.6.12+6505197/transcript.jsonl": {
		Stops: 4, Reproduced: 2,
		// Written by hand, as for 2-10: all four hooks name the driven session.
		// Printing r.lastMetrics in applyHookEvent showed an open tool at the
		// first and the third. The shell command had ended 0.7 s and 2.0 s
		// before them, inside the 2 s window that had not closed yet; the
		// daemon reads the file again at the hook.
		Why: "at two hooks the replay's last metrics still have the turn's shell command open",
	},
	"mistral-vibe-v3/scenarios/4-1_multiple-sessions-same-cwd/recordings/2026-12-27-12-52-31_irrlichd-0.6.12+5d1a7dc/transcript.jsonl": {
		Stops: 3, Reproduced: 2,
		Why: "some Stops name a session the replay does not drive",
	},
	"mistral-vibe-v3/scenarios/5-1_token-accounting/recordings/2026-12-01-21-08-29_irrlichd-0.6.10+75b6f7e/transcript.jsonl": {
		Stops: 3, Reproduced: 3,
	},
	"mistral-vibe-v3/scenarios/5-8_task-estimate-marker/recordings/2026-12-25-00-45-12_irrlichd-0.6.11+8bcb342/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		// Written by hand: the generated text ("every Stop names a session the
		// replay does not drive") is gradeStops' catch-all and is wrong here.
		// The hooks name the driven session. Printing r.lastMetrics in
		// applyHookEvent showed HasOpenToolCall true at each of them, and false
		// in 2-11 and 2-5, whose Stops do reproduce.
		Why: "the replay judges the Stop on its last read, which falls inside a tool call; the daemon rereads the journal",
	},
	"mistral-vibe/scenarios/2-1_basic-turn/recordings/2026-08-22-03-50-34_irrlichd-0.5.10+763e5ca/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session session_20260822_015033_156d37d3",
	},
	"muse/scenarios/4-2_multiple-agents-same-workspace/recordings/2026-09-14-20-38-11_irrlichd-0.6.3+276a199/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
	"opencode/scenarios/2-5_synchronous-slash-command/recordings/2026-08-22-14-10-01_irrlichd-0.5.10+ae8b836/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_fd69f27acffePoG9lVtPjn9640",
	},
	// #2109: the opencode-v2 column (OpenCode 2.x through the service API) —
	// P5a's three smoke cells, P5b-1's cells 1-*, 3-*, 4-*, 5-* and P5b-2's
	// remaining 2-* cells. Like every opencode recording, the 2.x watcher
	// emits activity with no file_size, so the sidecar cannot drive the replay
	// and each Stop — the 2.x plugin's session.execution.* turn end, a failed
	// one included — is graded transcript-only. 3-4 is absent: its turn is
	// killed with the service, so no Stop fires.
	"opencode-v2/scenarios/1-1_session-start/recordings/2026-11-08-10-19-29_irrlichd-0.6.7+3c9015d/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e458b3370ffehdxLJib5HUMN9K",
	},
	"opencode-v2/scenarios/1-2_session-end/recordings/2026-11-08-11-12-27_irrlichd-0.6.7+11d6faa/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e455ab333ffeAItY0NVgf8ldN0",
	},
	"opencode-v2/scenarios/1-3_long-idle-live-session/recordings/2026-11-08-10-20-32_irrlichd-0.6.7+9ba95b2/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e458a3c46ffedZ8Uj1tNj9vNfk",
	},
	"opencode-v2/scenarios/1-4_session-resume/recordings/2026-11-08-10-58-48_irrlichd-0.6.7+654418a/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e456732b3ffejLTkE55Kdf5Xyz",
	},
	"opencode-v2/scenarios/1-5_session-reset/recordings/2026-11-08-10-57-36_irrlichd-0.6.7+40ba2f0/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e45684d50ffeYLQ8XjWrIw22dK",
	},
	"opencode-v2/scenarios/1-6_checkpoint-rewind/recordings/2026-11-08-11-01-11_irrlichd-0.6.7+7526222/transcript.jsonl": {
		Stops: 3, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e456501e3ffe9v2HHs9jbre74i",
	},
	"opencode-v2/scenarios/1-8_model-context-display/recordings/2026-11-08-10-26-31_irrlichd-0.6.7+0907390.dirty/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e4584c131ffe2xjSX2gBXkfv1D",
	},
	"opencode-v2/scenarios/2-10_mid-turn-message-queued/recordings/2026-11-08-18-47-51_irrlichd-0.6.7+f954356/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43b9c6acffeHljbx052KFOohc",
	},
	"opencode-v2/scenarios/2-11_auto-classified-permission/recordings/2026-11-08-18-35-58_irrlichd-0.6.7+2e8d1de/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c4a784ffelOiR7racP4pxsX",
	},
	"opencode-v2/scenarios/2-13_turn-end-terminal-text/recordings/2026-11-08-18-33-43_irrlichd-0.6.7+0d5c53c/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c6b8d6ffekWMr7XIYwDZ4XW",
	},
	"opencode-v2/scenarios/2-14_turn-aborted-by-error/recordings/2026-11-08-18-53-21_irrlichd-0.6.7+29cfcab/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43b4bd44ffeSUP3ekO0vmGVta",
	},
	"opencode-v2/scenarios/2-15_shell-escape-command/recordings/2026-11-08-18-46-48_irrlichd-0.6.7+861013a/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43babf10ffeqpTCgyMs5WUSIg",
	},
	"opencode-v2/scenarios/2-19_tool-gate-permission-prompt/recordings/2026-11-08-01-48-42_irrlichd-0.6.7+dc1fdce/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e475ed2c5ffeJfSEv1V9umg51m",
	},
	"opencode-v2/scenarios/2-1_basic-turn/recordings/2026-11-08-01-45-32_irrlichd-0.6.7+901d7ba/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e4761b88dffeHGB41U241wRyry",
	},
	"opencode-v2/scenarios/2-20_user-esc-interrupt/recordings/2026-11-08-01-50-20_irrlichd-0.6.7+aa12987/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e475d55b9ffeCz8SRfSn02Idsu",
	},
	"opencode-v2/scenarios/2-21_streaming-partial-writes/recordings/2026-11-08-18-38-09_irrlichd-0.6.7+a4c4103/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c2a97affeBba7TcBgMCYXN6",
	},
	"opencode-v2/scenarios/2-26_permission-gate-non-mutating-tool/recordings/2026-11-08-18-42-19_irrlichd-0.6.7+7a5c1d6/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43bed96effe76Twr3FFoTGJoz",
	},
	"opencode-v2/scenarios/2-2_auto-executed-tool-call/recordings/2026-11-08-18-34-52_irrlichd-0.6.7+4aa5e7a/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c5a8a6ffe4LibSrQY0PR8Kn",
	},
	"opencode-v2/scenarios/2-3_task-list/recordings/2026-11-08-18-39-09_irrlichd-0.6.7+f026587/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c1bee0ffe676vdQU4FsiIEz",
	},
	"opencode-v2/scenarios/2-4_self-correction-iteration/recordings/2026-11-08-18-37-10_irrlichd-0.6.7+04c42e0/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c390deffeiaAopbH7sBMv3k",
	},
	"opencode-v2/scenarios/2-6_long-agentic-session-stress/recordings/2026-11-08-18-40-21_irrlichd-0.6.7+c7c3b9b/transcript.jsonl": {
		Stops: 6, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43c0a787ffeu7Mu8jDpH74Ij2",
	},
	"opencode-v2/scenarios/2-9_token-quota-exhausted/recordings/2026-11-08-18-52-21_irrlichd-0.6.7+65e2788/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e43b5a9caffeOuJKqhVhmFFeM2",
	},
	"opencode-v2/scenarios/3-1_foreground-subagent/recordings/2026-11-08-10-35-26_irrlichd-0.6.7+742df6c/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e457c9598ffe2EgAmbm0aEBp3x",
	},
	"opencode-v2/scenarios/3-2_background-subagent/recordings/2026-11-08-11-04-22_irrlichd-0.6.7+e968be4/transcript.jsonl": {
		Stops: 3, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e45621bf4ffenRVsKCbDYO9u6S",
	},
	"opencode-v2/scenarios/4-1_multiple-sessions-same-cwd/recordings/2026-11-08-10-45-14_irrlichd-0.6.7+a221738/transcript.jsonl": {
		Stops: 3, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e45739d2bffeAkOPGlzdDyfVMy",
	},
	"opencode-v2/scenarios/5-1_token-accounting/recordings/2026-11-08-10-27-38_irrlichd-0.6.7+c409505.dirty/transcript.jsonl": {
		Stops: 3, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e4583ba32ffek2CxFzTNtayYZ3",
	},
	"opencode-v2/scenarios/5-2_model-identification/recordings/2026-11-08-11-02-14_irrlichd-0.6.7+77576bf/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e45640ddfffesBALpNnNZh9BY0",
	},
	"opencode-v2/scenarios/5-3_model-switch-midsession/recordings/2026-11-08-11-03-00_irrlichd-0.6.7+b1189a9/transcript.jsonl": {
		Stops: 2, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e45635b50ffeiGOyiQj5Z6qFLx",
	},
	"opencode-v2/scenarios/5-8_task-estimate-marker/recordings/2026-11-08-10-32-45_irrlichd-0.6.7+65cae3c/transcript.jsonl": {
		Stops: 3, Reproduced: 0,
		Why: "the sidecar could not drive this replay: sidecar cannot drive a replay: no transcript_activity events with file_size for primary session ses_e457f0989ffetNv0kdCBsqJSxg",
	},
	"pi/scenarios/1-1_session-start/recordings/2026-08-22-14-14-18_irrlichd-0.5.10+ae8b836/transcript.jsonl": {
		Stops: 1, Reproduced: 0,
		Why: "every Stop names a session the replay does not drive",
	},
}

// READ THE `Why` STRINGS AS WHAT THEY ARE, which the two rows added by #1770
// make worth spelling out because both are easy to misread as an accusation.
//
// `hook_name` in a sidecar is NOT the adapter's wire name. Every adapter whose
// turn-end event routes through SessionDetector.HandleStopHook records the
// CANONICAL session.HookStop — the literal string "Stop" — whatever it was
// called on the wire: pi's `agent_settled` (pi/hooks.go:194), opencode's
// `session.idle` (opencode/hooks.go:206), mistral-vibe's `post_agent_turn`,
// kiro-cli's lowercase `stop`. session_detector_lifecycle.go:343 passes
// session.HookStop, not the wire name. So a "Stop" in a pi or opencode
// recording is that adapter's own hook, and the thing that attributes it is
// the SESSION_ID: both rows above name their own adapter's session
// (`ses_…` / the pi rollout stem), not a foreign one.
//
// And "every Stop names a session the replay does not drive" is gradeStops'
// CATCH-ALL for Reproduced == 0 with no sidecar fallback — it is inferred from
// the timestamp match failing, not measured from session ownership. The pi row
// carries it because the hook lands BEFORE the transcript activity that drives
// the replayed transitions, so no replayed transition sits at the hook's own
// virtual time. It is not evidence that the Stop belongs to another agent.

// sidecarHookEvent is the sliver of lifecycle.Event this walk reads. Decoded
// locally rather than through lifecycle.Event so a future field addition there
// cannot change what this measures.
type sidecarHookEvent struct {
	Kind      string    `json:"kind"`
	SessionID string    `json:"session_id"`
	HookName  string    `json:"hook_name"`
	TS        time.Time `json:"ts"`
}

func TestStopHookIsGradedByTheCommittedCatalog(t *testing.T) {
	root := replaydataRoot(t)
	measured := map[string]stopRecording{}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Base(path) != eventsSidecarName {
			return nil
		}
		if name, rec, ok := measureStopsIn(t, root, path); ok {
			measured[name] = rec
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk replaydata/agents: %v", err)
	}

	// Fail loudly rather than pass quietly. An empty walk and a healthy one
	// must not produce the same output: with no Stop in the catalog every
	// assertion below is vacuously satisfied, which is precisely the state
	// #1695 was filed about (a Stop channel exercised at record time and
	// graded by nothing).
	if len(measured) == 0 {
		t.Fatal("no committed sidecar carries a hook_received{Stop} — this check cannot run, " +
			"and a Stop-handling regression is once again invisible to every golden (#1695). " +
			"Record one, or delete this file and say in the PR that the coverage went with it")
	}

	t.Logf("#1695 Stop census, measured over %d Stop-bearing recording(s):\n\n%s",
		len(measured), stopCensusLiteral(measured))

	assertSomeStopIsReproduced(t, measured)
	assertCensusMatches(t, measured)
}

// assertSomeStopIsReproduced is the floor: whatever the census says about
// individual recordings, at least one Stop in the catalog must produce a
// transition, or the channel is once again exercised at record time and graded
// by nothing.
func assertSomeStopIsReproduced(t *testing.T, measured map[string]stopRecording) {
	t.Helper()
	var total int
	for _, r := range measured {
		total += r.Reproduced
	}
	if total > 0 {
		return
	}
	t.Errorf("the catalog carries %d Stop-bearing recording(s) and the replay reproduces "+
		"NONE of their Stops. Either hookSignalEffects lost its HookStop row, or "+
		"applyHookEvent stopped reaching the classifier — both leave every golden "+
		"byte-identical and both are #1695 returning", len(measured))
}

// assertCensusMatches compares the measurement to the committed literal in BOTH
// directions. Both matter and they catch opposite things: an unlisted recording
// is a change in what this repo can grade arriving unannounced, and a listed one
// the walk no longer reaches is either a retirement or a walk that stopped
// pairing — the #1517 blindness, which reads as health from the inside.
func assertCensusMatches(t *testing.T, measured map[string]stopRecording) {
	t.Helper()
	for _, name := range sortedKeys(measured) {
		got, want := measured[name], stopHookCensus[name]
		if _, known := stopHookCensus[name]; !known {
			t.Errorf("%s carries %d Stop(s) and is not in stopHookCensus — a new Stop-bearing "+
				"recording is a change in what this repo can grade, so it lands in the census "+
				"deliberately rather than by nobody noticing", name, got.Stops)
			continue
		}
		if got.Stops != want.Stops || got.Reproduced != want.Reproduced {
			t.Errorf("%s: measured {Stops:%d Reproduced:%d}, census says {Stops:%d Reproduced:%d}",
				name, got.Stops, got.Reproduced, want.Stops, want.Reproduced)
		}
	}
	for _, name := range sortedKeys(stopHookCensus) {
		if _, ok := measured[name]; !ok {
			t.Errorf("stopHookCensus names %s, which the walk no longer reaches — a retired or "+
				"renamed recording, or a walk that stopped pairing", name)
		}
	}
}

// measureStopsIn grades one sidecar's Stops, returning the name it is filed
// under in the census and ok=false for a sidecar carrying no Stop at all.
//
// A recording that cannot be replayed is REPORTED with Why rather than skipped:
// "this sidecar has no gradeable Stop" and "this sidecar was never looked at"
// must not produce the same census row, which is the whole shape #1695 is about.
func measureStopsIn(t *testing.T, root, sidecar string) (string, stopRecording, bool) {
	t.Helper()
	stops := stopTimestamps(t, sidecar)
	if len(stops) == 0 {
		return "", stopRecording{}, false
	}
	transcript, paired := pairedTranscript(filepath.Dir(sidecar))
	if !paired {
		return rel(root, sidecar), stopRecording{
			Stops: len(stops), Why: "no transcript is paired with this sidecar",
		}, true
	}
	name := rel(root, transcript)

	tp, sp, useSidecar := resolveInputPaths(transcript)
	if !useSidecar {
		return name, stopRecording{
			Stops: len(stops),
			Why:   "the sidecar cannot drive a replay at all (transcript-only fallback)",
		}, true
	}
	report, err := runReplay(tp, sp, useSidecar, replaySettingsForTest(t, tp))
	if err != nil {
		t.Errorf("runReplay(%s): %v", name, err)
		return name, stopRecording{Stops: len(stops), Why: "runReplay failed"}, true
	}
	return name, gradeStops(stops, report), true
}

// stopTimestamps returns the ts of every hook_received{Stop} in a sidecar.
func stopTimestamps(t *testing.T, sidecar string) []time.Time {
	t.Helper()
	f, err := os.Open(sidecar)
	if err != nil {
		t.Fatalf("open sidecar %s: %v", sidecar, err)
	}
	defer f.Close()

	var out []time.Time
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev sidecarHookEvent
		if json.Unmarshal(line, &ev) != nil {
			continue // a sidecar line this walk cannot read carries no Stop it can attribute
		}
		if ev.Kind == "hook_received" && ev.HookName == session.HookStop {
			out = append(out, ev.TS)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan sidecar %s: %v", sidecar, err)
	}
	return out
}

// gradeStops counts how many of a recording's Stops produced a replayed
// transition at the hook's own virtual time.
func gradeStops(stops []time.Time, report *replayReport) stopRecording {
	at := map[int64]bool{}
	for _, tr := range report.Transitions {
		at[tr.VirtualTime.UnixNano()] = true
	}
	r := stopRecording{Stops: len(stops)}
	for _, ts := range stops {
		if at[ts.UnixNano()] {
			r.Reproduced++
		}
	}
	switch {
	case r.Reproduced == r.Stops:
	case report.SidecarFallback != "":
		// The report says so itself, so quote it rather than infer: a
		// transcript-only replay never reaches applyHookEvent at all, which is
		// a different shortfall from a Stop naming a foreign session.
		r.Why = "the sidecar could not drive this replay: " + report.SidecarFallback
	case r.Reproduced == 0:
		r.Why = "every Stop names a session the replay does not drive"
	default:
		r.Why = "some Stops name a session the replay does not drive"
	}
	return r
}

// stopCensusLiteral renders the measured census as the Go source to paste over
// stopHookCensus. Rendered from the measurement rather than reported in prose,
// because the transcription step is where a stale figure enters (#1503).
func stopCensusLiteral(m map[string]stopRecording) string {
	var b strings.Builder
	b.WriteString("var stopHookCensus = map[string]stopRecording{\n")
	for _, name := range sortedKeys(m) {
		r := m[name]
		fmt.Fprintf(&b, "\t%q: {\n\t\tStops: %d, Reproduced: %d,\n", name, r.Stops, r.Reproduced)
		if r.Why != "" {
			fmt.Fprintf(&b, "\t\tWhy: %q,\n", r.Why)
		}
		b.WriteString("\t},\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func sortedKeys(m map[string]stopRecording) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
