# `of explain` fixtures

Synthetic `--record` runs for `internal/explain` and `of explain` (#2222). Each
case directory is laid out the way the recording rig leaves a run:
`<case>/recordings/<stem>.jsonl` is the daemon's raw recording and
`<case>/recordings/trace/<stem>.jsonl` its decision trace.

They are written by hand, not captured. Session ids are made up and the only
paths are under `/fixture/`, because this repo is public and a real run carries
home-directory paths. Nothing here is replay data: `cmd/replay` never reads it.

- `held-pass/` — one session that goes working → waiting, then has two passes
  whose working verdict the waiting-exit dwell holds (6 s, then 1 s left), then
  publishes waiting → working. A second session's lines are interleaved, so a
  reader that does not filter by session shows them.
