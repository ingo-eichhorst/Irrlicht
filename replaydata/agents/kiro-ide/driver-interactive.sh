#!/usr/bin/env bash
# driver-interactive.sh (kiro-ide) — record Kiro IDE by starting a Kiro of its
# own and typing into its chat over the DevTools protocol (#2192).
#
# prerequisites.md beside this file has the recipe for start and isolation,
# with what was measured. In short:
#
# ITS OWN KIRO. The app is started directly (never through `kiro` or `open`,
# which would hand the folder to a Kiro that already runs) with a throwaway
# user-data-dir. That directory is the instance's identity: only a process that
# carries it is ever signalled, never one found by name. The operator's own
# Kiro may run beside it.
#
# ITS OWN STORE. KIRO_HOME holds the sessions and leases the daemon watches, so
# the driver refuses without it and refuses the real ~/.kiro. HOME stays the
# real one: the sign-in is under it, not under KIRO_HOME.
#
# WHAT IT PACES BY. The page is read only to act on it (chat.mjs). A turn is
# over when the session's messages.jsonl says turn_end.
#
# STEP TYPES (DRIVE_ELICITS below is what recipe-lint holds a recipe to):
#   send       type the text into the chat, press Enter
#   wait_turn  wait until every prompt sent so far has its turn_end
#   sleep      pause N seconds (bounded by the deadline)
#
# Staging contract (identical across drivers): driver.log, driver.exit-reason
# (ok | timeout | nonzero(N)), session.uuid[s], transcript.path[s]. The app's
# own output goes to kiro-app.log.
#
# Usage:
#   driver-interactive.sh <staging-dir> <session-uuid> <timeout-seconds> <settings-path> <script-json>

set -euo pipefail

if [[ $# -ne 5 ]]; then
  echo "usage: driver-interactive.sh <staging> <uuid> <timeout-s> <settings-path> <script-json>" >&2
  exit 2
fi

# $2, a preferred session uuid, and $4, a settings file, have no use here: Kiro
# mints its own sess_ ids, and the model is chosen in the app.
STAGING="$1"
TIMEOUT_S="$3"
SCRIPT_JSON="$5"

mkdir -p "$STAGING"
DRIVER_LOG="$STAGING/driver.log"
: > "$DRIVER_LOG"

_HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# drive_exit: the rig's one EXIT_REASON → process-exit-code mapping.
# shellcheck source=/dev/null
source "$_HERE/../../_lib/drive/contracts.sh"
# drive_step_mark: one line per step (#2223); this column has no pane to snapshot.
# shellcheck source=/dev/null
source "$_HERE/../../_lib/drive/steps.sh"

# shellcheck disable=SC2034  # scraped from this file's SOURCE by recipe-lint.sh, never expanded in shell
DRIVE_ELICITS="send wait_turn sleep"
# shellcheck disable=SC2034  # scraped from this file's SOURCE by recipe-lint.sh
DRIVE_SLASH_REQUIRES_STEP_TYPE=true

# The rig-home variables handed to the app (start_app). righome's
# TestEveryRigHomeRowsDriverPassesTheHomeThroughTmux reads this line and holds
# it to the column's row in lib/agent-home.sh.
SERVICE_ENV_VARS="KIRO_HOME"

EXIT_REASON="ok"
REACHED_EPILOGUE=0
NONZERO_2='nonzero(2)'
TIMEOUT_REASON='timeout'
APP_PID=""     # the app's main process, once started
APP_DATA=""    # its user-data-dir, which every process of the instance carries
SENT=0         # prompts sent so far
TRANSCRIPT=""  # the session's messages.jsonl, known after the first prompt

# Waits, in seconds. Overridable only so the stand-in test need not spend them.
KIRO_PORT_WAIT_S="${KIRO_PORT_WAIT_S:-20}"    # start → the DevTools port answers
KIRO_CHAT_WAIT_S="${KIRO_CHAT_WAIT_S:-45}"    # → the chat editor is there
KIRO_MODEL_WAIT_S="${KIRO_MODEL_WAIT_S:-20}"  # → the model menu is there
KIRO_QUIT_WAIT_S="${KIRO_QUIT_WAIT_S:-30}"    # TERM → every process gone; 7 to 17 s measured

now() { date +%s; }
DEADLINE=$(( $(now) + TIMEOUT_S ))
log() { echo "[driver] $*" | tee -a "$DRIVER_LOG" >&2; }
refuse() { log "REFUSED: $*"; EXIT_REASON="$NONZERO_2"; exit 2; }

# own_pids prints the pid of every process of the instance this run started. A
# process belongs to it when its command line carries the run's user-data-dir as
# the flag Kiro passes to all of its processes, or as the crash handler's
# database. The value goes through the environment, so awk does not list itself.
own_pids() {
  [[ -n "$APP_DATA" ]] || return 0
  # shellcheck disable=SC2009  # pgrep takes a pattern, and this is an exact path
  ps -axww -o pid=,command= | APP_DATA="$APP_DATA" awk '
    index($0 " ", "--user-data-dir=" ENVIRON["APP_DATA"] " ") ||
    index($0, "--database=" ENVIRON["APP_DATA"] "/Crashpad") { print $1 }'
}

signal_own() { # <signal>
  local p
  for p in $(own_pids); do kill "-$1" "$p" 2>/dev/null || true; done
}

own_gone_within() { # <seconds>
  local end=$(( $(now) + $1 ))
  while [[ -n "$(own_pids)" ]]; do
    (( $(now) < end )) || return 1
    sleep 0.2
  done
}

# stop_app ends this run's Kiro and no other: TERM to the main process, which
# saves and quits, then KILL to whatever is left. Returns 1 if something
# survived both.
stop_app() {
  [[ -n "$APP_DATA" ]] || return 0
  local n=0
  # A signal can arrive right after the fork: before APP_PID is set, and before
  # the child is the app and carries the directory. bash knows the pid already;
  # give the child a moment to become recognisable.
  [[ -n "$APP_PID" ]] || APP_PID="${!:-}"
  while [[ -n "$APP_PID" ]] && kill -0 "$APP_PID" 2>/dev/null && [[ -z "$(own_pids)" ]] && (( n < 20 )); do
    sleep 0.1; n=$((n + 1))
  done
  if [[ -n "$APP_PID" ]] && own_pids | grep -qx "$APP_PID"; then
    kill -TERM "$APP_PID" 2>/dev/null || true
  else
    signal_own TERM   # the main process is gone and left helpers behind
  fi
  if ! own_gone_within "$KIRO_QUIT_WAIT_S"; then
    log "Kiro did not quit within ${KIRO_QUIT_WAIT_S}s of TERM: killing what is left of this run's instance"
    signal_own KILL
    if ! own_gone_within 5; then
      log "ERROR: processes of this run's Kiro survived KILL: $(own_pids | tr '\n' ' ')(user-data-dir $APP_DATA)"
      return 1
    fi
  fi
  rm -rf "$APP_DATA"
  APP_PID=""; APP_DATA=""
}

# Runs on ANY exit. An abort that never reached the epilogue never formed a
# verdict, so its "ok" is rewritten as a driver fault (#1825).
# BEGIN cleanup
cleanup() {
  trap '' INT TERM   # a second Ctrl-C must not leave the app behind
  if [[ "$REACHED_EPILOGUE" != "1" && "$EXIT_REASON" == "ok" ]]; then
    EXIT_REASON="$NONZERO_2"
    echo "[driver] aborted before the epilogue — recording exit reason $EXIT_REASON, not ok" >&2
  fi
  echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"
  stop_app || true
}
# END cleanup
trap cleanup EXIT
trap 'EXIT_REASON="nonzero(130)"; exit 130' INT
trap 'EXIT_REASON="nonzero(143)"; exit 143' TERM

# --- Refusals that need no app ---------------------------------------------

[[ -n "${KIRO_HOME:-}" ]] ||
  refuse "KIRO_HOME is not set. run-cell.sh sets it; without it the run would record into the real ~/.kiro."
mkdir -p "$KIRO_HOME"
if [[ "$KIRO_HOME" -ef "$HOME/.kiro" ]]; then
  refuse "KIRO_HOME is the real ~/.kiro. A recording needs a store of its own."
fi
command -v node >/dev/null || refuse "node is not on PATH, and chat.mjs needs it."

# The app is the one the `kiro` command on PATH belongs to, wherever it is
# installed: precheck.sh reads the recorded version from that command, so a
# second lookup could drive one app and record the version of another.
LAUNCHER="$(command -v kiro || true)"
[[ -n "$LAUNCHER" ]] ||
  refuse "Kiro IDE is missing: there is no \`kiro\` command on PATH. prerequisites.md says how to install both."
LAUNCHER_REAL="$(readlink -f "$LAUNCHER" || true)"
[[ "$LAUNCHER_REAL" == */Kiro.app/Contents/* ]] ||
  refuse "the \`kiro\` command on PATH is not inside a Kiro.app: $LAUNCHER"
APP_BIN="${LAUNCHER_REAL%%/Kiro.app/Contents/*}/Kiro.app/Contents/MacOS/Kiro"
[[ -x "$APP_BIN" ]] || refuse "Kiro IDE is missing: no executable at $APP_BIN"

RUN_CWD="${IRRLICHT_ONBOARD_CWD:-$STAGING/cwd}"
mkdir -p "$RUN_CWD"
RUN_CWD="$(cd "$RUN_CWD" && pwd -P)"

# --- Start -----------------------------------------------------------------

# The app gets only what it needs: an agent with a shell has no business with
# the caller's tokens, KIRO_API_KEY would sign it in to another account, and
# ELECTRON_RUN_AS_NODE would start it as a bare Node. VSCODE_CLI=1 keeps it that
# way: without it the app runs the login shell once at start and hands its
# environment to the extensions (seen on 1.7.76 with a SHELL that logs its calls).
app_env() {
  local v
  for v in HOME PATH USER LOGNAME SHELL TMPDIR LANG $SERVICE_ENV_VARS; do
    [[ -z "${!v:-}" ]] || printf '%s=%s\0' "$v" "${!v}"
  done
  printf 'VSCODE_CLI=1\0'
}

start_app() {
  local env_args=() kv
  while IFS= read -r -d '' kv; do env_args+=("$kv"); done < <(app_env)
  # Short on purpose: Kiro puts a unix socket in this directory, and a socket
  # path may have about 100 characters.
  APP_DATA="$(mktemp -d /tmp/irr-kiro.XXXXXX)"
  # Port 0: the app takes a free port and writes it into its own directory, so
  # the port that is read back is this instance's and nobody else's.
  # shared-data-dir and extensions-dir: both default to the real home, and the
  # first holds the operator's "recently opened" list.
  # disable-updates: a recording must never upgrade the operator's app.
  env -i "${env_args[@]}" "$APP_BIN" \
    --remote-debugging-port=0 \
    --user-data-dir="$APP_DATA" \
    --shared-data-dir="$APP_DATA/shared" \
    --extensions-dir="$APP_DATA/extensions" \
    --no-first-run --skip-welcome --skip-release-notes \
    --disable-workspace-trust --disable-updates \
    "$RUN_CWD" > "$STAGING/kiro-app.log" 2>&1 < /dev/null &
  APP_PID=$!
  log "started Kiro (pid $APP_PID, user-data-dir $APP_DATA)"
}

# Its reasons go to the log and to the screen, like the driver's own.
chat() { node "$_HERE/chat.mjs" "$1" "$PORT" 2> >(tee -a "$DRIVER_LOG" >&2); }

# wait_for <seconds> <reason> <command…> polls a command to a deadline, the
# run's own at the latest, and refuses with the reason. An app that ended is
# reported as that, not as whatever it then failed to show.
wait_for() {
  local end=$(( $(now) + $1 )) reason="$2"; shift 2
  (( end < DEADLINE )) || end="$DEADLINE"
  until "$@"; do
    kill -0 "$APP_PID" 2>/dev/null ||
      refuse "Kiro ended during start. Its output is in kiro-app.log."
    (( $(now) < end )) || refuse "$reason"
    sleep 0.3
  done
}

PORT=""
CHAT_STATE=""
port_answers() {
  [[ -s "$APP_DATA/DevToolsActivePort" ]] || return 1
  PORT="$(head -n1 "$APP_DATA/DevToolsActivePort")"
  curl -fsS --max-time 2 "http://127.0.0.1:$PORT/json/version" >/dev/null 2>&1 # NOSONAR (shell:S5332) — loopback DevTools port, no TLS listener exists
}
# While the app is still opening, not being able to look is the normal answer.
chat_state() { node "$_HERE/chat.mjs" state "$PORT" 2>> "$DRIVER_LOG" || true; }
chat_is_there() { CHAT_STATE="$(chat_state)"; [[ "$CHAT_STATE" == "ready" || "$CHAT_STATE" == "no-model-menu" ]]; }
model_menu_is_there() { CHAT_STATE="$(chat_state)"; [[ "$CHAT_STATE" == "ready" ]]; }

list_transcripts() { find "$KIRO_HOME/sessions" -mindepth 3 -maxdepth 3 -name messages.jsonl 2>/dev/null | sort || true; }
BEFORE="$(list_transcripts)"

start_app
wait_for "$KIRO_PORT_WAIT_S" "the DevTools port of Kiro did not answer within ${KIRO_PORT_WAIT_S}s" port_answers
wait_for "$KIRO_CHAT_WAIT_S" "the chat editor was not found within ${KIRO_CHAT_WAIT_S}s: Kiro changed its chat panel, or did not open it" chat_is_there
wait_for "$KIRO_MODEL_WAIT_S" "nobody is signed in to Kiro IDE: the chat shows no model menu after ${KIRO_MODEL_WAIT_S}s. Sign in once in the app itself (prerequisites.md)" model_menu_is_there
MODEL="$(chat pick-model)" || refuse "no model can be chosen; chat.mjs says why"
log "model: ${MODEL%%$'\t'*}, credit factor ${MODEL##*$'\t'}, the lowest in the menu"

# --- Steps -----------------------------------------------------------------

# find_transcript sets TRANSCRIPT to the one session file this run created.
find_transcript() {
  local new
  new="$(comm -13 <(printf '%s\n' "$BEFORE") <(list_transcripts))"
  [[ -n "$new" ]] || return 1
  [[ "$new" != *$'\n'* ]] ||
    refuse "more than one new session under KIRO_HOME, so the driven one is unknown"
  TRANSCRIPT="$new"
}

# turn_ends prints the stop reason of every finished turn, one per line. A line
# still being written does not parse and is read on the next look.
turn_ends() {
  jq -Rr 'fromjson? | select(.payload.type == "turn_end") | .payload.stopReason // "unknown"' "$TRANSCRIPT"
}

step_send() { # <text>
  if ! printf '%s' "$1" | chat send; then
    log "ERROR: the prompt was not sent; chat.mjs says why"
    EXIT_REASON="$NONZERO_2"
    return 1
  fi
  SENT=$((SENT + 1))
}

step_wait_turn() {
  local ends="" last
  if (( SENT == 0 )); then
    log "ERROR: wait_turn before any send"; EXIT_REASON="$NONZERO_2"; return 1
  fi
  while :; do
    if [[ -n "$TRANSCRIPT" ]] || find_transcript; then
      ends="$(turn_ends)"
      [[ -n "$ends" ]] && (( $(wc -l <<< "$ends") >= SENT )) && break
    fi
    if (( $(now) >= DEADLINE )); then
      log "ERROR: the turn did not end in time (prompts sent: $SENT, session file: ${TRANSCRIPT:-none yet})"
      EXIT_REASON="$TIMEOUT_REASON"
      return 1
    fi
    sleep 0.3
  done
  last="$(tail -n1 <<< "$ends")"
  # A turn that Kiro broke off (no credits left, a server error) also ends, and
  # would pass for an answered one in the recording.
  if [[ "$last" != "end_turn" ]]; then
    log "ERROR: the turn ended with \"$last\", not with an answer"
    EXIT_REASON="$NONZERO_2"
    return 1
  fi
}

bounded_sleep() { # <seconds>
  local left=$(( DEADLINE - $(now) ))
  if (( $1 > left )); then EXIT_REASON="$TIMEOUT_REASON"; return 1; fi
  sleep "$1"
}

while IFS= read -r step; do
  type="$(jq -r '.type' <<<"$step")"
  drive_step_mark "$type" ""
  case "$type" in
    send)      step_send "$(jq -r '.text' <<<"$step")" || break ;;
    wait_turn) step_wait_turn || break ;;
    sleep)     bounded_sleep "$(jq -r '.seconds // 1' <<<"$step")" || break ;;
    *)         log "unknown step type: $type"; EXIT_REASON="$NONZERO_2"; break ;;
  esac
done < <(jq -c '.[]' <<<"$SCRIPT_JSON")

# --- Epilogue --------------------------------------------------------------

[[ -n "$TRANSCRIPT" ]] || find_transcript || true
if [[ -z "$TRANSCRIPT" && "$EXIT_REASON" == "ok" ]]; then
  log "ERROR: Kiro wrote no session file under KIRO_HOME"
  EXIT_REASON="$NONZERO_2"
fi
SESSION_ID=""
[[ -z "$TRANSCRIPT" ]] || SESSION_ID="$(basename "$(dirname "$TRANSCRIPT")")"
printf '%s\n' "$SESSION_ID" | tee "$STAGING/session.uuid" > "$STAGING/session.uuids"
printf '%s\n' "$TRANSCRIPT" | tee "$STAGING/transcript.path" > "$STAGING/transcript.paths"

if ! stop_app && [[ "$EXIT_REASON" == "ok" ]]; then
  EXIT_REASON="$NONZERO_2"
fi
log "session ${SESSION_ID:-none}, $SENT prompt(s); exit reason: $EXIT_REASON"

REACHED_EPILOGUE=1
echo "$EXIT_REASON" > "$STAGING/driver.exit-reason"
drive_exit
