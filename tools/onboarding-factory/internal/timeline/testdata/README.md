# Synthetic run bundle for `of timeline` (#2224)

`bundle/` is a hand-written run bundle in the layout #2223's rig leaves
(`run-cell.sh`'s staging copy). Every value is synthetic: no real home path,
session or prompt. It was written by hand, not recorded, because the lanes it
exercises come from three PRs that had not merged when it was written:

| lane | file | from |
|---|---|---|
| driver, screen | `driver-steps.jsonl`, `panes/` | #2223 |
| transcript | `replaydata/agents/claudecode/scenarios/1-1_basic-turn/transcript.jsonl` | the rig's staged fixture |
| daemon | `recordings/*.jsonl` | `irrlichd --record` |
| decision | `recordings/trace/*.jsonl` | #2222 |
| ui | `ui-updates.jsonl` (`recv_ms` + `frame`) | #2225 |
| log | `daemon.log` (Go `log` prefix, no zone) | the daemon's stdout and stderr |

What each part is there to exercise:

- `panes/009-orphan.txt` is named by no driver step, so it has no time and is
  reported untimed.
- Step 3 of `driver-steps.jsonl` has `"pane": null` with a `pane_error` and a
  null `slot`.
- The transcript's `summary` line carries no timestamp; it is counted as
  untimed, never given a neighbour's time.
- `ui-updates.jsonl` holds a JSON frame, a frame with no session (a history
  tick), a `frame_text` line, a line with no `recv_ms`, and a truncated line.
- `daemon.log` holds one line with no stamp.
- `driver.log`, `driver.log.stdout.1` and `session_updates.jsonl` carry no
  per-line time and are listed as untimed sources.
- The staged `events.jsonl` is a copy of the recording. It must not be read as
  a second daemon source, or every daemon event would print twice.
- Two sessions, `sess-a` and `sess-b`, exercise `--session`.
- Equal timestamps across lanes (10:00:01.010, 10:00:03.510, 10:00:05.000,
  10:00:06.000) exercise the fixed lane order.

`bundle.timeline.golden` is `of timeline --log-tz UTC bundle`'s output.
