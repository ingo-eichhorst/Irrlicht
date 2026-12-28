#!/usr/bin/env bash
# driver-interactive.sh (kiro-ide) — record Kiro IDE by starting a Kiro of its
# own and typing into its chat over the DevTools protocol (#2192).
#
# prerequisites.md beside this file has the recipe for start and isolation,
# with what was measured. In short:
#
# ITS OWN KIRO. The app is started directly (never through `kiro` or `open`,
# which would hand the folder to a Kiro that already runs) with a throwaway
# user-data-dir. That directory is the instance's identity: of Kiro, only a
# process that carries it is ever signalled, never one found by name. The
# operator's own Kiro may run beside it.
#
# ITS OWN STORE. KIRO_HOME holds the sessions and leases the daemon watches, so
# the driver refuses without it and refuses the real ~/.kiro. HOME stays the
# real one: the sign-in is under it, not under KIRO_HOME.
#
# WHAT IT PACES BY. The page is read only to act on it (chat.mjs). A turn is
# over when the session's messages.jsonl says turn_end.
#
# STEP TYPES (DRIVE_ELICITS below is what recipe-lint holds a recipe to):
#   send              type the text into the chat, press Enter
#   wait_turn         wait until every prompt sent to this chat has its turn_end;
#                     it must say end_turn, or the "stop_reason" the step names
#   sleep             pause N seconds (bounded by the deadline)
#   seed_instruction  write {"path", "text"} into the workspace
#   start_session     open another chat in the same window; the first stays open
#   exit_clean        quit Kiro, as a user does
#   sigkill           KILL every process of this run's Kiro
#   restart           after one of those two: a new Kiro on the same store and
#                     workspace, with a new chat
#   cut_network       cut this run's Kiro off from the network while a turn runs
# A step with {"session": N} goes to the Nth chat of the run and stays there.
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
DRIVE_ELICITS="send wait_turn sleep seed_instruction start_session exit_clean sigkill restart cut_network"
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
TUNNEL_PID=""  # tunnel.mjs, only for a recipe that cuts the network
# The run's chats, counted from 1. Kiro names a session before its first prompt
# and writes its messages.jsonl with it.
ACTIVE=0       # the chat the steps go to; drive_step_mark notes it too
SES_ID=("")    # its session id
SES_SENT=(0)   # prompts sent to it

# Waits, in seconds. Overridable only so the stand-in test need not spend them.
KIRO_PORT_WAIT_S="${KIRO_PORT_WAIT_S:-20}"    # start → the DevTools port answers
KIRO_CHAT_WAIT_S="${KIRO_CHAT_WAIT_S:-45}"    # → the chat editor is there
KIRO_MODEL_WAIT_S="${KIRO_MODEL_WAIT_S:-20}"  # → the model menu is there
KIRO_QUIT_WAIT_S="${KIRO_QUIT_WAIT_S:-30}"    # TERM → every process gone; 0.6 to 17 s measured

now() { date +%s; }
DEADLINE=$(( $(now) + TIMEOUT_S ))
log() { echo "[driver] $*" | tee -a "$DRIVER_LOG" >&2; }
refuse() { log "REFUSED: $*"; EXIT_REASON="$NONZERO_2"; exit 2; }
fault() { log "ERROR: $*"; EXIT_REASON="$NONZERO_2"; }   # the run failed; the caller leaves

# poll <seconds> <command…> repeats a command until it succeeds, and returns 1
# when the time is over.
poll() {
  local end=$(( $(now) + $1 )); shift
  until "$@"; do
    (( $(now) < end )) || return 1
    sleep 0.2
  done
}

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

own_gone() { [[ -z "$(own_pids)" ]]; }
kill_app() { signal_own KILL; poll 5 own_gone; }

# quit_app asks the main process to quit, which is what closing Kiro does, and
# returns 1 if any process of the instance is still there after the wait.
quit_app() {
  local n=0
  # A signal can arrive right after the fork: before APP_PID is set, and before
  # the child is the app and carries the directory. bash knows the pid already;
  # give the child a moment to become recognisable.
  [[ -n "$APP_PID" ]] || APP_PID="${!:-}"
  while [[ -n "$APP_PID" ]] && kill -0 "$APP_PID" 2>/dev/null && [[ -z "$(own_pids)" ]] && (( n < 20 )); do
    sleep 0.1; n=$((n + 1))
  done
  if [[ -n "$APP_PID" && $'\n'"$(own_pids)"$'\n' == *$'\n'"$APP_PID"$'\n'* ]]; then
    kill -TERM "$APP_PID" 2>/dev/null || true
  else
    signal_own TERM   # the main process is gone and left helpers behind
  fi
  poll "$KIRO_QUIT_WAIT_S" own_gone
}

forget_app() { rm -rf "$APP_DATA"; APP_PID=""; APP_DATA=""; }

# stop_app ends this run's Kiro and no other: it is asked to quit, then whatever
# is left gets KILL. Returns 1 if something survived both.
stop_app() {
  [[ -n "$APP_DATA" ]] || return 0
  if ! quit_app; then
    log "Kiro did not quit within ${KIRO_QUIT_WAIT_S}s of TERM: killing what is left of this run's instance"
    if ! kill_app; then
      log "ERROR: processes of this run's Kiro survived KILL: $(own_pids | tr '\n' ' ')(user-data-dir $APP_DATA)"
      return 1
    fi
  fi
  forget_app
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
node -e 'process.exit(typeof WebSocket === "function" ? 0 : 1)' 2>/dev/null ||
  refuse "chat.mjs needs a node with a WebSocket of its own (22 or later) on PATH."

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

start_app() {
  # The app gets only what it needs: an agent with a shell has no business with
  # the caller's tokens, KIRO_API_KEY would sign it in to another account, and
  # ELECTRON_RUN_AS_NODE would start it as a bare Node. VSCODE_CLI=1 keeps it
  # that way: without it the app runs the login shell once at start and hands its
  # environment to the extensions.
  local v env_args=(VSCODE_CLI=1)
  for v in HOME PATH USER LOGNAME SHELL TMPDIR LANG $SERVICE_ENV_VARS; do
    [[ -z "${!v:-}" ]] || env_args+=("$v=${!v}")
  done
  # Short on purpose: Kiro puts a unix socket in this directory, and a socket
  # path may have about 100 characters.
  # Checked here, because errexit is off in a step: without a directory of its
  # own the app would take the operator's.
  APP_DATA="$(mktemp -d /tmp/irr-kiro.XXXXXX)" && [[ -d "$APP_DATA" ]] ||
    { fault "no user-data-dir could be made under /tmp"; return 1; }
  # Port 0: the app takes a free port and writes it into its own directory, so
  # the port that is read back is this instance's and nobody else's.
  # shared-data-dir and extensions-dir: both default to the real home, and the
  # first holds the operator's "recently opened" list.
  # disable-updates: a recording must never upgrade the operator's app.
  # proxy-server: only for a recipe that cuts the network (start_tunnel).
  env -i "${env_args[@]}" "$APP_BIN" \
    --remote-debugging-port=0 \
    --user-data-dir="$APP_DATA" \
    --shared-data-dir="$APP_DATA/shared" \
    --extensions-dir="$APP_DATA/extensions" \
    --no-first-run --skip-welcome --skip-release-notes \
    --disable-workspace-trust --disable-updates \
    ${PROXY_ARG:+"$PROXY_ARG"} \
    "$RUN_CWD" >> "$STAGING/kiro-app.log" 2>&1 < /dev/null &
  APP_PID=$!
  log "started Kiro (pid $APP_PID, user-data-dir $APP_DATA)"
}

# Its reasons go to the log and to the screen, like the driver's own.
chat() { node "$_HERE/chat.mjs" "$1" "$PORT" "${@:2}" 2> >(tee -a "$DRIVER_LOG" >&2); }

# wait_for <seconds> <reason> <command…> polls a command to a deadline, the
# run's own at the latest, and faults with the reason. An app that ended is
# reported as that, not as whatever it then failed to show.
wait_for() {
  local end=$(( $(now) + $1 )) reason="$2"; shift 2
  (( end < DEADLINE )) || end="$DEADLINE"
  until "$@"; do
    kill -0 "$APP_PID" 2>/dev/null ||
      { fault "Kiro ended during start. Its output is in kiro-app.log."; return 1; }
    (( $(now) < end )) || { fault "$reason"; return 1; }
    sleep 0.3
  done
}

PORT=""
port_answers() {
  [[ -s "$APP_DATA/DevToolsActivePort" ]] || return 1
  PORT="$(head -n1 "$APP_DATA/DevToolsActivePort")"
  curl -fsS --max-time 2 "http://127.0.0.1:$PORT/json/version" >/dev/null 2>&1 # NOSONAR (shell:S5332) — loopback DevTools port, no TLS listener exists
}
# While the app is still opening, not being able to look is the normal answer.
chat_state() { node "$_HERE/chat.mjs" state "$PORT" 2>> "$DRIVER_LOG" || true; }
chat_is_there() { [[ "$(chat_state)" =~ ^(ready|no-model-menu)$ ]]; }
model_menu_is_there() { [[ "$(chat_state)" == "ready" ]]; }

# A recipe that cuts the network gets its Kiro started behind tunnel.mjs. Every
# other one runs without a proxy.
PROXY_ARG=""
start_tunnel() {
  node "$_HERE/tunnel.mjs" "$STAGING/tunnel.port" "$STAGING/tunnel.cut" < /dev/null >> "$DRIVER_LOG" 2>&1 &
  TUNNEL_PID=$!
  poll 10 test -s "$STAGING/tunnel.port" || refuse "tunnel.mjs did not come up, so the network could not be cut"
  PROXY_ARG="--proxy-server=http://127.0.0.1:$(< "$STAGING/tunnel.port")" # NOSONAR (shell:S5332) — loopback, and only encrypted connections go through
}

# take_chat <chat.mjs command> adds the chat that command names to the run's
# list, makes it the active one and gives it the cheapest model.
take_chat() {
  local id model
  id="$(chat "$1")" || { fault "no chat to drive; chat.mjs says why"; return 1; }
  model="$(chat pick-model)" || { fault "no model can be chosen; chat.mjs says why"; return 1; }
  SES_ID+=("$id"); SES_SENT+=(0)
  ACTIVE=$(( ${#SES_ID[@]} - 1 ))
  log "chat $ACTIVE: $id, model: ${model%%$'\t'*}, credit factor ${model##*$'\t'}, the lowest in the menu"
}

launch() {
  start_app &&
  wait_for "$KIRO_PORT_WAIT_S" "the DevTools port of Kiro did not answer within ${KIRO_PORT_WAIT_S}s" port_answers &&
  wait_for "$KIRO_CHAT_WAIT_S" "the chat editor was not found within ${KIRO_CHAT_WAIT_S}s: Kiro changed its chat panel, or did not open it" chat_is_there &&
  wait_for "$KIRO_MODEL_WAIT_S" "nobody is signed in to Kiro IDE: the chat shows no model menu after ${KIRO_MODEL_WAIT_S}s. Sign in once in the app itself (prerequisites.md)" model_menu_is_there &&
  take_chat session
}

if jq -e 'any(.[]; .type == "cut_network")' <<<"$SCRIPT_JSON" >/dev/null; then start_tunnel; fi
launch || exit 2

# --- Steps -----------------------------------------------------------------

# transcript_of prints the session file of a chat, or nothing before its first
# prompt.
transcript_of() { # <n>
  find "$KIRO_HOME/sessions" -mindepth 3 -maxdepth 3 -path "*/${SES_ID[$1]}/messages.jsonl" 2>/dev/null || true
}

# rows <type> prints a line for every such row of the active chat: its stop
# reason, or "unknown". A line still being written does not parse and is read on
# the next look.
rows() {
  local file
  file="$(transcript_of "$ACTIVE")"
  [[ -z "$file" ]] || jq -Rr --arg type "$1" \
    'fromjson? | select(.payload.type == $type) | .payload.stopReason // "unknown"' "$file"
}
count() { grep -c . || true; }

app_runs() { # <step>
  [[ -n "$APP_PID" ]] && kill -0 "$APP_PID" 2>/dev/null && return 0
  fault "$1 without a running Kiro: this recipe has ended it, or it ended by itself"
  return 1
}

use_chat() { # <n>
  if [[ ! "$1" =~ ^[1-9][0-9]*$ ]] || (( $1 >= ${#SES_ID[@]} )); then
    fault "there is no chat $1: this run has $(( ${#SES_ID[@]} - 1 ))"
    return 1
  fi
  ACTIVE="$1"
}

step_send() { # <text>
  if ! printf '%s' "$1" | chat send "${SES_ID[$ACTIVE]}"; then
    fault "the prompt was not sent; chat.mjs says why"
    return 1
  fi
  SES_SENT[ACTIVE]=$(( SES_SENT[ACTIVE] + 1 ))
}

step_wait_turn() { # <the stop reason it has to end with>
  local ends="" last sent="${SES_SENT[$ACTIVE]}"
  if (( sent == 0 )); then
    fault "wait_turn before any send"
    return 1
  fi
  while :; do
    ends="$(rows turn_end)"
    (( $(count <<< "$ends") >= sent )) && break
    app_runs wait_turn || return 1
    if (( $(now) >= DEADLINE )); then
      log "ERROR: the turn did not end in time (chat $ACTIVE, prompts sent: $sent)"
      EXIT_REASON="$TIMEOUT_REASON"
      return 1
    fi
    sleep 0.3
  done
  last="$(tail -n1 <<< "$ends")"
  # A turn that Kiro broke off (no credits left, a server error) also ends, and
  # would pass for an answered one in the recording.
  if [[ "$last" != "$1" ]]; then
    fault "the turn ended with \"$last\", and this recipe expects \"$1\""
    return 1
  fi
}

step_seed_instruction() { # <path> <text>
  if [[ -z "$1" || "$1" == /* || "/$1/" == */../* ]]; then
    fault "seed_instruction writes only inside the workspace, not to \"$1\""
    return 1
  fi
  if ! printf '%s' "$2" > "$RUN_CWD/$1"; then
    fault "seed_instruction could not write $1"
    return 1
  fi
}

step_start_session() { take_chat new-session; }

has_lease() { [[ -e "$KIRO_HOME/session-leases/${SES_ID[$ACTIVE]}.lease" ]]; }

# A clean quit is one that Kiro finishes by itself. It takes its lease with it,
# and that is what tells it from a kill, because the daemon sees a process end
# either way.
step_exit_clean() {
  if ! has_lease; then
    fault "exit_clean: the chat has no lease before the quit, so its going would show nothing"
    return 1
  fi
  if ! quit_app; then
    fault "exit_clean: Kiro did not quit by itself within ${KIRO_QUIT_WAIT_S}s"
    return 1
  fi
  if has_lease; then
    fault "exit_clean: Kiro is gone and its lease is not, so it did not quit cleanly"
    return 1
  fi
  log "exit_clean: Kiro quit and removed its lease"
  forget_app
}

step_sigkill() {
  if ! kill_app; then
    fault "sigkill: processes of this run's Kiro survived: $(own_pids | tr '\n' ' ')"
    return 1
  fi
  log "sigkill: Kiro is gone$(has_lease && echo ', and its lease is still there')"
  forget_app
}

step_restart() {
  if [[ -n "$APP_DATA" ]]; then
    fault "restart while this run's Kiro still runs: end it first with exit_clean or sigkill"
    return 1
  fi
  launch
}

# cut_network cuts in the middle of a turn or fails: the turn has begun and has
# not ended, well or badly, and the app had a connection open that the cut
# dropped.
turn_has_begun() { (( $(rows turn_start | count) >= SES_SENT[ACTIVE] )); }
step_cut_network() {
  if (( SES_SENT[ACTIVE] == 0 )) || ! poll 5 turn_has_begun; then
    fault "cut_network: no turn has begun"
    return 1
  fi
  if (( $(rows turn_end | count) >= SES_SENT[ACTIVE] )); then
    fault "cut_network: the turn was over before the cut"
    return 1
  fi
  kill -USR2 "$TUNNEL_PID"
  if ! poll 5 test -s "$STAGING/tunnel.cut"; then
    fault "cut_network: tunnel.mjs did not cut"
    return 1
  fi
  if (( $(< "$STAGING/tunnel.cut") == 0 )); then
    fault "cut_network: Kiro had no connection open, so nothing was cut"
    return 1
  fi
  log "cut_network: $(< "$STAGING/tunnel.cut") connection(s) dropped while the turn ran"
}

bounded_sleep() { # <seconds>
  local left=$(( DEADLINE - $(now) ))
  if (( $1 > left )); then EXIT_REASON="$TIMEOUT_REASON"; return 1; fi
  sleep "$1"
}

NEEDS_APP='^(send|start_session|exit_clean|sigkill|cut_network)$'
while IFS= read -r step; do
  type="$(jq -r '.type' <<<"$step")"
  chat_n="$(jq -r '.session // empty' <<<"$step")"
  [[ -z "$chat_n" ]] || use_chat "$chat_n" || break
  [[ ! "$type" =~ $NEEDS_APP ]] || app_runs "$type" || break
  drive_step_mark "$type" ""
  case "$type" in
    send)             step_send "$(jq -r '.text' <<<"$step")" || break ;;
    wait_turn)        step_wait_turn "$(jq -r '.stop_reason // "end_turn"' <<<"$step")" || break ;;
    sleep)            bounded_sleep "$(jq -r '.seconds // 1' <<<"$step")" || break ;;
    seed_instruction) step_seed_instruction "$(jq -r '.path // empty' <<<"$step")" "$(jq -r '.text' <<<"$step")" || break ;;
    start_session)    step_start_session || break ;;
    exit_clean)       step_exit_clean || break ;;
    sigkill)          step_sigkill || break ;;
    restart)          step_restart || break ;;
    cut_network)      step_cut_network || break ;;
    *)                fault "unknown step type: $type"; break ;;
  esac
done < <(jq -c '.[]' <<<"$SCRIPT_JSON")

# --- Epilogue --------------------------------------------------------------

# The staging contract: one line per chat, in the order they were opened. A chat
# without a session file has nothing to record, and the rig would leave it out
# without a word.
: > "$STAGING/session.uuids"; : > "$STAGING/transcript.paths"
for (( i = 1; i < ${#SES_ID[@]}; i++ )); do
  file="$(transcript_of "$i")"
  if [[ -z "$file" ]]; then
    [[ "$EXIT_REASON" != "ok" ]] || fault "Kiro wrote no session file for chat $i under KIRO_HOME"
    continue
  fi
  printf '%s\n' "${SES_ID[$i]}" >> "$STAGING/session.uuids"
  printf '%s\n' "$file" >> "$STAGING/transcript.paths"
done
head -n1 "$STAGING/session.uuids" > "$STAGING/session.uuid"
head -n1 "$STAGING/transcript.paths" > "$STAGING/transcript.path"

if ! stop_app && [[ "$EXIT_REASON" == "ok" ]]; then
  EXIT_REASON="$NONZERO_2"
fi
sent=0
for n in "${SES_SENT[@]}"; do sent=$((sent + n)); done
log "session(s) $(tr '\n' ' ' < "$STAGING/session.uuids")- $sent prompt(s); exit reason: $EXIT_REASON"

REACHED_EPILOGUE=1   # cleanup writes driver.exit-reason
drive_exit
