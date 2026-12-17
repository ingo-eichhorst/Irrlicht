#!/bin/bash
# fake-agent.sh — the agent the `of probe` tests drive (#2226).
#
# The stub tmux beside it appends every key it is sent to state/keys, one per
# line. This script reacts to two of those keys and to its own start, and to
# nothing else, so each reacting action produces exactly one write:
#   start          creates $HOME/b
#   PROBE-PROMPT   0.2 s later stamps state/a.marker, creates ./a (the pane's
#                  cwd) and forks fake-child.sh
#   /exit          deletes $HOME/b, stops the child and exits
# state/a.marker is outside every watched root. Its mtime is when ./a was
# written, which the test compares with the latency the probe reports.
here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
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
        "$here/fake-child.sh" &
        child=$!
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
