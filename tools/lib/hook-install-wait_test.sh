#!/usr/bin/env bash
# hook-install-wait_test.sh — unit tests for
# tools/onboarding-factory/scripts/lib/hook-install-wait.sh. Plain bash, no
# framework, matching tools/lib/await-gone_test.sh. Run directly, or via
# tools/preflight.sh's `tools` gate and test.yml's tools/lib loop.
#
# WHAT IS GRADED. The library had no test corpus at all; this file adds one for
# the behaviour #1770 ADDS — HOOK_INSTALL_WAIT_PATHS, the operator-named path
# for the two hooks-declaring adapters that structurally cannot have a rig-home
# row — and pins, as LOCKS, the two pre-existing "did not check anything" arms
# it must not have changed.
#
# The added rows each owe a mutation seen red, and each was run against this
# file before the arm existed:
#
#   - delete the `hook_install_manifest_has` guard → "refuses a path the daemon
#     does not declare" goes red (it returns 0 and polls a file nothing writes).
#   - accept a relative path → "refuses a relative path" goes red.
#   - poll the prefix instead of the explicit list → "waits for an
#     operator-named path" goes red, because the manifest here declares the
#     path under no exported home.
#   - return 0 on deadline → "fails when the named path never arrives" goes red.
#
# The two LOCKS pass by construction and are labelled as such rather than
# presented as red-first evidence: they are the arms that predate this change.
#
# Time is bought down by the poll knobs, which the library reads at call time
# for exactly this reason. Nothing here sleeps for a fixed duration to "let
# something happen" — the one row that must observe an arrival writes the file
# first, so the poll's own loop is the observation.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
LIBDIR="$REPO_ROOT/tools/onboarding-factory/scripts/lib"

for f in agent-home.sh hook-install-wait.sh; do
  if [[ ! -f "$LIBDIR/$f" ]]; then
    echo "FAIL: hook-install-wait_test — subject not found at $LIBDIR/$f" >&2
    exit 1
  fi
done
# agent-home.sh first: wait_for_hook_install calls agent_home_var from it, and a
# missing function would make every row take the "no isolated home" arm and
# pass for the wrong reason.
# shellcheck source=../onboarding-factory/scripts/lib/agent-home.sh
source "$LIBDIR/agent-home.sh"
# shellcheck source=../onboarding-factory/scripts/lib/hook-install-wait.sh
source "$LIBDIR/hook-install-wait.sh"
for fn in agent_home_var agent_home_daemon_vars wait_for_hook_install hook_install_explicit_paths hook_install_manifest_has; do
  if ! declare -F "$fn" >/dev/null; then
    echo "FAIL: hook-install-wait_test — sourcing the libs defined no $fn" >&2
    exit 1
  fi
done

# Fast poll: 10 × 0.05s = 0.5s to the deadline. These are the knobs the library
# documents as existing so the tests need not spend production seconds.
#
# shellcheck disable=SC2034  # read by the SOURCED library, not by this file:
# hook-install-wait.sh defaults both at its "Poll knobs" block and reads them in
# wait_for_hook_install's loop. shellcheck does not follow a source through a
# variable path, so it cannot see the consumer.
HOOK_INSTALL_WAIT_TICKS=10
# shellcheck disable=SC2034  # same reader as the tick count above.
HOOK_INSTALL_WAIT_TICK_S=0.05

TMP="$(mktemp -d -t hookinstallwait)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1 — expected [$2] got [$3]"; fails=$((fails + 1)); return 0; }
assert_eq() {
  if [[ "$2" == "$3" ]]; then pass "$1"; else fail "$1" "$2" "$3"; fi
}
# A refusal assertion names a FRAGMENT of the message, never just the status:
# several arms return 1, so "it returned 1" is satisfied by the wrong refusal.
assert_says() {
  case "$3" in
    *"$2"*) pass "$1" ;;
    *) fail "$1" "output containing: $2" "${3:-nothing}" ;;
  esac
}

# staging_with <name> <manifest-lines...> builds a staging tree carrying a
# managed-file manifest, in the tab-separated shape managed-file-snapshot.sh
# writes: <state>\t<slot>\t<path>.
staging_with() {
  local name="$1"; shift
  local s="$TMP/$name"
  mkdir -p "$s/managed-file-backup"
  : > "$s/managed-file-backup/manifest"
  local line
  for line in "$@"; do
    printf '%s\n' "$line" >> "$s/managed-file-backup/manifest"
  done
  printf '%s\n' "$s"
}

# absent_row <path> [slot] — a manifest line for a file that did not exist.
absent_row() { printf 'absent\t%s\t%s' "${2:-0}" "$1"; }

echo "== HOOK_INSTALL_WAIT_PATHS =="

PLUGIN="$TMP/xdg/opencode/plugin/irrlicht.js"
S1="$(staging_with s1 "$(absent_row "$PLUGIN")")"

# The file is written BEFORE the call, so what is asserted is that the poll
# looked at the operator's path and saw it — not that a sleep was long enough.
mkdir -p "$(dirname "$PLUGIN")"; : > "$PLUGIN"
out="$(HOOK_INSTALL_WAIT_PATHS="$PLUGIN" wait_for_hook_install opencode "$S1" 2>&1)"; rc=$?
assert_eq "waits for an operator-named path and returns 0 when it is there" 0 "$rc"
assert_says "…and says which subject it checked" "1 operator-named path" "$out"

rm -f "$PLUGIN"
out="$(HOOK_INSTALL_WAIT_PATHS="$PLUGIN" wait_for_hook_install opencode "$S1" 2>&1)"; rc=$?
assert_eq "fails when the named path never arrives" 1 "$rc"
assert_says "…and names the file that never appeared" "$PLUGIN" "$out"
assert_says "…and says it is refusing to drive the adapter" "refusing to drive opencode" "$out"

# The vacuity guard. A path the daemon does not manage can never arrive, so
# polling it is a wait that hangs and then reports a failure whose real cause
# (a home variable exported after the daemon spawned) is nowhere on screen.
out="$(HOOK_INSTALL_WAIT_PATHS="$TMP/nowhere/irrlicht.js" wait_for_hook_install opencode "$S1" 2>&1)"; rc=$?
assert_eq "refuses a path the daemon does not declare" 1 "$rc"
assert_says "…and says the daemon does not declare it" "does not declare" "$out"

out="$(HOOK_INSTALL_WAIT_PATHS="relative/irrlicht.js" wait_for_hook_install opencode "$S1" 2>&1)"; rc=$?
assert_eq "refuses a relative path" 1 "$rc"
assert_says "…and says it must be absolute" "must name absolute paths" "$out"

# Two paths, colon-separated: both must be present, so one missing is a refusal
# even though the other arrived.
OTHER="$TMP/xdg/opencode/plugin/second.js"
S2="$(staging_with s2 \
  "$(absent_row "$PLUGIN")" \
  "$(absent_row "$OTHER" 1)")"
mkdir -p "$(dirname "$PLUGIN")"; : > "$PLUGIN"
out="$(HOOK_INSTALL_WAIT_PATHS="$PLUGIN:$OTHER" wait_for_hook_install opencode "$S2" 2>&1)"; rc=$?
assert_eq "a colon-separated list needs EVERY path present" 1 "$rc"
assert_says "…and names only the missing one" "$OTHER" "$out"
: > "$OTHER"
out="$(HOOK_INSTALL_WAIT_PATHS="$PLUGIN:$OTHER" wait_for_hook_install opencode "$S2" 2>&1)"; rc=$?
assert_eq "…and passes once both are present" 0 "$rc"
assert_says "…counting both" "2 operator-named path" "$out"

echo "== locks (behaviour that predates this change; these pass by construction) =="

# LOCK: an adapter with no exported home and no operator-named path still
# declines to wait, and still SAYS it declined. Silence here would be
# indistinguishable from a check that ran.
S3="$(staging_with s3 "$(absent_row "$TMP/elsewhere/x.json")")"
out="$(wait_for_hook_install opencode "$S3" 2>&1)"; rc=$?
assert_eq "LOCK: no home, no named path → returns 0" 0 "$rc"
assert_says "LOCK: …and says it is NOT waiting" "NOT waiting" "$out"

# LOCK: an exported home under which the daemon declares nothing is reported as
# "nothing was checked", never as a passing check.
S4="$(staging_with s4 "$(absent_row "$TMP/elsewhere/x.json")")"
export PI_CODING_AGENT_DIR="$TMP/pi-home"
out="$(wait_for_hook_install pi "$S4" 2>&1)"; rc=$?
unset PI_CODING_AGENT_DIR
assert_eq "LOCK: home exported but nothing declared under it → returns 0" 0 "$rc"
assert_says "LOCK: …and says nothing was checked" "nothing was checked" "$out"

# LOCK: the rig-home path still works end to end for an adapter that has a row.
S5DIR="$TMP/pi-home2"
S5="$(staging_with s5 "$(absent_row "$S5DIR/extensions/irrlicht.js")")"
mkdir -p "$S5DIR/extensions"; : > "$S5DIR/extensions/irrlicht.js"
export PI_CODING_AGENT_DIR="$S5DIR"
out="$(wait_for_hook_install pi "$S5" 2>&1)"; rc=$?
unset PI_CODING_AGENT_DIR
assert_eq "LOCK: rig-home prefix selection still passes when the file is there" 0 "$rc"
assert_says "LOCK: …naming the prefix it selected on" "$S5DIR" "$out"

echo "== a multi-variable row polls under EVERY daemon-read home (#2109) =="
# opencode-v2's row is XDG_CONFIG_HOME,XDG_DATA_HOME,XDG_STATE_HOME:driver. The
# plugin lands under the FIRST; a wait that read one variable — the old shape —
# would read the whole comma field as a variable name, find no value, and
# decline to wait at all.
OC2="$TMP/oc2"
OC2_PLUGIN="$OC2/config/opencode/plugin/irrlicht.js"
S6="$(staging_with s6 "$(absent_row "$OC2_PLUGIN")")"
mkdir -p "$(dirname "$OC2_PLUGIN")"; : > "$OC2_PLUGIN"
out="$(XDG_CONFIG_HOME="$OC2/config" XDG_DATA_HOME="$OC2/data" XDG_STATE_HOME="$OC2/state" \
  wait_for_hook_install opencode-v2 "$S6" 2>&1)"; rc=$?
assert_eq "opencode-v2: the plugin under XDG_CONFIG_HOME is waited for and found" 0 "$rc"
assert_says "…counting the one declared file" "all 1 managed file(s)" "$out"
assert_says "…naming the config home it polled" "$OC2/config/opencode" "$out"
rm -f "$OC2_PLUGIN"
out="$(XDG_CONFIG_HOME="$OC2/config" XDG_DATA_HOME="$OC2/data" XDG_STATE_HOME="$OC2/state" \
  wait_for_hook_install opencode-v2 "$S6" 2>&1)"; rc=$?
assert_eq "opencode-v2: a plugin that never arrives refuses the run" 1 "$rc"
assert_says "…naming it" "$OC2_PLUGIN" "$out"
# An XDG base directory is shared: another tool's managed file under it (the
# kitty terminal integration's kitty.conf, absent and never written by an
# opencode recording — measured on the first live opencode-v2 run) is not this
# column's to wait for, only <base>/opencode/ is.
S8="$(staging_with s8 "$(absent_row "$OC2_PLUGIN")" "$(absent_row "$OC2/config/kitty/kitty.conf" 1)")"
mkdir -p "$(dirname "$OC2_PLUGIN")"; : > "$OC2_PLUGIN"
out="$(XDG_CONFIG_HOME="$OC2/config" XDG_DATA_HOME="$OC2/data" XDG_STATE_HOME="$OC2/state" \
  wait_for_hook_install opencode-v2 "$S8" 2>&1)"; rc=$?
assert_eq "opencode-v2: another tool's file under the shared XDG base is not waited on" 0 "$rc"
assert_says "…naming the adapter's own subdirectory as the prefix" "$OC2/config/opencode" "$out"
# When the plugin never arrives, the failure names the daemon's own refusal
# for the ADAPTER — the daemon writes unapplied_grants[].agent as "opencode",
# never as the column slug, so a filter on "opencode-v2" found nothing and
# reported "the daemon names NO refusal" over a real one (#2109). curl is
# shadowed so the daemon's permissions endpoint is a canned answer.
rm -f "$OC2_PLUGIN"
curl() { printf '%s' '{"unapplied_grants":[{"agent":"opencode","key":"hooks","reason":"version 1.19.4 is below the 2.x artifact"}]}'; return 0; }
out="$(XDG_CONFIG_HOME="$OC2/config" XDG_DATA_HOME="$OC2/data" XDG_STATE_HOME="$OC2/state" \
  wait_for_hook_install opencode-v2 "$S6" 127.0.0.1:7999 2>&1)"; rc=$?
unset -f curl
assert_eq "opencode-v2: a missing plugin with a named refusal still refuses" 1 "$rc"
assert_says "…and names the opencode adapter's refusal" "the daemon names a refusal: hooks: version 1.19.4" "$out"
# The driver-only variable is no place a hook install writes: a manifest row
# under XDG_STATE_HOME is not something this column's wait owns.
S7="$(staging_with s7 "$(absent_row "$OC2/state/opencode/x.json")")"
out="$(XDG_CONFIG_HOME="$OC2/config" XDG_DATA_HOME="$OC2/data" XDG_STATE_HOME="$OC2/state" \
  wait_for_hook_install opencode-v2 "$S7" 2>&1)"; rc=$?
assert_eq "opencode-v2: nothing is polled under the driver-only XDG_STATE_HOME" 0 "$rc"
assert_says "…and says nothing was checked" "nothing was checked" "$out"

# kiro-ide declares no hooks and shares KIRO_HOME with kiro-cli, whose hook file
# the manifest names under it. Only the daemon can say that nobody writes that
# file for this column, and only a clear answer counts (#2192).
KIRO="$TMP/kiro-home"
S8="$(staging_with s8 "$(absent_row "$KIRO/agents/irrlicht.json")")"
kiro_wait() { # <the daemon's answer> sets rc and out
  # shellcheck disable=SC2034  # hook-install-wait.sh reads it
  local HOOK_INSTALL_WAIT_TICKS=1   # nothing writes the file here, so one look is enough
  DAEMON_SAYS="$1"
  curl() { [[ -n "$DAEMON_SAYS" ]] && printf '%s' "$DAEMON_SAYS"; }
  out="$(KIRO_HOME="$KIRO" wait_for_hook_install kiro-ide "$S8" 127.0.0.1:7999 2>&1)"; rc=$?
  unset -f curl
}
kiro_wait '{"agents":[{"name":"kiro-ide","permissions":[{"key":"transcripts"}]},{"name":"kiro-cli","permissions":[{"key":"hooks"}]}]}'
assert_eq "kiro-ide: an adapter without hooks waits for nothing" 0 "$rc"
assert_says "…and says why" "the daemon declares no hooks permission for it" "$out"
kiro_wait '{"agents":[{"name":"kiro-ide","permissions":[{"key":"transcripts"},{"key":"hooks"}]}]}'
assert_eq "kiro-ide: with a hooks permission it waits, and refuses" 1 "$rc"
kiro_wait '{"agents":[{"name":"kiro-cli","permissions":[{"key":"transcripts"}]}]}'
assert_eq "kiro-ide: another adapter's answer does not count" 1 "$rc"
kiro_wait '{"agents":[{"name":"kiro-ide","permissions":[]}]}'
assert_eq "kiro-ide: a list without any permission does not count" 1 "$rc"
kiro_wait ''
assert_eq "kiro-ide: no answer does not count" 1 "$rc"

if (( fails > 0 )); then
  echo "hook-install-wait_test: $fails failure(s)"
  exit 1
fi
echo "hook-install-wait_test: all assertions passed"
