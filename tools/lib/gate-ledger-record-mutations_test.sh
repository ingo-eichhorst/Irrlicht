#!/usr/bin/env bash
# gate-ledger-record-mutations_test.sh — committed mutation fixtures for
# tools/lib/gate-ledger_test.sh (#2238): what the pass ledger reads and what
# it records.
#
# The pass ledger ADDS a way for a gate to read as passed without running, so
# every rule that keeps a CACHED honest is broken once across the four
# gate-ledger-*-mutations_test.sh files, and the lock test must go red for the
# stated reason each time. This file breaks the reading and recording rules:
#
#   1. an unreadable ledger read as a hit — CACHED from a file nobody read;
#   2. a malformed ledger read past its bad line — CACHED from a torn file;
#   3. a tools/lib pass recorded from a lax run — a mutation suite that exited
#      0 on a dirty tree without running would read as passed;
#   4. a pass recorded although its inputs changed while it ran;
#   5. a self-skip (exit 77) recorded — a file that could not run reads CACHED;
#   6. a TIMEOUT recorded — a killed gate reads CACHED;
#   7. a strict gate's pass (the rig smoke test runs shell test files)
#      recorded from a lax run;
#   8. a one-file fixture gate's lax pass recorded as strict.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore. Each row
# re-runs the whole lock test (about 30 s on the Factory host), so the rows
# are split over four files of at most eight rows each, to fit one
# `tools/preflight.sh --only tools --budget 560` call apiece:
# gate-ledger-{record,keys,sets,reads}-mutations_test.sh.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/gate-ledger_test.sh"
SELF="${0##*/}"
SELF="${SELF%_test.sh}"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: $SELF — $1 not found" >&2; exit 1; }; }
need bash
need git
need go
need jq

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: $SELF — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$SELF: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$SELF""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

assert_mutation_is_red \
  "catches an unreadable ledger read as a hit" \
  "tools/lib/gate-ledger.sh" \
  $'nothing is reported CACHED from it. Fix its permissions or delete it."\n    return 2' \
  $'nothing is reported CACHED from it. Fix its permissions or delete it."\n    return 0' \
  "an unreadable ledger did not make the gate run loudly"

assert_mutation_is_red \
  "catches a malformed ledger read past its bad line" \
  "tools/lib/gate-ledger-scan.awk" \
  'if (bad != "") { print bad; exit 3 }' \
  'if (bad != "" && 0) { print bad; exit 3 }' \
  "a malformed ledger still produced CACHED"

assert_mutation_is_red \
  "catches a tools/lib pass recorded from a lax run" \
  "tools/lib/gate-ledger.sh" \
  $'  [[ -n "$_GATE_LEDGER_SK_ID" ]] || return 2\n  _gate_ledger_strict || return 0\n' \
  $'  [[ -n "$_GATE_LEDGER_SK_ID" ]] || return 2\n' \
  "a lax run recorded a tools/lib pass"

assert_mutation_is_red \
  "catches a pass recorded although its inputs changed while it ran" \
  "tools/preflight.sh" \
  '&& [[ "$post" == "$GK_INPUT" ]]; then' \
  '&& true; then' \
  "a pass over moving inputs was recorded"

assert_mutation_is_red \
  "catches a self-skip recorded as a pass" \
  "tools/lib/shell-lib-suite.sh" \
  $'          is_self_skip=1\n' \
  $'          is_self_skip=1; [[ -z "${SHELL_LIB_SUITE_CACHE:-}" ]] || gate_ledger_suite_record || :\n' \
  "a self-skip was recorded in the ledger"

assert_mutation_is_red \
  "catches a TIMEOUT recorded as a pass" \
  "tools/preflight.sh" \
  '    NAMES+=("$name"); RESULTS+=("TIMEOUT")' \
  '    NAMES+=("$name"); RESULTS+=("TIMEOUT"); [[ "$keyed" == 1 ]] && gate_cache_record' \
  "a TIMEOUT was recorded as a pass"

assert_mutation_is_red \
  "catches a strict gate's pass recorded from a lax run" \
  "tools/preflight.sh" \
  '  if [[ "$GK_STRICT" == strict ]] && ! _gate_ledger_strict; then' \
  '  if false; then' \
  "a lax smoke-test pass was recorded"

assert_mutation_is_red \
  "catches a one-file gate's lax pass recorded as strict" \
  "tools/preflight.sh" \
  '    gate_ledger_suite_record || echo "  (not recorded in the pass ledger)"' \
  '    gate_ledger_record "$GK_ID" full strict "$GK_INPUT" "$GK_TC" || echo "  (not recorded in the pass ledger)"' \
  "a lax pass of a one-file tools/lib gate was recorded"

if [[ $fails -gt 0 ]]; then
  echo "$SELF: $fails FAILED"
  exit 1
fi
echo "$SELF: ALL PASS"
