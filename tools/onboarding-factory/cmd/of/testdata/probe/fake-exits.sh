#!/bin/bash
# fake-exits.sh — an agent that prints an error and exits on its own (#2226),
# as a CLI with no login or API key does. Its behaviour is read from state/:
#   state/spawn-daemon  when present, first start fake-daemon.sh
#   state/exit-after    seconds to wait before exiting (default: none)
# It exits with status 3.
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
exit 3
