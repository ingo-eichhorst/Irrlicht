#!/usr/bin/env bash
# timeout-fallback.sh — a timeout(1) for the drivers on a host that has none.
#
# The headless drivers (aider, claudecode, codex, pi) and opencode's bound the
# agent with `timeout --signal=SIGINT --kill-after=10 <seconds>`. Stock macOS
# ships no timeout, so there each of them ended in `timeout: command not found`
# (exit 127) and the cell was red for a reason that is not the agent (#2233).
#
# Usage, before a driver starts:
#   source "$SCRIPT_DIR/lib/timeout-fallback.sh"
#   timeout_fallback_path

# timeout_fallback_path — appends lib/timeout-fallback, which holds a stand-in,
# to PATH when there is no timeout on it. Nothing changes on any other host.
timeout_fallback_path() {
  local dir
  type -P timeout >/dev/null && return 0
  dir="$(cd "${BASH_SOURCE[0]%/*}" && pwd)" || return 1
  export PATH="$PATH:$dir/timeout-fallback"
}
