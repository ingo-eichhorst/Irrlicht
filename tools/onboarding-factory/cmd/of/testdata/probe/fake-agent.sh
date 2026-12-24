#!/bin/bash
# fake-agent.sh — the agent the `of probe` tests drive (#2226).
#
# The stub tmux beside it appends every key it is sent to state/keys, one per
# line. This script reacts to two of those keys and to its own start, and to
# nothing else, so each reacting action produces exactly one write:
#   start          creates $HOME/b and dumps its environment to state/agent.env
#   PROBE-PROMPT   0.2 s later stamps state/a.marker, creates ./a (the pane's
#                  cwd), forks fake-child.sh in a process group of its own
#                  (set -m), so the probe reaches it only as this agent's child,
#                  and starts fake-daemon.sh in this agent's group, which it
#                  never stops: teardown must find and kill it
#   C-c            only when state/react-to-interrupt exists: creates
#                  $HOME/interrupted
#   /exit          deletes $HOME/b, stops the child and exits
# state/a.marker is outside every watched root. Its mtime is when ./a was
# written, which the test compares with the latency the probe reports.
[ -n "${OFP_FIRST_RUN:-}" ] && exit 0  # probetest.LinkScripts execs this file once, untimed
here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
env > "$state/agent.env"
: > "$HOME/b"
child=
n=0
while :; do
  total=$(wc -l 2>/dev/null < "$state/keys")
  total=${total//[[:space:]]/}
  while [[ $n -lt ${total:-0} ]]; do
    n=$((n + 1))
    key=$(sed -n "${n}p" "$state/keys")
    case "$key" in
      PROBE-PROMPT)
        sleep 0.2
        : > "$state/a.marker"
        : > a
        set -m
        "$here/fake-child.sh" &
        child=$!
        set +m
        "$here/fake-daemon.sh" > /dev/null 2>&1 < /dev/null &
        echo $! > "$state/daemon.pid"
        ;;
      C-c)
        [[ -f $state/react-to-interrupt ]] && : > "$HOME/interrupted"
        ;;
      /exit)
        rm -f "$HOME/b"
        [[ -n $child ]] && kill "$child" 2>/dev/null
        exit 0
        ;;
    esac
  done
  sleep 0.05
done
