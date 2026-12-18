#!/bin/bash
# fake-child.sh — the child fake-agent.sh forks on its prompt (#2226). It only
# has to exist, under a name the test can find in the probe's process list.
trap 'exit 0' TERM
while :; do
  sleep 0.2 &
  wait $!
done
