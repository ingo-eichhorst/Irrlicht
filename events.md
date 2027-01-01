# Irrlicht Session State Machine

## States (4, MECE)

| State | Definition |
|-------|-----------|
| **`working`** | Agent actively processing (tools, text generation, hooks, compaction, API retries) |
| **`waiting`** | User-blocking tool open -- agent needs user to respond (AskUserQuestion, ExitPlanMode) |
| **`ready`** | Agent idle at prompt, waiting for next user message |
| **`error`** | The session's own machinery failed -- provider refused or failed the call, credentials rejected, or Irrlicht could not read the session (#1796) |

`error` is NOT a tool failure. A grep that matched nothing or a build that
broke is the agent working normally and stays `working`.

The vocabulary is declared once, in `session.CanonicalStates()`; the daemon
derives both `IsCanonicalState` and every message that lists the states from
it, so this table is documentation rather than a second source of truth.

### Decision Tree

1. Is there an open user-blocking tool? **Yes** -> `waiting`
2. Is there an unrecovered session-level failure? **Yes** -> `error`
3. Is the agent actively processing? **Yes** -> `working`
4. Otherwise -> `ready`

Step 2 sits above step 3 deliberately: a terminal provider failure often
leaves a transcript tail that reads like a finished turn, so a lower placement
would report a failed session as `ready` -- green, and silent.

### Leaving `error`

Three ways out, and they clear the failure on different conditions. None is a
timeout and none has a minimum hold (`clearSessionErrorOnRecovery`, in the
tailer):

- `error -> working` when the user's next message arrives. This clears the
  sticky error IMMEDIATELY and UNCONDITIONALLY -- the function returns on
  `StartsNewUserTurn` before it examines the failure at all. A user who has
  typed again has moved on, and holding the previous turn's failure against the
  new one would pin the session red for the rest of its life.
- `error -> ready` on `turn_done`, but ONLY for a failure whose phase is
  `retrying` (`SessionError.ClearedByTurnBoundary`). A terminal failure is not
  retired by a turn boundary.
- An agent-initiated resume, but ONLY for a failure whose phase is `terminal`
  (`ParsedEvent.IsAgentResume`, gated on `SessionError.ClearedByAgentResume`,
  #1858): Claude Code's `isMeta` auto-continuation once a usage limit resets,
  which `StartsNewUserTurn` does not see. The pass that clears it is marked
  substantive, so the session is re-classified at once. Set only by claudecode
  today.

EVERY PRODUCER OF `error` READS A TRANSCRIPT. #1800 added one that did not --
the daemon synthesizing a failure when the agent PROCESS went away mid-turn --
and #1860 removed it. irrlicht is not the agent's parent, so it gets no exit
status on any platform: a segfault, an OOM kill, a `kill -9` and a clean
`exit(0)` are one observation, and the verdict had to be guessed from the
session's shape. The guess was wrong for the two commonest endings, an ESC
interrupt and a denied tool prompt, because the classifier's activity debounce
means the exit edge routinely reads a row that has not yet seen them. A process
exit therefore deletes the row again, whatever state the row was in --
knowingly giving up a genuine mid-turn crash, which now disappears silently
too, in exchange for never showing a false one.

Known and accepted: with no minimum hold, a provider error that recovers in a
few hundred milliseconds can enter and leave `error` inside one poll interval
and never be seen.

An errored session does not count toward concurrency, the same as `ready`.

---

## Application Lifecycle Events

These events manage the existence of sessions -- creation and deletion. They are independent of the lifecycle state machine.

| User Scenario | Before | After | Technical Trigger | Detection |
|--------------|--------|-------|-------------------|-----------|
| User opens Claude Code | no session | `ready` | `claude` process appears | Process scanner (`pgrep -x claude`, 1s poll) |
| User types first message | pre-session exists | real session created | New `.jsonl` file created | fsnotify CREATE |
| Real transcript appears for pre-session | pre-session + real session | real session only | `cleanupPreSessionsForProject` | Automatic on EventNewSession with transcript path |
| User exits normally (`/quit`, Ctrl-D) | any state | **deleted** | Process exits | kqueue NOTE_EXIT |
| Process killed (SIGKILL, SIGTERM, crash) | any state | **deleted** | Process exits | kqueue NOTE_EXIT |
| Transcript file deleted | any state | `ready` | File removed from disk | fsnotify REMOVE |
| Daemon starts, finds dead PID on disk | session file exists | **deleted** | `syscall.Kill(pid, 0)` returns ESRCH | Synchronous check in `seedFromDisk` |
| Dead PID detected during runtime | session exists | **deleted** | `syscall.Kill(pid, 0)` returns ESRCH | Periodic liveness sweep (5s) |

**deleted** = session file removed from disk and memory, `session_deleted` broadcast via WebSocket. The session ceases to exist.

### Pre-session Lifecycle

Pre-sessions (`proc-<pid>`) are synthetic sessions created by the process scanner before any transcript exists. They allow the UI to show a session as soon as the user opens Claude Code.

1. Process scanner detects `claude` process via `pgrep`
2. Checks `hasActiveSession`: skips if a real (transcript-backed, non-`proc-`) session already exists for this PID and project directory (`HasRealSessionForPID`, matched by transcript-path parent or CWD)
3. Creates pre-session with `proc-<pid>` ID, state `ready`
4. When real transcript arrives, pre-session is deleted and replaced by the real session

### PID Discovery and Monitoring

| Step | Mechanism | Details |
|------|-----------|---------|
| Discovery | the adapter's own `DiscoverPID` (e.g. Claude Code: `~/.claude/sessions/<pid>.json`, then a CWD match; Codex: the process holding the transcript open for writing, via `lsof`) | `DiscoverPIDWithRetry` on session creation: at once, then retried at 500ms, 1s, 2s; retried async on activity if PID=0 |
| Registration | `EVFILT_PROC NOTE_EXIT` | kqueue watches the PID for exit |
| Liveness sweep | `syscall.Kill(pid, 0)` | Every 5s, backing off to 15s after 3 consecutive clean sweeps; checks all sessions and deletes dead ones |
| Startup cleanup | `syscall.Kill(pid, 0)` | Synchronous in `seedFromDisk`; dead PIDs deleted before kqueue registration |

---

## Session State Transitions

These transitions change the lifecycle state of an existing session.

| User Scenario | Before | After | Technical Trigger | Detection |
|--------------|--------|-------|-------------------|-----------|
| User sends message, assistant starts | `ready` | `working` | Transcript write | fsnotify WRITE, `NeedsUserAttention()=false`, `IsAgentDone()=false` |
| Assistant calls tool (stop_reason=tool_use) | `working` | `working` | Transcript write | Open tool call count > 0 |
| Tool result returned, assistant continues | `working` | `working` | Transcript write | Activity event, agent still processing |
| Assistant finished turn (end_turn) | `working` | `ready` | `turn_duration` or `stop_hook_summary` system event | `IsAgentDone()=true` |
| User cancelled mid-turn (ESC) | `working` | `ready` | `[Request interrupted by user]` user event | classifier rule `user_interrupt` (`LastWasUserInterrupt=true`, no open tool call) |
| AskUserQuestion tool opened | `working` | `waiting` | Tool use in transcript | `NeedsUserAttention()=true` |
| ExitPlanMode tool opened | `working` | `waiting` | Tool use in transcript | `NeedsUserAttention()=true` |
| User answers question / approves plan | `waiting` | `working` | Tool result in transcript | `NeedsUserAttention()=false` |
| Provider refuses or fails the call, or credentials are rejected | `working` | `error` | Adapter parses a session-level failure out of the transcript | classifier rule `session error -> error`, signal `SignalSessionError`. The transcript path places NO hold -- the sticky error reaches the classifier through the tailer's own metrics; the signal names the rule's tier |
| User sends the next message after a failure | `error` | `working` | Transcript write | `clearSessionErrorOnRecovery` clears the failure on the message itself, before the turn's outcome is known |
| A RETRYING failure's next turn completes | `error` | `ready` | `turn_done` | `clearSessionErrorOnRecovery`, gated on `ClearedByTurnBoundary` -- a terminal failure stays `error` |

### Impossible Transitions

- `ready` -> `waiting`: Cannot skip `working`; any activity goes through `working` first
- `waiting` -> `ready` (via content): Agent cannot finish while a blocking tool is open; only process exit clears it (as deletion)

Both bullets predate `error` and constrain only the three original states. **No
impossibility is asserted about `error` in either direction** -- its edges are
the three in "Leaving `error`" above. If a genuine `error` impossibility is ever
established it belongs here; do not infer one from this list's silence.

**`error` sits BELOW the waiting rules.** The classifier is a ladder, and
`session_error` (the only error producer, and a transcript-tier one) is placed
under them: a live session that hit a provider failure and then opened a
blocking tool does read `waiting`, because the user really is being asked
something. #1800 briefly added a second error rule ABOVE them at TierProcess,
for a session whose process was dead and whose frozen transcript therefore kept
reporting an open blocking tool forever; #1860 removed that producer, so the
case no longer arises -- the row is deleted instead.

---

## Core Detection Logic

### `NeedsUserAttention()` -> triggers `waiting`

```
HasOpenToolCall=true AND any LastOpenToolNames entry is a user-blocking tool
  (AskUserQuestion, ExitPlanMode, question, ask_user_question, exit_plan_mode, ask_user, request_user_input)
```

### `IsAgentDone()` -> triggers `ready`

```
Guard:         never fires while HasOpenToolCall or HasLiveBackgroundProcess is true
Authoritative: HookTurnDone (Claude Code Stop hook)
Primary:       LastEventType == "turn_done"
Fallback:      LastEventType in {assistant, assistant_output}
```

### Turn Completion Signals

The transcript tailer maps these system events to `LastEventType = "turn_done"`:

| System Subtype | When Written |
|---------------|-------------|
| `turn_duration` | End of each agent turn (primary signal) |
| `stop_hook_summary` | After stop hooks run (fallback when turn_duration is absent) |
| `compact_boundary` | A manual `/compact` only (`compactMetadata.trigger` = `manual`); auto-compaction fires mid-turn and stays skipped |

### Transcript Event Classification

**Message events** (affect `LastEventType`):
`user`, `assistant`, `tool_use`, `tool_call`, `tool_result`, `user_message`, `assistant_message`, `user_input`, `assistant_output`, `message`, `assistant_streaming` (the claudecode parser's type for a mid-stream assistant chunk; deliberately not matched by `IsAgentDone`)

**System events** (do NOT affect `LastEventType`, except turn completion):
`turn_duration`, `stop_hook_summary`, `local_command`, `compact_boundary`, `api_error`

**Management events** (ignored):
`permission-mode`, `attachment`, `file-history-snapshot`, `progress`, `last-prompt`

### User-Blocking Tools

| Tool | Description |
|------|-------------|
| `AskUserQuestion` | Explicitly asks the user a question |
| `ExitPlanMode` | Asks the user to approve the plan |
| `question`, `ask_user_question`, `ask_user`, `request_user_input` | Other adapters' spellings of the ask-the-user tool |
| `exit_plan_mode` | GitHub Copilot's spelling of the plan-approval gate |

The set is `isUserBlockingTool` (`core/domain/session/metrics_predicates.go`); the match is exact, not case-folded.

Note: transcript silence on a non-blocking open tool call (e.g. a long-running build) is **not** used as a signal. Earlier versions of irrlicht had a 15s stale-tool timer that tried to infer permission-pending state from silence, but it could not distinguish a modal from a long-running tool and produced spurious `working → waiting` flicker. A narrower duration-based fallback does exist: an open permission-gated edit tool (`Edit`, `Write`, `MultiEdit`, `NotebookEdit`, `write_file`) that has stayed open past `stalledEditToolThreshold` (30s) sets `OpenToolStalled`, which the classifier routes to `waiting` (#488, #1130). Long-running tools (Bash, WebFetch, MCP) are excluded and rely on the adapter's hooks.

---

## Subagent Detection

Parent-child relationships are derived from the transcript path: Claude Code writes an `isSidechain` transcript under `<parent>/subagents/agent-*.jsonl` for every `Agent` tool call, and the fswatcher registers each as a child session linked via `ParentSessionID`. Parent sessions carry a `subagentSummary` under the JSON key `subagents`:

```
subagentSummary { total, working, waiting, ready, error int }
```

The per-state buckets sum to `total`: every child lands in exactly one of them.
`error` was added in #1801 for that reason — before it, an errored child was
counted in `total` and in none of the buckets, so a red subagent was invisible
in the one badge a user checks to find out why a parent is stuck.

Subagent sessions run independent state machines with the same states.

---

## Orthogonal Axes (not states)

| Axis | Values |
|------|--------|
| **Adapter** | `claude-code` / `codex` / `pi` / `aider` / `opencode` / `kiro-cli` / `kiro-ide` / `gemini-cli` / `antigravity` / `mistral-vibe` / `copilot` / `hermes` / `junie` / `muse` / `dsh` -- identifies source agent |
| **PressureLevel** | `safe` / `caution` / `warning` / `critical` -- context window utilization; `unknown` when there are no tokens or model yet, or no context window is known for the model |

---

## State Persistence

Session files: `~/Library/Application Support/Irrlicht/instances/<sessionID>.json`
Atomic writes via temp file + rename. Real-time updates fan out via WebSocket (`session_created`, `session_updated`, `session_deleted`).

There is no in-memory session store: `ListAll` reads the instances directory through `filesystem.SessionRepository`, behind a 3s TTL cache (`NewCachedSessionRepository`) that every `Save`/`Delete` invalidates.

## Session Discovery Paths

| Assistant | Transcript Location |
|-----------|-------------------|
| Claude Code | `~/.claude/projects/**/*.jsonl` |
| OpenAI Codex | `~/.codex/**/*.jsonl` |
| Pi | `~/.pi/agent/sessions/**/*.jsonl` |
| Aider | `<project-cwd>/.aider.chat.history.md` |
| OpenCode | `~/.local/share/opencode/opencode.db` (SQLite, polled — not a JSONL glob) |
| Kiro CLI | `~/.kiro/sessions/cli/*.jsonl` |
| Kiro IDE | `~/.kiro/sessions/<workspace-hash>/<session-id>/messages.jsonl` (plus a sibling `session.json`; relocatable via `$KIRO_HOME`) |
| Gemini CLI | `~/.gemini/tmp/**/chats/*.jsonl` |
| Antigravity | `~/.gemini/antigravity-cli/brain/**/transcript.jsonl` (CLI) and `~/.gemini/antigravity/brain/**/transcript.jsonl` (IDE) |
| Mistral Vibe | 2.x: `~/.vibe/logs/session/<session-id>/messages.jsonl`; 3.x: `~/.vibe/logs/session/unified/<session-id>/journal/<16 digits>.jsonl` (both with a `meta.json` in the `<session-id>` folder) |
| GitHub Copilot | `~/.copilot/session-state/<session-id>/events.jsonl` |
| Hermes Agent | `~/.hermes/state.db` (SQLite, polled — no transcript files) |
| Junie | `~/.junie/sessions/<session-id>/events.jsonl` (plus process sidecars under `~/.junie/processes/`) |
| Muse | `~/.local/share/muse/sessions/<YYYY>/<MM>/<DD>/<session-id>/session.jsonl` (nested subagent copies under each session's `subagent/<child-id>/`) |
| DeepSeek Harness | `~/.dsh/sessions/<cwd-key>/session-<uuid>/session.v<N>.jsonl.zstd` (zstd-compressed; relocatable via `$DSH_HOME`) |

---

## Lifecycle Event Kinds (recording/replay)

Underneath the state machine the daemon records typed lifecycle events for
session recording and replay. The vocabulary is declared once, in
`canonicalKinds` (`core/domain/lifecycle/event.go`); this list mirrors its 21
`Kind` values in declaration order.

| Kind | When it is recorded |
|------|---------------------|
| `transcript_new` | A session's transcript file appears for the first time |
| `transcript_activity` | Further writes to an already-known transcript |
| `transcript_removed` | A tracked transcript file is deleted |
| `pid_discovered` | A PID is bound to a session (`PIDManager.HandlePIDAssigned`) |
| `process_spawned` | Declared in the vocabulary; no current daemon path emits it |
| `process_exited` | A tracked agent process exits and its session row is deleted |
| `file_event` | Reserved for debounced working-directory file events; declared, not emitted yet |
| `state_transition` | `ClassifyState` changes a session's state |
| `parent_linked` | A child session is linked to its parent via `ParentSessionID` |
| `debounce_coalesced` | Rapid events inside the debounce window are coalesced into one |
| `debounce_terminal` | A terminal event bypasses the debounce window |
| `hook_received` | An agent hook request reaches the daemon |
| `presession_created` | The process scanner creates a `proc-<pid>` pre-session |
| `presession_removed` | A pre-session is superseded by its real session's transcript (one whose process exits first is recorded as `process_exited` instead) |
| `task_delta` | The tailer folds one task-list change into a session |
| `ui_detected` | Retired terminal read-back of a UI dialog; no daemon path emits it since #1875, kept so frozen recordings stay readable |
| `cache_bloat_detected` | A cache-creation regression is first detected for a (project, version) pair (#374) |
| `hold_expired` | An out-of-band signal hold is dropped because its wall-clock ceiling elapsed (#1360) |
| `hook_channel_silent` | A granted, installed hook channel delivered nothing for N turns; the adapter falls back to transcript signals (#1368) |
| `hook_channel_recovered` | A hook receipt arrives for an adapter previously declared silent |
| `hook_hold_released` | A hook-tier hold is dropped because its channel was declared silent |
