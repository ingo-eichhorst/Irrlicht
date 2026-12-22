#!/usr/bin/env bash
# session-id.sh — codex's transcript-path → daemon session_id mapping, sourced
# by driver-interactive.sh AFTER slots.sh, whose filename-stem default it
# replaces. Kept apart so it can be tested without running the driver.
#
# The daemon keys a rollout on its thread UUID (sessionIDFromPath in
# core/adapters/inbound/agents/codex/session_meta.go), not on the
# `rollout-<ts>-<uuid>` stem. With the stem in session.uuids, run-cell.sh's
# events filter matched no slot after the first, so every multi-session cell
# was graded on session 1 alone (#2233).

# daemon_sid echoes the rollout's session_meta payload.id, or the UUID in the
# filename while that header is not readable. A paginated thread's later files
# are named rollout-<ts>-<thread>_<segment>.jsonl; the thread is what counts.
daemon_sid() {
  local p="$1" id="" b
  [[ -z "$p" ]] && { echo ""; return; }
  if [[ -f "$p" ]]; then
    id="$(head -n1 "$p" | jq -r 'select(.type=="session_meta") | .payload.id // empty' 2>/dev/null || true)"
  fi
  if [[ -z "$id" ]]; then
    b="$(basename "$p")"
    b="${b%.jsonl}"
    b="${b%%_*}"
    id="$b"
    [[ ${#b} -gt 36 ]] && id="${b:$(( ${#b} - 36 ))}"
  fi
  echo "$id"
}
