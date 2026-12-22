# Nightly re-verification 20261222T004405Z: RED

host `factory`, ref `0123456789ab`

**Why red:**
- codex/basic-turn is red
- codex/session-end is red
- the night halted all live driving (halted after codex/session-end: timeout); 1 cell(s) were never driven

## Agents

| agent | installed | verified | latest | cells | status |
|---|---|---|---|---|---|
| claudecode | 2.1.353 | 2.1.260 | 2.1.354 | 0 green, 0 yellow, 0 red, 0 not run | NOT RUN: shared config host: a live cell writes the real home |
| codex | 0.179.0 | 0.147.0 | 0.179.0 | 0 green, 1 yellow, 2 red, 0 not run | ran |
| pi | 1.10.0 | 0.83.0 | unknown (registry refused) | 0 green, 0 yellow, 0 red, 1 not run | ran |

## Cells

| agent | cell | verdict | detail |
|---|---|---|---|
| codex | basic-turn | RED | run ended in ERROR: transcript_recording_or_uuid_missing (classified transcript_missing); retry: the spec broke on axis state |
| codex | session-start | YELLOW | transcript format changed: +tool_names read |
| codex | session-end | RED | run-cell exited 124 and left no run manifest; no retry was recorded |
| pi | basic-turn | NOT RUN | halted after codex/session-end: timeout |

## Red cells

- **codex/basic-turn** (unattributed): run ended in ERROR: transcript_recording_or_uuid_missing (classified transcript_missing); retry: the spec broke on axis state. Evidence bundle: `runs/codex-basic-turn-2/codex/b` (under the night dir)
- **codex/session-end** (unattributed): run-cell exited 124 and left no run manifest; no retry was recorded
