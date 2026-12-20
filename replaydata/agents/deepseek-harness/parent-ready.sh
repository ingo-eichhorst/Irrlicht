#!/usr/bin/env bash
# Helpers for the DSH interactive recording driver. This file is sourced.

# The daemon poll this file used to carry is the shared wait_daemon_state now
# (#2225); the driver also takes its websocket capture from the same lib.
# shellcheck source=../../_lib/drive/daemon.sh
source "$(dirname "${BASH_SOURCE[0]}")/../../_lib/drive/daemon.sh"

# dsh_await_parent_ready polls Irrlicht's live session snapshot until parent_id
# reaches ready. It fails distinctly when the snapshot cannot be read, parsed,
# or found (wait_daemon_state's return codes). Arguments: <bind-address>
# <parent-id> <deadline-epoch-seconds>
dsh_await_parent_ready() {
  wait_daemon_state "$1" "$2" ready "$3" || return $?
  echo "[driver] parent session ready: $2" >&2
}
