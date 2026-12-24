#!/bin/bash
# fake-daemon.sh — a process the fake agents start and never stop (#2226), as
# a CLI that leaves a background server behind would. The probe's teardown
# must list it and kill it. It ignores SIGHUP and SIGTERM, so only teardown's
# SIGKILL ends it early, and it ends itself after 30 s, so a probe that fails
# to kill it leaks nothing for long.
[ -n "${OFP_FIRST_RUN:-}" ] && exit 0  # probetest.LinkScripts execs this file once, untimed
trap '' HUP TERM
end=$((SECONDS + 30))
while ((SECONDS < end)); do
  sleep 1
done
