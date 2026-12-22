#!/usr/bin/env bash
# steps.sh — one timestamped line and one pane snapshot per driver step (#2223).
#
# Before this, no driver recorded WHEN it ran a step or what the screen showed
# when it did: 10 of the 15 stream the pane continuously through `tmux
# pipe-pane` into driver.log.stdout.<slot>, untimed (`git grep -l pipe-pane --
# 'replaydata/agents/*/driver-interactive.sh' | wc -l`), and the rest keep
# nothing. A run could not be lined up against its own daemon events afterwards.
#
#   drive_step_mark <step-type> [<pane-target>]
#
# appends one JSON line to $STAGING/driver-steps.jsonl:
#
#   {"ts_ms": 1797455232312, "n": 3, "step": "send", "slot": 1,
#    "pane": "panes/003-send.txt"}
#
# and saves `tmux capture-pane -p` of <pane-target>, as the pane stands just
# before the step runs, to $STAGING/panes/<n>-<step>.txt. ts_ms is taken as the
# line is written, after the capture and just before the step runs. n counts this
# staging dir's marks from 1; slot is the driver's 1-based ACTIVE slot, or null
# for a driver without slots. Every driver calls it once per step, as the last
# line before its `case "$type" in` dispatcher, so the slot switch a step asks
# for has already happened (recipe-lint.sh's recipe_lint_step_mark_gaps holds
# every driver to that placement). So n counts the steps that reached the
# dispatcher: a step refused before it (an invalid {"session": N} target, which
# ends the run) leaves no line. Headless drivers (driver.sh) have no dispatcher
# and leave no driver-steps.jsonl.
#
# A step without a pane still gets its line, with "pane": null and a
# "pane_error" saying why:
#   - an empty <pane-target>: a column with no tmux pane at all (opencode-v2
#     drives an HTTP service; opencode's headless path runs `opencode run`);
#   - a capture that failed: tmux's own first line of stderr.
# It never aborts the driver: every interactive driver runs under
# `set -euo pipefail`, and this runs between two steps of a live recording.
# A failed append is a warning on stderr, never a non-zero return.
#
# Every literal `tmux` the mark needs is in this file, never in a driver's call
# line: driver_launches_tmux (tools/onboarding-factory/scripts/lib/
# tmux-teardown-check.sh) reads the DRIVER file, and opencode-v2's must keep
# reading as "launches no tmux".
#
# Driver-owned globals read: STAGING, ACTIVE (optional).
# Sourced as a library; MUST NOT call `set` at top level.

drive_step_mark() {
  local step="${1:-}" target="${2:-}" dir="${STAGING:-}" log n=1 safe p pane="" err=""
  [[ -n "$dir" && -d "$dir" ]] || return 0
  log="$dir/driver-steps.jsonl"
  # Counted from the log, not kept in a global: a mark made in a subshell still
  # numbers the next one right.
  if [[ -f "$log" ]]; then
    n=$(( $(wc -l < "$log") + 1 ))
  fi
  safe="${step//[^A-Za-z0-9_-]/_}"
  printf -v p 'panes/%03d-%s.txt' "$n" "${safe:-step}"
  if [[ -z "$target" ]]; then
    err="no pane target"
  elif [[ ! -d "$dir/panes" ]] && ! mkdir -p "$dir/panes" 2>/dev/null; then
    err="could not create $dir/panes"
  elif err="$(tmux capture-pane -p -t "$target" 2>&1 >"$dir/$p")"; then
    pane="$p" err=""
  else
    rm -f "$dir/$p"
    err="${err%%$'\n'*}"
    err="${err:-tmux capture-pane failed}"
  fi
  # ts_ms is jq's clock: BSD date has no %N, and this jq runs anyway.
  jq -nc --argjson n "$n" --arg step "$step" --arg slot "${ACTIVE:-}" \
    --arg pane "$pane" --arg err "$err" \
    '{ts_ms: (now * 1000 | floor), n: $n, step: $step,
      slot: (if $slot == "" then null else ($slot | tonumber? // $slot) end),
      pane: (if $pane == "" then null else $pane end)}
     + (if $err == "" then {} else {pane_error: $err} end)' \
    >> "$log" 2>/dev/null ||
    echo "drive_step_mark: WARNING — could not append step $n ($step) to $log" >&2
  return 0
}
