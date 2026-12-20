#!/bin/bash
# tmux.sh — the stub tmux the `of probe` tests pass as --tmux (#2226).
#
# It handles the subcommands probe.go sends, and refuses any other, so a probe
# that starts sending something new fails here by name. Its bookkeeping lives
# in state/ beside this script, which is outside every root the probe watches:
#   state/calls.log    every invocation, one per line (the tests assert it is
#                      non-empty, so a test that never reached tmux cannot pass)
#   state/keys         every key or literal string send-keys delivered, one per
#                      line, in order; fake-agent.sh reads it as its keyboard
#   state/pane.pid     the pid of the "pane" process new-session started
#   state/pane.status  that process's exit status, once it has exited: empty
#                      when a signal ended it (written last: it marks the exit)
#   state/pane.signal  the signal that ended it, in lower case ("kill")
#   state/pane.out     that process's stdout and stderr (capture-pane prints it)
#   state/remain       present when new-session's -f config set remain-on-exit
#   state/no-pane      when present, display-message fails as a tmux with no
#                      such session would
#   state/exit-first   when present, new-session returns only once the pane's
#                      process has exited, as for an agent that exits before
#                      the probe's first look at it
#
# It models what real tmux 3.8a did when measured on the Factory host: when
# the pane's process exits, the session (and with it the server) is gone and
# every later call fails with "no server running", unless the server started
# with remain-on-exit on, in which case the dead pane stays: its #{pane_pid} is
# empty, #{pane_dead} is 1, #{pane_dead_status} is the exit status, and
# capture-pane still prints its text followed by a "Pane is dead" line. For a
# pane a signal ended, #{pane_dead_status} is empty and #{pane_dead_signal}
# names the signal: a pane that ran `kill -KILL $$` read
# `dead=1 pid=[] status=[] signal=[kill]` and "Pane is dead (signal kill, ...)".
# `new-session -P -F '#{pane_pid}'` prints the pane's pid, and the pane's
# process leads a process group of its own: in that same run it listed itself
# with pgid equal to its pid. set -m gives the stub's pane process the same.
here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
mkdir -p "$state"
printf '%s\n' "$*" >> "$state/calls.log"

conf=
while [[ $# -gt 0 ]]; do
  case "$1" in
    -S) shift 2 ;;
    -f) conf=$2; shift 2 ;;
    *) break ;;
  esac
done
sub=$1
shift

# pane_dead succeeds when the pane's process has been started and is gone.
pane_dead() {
  local pid
  pid=$(cat "$state/pane.pid" 2>/dev/null)
  [[ -n $pid ]] && ! kill -0 "$pid" 2>/dev/null
}

# A dead pane without remain-on-exit took the whole server with it.
if [[ $sub != new-session ]] && pane_dead && [[ ! -f $state/remain ]]; then
  echo "no server running on stub" >&2
  exit 1
fi

case "$sub" in
  new-session)
    cwd=$PWD
    print= pfmt=
    while [[ $# -gt 0 ]]; do
      case "$1" in
        -d) shift ;;
        -P) print=1; shift ;;
        -F) pfmt=$2; shift 2 ;;
        -s|-x|-y) shift 2 ;;
        -c) cwd=$2; shift 2 ;;
        --) shift; break ;;
        *) break ;;
      esac
    done
    : > "$state/keys"
    rm -f "$state/pane.pid" "$state/pane.status" "$state/pane.signal" "$state/remain"
    if [[ -n $conf ]] && grep -q '^set -g remain-on-exit on$' "$conf"; then
      : > "$state/remain"
    fi
    # The pane runs with this stub's own environment, as a real pane inherits
    # the server's, in a process group of its own (set -m). A monitor subshell
    # records how it ended: wait reports a signal death as 128 + the signal.
    (
      set -m
      (cd "$cwd" && exec "$@") > "$state/pane.out" 2>&1 < /dev/null &
      echo $! > "$state/pane.pid.tmp" && mv "$state/pane.pid.tmp" "$state/pane.pid"
      wait $!
      rc=$?
      if [[ $rc -gt 128 ]]; then
        kill -l $((rc - 128)) | tr '[:upper:]' '[:lower:]' > "$state/pane.signal"
        : > "$state/pane.status"
      else
        echo $rc > "$state/pane.status"
      fi
    ) > /dev/null 2>&1 < /dev/null &
    if [[ -f $state/exit-first ]]; then
      n=0
      while [[ ! -e $state/pane.status && $n -lt 500 ]]; do sleep 0.01; n=$((n + 1)); done
    fi
    if [[ -n $print ]]; then
      n=0
      while [[ ! -s $state/pane.pid && $n -lt 500 ]]; do sleep 0.01; n=$((n + 1)); done
      pid=$(cat "$state/pane.pid" 2>/dev/null)
      [[ -n $pid ]] || { echo "stub tmux: the pane reported no pid within 5s" >&2; exit 1; }
      printf '%s\n' "${pfmt//'#{pane_pid}'/$pid}"
    fi
    ;;
  display-message)
    if [[ -f $state/no-pane ]]; then
      echo "can't find session: ofp" >&2
      exit 1
    fi
    fmt=${!#}
    pid=$(cat "$state/pane.pid" 2>/dev/null)
    dead=0 status= signal=
    if pane_dead; then
      dead=1 pid=
      status=$(cat "$state/pane.status" 2>/dev/null)
      signal=$(cat "$state/pane.signal" 2>/dev/null)
    fi
    fmt=${fmt//'#{pane_pid}'/$pid}
    fmt=${fmt//'#{pane_dead_status}'/$status}
    fmt=${fmt//'#{pane_dead_signal}'/$signal}
    fmt=${fmt//'#{pane_dead}'/$dead}
    printf '%s\n' "$fmt"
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
    if pane_dead && [[ -s $state/pane.signal ]]; then
      printf '\nPane is dead (signal %s)\n' "$(cat "$state/pane.signal")"
    elif pane_dead; then
      printf '\nPane is dead (status %s)\n' "$(cat "$state/pane.status" 2>/dev/null)"
    fi
    ;;
  kill-server)
    pid=$(cat "$state/pane.pid" 2>/dev/null)
    [[ -n $pid ]] && kill "$pid" 2>/dev/null
    rm -f "$state/remain"
    ;;
  *)
    echo "stub tmux: unsupported subcommand '$sub'" >&2
    exit 1
    ;;
esac
exit 0
