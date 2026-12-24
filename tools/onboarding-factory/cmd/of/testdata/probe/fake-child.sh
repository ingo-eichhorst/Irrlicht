#!/bin/bash
# fake-child.sh — the child fake-agent.sh forks on its prompt (#2226). It only
# has to exist, under a name the test can find in the probe's process list.
# It ends itself after 30 s, so a test that fails before stopping it leaks
# nothing for long.
[ -n "${OFP_FIRST_RUN:-}" ] && exit 0  # probetest.LinkScripts execs this file once, untimed
trap 'exit 0' TERM
end=$((SECONDS + 30))
while ((SECONDS < end)); do
  sleep 0.2 &
  wait $!
done
