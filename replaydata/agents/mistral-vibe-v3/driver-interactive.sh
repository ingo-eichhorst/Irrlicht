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
#   - The process. The `vibe` script execs vibe-rs in the same PID, so the
#     tmux pane's pid is still the session's process; its children
#     vibe-app-server and vibe-background are not sessions.
#   - The interrupt key is Escape: the 2026-11-29 capture interrupted its
#     fourth turn with Esc, and that turn's journal (0000000000000071.jsonl in
#     the testdata above) records latestTurn.status "interrupted".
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
EXIT_DRIVER_FAULT="nonzero(2)"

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

N_SLOTS=0; ACTIVE=0
SES_SESSION=()
SES_TRANSCRIPT=()
SES_UUID=()
# shellcheck disable=SC2034  # driver-owned slot array; the sourced replaydata/_lib/drive/slots.sh reads it (save_active/load_slot/alloc_slot)
SES_EXPECTED=()
# shellcheck disable=SC2034  # driver-owned slot array; the sourced replaydata/_lib/drive/slots.sh reads it (save_active/load_slot/alloc_slot)
SES_MARKER=()
SES_CWD=()
SES_OWNED=()

# recipe-lint contract (#508 #4): the step types this driver ELICITS, read from
# this file's source by tools/onboarding-factory/scripts/lib/recipe-lint.sh. A
# step type whose 3.x behaviour nothing has shown yet is left out, so a recipe
# needing it is a semantic_gap before any recording is spent on it:
#   slash, reset_session — whether /clear, /new or /compact rotate the unified
#                          store to a new <id> is not known for 3.x
#   resume               — which id `vibe --resume` takes in 3.x is not known
# The rest: send/wait_turn/sleep are the 2-1 recipe; interrupt is Escape
# (measured, see the header); keys/session/start_session/restart/sigkill/
# exit_clean are tmux and process mechanics the 3.x process tree does not
# change (the pane's pid is vibe-rs).
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:97 (sed), never expanded in shell
DRIVE_ELICITS="send sleep wait_turn exit_clean restart sigkill keys start_session session interrupt"
# shellcheck disable=SC2034  # scraped from this file's SOURCE by tools/onboarding-factory/scripts/lib/recipe-lint.sh:113 (sed), never expanded in shell
DRIVE_SLASH_REQUIRES_STEP_TYPE=false
RUN_CWD="${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}"
mkdir -p "$RUN_CWD"
RUN_CWD="$(cd "$RUN_CWD" && pwd -P)"   # canonicalize (resolve symlinks) for the daemon's cwd match
DEADLINE=$(( $(date +%s) + TIMEOUT_S ))
EXIT_REASON="ok"
REACHED_EPILOGUE=0
SESSION=""
# Session stores that already existed when the CURRENT slot launched (the
# set-difference resolve_transcript binds against), and those that existed when
# the RUN started (what the archiver must never copy: an operator's or an
# earlier run's sessions).
PRE_LAUNCH_DIRS=""
# shellcheck disable=SC2034  # read by the sourced journal-archive.sh (archive_once)
RUN_PRE_DIRS="$(find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort)"

# --- The journal archive (journal-archive.sh) ---------------------------------
# A transcript read from Vibe's store at the end of a run would hold only the
# last two journal segments, so the driver archives every segment while it is
# on disk and hands the rig a merged copy. journal-archive.sh says why and how.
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
# it: the one that did not exist at this slot's launch, is not a subagent's,
# and whose journal has a non-empty segment. Lazy, as in 2.x — called from
# wait_turn — because the store is not known to exist before the first prompt
# (not measured for 3.x; the 2.x store appeared only then).
#
# [wait-seconds] bounds the poll, 30 by default (the 2.x driver's 60 × 0.5 s).
# wait_turn passes the rest of the cell's deadline instead: how long a cold
# 3.x launch takes to write its first journal record was never timed, and a
# recording lost to a guessed 30 s is a credentialed run spent for nothing.
resolve_transcript() {
  [[ -n "$TRANSCRIPT" ]] && return 0
  local wait_s="${1:-30}" d cand f end
  end=$(( $(date +%s) + wait_s ))
  while :; do
    cand=""
    while IFS= read -r d; do
      [[ -z "$d" ]] && continue
      # shellcheck disable=SC2053  # the right-hand side is a glob on purpose
      [[ "$(basename "$d")" == $CHILD_STORE_GLOB ]] && continue
      grep -qxF "$d" <<<"$PRE_LAUNCH_DIRS" && continue
      for f in "$d"/journal/*.jsonl; do
        [[ -s "$f" ]] && { cand="$d"; break; }
      done
    done < <(find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort)
    if [[ -n "$cand" ]]; then
      UUID="$(basename "$cand")"
      TRANSCRIPT="$JOURNAL_ARCHIVE/$UUID/transcript.jsonl"
      SES_TRANSCRIPT[$ACTIVE]="$TRANSCRIPT"
      SES_UUID[$ACTIVE]="$UUID"
      echo "[driver] resolve_transcript[s$ACTIVE]: store $cand (sid=$UUID), merged journal $TRANSCRIPT" >&2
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
  EXIT_REASON="nonzero(3)"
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
# session"); a slash or a `!` shell escape must be typed into the live TUI, as
# in 2.x.
FIRST_PROMPT="$(jq -r '.[0] | select(.type=="send" and ((.text // "") | startswith("!") | not)) | .text // empty' <<<"$SCRIPT_JSON" 2>/dev/null || true)"
FIRST_SEND_PENDING=0

# boot_vibe_active <positional-prompt> — launch vibe in the active slot's tmux
# session + cwd. The env prefix and the flags are the 2.x driver's, for the
# reasons it gives, with three 3.x differences:
#   "$VIBE_BIN" — the absolute path probed above, never a bare `vibe`.
#   PATH=$PATH — this process's PATH, the one the probe ran on, rather than
#     the tmux server's. vibe-rs starts vibe-app-server and vibe-background
#     itself; how it locates them was not traced (the 3.1.5 binary names
#     VIBE_APP_SERVER_BIN and VIBE_APP_SERVER_CMD overrides), so the pane gets
#     the environment the 3.x install was put on.
#   --approval-policy ask — the policy the captures ran with, named rather than
#     left to the home's default_approval_policy, so a tool-gate cell sees the
#     approval prompt. bypass_tool_permissions swaps it for --auto-approve.
#   no --resume — see DRIVE_ELICITS.
boot_vibe_active() {
  local prompt="$1"
  command -v tmux >/dev/null 2>&1 || { echo "[driver] tmux required" >&2; EXIT_REASON="$EXIT_DRIVER_FAULT"; exit 1; }
  PRE_LAUNCH_DIRS="$(find "$UNIFIED_ROOT" -mindepth 1 -maxdepth 1 -type d 2>/dev/null | sort)"
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  : > "$DRIVER_LOG.stdout.$ACTIVE"
  mkdir -p "${SES_CWD[$ACTIVE]}"
  local -a vibe_args=(--trust)
  if [[ -f "$SETTINGS_PATH" ]] && jq -e '.bypass_tool_permissions == true' "$SETTINGS_PATH" >/dev/null 2>&1; then
    vibe_args+=(--auto-approve)
    echo "[driver] bypass_tool_permissions: launching vibe with --auto-approve" >&2
  else
    vibe_args+=(--approval-policy ask)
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
  # Bare launch (no positional prompt): wait for the TUI before a later send
  # types into it. The two markers are the 2.x driver's; both strings are in
  # the 3.1.5 vibe-rs binary ("Type /help for more information",
  # "Initializing"), but a 3.x pane rendering them was not observed.
  if [[ -z "$prompt" ]]; then
    local waited=0
    while [[ $waited -lt 120 ]]; do
      tmux capture-pane -t "$SESSION" -p -S -40 2>/dev/null | grep -q 'Type /help' && break
      sleep 0.5; waited=$((waited + 1))
    done
    waited=0
    while [[ $waited -lt 120 ]]; do
      tmux capture-pane -t "$SESSION" -p -S -40 2>/dev/null | grep -q 'Initializing' || break
      sleep 0.5; waited=$((waited + 1))
    done
    sleep 2
  fi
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
  resolve_transcript "$(remaining_seconds)" || {
    echo "[driver] wait_turn[s$ACTIVE]: vibe created no session store under $UNIFIED_ROOT" >&2
    EXIT_REASON="readiness_timeout"
    return 1
  }
  local now=0
  while [[ $(date +%s) -lt $DEADLINE ]]; do
    journal_merge "$UUID" >/dev/null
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

type_enter() { # <text>
  local text="$1"
  tmux send-keys -t "$SESSION" -l -- "$text"
  sleep 0.3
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

# step_exit_clean — type /exit and require the pane to be gone, as in 2.x
# (the 3.1.5 vibe-rs binary carries "/exit"; a 3.x shutdown was not timed).
step_exit_clean() {
  resolve_transcript || true
  type_enter "/exit"
  if require_tmux_session_gone "$SESSION" "$DRIVE_EXIT_CLEAN_CAP_S"; then
    SES_OWNED[$ACTIVE]=0
    echo "[driver] exit_clean[s$ACTIVE]: sent /exit; process exited (sid=$(daemon_sid "$TRANSCRIPT"))" >&2
  else
    echo "[driver] exit_clean[s$ACTIVE]: FAILED — $SESSION still alive ${DRIVE_EXIT_CLEAN_CAP_S}s after /exit;" \
         "killing it explicitly, so this recording has no clean-exit process_exited." >&2
    tmux kill-session -t "$SESSION" 2>/dev/null || true
    SES_OWNED[$ACTIVE]=0
    EXIT_REASON="$EXIT_DRIVER_FAULT"
  fi
}

# step_restart — end the active session and start a fresh one in a fresh cwd.
step_restart() {
  resolve_transcript || true
  save_active
  SES_OWNED[$ACTIVE]=0
  tmux kill-session -t "$SESSION" 2>/dev/null || true
  sleep 1
  local idx=$(( N_SLOTS + 1 ))
  alloc_slot "mistral-vibe-v3drv-$$-$(date +%s)-${idx}" "${RUN_CWD}-${idx}"
  echo "[driver] restart: new session slot #${ACTIVE} (cwd=${SES_CWD[$ACTIVE]})" >&2
  boot_vibe_active ""
}

# step_sigkill — kill -9 the pane's process. tmux runs `env … vibe …` as the
# pane's own process; env execs vibe, and the vibe script execs vibe-rs
# without forking (measured 2026-11-30: vibe-rs's ppid was the tmux shell that
# had started `vibe`). So the pane pid should be vibe-rs's — inferred from
# those two execs, not yet observed through this driver.
step_sigkill() {
  resolve_transcript || true
  local pid
  pid=$(tmux list-panes -t "$SESSION" -F '#{pane_pid}' 2>/dev/null | head -1)
  if [[ -n "$pid" ]]; then
    echo "[driver] sigkill[s$ACTIVE]: killed PID $pid (sid=$(daemon_sid "$TRANSCRIPT"))" >&2
  else
    echo "[driver] sigkill[s$ACTIVE]: no vibe PID found (session=$SESSION)" >&2
  fi
  sigkill_and_wait "$pid" 1
  # shellcheck disable=SC2034  # part of the shared slot model replaydata/_lib/drive/slots.sh:64 (alloc_slot) initialises; this driver keeps it current but has no branch that reads it, as the 2.x column's does not
  SES_OWNED[$ACTIVE]=0
}

# step_start_session — a concurrent session; the active one stays up.
step_start_session() {
  local req_cwd="$1"
  resolve_transcript || true
  save_active
  local idx=$(( N_SLOTS + 1 ))
  local new_cwd="${req_cwd:-$RUN_CWD}"
  alloc_slot "mistral-vibe-v3drv-$$-$(date +%s)-start${idx}" "$new_cwd"
  echo "[driver] start_session: concurrent session slot #${ACTIVE} (cwd=$new_cwd, prior slots stay alive)" >&2
  boot_vibe_active ""
}

# --- Step dispatch: every standard arm present; unported ones fail loudly -----
launch_repl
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
  case "$type" in
    send)            send_text "$(jq -r '.text' <<<"$step")" ;;
    slash)           not_implemented slash || break ;;
    wait_turn)       wait_turn || break ;;
    sleep)           sleep "$(jq -r '.seconds // 1' <<<"$step")" ;;
    interrupt)       step_interrupt ;;
    keys)            ks="$(jq -r '.keys' <<<"$step")"
                     # shellcheck disable=SC2086  # intentional word-split of the key list
                     tmux send-keys -t "$SESSION" $ks
                     echo "[driver] keys[s$ACTIVE]: $ks" >&2
                     sleep 0.5 ;;
    reset_session)   not_implemented reset_session || break ;;
    restart)         step_restart ;;
    resume)          not_implemented resume || break ;;
    sigkill)         step_sigkill ;;
    exit_clean)      step_exit_clean ;;
    start_session)   step_start_session "$(jq -r '.cwd // empty' <<<"$step")" ;;
    session)         : ;;
    *)               echo "[driver] unknown step type: $type" >&2; EXIT_REASON="$EXIT_DRIVER_FAULT"; break ;;
  esac
  (( $(remaining_seconds) <= 0 )) && { EXIT_REASON="timeout"; break; }
done < <(jq -c '.[]' <<<"$SCRIPT_JSON")

# --- Write the staging contract ----------------------------------------------
# Bind a slot no wait_turn resolved, stop the archiver, take one last pass so
# the segments still on disk are archived at their final size, and merge every
# slot's journal before the contract names it.
resolve_transcript || true
save_active
stop_archiver
archive_once
for (( i = 1; i <= N_SLOTS; i++ )); do
  [[ -n "${SES_UUID[$i]:-}" ]] && journal_merge "${SES_UUID[$i]}" >/dev/null
done
emit_session_contract "$(daemon_sid "${SES_TRANSCRIPT[1]}")"
REACHED_EPILOGUE=1
drive_exit
