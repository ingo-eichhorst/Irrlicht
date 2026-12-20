#!/usr/bin/env bash
# drive-aider-interactive.sh — drive aider's REPL via tmux, executing a
# step-script (send / wait_turn / interrupt / slash). For scenarios that
# can't be expressed as a single `aider --message` invocation: multi-turn
# conversations, mid-turn interrupts, /model switches.
#
# Sister script to drive-aider.sh (headless --message mode). Same staging
# contract: writes driver.log[.stdout|.stderr], driver.exit-reason,
# transcript.path, session.uuid.
#
# The 5th argument is a JSON array of steps instead of a literal prompt:
#   [{"type":"send","text":"hi"},{"type":"wait_turn"}, ...]
# Step types:
#   send       — type text, press Enter
#   slash      — same as send, but used for /commands (e.g. "/model gpt-5")
#   wait_turn  — block until a new `> Tokens: …` line appears in the
#                transcript (signals aider finished the LLM round)
#   interrupt  — Ctrl-C the current turn; the in-flight turn will NOT
#                produce a `> Tokens:` line, so don't follow it with
#                wait_turn
#   sleep      — pause N seconds (field: "seconds"); useful before an
#                interrupt to let the model start generating, or after a
#                /model switch before the next prompt
#
# Optional env:
#   IRRLICHT_AIDER_MODEL  — passed via `aider --model` if set
#
# Optional recipe settings (settings.json, arg 4):
#   aider_extra_args: [string]  — extra aider CLI flags appended at launch,
#       e.g. ["--auto-test","--test-cmd","false"] to force the within-turn
#       reflection loop (max_reflections=3) for self-correction scenarios.
#
# Usage:
#   drive-aider-interactive.sh <staging-dir> <session-uuid> \
#       <timeout-seconds> <settings-path> <script-json>

set -euo pipefail

if [[ $# -ne 5 ]]; then
  echo "usage: drive-aider-interactive.sh <staging> <uuid> <timeout-s> <settings-path> <script-json>" >&2
  exit 2
fi

STAGING="$1"
UUID="$2"
TIMEOUT_S="$3"
_SETTINGS_PATH="$4"
SCRIPT_JSON="$5"

mkdir -p "$STAGING"
DRIVER_LOG="$STAGING/driver.log"

# recipe-lint contract (#508 #4): the step types this driver genuinely ELICITS
# (a subset of its case arms — accepting ≠ producing), read directly by
# recipe-lint so the grammar has ONE owner here, not a parallel manifest.
# tmux-TUI driver.
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:97 (sed), never expanded in shell
DRIVE_ELICITS="send slash wait_turn interrupt sleep"
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:113 (sed), never expanded in shell
DRIVE_SLASH_REQUIRES_STEP_TYPE=false

# Per-run git-init'd CWD — same trick as drive-aider.sh; aider walks up
# from CWD looking for a git root and writes .aider.chat.history.md AT that
# root (its "git working dir"), not necessarily in CWD.
# Honor IRRLICHT_ONBOARD_CWD (set per-adapter by run-cell-multi.sh) so a
# cross-adapter run shares ONE workspace with the other agents — matching
# the codex/claudecode interactive drivers.
#
# Aider REQUIRES $RUN_CWD to be its OWN git toplevel: only then does it
# write the transcript into $RUN_CWD (the shared workspace) instead of
# walking up to an enclosing repo. The shared cwd run-cell-multi.sh hands
# us lives UNDER the irrlicht worktree (.build/refresh/_multi/.../cwd), and
# the sibling claudecode/codex/pi drivers never git-init it — so a bare
# `rev-parse --git-dir` would SUCCEED against the enclosing irrlicht repo
# and we'd skip the init, making aider resolve its git working dir to the
# irrlicht root (1,685 files) and write the transcript THERE, outside the
# shared cwd. Guard on whether $RUN_CWD is ITSELF the toplevel, not merely
# inside some repo: init only when the resolved toplevel != $RUN_CWD. The
# init is idempotent enough for a shared workspace — if a sibling already
# made $RUN_CWD a toplevel, this branch is skipped.
RUN_CWD="${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}"
mkdir -p "$RUN_CWD"
RUN_CWD_ABS="$(cd "$RUN_CWD" && pwd -P)"
TOPLEVEL="$(git -C "$RUN_CWD" rev-parse --show-toplevel 2>/dev/null || true)"
[[ -n "$TOPLEVEL" ]] && TOPLEVEL="$(cd "$TOPLEVEL" && pwd -P)"
if [[ "$TOPLEVEL" != "$RUN_CWD_ABS" ]]; then
  ( cd "$RUN_CWD" \
      && git init -q \
      && git config user.email aider-onboard@local \
      && git config user.name aider-onboard \
      && : > README.md \
      && git add README.md \
      && git commit -q -m init )
fi

TRANSCRIPT="$RUN_CWD/.aider.chat.history.md"

AIDER_ARGS=( --no-auto-commits --yes-always --no-gitignore )
if [[ -n "${IRRLICHT_AIDER_MODEL:-}" ]]; then
  AIDER_ARGS+=( --model "$IRRLICHT_AIDER_MODEL" )
fi
# The recipe's settings blob may carry an `aider_extra_args` array — extra
# CLI flags appended to the aider launch (e.g. ["--auto-test","--test-cmd",
# "false"] to force the within-turn reflection loop for self-correction).
# This keeps the recipe authoritative: the flags that shape the scenario
# live in scenarios.json, not in ad-hoc env at invocation time.
if [[ -f "$_SETTINGS_PATH" ]]; then
  # No 2>/dev/null here: a malformed settings.json or a non-array
  # aider_extra_args should surface a jq error (captured into the driver
  # log) rather than silently dropping the scenario-shaping flags.
  while IFS= read -r _xa; do
    [[ -n "$_xa" ]] && AIDER_ARGS+=( "$_xa" )
  done < <(jq -r '.aider_extra_args[]? // empty' "$_SETTINGS_PATH")
fi

SESSION="aider-onboard-${UUID:0:8}-$$"
DEADLINE=$(( $(date +%s) + TIMEOUT_S ))
EXIT_REASON="ok"
# Raised to 1 by the epilogue, immediately before the final exit. cleanup() reads
# it to tell a run that FINISHED (EXIT_REASON is its verdict) apart from a `set
# -e` abort that never formed one (#1825) — see cleanup().
REACHED_EPILOGUE=0

# Always honor the staging contract: tear the tmux session down and write
# driver.exit-reason on ANY exit, including a `set -e` abort mid-run (#1825).
# Installed HERE, before the launch below, because everything from `tmux
# new-session` onward can abort: this driver runs under `set -euo pipefail` and
# its only other teardown is the `tmux kill-session` at the very bottom, which a
# failed wait_turn, a failed jq or a timeout `exit` never reaches — leaking both
# the pane and the live aider process. Same shape as the scaffold template's
# cleanup (scripts/templates/drive-interactive.sh.tmpl:144-154), reduced to this
# driver's single scalar SESSION: aider has no slot model and no exit_clean, so
# there is one session to kill and presence of its NAME is the gate.
#
# SINGLE WRITER, deliberately: the epilogue below no longer writes
# driver.exit-reason — this trap is the only writer, so the staging contract's
# exit reason comes from exactly one place on every path.
#
# The REACHED_EPILOGUE guard below subsumes the template's per-`exit` "set
# EXIT_REASON before a failing exit" discipline for this driver's launch path,
# so the launch line stays unchanged.
# BEGIN cleanup
cleanup() {
  # An abort that never reached the epilogue never formed a verdict, so
  # EXIT_REASON is still its initial "ok". Writing that would report SUCCESS for
  # a failed run — the exact shape #1825 exists to stop — so record the
  # driver-fault reason instead. A verdict already formed (timeout, …) stands.
  if [[ "$REACHED_EPILOGUE" != "1" && "$EXIT_REASON" == "ok" ]]; then
    EXIT_REASON="nonzero(2)"
    echo "[driver] aborted before the epilogue — recording exit reason $EXIT_REASON, not ok" >&2
  fi
  [[ -n "${SESSION:-}" ]] && tmux kill-session -t "$SESSION" 2>/dev/null || true
  echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"
}
# END cleanup
trap cleanup EXIT

# Tear down any stale session with the same name (defensive, shouldn't happen).
tmux kill-session -t "$SESSION" 2>/dev/null || true

# Start aider detached. The transcript file is the canonical record-of-truth;
# pane output goes through `tmux pipe-pane` instead of an `aider | tee`
# pipeline — the pipeline form makes Ctrl-C kill the whole process group
# including aider, which breaks the `interrupt` step type.
#
# Build the command with printf %q so each arg is shell-quoted: tmux runs the
# string via `sh -c`, and a bare `${AIDER_ARGS[*]}` splat would let sh re-split
# any arg value containing spaces (e.g. aider_extra_args ["--test-cmd","go test ./..."]).
printf -v AIDER_CMD '%q ' aider "${AIDER_ARGS[@]}"
tmux new-session -d -s "$SESSION" -c "$RUN_CWD" "$AIDER_CMD"
tmux pipe-pane -t "$SESSION" -o "cat >> '$DRIVER_LOG.stdout'"
echo "[driver] tmux started: $SESSION (model=${IRRLICHT_AIDER_MODEL:-default})" >&2

# Wait for aider to be ready for input. The transcript file is the most
# reliable readiness signal: aider writes its banner (`> Aider v…`,
# `> Model: …`, `> Repo-map: …`) to .aider.chat.history.md before the
# first input prompt, in plain Markdown — no TTY box-drawing chrome to
# confuse the grep. Cap the wait at 30s.
WAITED=0
while [[ $WAITED -lt 60 ]]; do
  if [[ -f "$TRANSCRIPT" ]] \
     && grep -qE '^> Repo-map:' "$TRANSCRIPT" 2>/dev/null; then
    break
  fi
  sleep 0.5
  WAITED=$((WAITED + 1))
done
sleep 1  # extra grace for the input prompt to settle

# Track turn completions by counting `> Tokens:` lines in the transcript.
# The transcript is the source of truth — even if the pane wraps text or
# garbles output, aider always writes a clean `> Tokens:` line at end of
# each LLM round.
# turn_count lives in a sibling lib so it can be unit-tested without executing
# this driver (#1333 / B4). See replaydata/_lib/drive/turn-count_test.sh.
# shellcheck source=turn-count.sh
source "$(dirname "${BASH_SOURCE[0]}")/turn-count.sh"
# One line + one pane snapshot per step (#2223).
# shellcheck source=../../_lib/drive/steps.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../_lib/drive" && pwd)/steps.sh"

step_send() {
  local text="$1"
  # Send literal text (no key-name expansion) then a separate Enter.
  tmux send-keys -t "$SESSION" -l -- "$text"
  tmux send-keys -t "$SESSION" Enter
  echo "[driver] send: ${text:0:60}" >&2
}

step_wait_turn() {
  local before
  before=$(turn_count)
  while [[ $(date +%s) -lt $DEADLINE ]]; do
    local now
    now=$(turn_count)
    if [[ $now -gt $before ]]; then
      echo "[driver] wait_turn: $before → $now" >&2
      return 0
    fi
    sleep 1
  done
  echo "[driver] wait_turn: timeout (turn count stuck at $before)" >&2
  EXIT_REASON="timeout"
  return 1
}

step_interrupt() {
  tmux send-keys -t "$SESSION" C-c
  echo "[driver] interrupt (Ctrl-C)" >&2
  sleep 1
}

# Iterate steps. Use process substitution so EXIT_REASON updates persist
# in the parent shell.
STEP_OK=true
while read -r step; do
  if ! $STEP_OK; then break; fi
  type=$(jq -r '.type' <<<"$step")
  drive_step_mark "$type" "$SESSION"
  case "$type" in
    send|slash)
      step_send "$(jq -r '.text' <<<"$step")"
      ;;
    wait_turn)
      step_wait_turn || STEP_OK=false
      ;;
    interrupt)
      step_interrupt
      ;;
    sleep)
      secs=$(jq -r '.seconds // 1' <<<"$step")
      echo "[driver] sleep: ${secs}s" >&2
      sleep "$secs"
      ;;
    *)
      echo "[driver] unknown step type: $type" >&2
      EXIT_REASON="nonzero(2)"
      STEP_OK=false
      ;;
  esac
done < <(jq -c '.[]' <<<"$SCRIPT_JSON")

# Shutdown: just kill the tmux session. We deliberately do NOT send Ctrl-C
# or /exit here — both leave artifacts in the transcript:
#   - Ctrl-C → "> ^C again to exit" blockquote line
#   - /exit  → trailing "#### /exit" user_message that opens a half-turn
#             without a `> Tokens:` close, leaving the replay in `working`
# A successful script ends on `wait_turn` (or after an `interrupt`+turn-done
# pair), so there's nothing in-flight to interrupt — kill is safe.
sleep 0.5
tmux kill-session -t "$SESSION" 2>/dev/null || true

# Final pane capture for forensics.
{
  echo "=== stdout ==="
  cat "$DRIVER_LOG.stdout" 2>/dev/null || true
  echo
  echo "=== exit reason: $EXIT_REASON ==="
} > "$DRIVER_LOG"

# driver.exit-reason is written by cleanup() (the EXIT trap), the SINGLE writer
# — see its comment. Writing it here too would be redundant on this path and
# would read as authoritative on paths that never reach this line.
echo "$UUID" > "$STAGING/session.uuid"
if [[ -f "$TRANSCRIPT" ]]; then
  echo "$TRANSCRIPT" > "$STAGING/transcript.path"
else
  echo "" > "$STAGING/transcript.path"
fi

echo "drive-aider-interactive: $EXIT_REASON (uuid=$UUID, transcript=$TRANSCRIPT)"

# The epilogue completed: EXIT_REASON is this run's real verdict, so cleanup()
# must record it as-is rather than rewrite it as an abort.
REACHED_EPILOGUE=1

case "$EXIT_REASON" in
  ok)            exit 0 ;;
  timeout)       exit 124 ;;
  nonzero\(*\))  exit "${EXIT_REASON//[!0-9]/}" ;;
  *)             exit 1 ;;
esac
