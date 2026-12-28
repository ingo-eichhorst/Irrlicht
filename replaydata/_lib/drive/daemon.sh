#!/usr/bin/env bash
# daemon.sh — the recording rig's live view of its OWN irrlichd (#2225). Sourced.
#
# #1018 §3 called this "the single highest-leverage change" for the rig: a
# driver could watch the agent (the tmux pane, the transcript on disk) but not
# the daemon whose behaviour the recording is about. Three things live here:
#
#   wait_daemon_state      poll GET /api/v1/sessions until a session reaches a
#                          state, or fail distinctly. Generalised from
#                          deepseek-harness's dsh_await_parent_ready, which is
#                          now a thin call to it.
#   daemon_capture_start   record the websocket stream a UI client receives,
#   daemon_capture_stop    one receive-time-stamped frame per line
#                          (capture-session-updates.mjs, beside this file).
#   daemon_capture_preflight  whether this host's node can run that capture.
#
# Which session is a run's own is the runner's question, not a driver's: the
# discovery scan behind run-cell.sh's slow-discovery warning lives in
# tools/onboarding-factory/scripts/lib/daemon-visibility.sh.
#
# Every call names its daemon. There is deliberately no default address: the
# deepseek driver used to fall back to 127.0.0.1:7837, so a run that lost its
# IRRLICHT_BIND_ADDR would have recorded the production daemon's stream without
# a word. An empty address is refused before any request (daemon_test.sh,
# "refusals happen before any request").

# Resolved once, at source time, so a caller in any directory finds the script.
DAEMON_CAPTURE_MJS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/capture-session-updates.mjs"

# daemon_url <bind-address> <caller> — print http://127.0.0.1:<port>, or refuse
# (return 1) with a message naming <caller>. Only 127.0.0.1 with an unprivileged
# port is accepted: these helpers read the daemon the rig itself bound to
# loopback, and a URL built from an unchecked value is an injection point
# (deepseek-harness/parent-ready_test.sh holds the address matrix).
daemon_url() {
  local bind_addr="$1" caller="$2" port
  if [[ -z "$bind_addr" ]]; then
    echo "$caller: no daemon address — pass the rig's own IRRLICHT_BIND_ADDR; there is no default, so another daemon is never read by accident" >&2
    return 1
  fi
  if [[ ! "$bind_addr" =~ ^127\.0\.0\.1:([0-9]{1,5})$ ]]; then
    echo "$caller: daemon bind address must be 127.0.0.1 with a numeric unprivileged port" >&2
    return 1
  fi
  port="${BASH_REMATCH[1]}"
  if (( 10#$port < 1024 || 10#$port > 65535 )); then
    echo "$caller: daemon bind address must use an unprivileged port" >&2
    return 1
  fi
  echo "http://127.0.0.1:$port" # NOSONAR: the validated literal is loopback-only.
}

# daemon_sessions_snapshot <daemon-url> <bind-address> <caller> — one bounded
# GET /api/v1/sessions, printed on stdout. Returns 2 when the daemon cannot be
# read and 3 when the answer is not a session snapshot, so a caller can tell
# "the daemon is gone" from "the daemon answered nonsense".
daemon_sessions_snapshot() {
  local url="$1" bind_addr="$2" caller="$3" response
  if ! response="$(curl -fsS --connect-timeout 1 --max-time 2 "$url/api/v1/sessions")"; then
    echo "$caller: could not read daemon session snapshot from $bind_addr" >&2
    return 2
  fi
  if ! jq -e '.groups | arrays' >/dev/null 2>&1 <<<"$response"; then
    echo "$caller: daemon session snapshot was malformed" >&2
    return 3
  fi
  printf '%s\n' "$response"
}

# daemon_is_state <word> — whether <word> is one of the four session states
# (session.CanonicalStates() in core; the shell has no way to derive it).
daemon_is_state() {
  case "$1" in
    ready|working|waiting|error) return 0 ;;
    *) ;; # any other word is no state, answered below
  esac
  return 1
}

# wait_daemon_state <bind-address> <session-id> <state> <deadline-epoch-seconds>
#
# Polls until <session-id> is listed in <state>. It always scans once, even
# when the deadline has already passed, and the FIRST row carrying the id wins:
# a child row reusing its parent's id does not count (parent-ready_test.sh's
# duplicate case).
#   0  reached
#   1  refused before any request: no or non-loopback address, no session id, a
#      state outside the vocabulary, or a deadline that is not epoch seconds
#   2  the daemon could not be read
#   3  the snapshot, or the session's state in it, was malformed
#   4  the deadline passed. The message names the last state seen (or that the
#      session was never listed), the wanted state and the seconds waited.
# The timeout has one exit, after the loop, so which message a deadline that
# falls mid-poll produces does not depend on where in the loop it fell.
wait_daemon_state() {
  local bind_addr="$1" session_id="$2" want="$3" deadline="$4"
  local url response state last_state="" started first_scan=1
  url="$(daemon_url "$bind_addr" wait_daemon_state)" || return 1
  if [[ -z "$session_id" ]]; then
    echo "wait_daemon_state: no session id to wait for" >&2
    return 1
  fi
  if ! daemon_is_state "$want"; then
    echo "wait_daemon_state: '$want' is not a session state" >&2
    return 1
  fi
  if [[ ! "$deadline" =~ ^[0-9]+$ ]]; then
    echo "wait_daemon_state: the deadline must be epoch seconds, got '$deadline'" >&2
    return 1
  fi
  started=$(date +%s)
  while (( first_scan || $(date +%s) <= deadline )); do
    first_scan=0
    response="$(daemon_sessions_snapshot "$url" "$bind_addr" wait_daemon_state)" || return $?
    if state="$(jq -er --arg id "$session_id" 'first(.. | objects | select(.session_id? == $id) | .state)' <<<"$response" 2>/dev/null)"; then
      if ! daemon_is_state "$state"; then
        echo "wait_daemon_state: session $session_id had malformed state $state" >&2
        return 3
      fi
      last_state="$state"
      [[ "$state" == "$want" ]] && return 0
    fi
    sleep 0.2
  done
  if [[ -n "$last_state" ]]; then
    echo "wait_daemon_state: session $session_id remained $last_state before deadline — wanted $want, waited $(( $(date +%s) - started ))s" >&2
  else
    echo "wait_daemon_state: session $session_id was absent from daemon snapshot before deadline — wanted $want, waited $(( $(date +%s) - started ))s, never listed" >&2
  fi
  return 4
}

# daemon_capture_preflight — whether this host's node can run the capture
# (it needs a global WebSocket: Node 22 or later). The capture script answers
# for itself, so the requirement is written down once: its exit 3 means no
# WebSocket. Any other failure (a missing script, a node that cannot load it)
# is said as that, with node's own error line. Says what is wrong and returns 1.
daemon_capture_preflight() {
  local rc=0 err line
  if ! command -v node >/dev/null 2>&1; then
    echo "capture: node is not on PATH — the websocket capture (#2225) needs Node 22 or later" >&2
    return 1
  fi
  err="$(node "$DAEMON_CAPTURE_MJS" --preflight 2>&1 >/dev/null)" || rc=$?
  case "$rc" in
    0) return 0 ;;
    3) echo "capture: $(node --version 2>/dev/null || echo 'this node') has no global WebSocket — the websocket capture (#2225) needs Node 22 or later" >&2 ;;
    *)
      line="$(grep -m1 -E '^[A-Za-z]*Error' <<<"$err" || head -n1 <<<"$err")"
      echo "capture: $(node --version 2>/dev/null || echo 'this node') could not run $DAEMON_CAPTURE_MJS --preflight (rc=$rc)${line:+: $line}" >&2
      ;;
  esac
  return 1
}

# daemon_capture_start <bind-address> <out-file> <ready-file> [ready-timeout-s] [log-file]
#
# Starts capture-session-updates.mjs in the background on the daemon's
# websocket stream, then waits up to [ready-timeout-s] (default 10) for it to
# open. Sets DAEMON_CAPTURE_PID, so call it directly, never inside $(…). The
# capture stops itself once this shell is gone ($$ is passed as its owner).
# node's stderr goes to [log-file] when one is given; the script writes its
# own line there when its websocket errors, except while it is being stopped
# (an error our own stop causes, as at the timeout below, is not logged).
#   0  open and alive
#   1  refused: a bad address, no node on PATH, or a node with no WebSocket
#   2  it did not open: still waiting at the timeout (it is stopped), or it
#      exited before opening (its exit code is said, and [log-file] holds why)
#   3  it opened and had already exited when checked
daemon_capture_start() {
  local bind_addr="$1" out="$2" ready="$3" timeout_s="${4:-10}" log="${5:-}" url ws until rc=0
  DAEMON_CAPTURE_PID=""
  url="$(daemon_url "$bind_addr" daemon_capture_start)" || return 1
  if ! command -v node >/dev/null 2>&1; then
    echo "daemon_capture_start: node is not on PATH — the websocket capture needs it" >&2
    return 1
  fi
  ws="${url/#http:/ws:}/api/v1/sessions/stream"
  rm -f "$out" "$ready"
  if [[ -n "$log" ]]; then
    node "$DAEMON_CAPTURE_MJS" "$ws" "$out" "$ready" "$$" 2>>"$log" &
  else
    node "$DAEMON_CAPTURE_MJS" "$ws" "$out" "$ready" "$$" &
  fi
  DAEMON_CAPTURE_PID=$!
  until=$(( $(date +%s) + timeout_s ))
  while [[ ! -s "$ready" ]] && (( $(date +%s) < until )) && kill -0 "$DAEMON_CAPTURE_PID" 2>/dev/null; do
    sleep 0.1
  done
  if [[ ! -s "$ready" ]]; then
    if kill -0 "$DAEMON_CAPTURE_PID" 2>/dev/null; then
      daemon_capture_stop "$DAEMON_CAPTURE_PID" || true
      DAEMON_CAPTURE_PID=""
      echo "daemon_capture_start: the websocket capture did not open within ${timeout_s}s ($ws)" >&2
      return 2
    fi
    wait "$DAEMON_CAPTURE_PID" 2>/dev/null || rc=$?
    DAEMON_CAPTURE_PID=""
    if [[ $rc -eq 3 ]]; then
      echo "daemon_capture_start: $(node --version 2>/dev/null || echo 'this node') has no global WebSocket — the websocket capture needs Node 22 or later" >&2
      return 1
    fi
    echo "daemon_capture_start: the websocket capture exited (rc=$rc) before it opened ($ws)${log:+ — its log: $log}" >&2
    return 2
  fi
  if ! kill -0 "$DAEMON_CAPTURE_PID" 2>/dev/null; then
    echo "daemon_capture_start: the websocket capture closed right after opening" >&2
    wait "$DAEMON_CAPTURE_PID" 2>/dev/null || true
    DAEMON_CAPTURE_PID=""
    return 3
  fi
  return 0
}

# daemon_capture_stop <pid> — stop a capture daemon_capture_start started.
# SIGTERM makes the script close its socket and exit within about a second; it
# gets 4 seconds, then SIGKILL.
#   0  it was running and stopped on SIGTERM
#   1  there was nothing to stop: no pid, or it had already exited (the stream
#      closed under it, or it crashed)
#   2  it survived SIGTERM and was killed
daemon_capture_stop() {
  local pid="${1:-}" i
  [[ -n "$pid" ]] || return 1
  if ! kill -0 "$pid" 2>/dev/null || ! kill -TERM "$pid" 2>/dev/null; then
    wait "$pid" 2>/dev/null || true
    return 1
  fi
  for (( i = 0; i < 40; i++ )); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.1
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    return 2
  fi
  wait "$pid" 2>/dev/null || true
  return 0
}
