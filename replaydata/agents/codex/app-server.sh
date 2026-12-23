#!/usr/bin/env bash
# app-server.sh — codex's shared background server, sourced by
# driver-interactive.sh (#2233).
#
# From 0.179.0 a codex TUI is a client. It starts one app-server per CODEX_HOME
# (feature daemon_auto_start) that runs every session of that home and writes the
# rollouts, plus an updater beside it. Measured on 0.179.0, 2026-12-23:
#   - both outlive the TUI, so the next cell's sessions run in the same server;
#   - 5 min after its start the updater replaced the 0.179.0 server with 0.180.0,
#     the newest release, while the TUI stayed 0.179.0. 15 of 20 runs asked for
#     0.179.0 had their session written by 0.180.0;
#   - neither `-c features.daemon_updates=false`, `--disable daemon_updates` nor
#     the same key in config.toml changed what `codex features list` shows for it;
#   - `codex app-server daemon stop` stops the server and leaves the updater;
#   - a TUI starts the package the home has selected, not its own version: 0.180.0
#     in a home last used by 0.179.0 was served by 0.179.0 in 4 of 4 runs.
# So a run selects its own version before it starts and stops server and updater
# when it ends. Only in a home and for a server that are its own: ~/.codex is the
# operator's, and a server already running hosts their live sessions.
#
# Older versions (0.147.0) start no server; every function here is then a no-op.

# codex_server_pids <codex-home> prints the live updater and server PIDs of that
# home, the updater first (it restarts the server). The PIDs come from the home's
# own pid files; the argv check keeps a stale file from naming a reused PID.
codex_server_pids() {
  local home="$1" name pid cmd
  for name in daemon-updater daemon; do
    pid="$(jq -r '.pid // empty' "$home/app-server-daemon/$name.pid" 2>/dev/null)" || continue
    [[ "$pid" =~ ^[0-9]+$ ]] || continue
    cmd="$(ps -o command= -p "$pid" 2>/dev/null)" || continue
    [[ "$cmd" == *"/app-server-daemon/"*" app-server "* ]] || continue
    printf '%s\n' "$pid"
  done
  return 0
}

# codex_server_note <codex-home> records, before the first TUI, whether the home
# already had a server. Then nothing in it is this run's to stop or kill.
CODEX_SERVER_HOME=""
CODEX_SERVER_FOREIGN=0
codex_server_note() {
  CODEX_SERVER_HOME="$1"
  CODEX_SERVER_FOREIGN=0
  if [[ -n "$(codex_server_pids "$1")" ]]; then
    CODEX_SERVER_FOREIGN=1
    echo "[driver] codex app-server already running for $1: not this run's, it will be left alone" >&2
  fi
}

# codex_server_use_cli makes the noted home start the server of the `codex` on
# PATH: codex copies its own package in and pins it, so the updater leaves it
# alone. It took 2 to 3 s and started no server (0.179.0 and 0.180.0,
# 2026-12-23). Left alone: the operator's ~/.codex, whose version is not a run's
# to pin; a home with a server this run did not start; a codex without the
# command. A failure is only reported, because session-versions.sh tells the
# nightly which version wrote the session either way.
codex_server_use_cli() {
  local home="$CODEX_SERVER_HOME" out
  [[ -n "$home" && "$CODEX_SERVER_FOREIGN" == 0 ]] || return 0
  if [[ "$(cd "$home" 2>/dev/null && pwd -P)" == "$(cd "$HOME/.codex" 2>/dev/null && pwd -P)" ]]; then
    return 0
  fi
  # Captured, not piped into grep -q: under pipefail an early exit of grep would
  # read as "no such command".
  out="$(codex app-server daemon --help 2>/dev/null </dev/null)" || return 0
  grep -qE '^ +update ' <<<"$out" || return 0
  if out="$(CODEX_HOME="$home" codex app-server daemon update --from-cli --yes 2>&1 </dev/null)"; then
    echo "[driver] codex app-server pinned to this codex in $home" >&2
  else
    echo "[driver] WARNING: could not select this codex as the app-server of $home: $(tail -n1 <<<"$out")" >&2
  fi
}

# codex_server_is_foreign <pid>: true when pid is a server this run did not start.
codex_server_is_foreign() {
  local pids
  [[ "$CODEX_SERVER_FOREIGN" == 1 ]] || return 1
  pids="$(codex_server_pids "$CODEX_SERVER_HOME")"   # captured, as above
  grep -qxF -- "$1" <<<"$pids"
}

# codex_stop_own_server [<max-secs>] stops the server and updater this run
# started and waits until both are gone: TERM, then KILL for the second half of
# the bound. Returns 1, naming them, when one is still alive at the end.
codex_stop_own_server() {
  local max="${1:-10}" start=$SECONDS pids pid sig said=""
  [[ -n "$CODEX_SERVER_HOME" && "$CODEX_SERVER_FOREIGN" == 0 ]] || return 0
  while pids="$(codex_server_pids "$CODEX_SERVER_HOME")"; [[ -n "$pids" ]]; do
    if (( SECONDS - start >= max )); then
      echo "[driver] FAILED to stop this run's codex app-server after ${max}s: PIDs $(tr '\n' ' ' <<<"$pids")" >&2
      return 1
    fi
    sig=TERM; (( SECONDS - start >= max / 2 )) && sig=KILL
    for pid in $pids; do kill "-$sig" "$pid" 2>/dev/null || true; done
    [[ -n "$said" ]] || { said=1; echo "[driver] stopping this run's codex app-server: PIDs $(tr '\n' ' ' <<<"$pids")" >&2; }
    sleep 0.2
  done
  return 0
}
