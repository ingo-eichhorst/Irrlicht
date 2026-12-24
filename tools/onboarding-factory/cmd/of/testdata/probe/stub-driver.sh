#!/bin/bash
# stub-driver.sh — the stub driver the `of probe` smoke-test test
# installs as replaydata/agents/fakeagent/driver-interactive.sh (#2226).
#
# It takes the real drivers' five arguments and answers each recipe by the
# primitive it carries, with the outcomes the real drivers produce:
#   slash       exit 0, driver.exit-reason ok                 → works
#   resume      the not_implemented STUB line, nonzero(3)     → not_implemented
#   restart     exit 2, nonzero(2)                            → failed
#   exit_clean  exit 1 while driver.exit-reason reads ok      → failed
#               (a failed launch in the real drivers sets the two apart)
# sigkill and start_session are left out of DRIVE_ELICITS, so the probe must
# report them without running this script at all. Every call is logged to
# invocations.log beside it, with the HOME it ran under.
[ -n "${OFP_FIRST_RUN:-}" ] && exit 0  # probetest.LinkScripts execs this file once, untimed
# shellcheck disable=SC2034  # scraped from this file's source by `of probe` (cmd/of/probe.go), never expanded in shell
DRIVE_ELICITS="send wait_turn slash resume restart exit_clean"   # the declared set

here=$(cd "$(dirname "$0")" && pwd)
staging=$1
recipe=$5
{
  printf 'HOME=%s\n' "$HOME"
  printf 'RECIPE=%s\n' "$recipe"
} >> "$here/invocations.log"
[[ $# -eq 5 ]] || { echo "[driver] usage: <staging> <uuid> <timeout> <settings> <recipe>" >&2; exit 2; }

case "$recipe" in
  *'"resume"'*)
    echo "[driver] STUB: step type 'resume' not yet ported for fakeagent" >&2
    echo "nonzero(3)" > "$staging/driver.exit-reason"
    exit 3
    ;;
  *'"restart"'*)
    echo "[driver] restart: relaunch failed" >&2
    echo "nonzero(2)" > "$staging/driver.exit-reason"
    exit 2
    ;;
  *'"exit_clean"'*)
    echo "[driver] exit_clean: the process is still alive" >&2
    echo "ok" > "$staging/driver.exit-reason"
    exit 1
    ;;
esac
echo "[driver] slash: sent" >&2
echo "ok" > "$staging/driver.exit-reason"
exit 0
