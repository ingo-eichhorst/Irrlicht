#!/bin/bash
# fake-exits.sh — an agent that prints an error and exits on its own (#2226),
# as a CLI with no login or API key does. Its behaviour is read from state/:
#   state/spawn-daemon  when present, first start fake-daemon.sh
#   state/exit-after    seconds to wait before exiting (default: none)
#   state/exit-status   the status it exits with (default: 3)
#   state/exit-signal   when present, it ends by sending itself this signal
#                       (INT, say) instead of exiting
[ -n "${OFP_FIRST_RUN:-}" ] && exit 0  # probetest.LinkScripts execs this file once, untimed
here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
echo "fatal: no API key configured"
if [[ -f $state/spawn-daemon ]]; then
  "$here/fake-daemon.sh" > /dev/null 2>&1 < /dev/null &
  echo $! > "$state/daemon.pid"
fi
if [[ -s $state/exit-after ]]; then
  sleep "$(cat "$state/exit-after")"
fi
if [[ -s $state/exit-signal ]]; then
  kill -s "$(cat "$state/exit-signal")" $$
  # A signal that does not end it fails the test that sent it by name.
  echo "fake-exits.sh: survived SIG$(cat "$state/exit-signal")"
  exit 99
fi
if [[ -s $state/exit-status ]]; then
  exit "$(cat "$state/exit-status")"
fi
exit 3
