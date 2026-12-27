#!/usr/bin/env bash
# driver-interactive.sh (mistral-vibe-v3) — drive Mistral Vibe 3.x's TUI via
# tmux, executing a step-script. The 3.x column (#2190) of the mistral-vibe
# adapter, ported from replaydata/agents/mistral-vibe/driver-interactive.sh
# (the 2.x column, unchanged). Read that driver's comments for everything this
# one inherits as is: the positional first prompt, --trust, the `env` prefix
# for the tmux server, IRRLICHT_BIND_ADDR for the hook beacon,
# VIBE_ENABLE_UPDATE_CHECKS=0, save_dir, and the dialog dismiss.
#
# WHAT 3.x CHANGES (measured on Vibe 3.1.5 in the #2188 captures of
# 2026-11-29 and 2026-11-30; the 2026-11-29 session's journal is committed,
# scrubbed, at core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/, and
# core/adapters/inbound/agents/vibe/unified.go states the roll measurements):
#   - The store. A session is <session root>/unified/<id>/ with
#     journal/<16 digits>.jsonl segments and meta.json; there is no
#     session_<id>/ folder and no messages.jsonl. A subagent gets
#     unified/child-<24 hex>/, which is not a session.
#   - The journal ROLLS: at every turn end and mid-turn, two segments on disk
#     at a time, the older unlinked when the next appears. So the transcript
#     this driver hands to the rig is not a Vibe file at all: an archiver
#     copies every segment while it exists, and journal_merge concatenates the
#     copies into one file per session (see below).
#   - A turn's end is an envelope whose latestTurn.status is "completed"
#     (turn-count.sh), not a text-only assistant line.
#   - The process. The `vibe` script execs vibe-rs in the same PID (measured
#     2026-11-30: vibe-rs's ppid was the shell that had started `vibe`); its
#     children vibe-app-server and vibe-background are not sessions.
#   - The interrupt key is Escape: the 2026-11-29 capture interrupted its
#     fourth turn with Esc, and that turn's journal (0000000000000071.jsonl in
#     the testdata above) records latestTurn.status "interrupted".
#   - A session's lifetimes, measured on Vibe 3.2.9 in five tmux probes on
#     2026-12-27 (#2190); the step functions below say what each one showed:
#     /exit, --resume, SIGKILL idle and mid-turn, a bare launch, and a second
#     session in the same cwd.
#
# VIBE_HOME IS REQUIRED HERE, unlike the 2.x column. Vibe 3 reads its API key
# from the macOS Keychain, so it runs with the operator's real HOME, and the
# only thing keeping a recording out of the operator's own ~/.vibe — the 2.x
# install's home on the host this column was built on, which the production
# daemon watches — is an isolated VIBE_HOME. prerequisites in metadata.json
# name the exports.
#
# Staging contract (identical across all drivers — do NOT change these names):
#   driver.log[.stdout|.stderr]  — captured CLI output
#   driver.exit-reason           — ok | timeout | killed | nonzero(N)
#   session.uuid / session.uuids — the session id(s) the daemon will key on
#   transcript.path / transcript.paths — absolute path(s) to the transcript(s)
#
# Usage:
#   driver-interactive.sh <staging-dir> <session-uuid> \
#       <timeout-seconds> <settings-path> <script-json>

set -euo pipefail

if [[ $# -ne 5 ]]; then
  echo "usage: driver-interactive.sh <staging> <uuid> <timeout-s> <settings-path> <script-json>" >&2
  exit 2
fi

STAGING="$1"
UUID="$2"            # preferred session id; Vibe mints its own, so it is ignored
TIMEOUT_S="$3"
SETTINGS_PATH="$4"   # scenario settings blob (bypass_tool_permissions)
SCRIPT_JSON="$5"

mkdir -p "$STAGING"
DRIVER_LOG="$STAGING/driver.log"

# EXIT_DRIVER_FAULT — driver.exit-reason for "the driver itself could not
# proceed"; contracts.sh maps nonzero(N) to exit code N.
# EXIT_JOURNAL_GAP  — the archive lost journal records (journal_gaps), so the
# transcript this run hands the rig is not the session's.
# EXIT_NOT_PORTED   — the recipe needs a behaviour this column has not ported:
# an unported step type (not_implemented) or an unstaged slash
# (refuse_unstaged_slashes).
EXIT_DRIVER_FAULT="nonzero(2)"
EXIT_JOURNAL_GAP="nonzero(4)"
EXIT_NOT_PORTED="nonzero(3)"

if [[ -z "${VIBE_HOME:-}" ]]; then
  echo "[driver] VIBE_HOME is required for the mistral-vibe-v3 column: Vibe 3 runs" >&2
  echo "[driver] with the real HOME (its API key is a Keychain item), so without an" >&2
  echo "[driver] isolated VIBE_HOME it would record into the operator's own ~/.vibe." >&2
  exit 1
fi
if [[ "$VIBE_HOME" != /* ]]; then
  echo "[driver] VIBE_HOME must be absolute — the daemon's agentpaths.FromEnv" >&2
  echo "[driver] ignores a relative value and falls back to \$HOME/.vibe, so the" >&2
  echo "[driver] daemon and vibe would use two different homes." >&2
  echo "[driver] Got: '$VIBE_HOME'" >&2
  exit 1
fi
VIBE_HOME_RESOLVED="$VIBE_HOME"

# The 3.x column must not record a 2.x Vibe: a 2.x session in it would replay
# through the 2.x parser and pass as 3.x coverage. `vibe --version` is the
# probe; on Vibe 3.1.5 it printed "vibe 3.1.5", exited 0 and wrote nothing into
# an empty VIBE_HOME (run 2026-11-30 against a uv-installed 3.1.5).
#
# The binary probed is the binary launched: VIBE_BIN is resolved once, on THIS
# process's PATH, and the tmux pane runs it by absolute path. A bare `vibe` in
# the pane would be looked up on the pane's PATH, which is the tmux SERVER's —
# measured 2026-11-30: a pane on a fresh server found the operator's
# ~/.local/bin/vibe (2.19.1) first, and a server started earlier keeps
# whatever PATH it started with.
#
# Both checks run before `trap cleanup EXIT` is armed, so a refusal is a bare
# exit.
VIBE_BIN="$(command -v vibe 2>/dev/null || true)"
if [[ -z "$VIBE_BIN" || "$VIBE_BIN" != /* ]]; then
  echo "[driver] no 'vibe' executable on PATH (got '${VIBE_BIN:-<nothing>}')." >&2
  echo "[driver] Put the 3.x install's launcher directory first on PATH." >&2
  exit 1
fi
VIBE_VERSION_LINE="$(env "VIBE_HOME=$VIBE_HOME_RESOLVED" "$VIBE_BIN" --version 2>/dev/null || true)"
if [[ ! "$VIBE_VERSION_LINE" =~ ^vibe\ 3\.[0-9]+\.[0-9]+ ]]; then
  echo "[driver] $VIBE_BIN is not a 3.x Vibe: '--version' printed" >&2
  echo "[driver]   '${VIBE_VERSION_LINE:-<nothing>}'" >&2
  echo "[driver] Put the 3.x install's launcher directory first on PATH." >&2
  exit 1
fi
echo "[driver] $VIBE_VERSION_LINE ($VIBE_BIN), vibe home: $VIBE_HOME_RESOLVED" >&2

# [session_logging].save_dir is still a 3.1.5 setting
# (vibe/core/config/models.py:115), and the daemon applies it before VIBE_HOME
# (core/adapters/inbound/agents/vibe/adapter.go sessionsDir). Whether vibe-rs
# writes its unified stores beneath it was not measured, so the driver follows
# the daemon's precedence — the two must watch the same root — and refuses a
# save_dir outside the isolated home exactly as the 2.x driver does.
vibe_configured_save_dir() {
  local cfg="$VIBE_HOME_RESOLVED/config.toml"
  [[ -f "$cfg" ]] || return 0
  awk '
    /^[[:space:]]*\[session_logging\][[:space:]]*$/ { in_section = 1; next }
    /^[[:space:]]*\[/                               { in_section = 0 }
    in_section && /^[[:space:]]*save_dir[[:space:]]*=/ {
      sub(/^[^=]*=[[:space:]]*/, ""); gsub(/^"|"[[:space:]]*$/, ""); print; exit
    }
  ' "$cfg"
}
VIBE_SESSION_ROOT="$(vibe_configured_save_dir)"
if [[ -n "$VIBE_SESSION_ROOT" ]]; then
  echo "[driver] session root from config.toml [session_logging].save_dir: $VIBE_SESSION_ROOT" >&2
else
  VIBE_SESSION_ROOT="$VIBE_HOME_RESOLVED/logs/session"
fi
if [[ "$VIBE_SESSION_ROOT" != "$VIBE_HOME_RESOLVED"/* ]]; then
  echo "[driver] $VIBE_HOME_RESOLVED/config.toml sets" >&2
  echo "[driver]   [session_logging] save_dir = \"$VIBE_SESSION_ROOT\"" >&2
  echo "[driver] which is OUTSIDE the isolated VIBE_HOME. Remove the line, or point" >&2
  echo "[driver] it at $VIBE_HOME_RESOLVED/logs/session." >&2
  exit 1
fi
UNIFIED_ROOT="$VIBE_SESSION_ROOT/unified"
mkdir -p "$UNIFIED_ROOT"

_DRIVE_LIB="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../_lib/drive" && pwd)"
# shellcheck disable=SC2034  # read by the sourced replaydata/_lib/drive/slots.sh:56 (alloc_slot)
DRIVE_MARKER_PREFIX="$STAGING/.mistral-vibe-v3-marker"
# shellcheck source=/dev/null
source "$_DRIVE_LIB/slots.sh"
# shellcheck source=/dev/null
source "$_DRIVE_LIB/contracts.sh"
# shellcheck source=/dev/null
source "$_DRIVE_LIB/dialogs.sh"
# shellcheck source=/dev/null
source "$_DRIVE_LIB/teardown.sh"
# shellcheck source=/dev/null
source "$_DRIVE_LIB/steps.sh"

N_SLOTS=0; ACTIVE=0
SES_SESSION=()
SES_TRANSCRIPT=()
SES_UUID=()
# shellcheck disable=SC2034  # driver-owned slot array; the sourced replaydata/_lib/drive/slots.sh reads it (save_active/load_slot/alloc_slot)
SES_EXPECTED=()
# shellcheck disable=SC2034  # driver-owned slot array; the sourced replaydata/_lib/drive/slots.sh reads it (save_active/load_slot/alloc_slot)
SES_MARKER=()
SES_CWD=()
# The stores that existed when each slot launched (boot_vibe_active), so a
# slot binds only a store that appeared after its own launch.
SES_PRE_DIRS=()

# recipe-lint contract (#508 #4): the step types this driver ELICITS, read from
# this file's source by tools/onboarding-factory/scripts/lib/recipe-lint.sh. A
# step type whose 3.x behaviour nothing has shown yet is left out, so a recipe
# needing it is a semantic_gap before any recording is spent on it. One is:
#   reset_session — /clear in Vibe 3.1.5 chains a second session onto the
#                   process (the 2026-12-01 probe; see the slash section),
#                   which no slot here stages; /new is its alias in 3.1.5.
# Its arm fails as not_implemented. What is listed:
# send/wait_turn/sleep, the recorded 2-1 recipe;
# interrupt, Escape, which the 2026-11-29 capture sent through tmux and saw
# end the turn as "interrupted"; keys and session, which are tmux keystrokes
# and slot bookkeeping with no 3.x behaviour of their own; slash, typed into
# the TUI with no turn expected, for the slashes the 2026-12-01 and 2026-12-27
# probes typed (PROBED_SLASHES, slash_cmd) — any other slash, or a probed one
# typed where it would not run, is refused before launch
# (refuse_unstaged_slashes);
# exit_clean, resume, restart, sigkill and start_session, each seen on Vibe
# 3.2.9 in the 2026-12-27 probes (see "session lifetimes").
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:97 (sed), never expanded in shell
DRIVE_ELICITS="send slash sleep wait_turn keys session interrupt exit_clean resume restart sigkill start_session"
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:113 (sed), never expanded in shell
DRIVE_SLASH_REQUIRES_STEP_TYPE=true
RUN_CWD="${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}"
mkdir -p "$RUN_CWD"
RUN_CWD="$(cd "$RUN_CWD" && pwd -P)"   # canonicalize (resolve symlinks) for the daemon's cwd match
DEADLINE=$(( $(date +%s) + TIMEOUT_S ))
EXIT_REASON="ok"
REACHED_EPILOGUE=0
SESSION=""
# Session stores that existed when the RUN started: what the archiver must
# never copy (an operator's or an earlier run's sessions). Each slot's own
# launch-time set is SES_PRE_DIRS.
# shellcheck disable=SC2034  # read by the sourced journal-archive.sh (archive_once)
RUN_PRE_DIRS="$(find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1 -type d 2>/dev/null)"

# --- The journal archive: journal-archive.sh says why and how ----------------
JOURNAL_ARCHIVE="$STAGING/vibe3-journal"
# shellcheck disable=SC2034  # read and written by the sourced journal-archive.sh (start_archiver/stop_archiver)
ARCHIVER_PID=""
mkdir -p "$JOURNAL_ARCHIVE"
# shellcheck source=journal-archive.sh
source "$(dirname "${BASH_SOURCE[0]}")/journal-archive.sh"

# daemon_sid OVERRIDE: the daemon keys a 3.x session on its unified/<id>
# folder (core/adapters/inbound/agents/vibe/unified.go unifiedSessionID), and
# the merged journal is $JOURNAL_ARCHIVE/<id>/transcript.jsonl, so the id is
# the parent directory's name in both. Defined AFTER `source slots.sh` so it
# wins.
daemon_sid() {
  local p="$1"
  [[ -z "$p" ]] && { echo ""; return; }
  basename "$(dirname "$p")"
}

remaining_seconds() { local now; now=$(date +%s); (( now >= DEADLINE )) && echo 0 || echo $((DEADLINE - now)); }

# resolve_transcript binds the active slot to the unified store Vibe minted for
# it: one that did not exist at THIS slot's launch (SES_PRE_DIRS), is not a
# subagent's, and whose journal has a non-empty segment. Lazy, as in 2.x —
# called from wait_turn — because the store is not known to exist before the
# first prompt (not measured for 3.x; the 2.x store appeared only then). More
# than one such store is refused rather than guessed (return 2, not 1):
# binding the wrong one would count another session's turns. That is also what
# a slot resolved only after a later slot's store appeared gets — a refusal,
# not a wrong bind.
#
# [wait-seconds] bounds the poll; by default the smaller of 30 s (the 2.x
# driver's 60 × 0.5 s) and what is left of the cell's deadline, so no caller
# runs past it. wait_turn passes the whole rest of the deadline: how long a
# cold 3.x launch takes to write its first journal record was never timed, and
# a recording lost to a guessed 30 s is a credentialed run spent for nothing.
resolve_transcript() {
  [[ -n "$TRANSCRIPT" ]] && return 0
  local wait_s="${1:-}" d f n end
  local -a cands
  if [[ -z "$wait_s" ]]; then
    wait_s="$(remaining_seconds)"
    if (( wait_s > 30 )); then wait_s=30; fi
  fi
  end=$(( $(date +%s) + wait_s ))
  while :; do
    cands=()
    while IFS= read -r d; do
      [[ -n "$d" ]] || continue
      for f in "$d"/journal/*.jsonl; do
        if [[ -s "$f" ]]; then cands+=("$d"); break; fi
      done
    done < <(stores_not_in "${SES_PRE_DIRS[$ACTIVE]:-}")
    n=${#cands[@]}
    if [[ "$n" -gt 1 ]]; then
      echo "[driver] resolve_transcript[s$ACTIVE]: $n new session stores, and nothing says which is this slot's: ${cands[*]}" >&2
      return 2
    fi
    if [[ "$n" -eq 1 ]]; then
      UUID="${cands[0]##*/}"
      TRANSCRIPT="$JOURNAL_ARCHIVE/$UUID/transcript.jsonl"
      SES_TRANSCRIPT[$ACTIVE]="$TRANSCRIPT"
      SES_UUID[$ACTIVE]="$UUID"
      echo "[driver] resolve_transcript[s$ACTIVE]: store ${cands[0]} (sid=$UUID), merged journal $TRANSCRIPT" >&2
      return 0
    fi
    (( $(date +%s) >= end )) && return 1
    sleep 0.5
  done
}

# shellcheck source=turn-count.sh
source "$(dirname "${BASH_SOURCE[0]}")/turn-count.sh"

not_implemented() { # <step-type>
  local step_type="$1"
  echo "[driver] STUB: step type '$step_type' not yet ported for mistral-vibe-v3 (see DRIVE_ELICITS)" >&2
  EXIT_REASON="$EXIT_NOT_PORTED"
  return 3
}

# BEGIN cleanup
cleanup() {
  local i
  stop_archiver
  for (( i = 1; i <= N_SLOTS; i++ )); do
    [[ -n "${SES_SESSION[$i]:-}" ]] && tmux kill-session -t "${SES_SESSION[$i]}" 2>/dev/null || true
  done
  # An abort that never reached the epilogue never formed a verdict (#1825).
  if [[ "$REACHED_EPILOGUE" != "1" && "$EXIT_REASON" == "ok" ]]; then
    EXIT_REASON="$EXIT_DRIVER_FAULT"
    echo "[driver] aborted before the epilogue — recording exit reason $EXIT_REASON, not ok" >&2
  fi
  echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"
}
# END cleanup
trap cleanup EXIT

# Only a plain `send` first step becomes vibe's launch positional prompt
# (vibe-rs --help: "INITIAL_PROMPT  Initial prompt for the interactive
# session"); a `!` shell escape must be typed into the live TUI, as in 2.x. A
# recipe with a slash and no positional prompt is refused before launch
# (refuse_unstaged_slashes).
FIRST_PROMPT="$(jq -r '.[0] | select(.type=="send" and ((.text // "") | startswith("!") | not)) | .text // empty' <<<"$SCRIPT_JSON" 2>/dev/null || true)"
FIRST_SEND_PENDING=0

# boot_vibe_active <positional-prompt> [<resume-id>] — launch vibe in the active
# slot's tmux session + cwd. The env prefix and the flags are the 2.x driver's,
# for the reasons it gives, with these 3.x differences:
#   "$VIBE_BIN" — the absolute path probed above, never a bare `vibe`.
#   PATH=$PATH — this process's PATH, the one the probe ran on, rather than
#     the tmux server's. vibe-rs starts vibe-app-server and vibe-background
#     itself; how it locates them was not traced (the 3.1.5 binary names
#     VIBE_APP_SERVER_BIN and VIBE_APP_SERVER_CMD overrides), so the pane gets
#     the environment the 3.x install was put on.
#   --approval-policy ask — the policy the captures ran with, named rather than
#     left to the home's default_approval_policy, so a tool-gate cell sees the
#     approval prompt. bypass_tool_permissions swaps it for --auto-approve.
#   --resume <resume-id> — the unified/<id> folder's name (step_resume).
# With no prompt it returns only once the TUI takes keys (wait_tui_ready), and
# returns 1, with EXIT_REASON set, when it never does.
boot_vibe_active() {
  local prompt="$1" resume_id="${2:-}"
  command -v tmux >/dev/null 2>&1 || { echo "[driver] tmux required" >&2; EXIT_REASON="$EXIT_DRIVER_FAULT"; exit 1; }
  SES_PRE_DIRS[$ACTIVE]="$(find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1 -type d 2>/dev/null)"
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  # A resumed slot keeps the pane output of its earlier lifetime.
  [[ -n "$resume_id" ]] || : > "$DRIVER_LOG.stdout.$ACTIVE"
  mkdir -p "${SES_CWD[$ACTIVE]}"
  local -a vibe_args=(--trust)
  if [[ -f "$SETTINGS_PATH" ]] && jq -e '.bypass_tool_permissions == true' "$SETTINGS_PATH" >/dev/null 2>&1; then
    vibe_args+=(--auto-approve)
    echo "[driver] bypass_tool_permissions: launching vibe with --auto-approve" >&2
  else
    vibe_args+=(--approval-policy ask)
  fi
  if [[ -n "$resume_id" ]]; then
    vibe_args+=(--resume "$resume_id")
  fi
  if [[ -n "$prompt" ]]; then
    vibe_args+=("$prompt")
    echo "[driver] launching with prompt as positional arg: ${prompt:0:60}" >&2
  fi
  tmux new-session -d -s "$SESSION" -x 200 -y 50 -c "${SES_CWD[$ACTIVE]}" -- \
    env "VIBE_HOME=$VIBE_HOME_RESOLVED" "IRRLICHT_BIND_ADDR=${IRRLICHT_BIND_ADDR:-}" \
        "VIBE_ENABLE_UPDATE_CHECKS=0" "PATH=$PATH" "$VIBE_BIN" "${vibe_args[@]}" 2>>"$DRIVER_LOG.stderr" \
    || { echo "[driver] failed to launch vibe under tmux" >&2; EXIT_REASON="$EXIT_DRIVER_FAULT"; exit 1; }
  tmux pipe-pane -t "$SESSION" -o "cat >> '$DRIVER_LOG.stdout.$ACTIVE'"
  echo "[driver] tmux started: $SESSION (slot=$ACTIVE, cwd=${SES_CWD[$ACTIVE]})" >&2
  start_archiver
  [[ -z "$prompt" ]] || return 0
  if [[ -n "$resume_id" ]]; then
    wait_tui_ready "Resumed session ${resume_id: -8}"
  else
    wait_tui_ready 'Type /help'
  fi
}

# wait_tui_ready <text> — wait until the pane of a launch without a prompt shows
# <text> and no "Initializing", so that the next send lands in the TUI. What
# Vibe 3.2.9 rendered in the 2026-12-27 probes: the banner's "Type /help for
# more information" and "Initializing…" together from the first frame on;
# "Initializing…" gone 3.5 to 9 s after the launch; and, for a --resume,
# "Resumed session <last 8 of the id>" in the frame that dropped it. The 2 s
# after that are the 2.x driver's margin; whether 3.x needs them was not tried.
# A pane that does not get there by the deadline ends the run as
# readiness_timeout, rather than typing a prompt into a TUI that may not take it.
wait_tui_ready() {
  local text="$1" pane=""
  while [[ $(date +%s) -lt $DEADLINE ]]; do
    pane="$(tmux capture-pane -t "$SESSION" -p 2>/dev/null || true)"
    if [[ "$pane" == *"$text"* && "$pane" != *Initializing* ]]; then
      sleep 2
      return 0
    fi
    sleep 0.5
  done
  echo "[driver] launch[s$ACTIVE]: the pane never showed '$text' without 'Initializing' — vibe is not taking keys" >&2
  EXIT_REASON="readiness_timeout"
  return 1
}

launch_repl() {
  # The tmux session name carries this driver's $$ as a whole '-'-delimited
  # field: run-cell.sh's tmux-teardown gate keys on it (contracts.sh).
  alloc_slot "mistral-vibe-v3drv-$$-$(date +%s)-$((N_SLOTS + 1))" "$RUN_CWD"
  [[ -n "$FIRST_PROMPT" ]] && FIRST_SEND_PENDING=1
  boot_vibe_active "$FIRST_PROMPT"
}

# wait_turn — block until the active session has EXPECTED_TURNS completed
# turns. Each tick re-merges the archived journal before counting, and
# dismisses an approval prompt (the 2.x markers; "Permission for the" and
# "Allow for remainder of this session" are both strings in the 3.1.5 vibe-rs
# binary, not observed in a 3.x pane).
wait_turn() {
  local rc=0
  resolve_transcript "$(remaining_seconds)" || rc=$?
  if [[ $rc -eq 2 ]]; then
    echo "[driver] wait_turn[s$ACTIVE]: refusing to guess this slot's session store (above)" >&2
    EXIT_REASON="$EXIT_DRIVER_FAULT"
    return 1
  elif [[ $rc -ne 0 ]]; then
    echo "[driver] wait_turn[s$ACTIVE]: vibe created no session store under $UNIFIED_ROOT" >&2
    EXIT_REASON="readiness_timeout"
    return 1
  fi
  local now=0
  while [[ $(date +%s) -lt $DEADLINE ]]; do
    journal_merge "$UUID"
    now=$(turn_count)
    if [[ $now -ge $EXPECTED_TURNS ]]; then
      echo "[driver] wait_turn[s$ACTIVE]: count=$now (expected >= $EXPECTED_TURNS)" >&2
      return 0
    fi
    if dismiss_dialog_if_visible "$SESSION" 'Permission for the|Allow for remainder of this session'; then
      echo "[driver] wait_turn[s$ACTIVE]: dismissed tool-permission dialog" >&2
    fi
    sleep 1
  done
  echo "[driver] wait_turn[s$ACTIVE]: timeout (count=$now, expected >= $EXPECTED_TURNS)" >&2
  EXIT_REASON="timeout"
  return 1
}

type_enter() { # <text> [seconds before Enter, default 0.3]
  local text="$1" settle="${2:-0.3}"
  tmux send-keys -t "$SESSION" -l -- "$text"
  sleep "$settle"
  tmux send-keys -t "$SESSION" Enter
}

send_text() { # <text>
  local text="$1"
  # A leading '!' is a shell escape, not a model turn (as in 2.x).
  if [[ "$text" == "!"* ]]; then
    type_enter "$text"
    echo "[driver] send[s$ACTIVE]: shell-escape ${text:0:60} (no turn expected)" >&2
    return 0
  fi
  if [[ "$FIRST_SEND_PENDING" == "1" ]]; then
    FIRST_SEND_PENDING=0
    EXPECTED_TURNS=$((EXPECTED_TURNS + 1))
    echo "[driver] send[s$ACTIVE]: (delivered at launch) ${text:0:60} (expecting turn $EXPECTED_TURNS)" >&2
    return 0
  fi
  type_enter "$text"
  EXPECTED_TURNS=$((EXPECTED_TURNS + 1))
  echo "[driver] send[s$ACTIVE]: ${text:0:60} (expecting turn $EXPECTED_TURNS)" >&2
}

# step_interrupt — Escape cancels the running turn (measured, see the header).
# An interrupted turn is not counted (turn-count.sh), so the send it aborted
# comes off EXPECTED_TURNS.
step_interrupt() {
  tmux send-keys -t "$SESSION" Escape
  if [[ $EXPECTED_TURNS -gt 0 ]]; then
    EXPECTED_TURNS=$((EXPECTED_TURNS - 1))
  fi
  echo "[driver] interrupt[s$ACTIVE] (Escape, expecting turn $EXPECTED_TURNS)" >&2
  sleep 1
}

# --- session lifetimes ------------------------------------------------------------
# What Vibe 3.2.9 did in the 2026-12-27 probes (tmux, one VIBE_HOME):
#   /exit         — typed, 0.3 s, Enter: the process and its vibe-app-server
#                   were gone about a second later, with no dialog. Ctrl-D
#                   instead answers "Press Ctrl+D again to quit". The store
#                   keeps its last two segments, and the farewell names
#                   `vibe --resume <the unified/<id> folder's name>`.
#   --resume <id> — reopens that store. After an /exit nothing is journaled
#                   until the next prompt, which then goes on in the empty
#                   segment the last turn end had opened, at the next sequence
#                   number. After a kill mid-turn Vibe takes the cut turn up
#                   again by itself and completes it, so turn_count answered 3
#                   for three prompts of which the second was killed. No second
#                   store appears either way.
#   SIGKILL       — the pane's pid is vibe-rs (lsof: the wheel's
#                   vibe/_bin/vibe-rs); killed idle or mid-turn, it took
#                   vibe-app-server with it. Mid-turn the store is already
#                   there, with latestTurn "in_progress" and whole records.
#   a bare launch — makes no store until its first prompt.
#   a second session in the same cwd — its own store; each session's turns went
#                   to its own store.
#
# bind_before <step> — bind the active slot to its store before the step ends
# or leaves it. A slot left unbound would be missing from session.uuids, and
# its store would be a second candidate for the next slot. So a step on a slot
# that has had no prompt fails the run.
bind_before() {
  resolve_transcript && return 0
  echo "[driver] $1[s$ACTIVE]: no session store to bind this slot to — its session would be missing from the run" >&2
  EXIT_REASON="$EXIT_DRIVER_FAULT"
  return 1
}

# step_exit_clean — quit through /exit, and require the session OBSERVED gone
# (require_tmux_session_gone, #1825). A Vibe still there at the cap is killed
# and fails the run: its process_exited would not be a clean exit's. So does one
# that was gone before the /exit, which nothing in events.jsonl would show.
step_exit_clean() {
  bind_before exit_clean || return 1
  if ! tmux has-session -t "$SESSION" 2>/dev/null; then
    echo "[driver] exit_clean[s$ACTIVE]: FAILED — $SESSION was gone before /exit. This run has no clean exit." >&2
    EXIT_REASON="$EXIT_DRIVER_FAULT"
    return 1
  fi
  type_enter "/exit"
  if require_tmux_session_gone "$SESSION" "$DRIVE_EXIT_CLEAN_CAP_S"; then
    echo "[driver] exit_clean[s$ACTIVE]: /exit; process gone after ${TMUX_SESSION_GONE_ELAPSED_S}s (sid=$UUID)" >&2
    return 0
  fi
  echo "[driver] exit_clean[s$ACTIVE]: FAILED — $SESSION still alive ${DRIVE_EXIT_CLEAN_CAP_S}s after /exit; killing it. This run has no clean exit." >&2
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  EXIT_REASON="$EXIT_DRIVER_FAULT"
  return 1
}

# step_sigkill — kill -9 the active slot's vibe-rs, and require it gone.
step_sigkill() {
  local pid
  bind_before sigkill || return 1
  pid="$(tmux list-panes -t "$SESSION" -F '#{pane_pid}' 2>/dev/null | head -1 || true)"
  if [[ -z "$pid" ]]; then
    echo "[driver] sigkill[s$ACTIVE]: FAILED — $SESSION has no pane, so there is no vibe to kill" >&2
    EXIT_REASON="$EXIT_DRIVER_FAULT"
    return 1
  fi
  sigkill_and_wait "$pid" 2
  if kill -0 "$pid" 2>/dev/null; then
    echo "[driver] sigkill[s$ACTIVE]: FAILED — pid $pid is still there 2 s after kill -9" >&2
    EXIT_REASON="$EXIT_DRIVER_FAULT"
    return 1
  fi
  echo "[driver] sigkill[s$ACTIVE]: killed pid $pid (sid=$UUID)" >&2
}

# launch_slot <cwd> — bare-launch Vibe in a new slot.
launch_slot() {
  alloc_slot "mistral-vibe-v3drv-$$-$(date +%s)-$((N_SLOTS + 1))" "$1"
  boot_vibe_active ""
}

# step_restart — end the active session, if an exit_clean or sigkill has not
# yet, and start a fresh one in a cwd of its own, so the PID, which binds by
# cwd, can only be the new session's.
step_restart() {
  bind_before restart || return 1
  save_active
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  sleep 1
  launch_slot "${RUN_CWD}-$((N_SLOTS + 1))"
}

# step_start_session [<cwd>] — start a session beside the active one, by
# default in session 1's cwd.
step_start_session() {
  bind_before start_session || return 1
  save_active
  launch_slot "${1:-$RUN_CWD}"
}

# step_resume — reopen the active slot's session in a new process, in the same
# slot and cwd. TRANSCRIPT, UUID and EXPECTED_TURNS stay: the store is the
# same, and a turn a sigkill cut short still completes (above), so the next
# send is the turn after the last one.
step_resume() {
  bind_before resume || return 1
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  sleep 1
  SESSION="mistral-vibe-v3drv-$$-$(date +%s)-resume$ACTIVE"
  SES_SESSION[$ACTIVE]="$SESSION"
  echo "[driver] resume[s$ACTIVE]: vibe --resume $UUID" >&2
  boot_vibe_active "" "$UUID"
}

# --- slash ----------------------------------------------------------------------
# What Vibe 3.1.5 did with each slash the 2026-12-01 probe (#2190) typed into a
# live TUI after a launch turn — literal text, 0.5 s, Enter — read from the
# pane and the session's journal after each:
#   /status, /help — rendered in the pane; no journal record, no new store.
#   /compact       — journaled compact and checkpoint records and one llm_call
#                    in the SAME store (2.x rotates on it), and latestTurn
#                    stayed the previous, completed turn: turn_count over that
#                    store's archived journal answered 2 for the two prompts
#                    around it (run 2026-12-01), so compaction is not a turn.
#   /model         — opened a picker ("Esc cancel"), no journal record; later
#                    `keys` steps drive it.
#   /clear         — printed "New conversation started. Previous session:
#                    <8 hex>", and the NEXT prompt created a second
#                    unified/<id> store: a chained session.
# What Vibe 3.2.9 did with the slashes of the 2026-12-27 probes (#2190), typed
# the same way after a launch turn:
#   /clear         — as above; the old store's meta.json names the new session
#                    in "cleared_into", and the new store came with the next
#                    prompt. Typed while a turn ran, it waited for it, and a
#                    prompt typed behind it still ran in the old session.
#   /rewind        — opened a picker, no journal record. Enter on "Edit message
#                    from here" and Enter on "Keep in current session" took the
#                    last turn off the screen and put its prompt back into the
#                    composer (C-c empties it). The next prompt was journaled in
#                    the SAME store, its sequence numbers running on, and the
#                    rewound turn's records stay in the archived journal, so
#                    turn_count goes on counting it. "Fork to a new session",
#                    the picker's other choice, was not taken.
#   /goal <text>   — journaled a session/context/inject command and then ran one
#                    turn after another with no send (turn/start, "injected":
#                    true) until the model marked the goal complete: 4 turns in
#                    one probe, 3 in the other. Each is a completed latestTurn,
#                    so turn_count counts it.
#   /loop 30s <p>  — ran a turn, in which the model scheduled the prompt; the
#                    scheduled turn started 30 s later with no send. Not staged.
# Not typed on 3.x, but in 3.1.5's own command list — the vibe-rs command
# table (`strings` on the 3.1.5 vibe-rs binary) and the "Built-in Slash
# Commands" of the skills/vibe/SKILL.md Vibe installs into VIBE_HOME, both read
# 2026-12-02: /new is /clear's alias ("Start a new conversation. Optionally
# pass a prompt to seed it"); /branch (/fork) forks into a new resumable
# session; /resume, /continue and /sessions open the Sessions page; /retry
# sends to the model.
#
# refuse_unstaged_slashes — before launch, end the run with EXIT_NOT_PORTED on
# a recipe with a slash this column cannot drive, so it spends no model turn
# (opencode-v2 refuses a service signal the same way). "Source" below is the
# published mistral_vibe-3.1.5.tar.gz (PyPI, sha256 b25ac479…), its paths under
# vibe/cli-rust/src, read 2026-12-22 and never run; those behaviours were not
# observed in a pane.
#   - a text that does not start with "/", the test recipe-lint makes of a send
#     (recipe_send_slash_texts). Vibe does not trim it into a slash: typed
#     behind whitespace, a "/" is message text, and " /help" is a prompt to the
#     model (source: input_modes.rs submitted_value, classify_submitted).
#   - a slash whose first word is not in PROBED_SLASHES, so a "/clear
#     <prompt>" is /clear. /clear and /new chain a second session, which this
#     driver binds no slot for; /loop's turns come on a timer; the rest are
#     unprobed on 3.x, and an allowed slash that ran a turn or switched the
#     session would leave wait_turn counting the wrong turns.
#   - any step but a sleep or another /goal ("/goal clear") after a /goal. The
#     goal's turns complete without a send, so a wait_turn behind it would be
#     met by one of them, and anything typed may land while one runs.
#   - an argument to a slash not in ARGUMENT_SLASHES. In 3.1.5 /compact is
#     declared with one and /help, /status and /model are not (source:
#     commands/commands.rs COMMANDS); /goal takes its objective, as probed on
#     3.2.9; /rewind was probed without one. /model opens the same picker
#     whatever follows it (commands/dispatch.rs run_command), so "/model
#     <name>" reads as a model switch and is none.
#   - a slash with no wait_turn since the last send. The turn may still be
#     running, and then /compact and /model are rejected (source:
#     commands/submission.rs command_hint). /help and /status do run mid-turn,
#     but the probe typed them only after a turn, so the rule is one for all.
#   - any slash when FIRST_PROMPT is empty, or in a recipe that relaunches Vibe
#     (restart, resume, start_session): no probe typed a slash but /exit into a
#     bare or a resumed launch, and the turn rule above reads one session's
#     steps.
# A slash typed through a send step is recipe-lint's to refuse, as a
# semantic_gap, since DRIVE_SLASH_REQUIRES_STEP_TYPE is true. The script is
# read in one plain assignment so that, under set -e, a script jq cannot parse
# aborts the driver rather than reading as a recipe with no slashes.
PROBED_SLASHES="/help /status /compact /model /rewind /goal"
ARGUMENT_SLASHES="/compact /goal"
refuse_slash() { # <reason>
  echo "[driver] REFUSED: $1" >&2
  EXIT_REASON="$EXIT_NOT_PORTED"; drive_exit
}
refuse_unstaged_slashes() {
  local rows cmd args turn text late
  # One row per slash step: the text's first word ("-" when it has none),
  # whether more words follow, whether a send is still unwaited-for, the text.
  rows="$(jq -r 'foreach .[] as $s ("idle";
      if $s.type == "send" then "sent" elif $s.type == "wait_turn" then "idle" else . end;
      . as $turn | $s | select(.type == "slash") | (.text // "") as $t
        | [([$t | scan("\\S+")][0] // "-"), ([$t | scan("\\S+")] | if length > 1 then "args" else "bare" end), $turn, "<" + $t + ">"]
        | @tsv)' <<<"$SCRIPT_JSON")"
  [[ -n "$rows" ]] || return 0
  if [[ -z "$FIRST_PROMPT" ]]; then
    refuse_slash "slash '${rows%%$'\t'*}' would be typed into a bare-launched TUI — the first step is not a plain send, so vibe starts with no positional prompt, and no slash but /exit was seen typed into that; put a send first"
  fi
  if jq -e 'any(.[]; .type == "restart" or .type == "resume" or .type == "start_session")' <<<"$SCRIPT_JSON" >/dev/null; then
    refuse_slash "slash '${rows%%$'\t'*}' in a recipe that relaunches vibe (restart, resume or start_session) — no slash but /exit was seen typed into such a launch"
  fi
  while IFS=$'\t' read -r cmd args turn text; do
    # The brackets keep read from trimming the text's own leading whitespace.
    text="${text#<}"; text="${text%>}"
    if [[ "$text" != /* ]]; then
      refuse_slash "slash text '$text' does not start with '/' — Vibe 3.1.5 sends it to the model as a prompt"
    fi
    if [[ " $PROBED_SLASHES " != *" $cmd "* ]]; then
      refuse_slash "slash '$cmd' is not staged for mistral-vibe-v3 — only $PROBED_SLASHES are. /clear and /new chain a second session (a new unified/<id> store), and this driver binds no slot for a chained session yet; /loop's turns come on a timer"
    fi
    if [[ "$args" == args && " $ARGUMENT_SLASHES " != *" $cmd "* ]]; then
      refuse_slash "slash '$cmd' was not seen to take an argument (Vibe 3.1.5 ignores /model's): '$text'"
    fi
    if [[ "$turn" == sent ]]; then
      refuse_slash "slash '$cmd' has no wait_turn since the last send — a turn may still be running when it is typed; put a wait_turn before it"
    fi
  done <<<"$rows"
  late="$(jq -r 'reduce .[] as $s ({goal: false};
      ($s.type == "slash" and (($s.text // "") | test("^/goal(\\s|$)"))) as $is_goal
      | if .goal and ($is_goal | not) and .late == null and $s.type != "sleep"
        then .late = $s.type else . end
      | .goal = (.goal or $is_goal)) | .late // empty' <<<"$SCRIPT_JSON")"
  if [[ -n "$late" ]]; then
    refuse_slash "a $late step after a /goal, whose own turns complete without a send — only a sleep or another /goal may follow it"
  fi
  return 0
}

# --- /compact's landing ---------------------------------------------------------
# A /compact that Vibe did not run leaves nothing behind but the pane, so the
# driver waits for the session's journal to record the compaction, and fails
# the run when it does not.
#
# What is waited for: a projection_delta op whose .entry is
#   {type: "checkpoint", kind: "compaction", id: "checkpoint-compaction-<uuid>",
#    generationStatus: "completed", message, details}
# with message "Context compacted", or "Context compaction failed" plus
# details.error.code. Where that comes from:
#   - a real 3.2.9 journal (cell 2-12, recorded 2026-12-25 and held back, so
#     not committed): this wait found the entry with the fields above, 6.0 s
#     after the same id was journaled "in_progress" / "Compacting context".
#     The failed form has not been seen in a journal.
#   - the fields are read in the published 3.1.5 source (the wheel, sha256
#     18101049…, mistralai_vibe_local_harness/vibe/, read 2026-12-22, never
#     run): _projection.py _running_compaction_entry (generationStatus
#     "in_progress") and _terminal_compaction_entry, which _storage.py
#     compute_projection_delta journals as append_entry and replace_entry ops.
#     The record and op envelope around them is the one the committed captures
#     carry for messages and tool effects.
#
# compaction_entries <file>… — the terminal compactions in those journal files,
# one "<id> <message> [(<error code>)]" per line. An automatic one is listed
# too; it runs inside a turn (source: protocol.py RustLLMCallAction
# validate_purpose), and a slash is typed only after one, so it is in
# journaled_compactions by then. A line cut mid-copy is skipped, as in
# turn_count; a segment unlinked since the caller's glob is one cat leaves out.
compaction_entries() {
  cat "$@" 2>/dev/null \
    | jq -rR 'fromjson? | select(.type == "projection_delta") | .payload.delta[]?.entry? | objects
        | select(.type == "checkpoint" and .kind == "compaction" and .generationStatus == "completed")
        | "\(.id) \(.message)" + (if .details.error then " (\(.details.error.code))" else "" end)' || true
}

# journaled_compactions — the ids of every such compaction so far, one per
# line: what wait_compact must not take for the landing. By id, not by place in
# the journal, because a delta that rewrites a changed suffix appends old
# entries again (compute_projection_delta). It reads the archived segments and
# the live ones: the merged transcript is as old as the last wait, and the
# archive can be a tick behind.
journaled_compactions() {
  compaction_entries "$JOURNAL_ARCHIVE/$UUID/segments"/*.jsonl "$UNIFIED_ROOT/$UUID/journal"/*.jsonl | cut -d' ' -f1
}

# wait_compact <ids> — poll the merged journal until it holds a compaction not
# in <ids>. One that failed, or none by the cell's deadline, is a driver fault:
# how long a compaction takes is the model's to decide (about 25 s in the
# probe, by #2204's review), so no shorter bound is guessed.
#
# The settle after it: Vibe journals the record before it answers its TUI, and
# the TUI drops prompts queued until that answer (source: commands/compact.rs
# apply_manual_compacted). 1 s is a margin, not a measurement; a send dropped
# all the same fails its wait_turn as a timeout.
wait_compact() {
  local before="$1" id message
  while [[ $(date +%s) -lt $DEADLINE ]]; do
    journal_merge "$UUID"
    while read -r id message; do
      [[ -n "$id" && $'\n'"$before"$'\n' != *$'\n'"$id"$'\n'* ]] || continue
      if [[ "$message" == "Context compacted" ]]; then
        echo "[driver] slash[s$ACTIVE]: /compact landed ($id)" >&2
        sleep 1
        return 0
      fi
      echo "[driver] slash[s$ACTIVE]: /compact failed: $message ($id)" >&2
      EXIT_REASON="$EXIT_DRIVER_FAULT"
      return 1
    done < <(compaction_entries "$TRANSCRIPT")
    sleep 1
  done
  echo "[driver] slash[s$ACTIVE]: /compact never landed — session $UUID journaled no new compaction by the deadline; the pane after the slash is in $DRIVER_LOG.stdout.$ACTIVE" >&2
  EXIT_REASON="$EXIT_DRIVER_FAULT"
  return 1
}

# slash_cmd — type a slash the refusal let through, with the probe's 0.5 s
# before Enter (a send's 0.3 s was not tried for a slash). EXPECTED_TURNS is
# left alone: no slash but /goal runs a turn, and nothing that waits for one
# may follow a /goal (refuse_unstaged_slashes). /compact is waited for. Whether
# any other landed is NOT verified, and the log says so: /help, /status, /model
# and /rewind journal nothing (the probes), and a /goal's records are left for
# the recipe's spec to check.
slash_cmd() { # <text>
  local text="$1" before turns="no turn expected"
  if [[ "${text%%[[:space:]]*}" != /compact ]]; then
    [[ "${text%%[[:space:]]*}" == /goal ]] && turns="Vibe runs turns of its own"
    type_enter "$text" 0.5
    echo "[driver] slash[s$ACTIVE]: $text ($turns); landing not verified" >&2
    return 0
  fi
  before="$(journaled_compactions)"
  type_enter "$text" 0.5
  echo "[driver] slash[s$ACTIVE]: $text (no turn expected); waiting for the journal to record the compaction" >&2
  wait_compact "$before"
}

# --- Step dispatch: every standard arm present; unported ones fail loudly -----
refuse_unstaged_slashes
launch_repl || drive_exit
EXPECTED_TURNS=0
while IFS= read -r step; do
  type="$(jq -r '.type' <<<"$step")"
  tgt="$(jq -r '.session // empty' <<<"$step")"
  if [[ -n "$tgt" && "$type" != "start_session" && "$tgt" != "$ACTIVE" ]]; then
    if [[ "$tgt" =~ ^[0-9]+$ && "$tgt" -ge 1 && "$tgt" -le "$N_SLOTS" ]]; then
      save_active
      load_slot "$tgt"
      echo "[driver] switch -> session slot $tgt (sid=$(daemon_sid "$TRANSCRIPT"))" >&2
    else
      echo "[driver] switch: invalid session slot '$tgt' (have $N_SLOTS)" >&2
      EXIT_REASON="$EXIT_DRIVER_FAULT"; break
    fi
  fi
  drive_step_mark "$type" "$SESSION"
  case "$type" in
    send)            send_text "$(jq -r '.text' <<<"$step")" ;;
    slash)           slash_cmd "$(jq -r '.text' <<<"$step")" || break ;;
    wait_turn)       wait_turn || break ;;
    sleep)           sleep "$(jq -r '.seconds // 1' <<<"$step")" ;;
    interrupt)       step_interrupt ;;
    keys)            ks="$(jq -r '.keys' <<<"$step")"
                     # shellcheck disable=SC2086  # intentional word-split of the key list
                     tmux send-keys -t "$SESSION" $ks
                     echo "[driver] keys[s$ACTIVE]: $ks" >&2
                     sleep 0.5 ;;
    reset_session)   not_implemented reset_session || break ;;
    restart)         step_restart || break ;;
    resume)          step_resume || break ;;
    sigkill)         step_sigkill || break ;;
    exit_clean)      step_exit_clean || break ;;
    start_session)   step_start_session "$(jq -r '.cwd // empty' <<<"$step")" || break ;;
    session)         : ;;
    *)               echo "[driver] unknown step type: $type" >&2; EXIT_REASON="$EXIT_DRIVER_FAULT"; break ;;
  esac
  (( $(remaining_seconds) <= 0 )) && { EXIT_REASON="timeout"; break; }
done < <(jq -c '.[]' <<<"$SCRIPT_JSON")

# --- Write the staging contract ----------------------------------------------
# Bind a slot no wait_turn resolved, stop the archiver, take one last pass so
# the segments still on disk are archived at their final size, and merge every
# slot's journal before the contract names it. A hole in a merged journal fails
# the run (EXIT_JOURNAL_GAP) rather than handing the rig a transcript with
# records missing; a verdict already formed (a timeout, say) is kept. A slot
# still unbound in a run of several fails it too: its line in session.uuids
# would be empty, and the rig would curate the others without a word. (A single
# unbound slot names no transcript at all, which the rig reports.)
resolve_transcript || true
save_active
stop_archiver
archive_once
for (( i = 1; i <= N_SLOTS; i++ )); do
  if [[ -z "${SES_UUID[$i]:-}" ]]; then
    if (( N_SLOTS > 1 )); then
      echo "[driver] slot $i of $N_SLOTS has no session store — its session is missing from this run" >&2
      [[ "$EXIT_REASON" == "ok" ]] && EXIT_REASON="$EXIT_DRIVER_FAULT"
    fi
    continue
  fi
  journal_merge "${SES_UUID[$i]}"
  gaps="$(journal_gaps "${SES_UUID[$i]}")"
  if [[ -n "$gaps" ]]; then
    echo "[driver] JOURNAL GAP in session ${SES_UUID[$i]} (slot $i) — the archive lost records Vibe wrote:" >&2
    printf '[driver]   %s\n' "$gaps" >&2
    [[ "$EXIT_REASON" == "ok" ]] && EXIT_REASON="$EXIT_JOURNAL_GAP"
  fi
done
emit_session_contract "$(daemon_sid "${SES_TRANSCRIPT[1]}")"
REACHED_EPILOGUE=1
drive_exit
