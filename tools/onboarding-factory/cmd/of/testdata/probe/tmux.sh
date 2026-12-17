#!/bin/bash
# tmux.sh — the stub tmux the `of probe` tests pass as --tmux (#2226).
#
# It handles the subcommands probe.go sends, and refuses any other, so a probe
# that starts sending something new fails here by name. Its bookkeeping lives
# in state/ beside this script, which is outside every root the probe watches:
#   state/calls.log  every invocation, one per line (the tests assert it is
#                    non-empty, so a test that never reached tmux cannot pass)
#   state/keys       every key or literal string send-keys delivered, one per
#                    line, in order; fake-agent.sh reads it as its keyboard
#   state/pane.pid   the pid of the "pane" process new-session started
#   state/pane.out   that process's stdout and stderr (capture-pane prints it)
#   state/no-pane    when present, display-message prints no pane pid, as a
#                    tmux whose pane died at once would
here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
mkdir -p "$state"
printf '%s\n' "$*" >> "$state/calls.log"

while [[ $# -gt 0 ]]; do
  case "$1" in
    -S|-L) shift 2 ;;
    *) break ;;
  esac
done
sub=$1
shift

case "$sub" in
  new-session)
    cwd=$PWD
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -d) shift ;;
        -s|-x|-y|-e) shift 2 ;;
        -c) cwd=$2; shift 2 ;;
        --) shift; break ;;
        *) break ;;
      esac
    done
    : > "$state/keys"
    (cd "$cwd" && exec "$@") > "$state/pane.out" 2>&1 < /dev/null &
    echo $! > "$state/pane.pid"
    ;;
  display-message)
    [[ -f $state/no-pane ]] || cat "$state/pane.pid"
    ;;
  send-keys)
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -t) shift 2 ;;
        -l) shift ;;
        --) shift; break ;;
        *) break ;;
      esac
    done
    for k in "$@"; do printf '%s\n' "$k" >> "$state/keys"; done
    ;;
  capture-pane)
    cat "$state/pane.out" 2>/dev/null
    ;;
  kill-server)
    pid=$(cat "$state/pane.pid" 2>/dev/null)
    [[ -n $pid ]] && kill "$pid" 2>/dev/null
    ;;
  *)
    echo "stub tmux: unsupported subcommand '$sub'" >&2
    exit 1
    ;;
esac
exit 0
