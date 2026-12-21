#!/usr/bin/env bash
# shell-lib-suite-limit-mutations_test.sh — committed mutations proving that
# tools/lib/shell-lib-suite-limit_test.sh goes red when the resumable tools/lib
# run (shell-lib-suite.sh's time limit, and preflight's INCOMPLETE) breaks.
#
# Each row breaks one thing through the real tools/mutate.sh, via
# tools/lib/mutation-assert.sh (the stale-anchor guard and the byte-for-byte
# restore), and requires the lock test to fail naming it. The lock test takes
# about 17 s on the Factory host, so this file is about 2.5 minutes:
#
#   the runner (shell-lib-suite.sh)   1. ignores the limit and starts every file
#                                     2. returns 0 for INCOMPLETE (a silent pass)
#                                     3. returns INCOMPLETE over a failure
#                                     4. lets the files it runs inherit the limit
#   preflight's tools gate            5. passes the suite no limit (TIMEOUT again)
#                                     6. reads the suite's 3 as a FAIL
#                                     7. reads every later gate's 3 as INCOMPLETE
#                                     8. exits 0 when INCOMPLETE was all (a silent pass)
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh
LOCK_TEST="tools/lib/shell-lib-suite-limit_test.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: shell-lib-suite-limit-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: shell-lib-suite-limit-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree cannot be mutated: skip ITSELF through the runner's self-skip
# status locally, fail under CI or strict mode (as
# swift-fixture-xctest-skip-mutations_test.sh does).
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "shell-lib-suite-limit-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/shell-lib-suite-limit-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  if [[ -n "${SHELL_LIB_SUITE_SKIP_NOTE:-}" ]] &&
     ! printf '%s\n' "the worktree is dirty, and mutate.sh needs a clean tree" >"$SHELL_LIB_SUITE_SKIP_NOTE"; then
    echo "FAIL: shell-lib-suite-limit-mutations — could not write the skip reason to $SHELL_LIB_SUITE_SKIP_NOTE" >&2
    exit 1
  fi
  exit 77
fi

fails=0

# ── the runner ────────────────────────────────────────────────────────────
assert_mutation_is_red \
  "1. a runner that ignores the limit and starts every file is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '      if [ "$left" -lt "$bound" ]; then' \
  '      if false; then' \
  "a limit of 0 exited 0, not 3"

assert_mutation_is_red \
  "2. a runner that returns 0 for INCOMPLETE is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '    return "$SHELL_LIB_SUITE_INCOMPLETE_STATUS"' \
  '    return 0' \
  "a limit of 0 exited 0, not 3"

assert_mutation_is_red \
  "3. a runner that returns INCOMPLETE over a failure is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '  if [ "$rc" -eq 0 ] && [ "$deferred" -gt 0 ]; then' \
  '  if [ "$deferred" -gt 0 ]; then' \
  "a failure plus a deferral exited 3, not 1"

assert_mutation_is_red \
  "4. a runner whose files inherit the limit is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '  SHELL_LIB_SUITE_LIMIT="" SHELL_LIB_SUITE_FILE_BOUND="" \' \
  '  SHELL_LIB_SUITE_FILE_BOUND="" \' \
  "a child inherited the limit"

# ── preflight's tools gate ────────────────────────────────────────────────
assert_mutation_is_red \
  "5. preflight passing the suite no limit is caught" \
  "tools/preflight.sh" \
  '    SHELL_LIB_SUITE_LIMIT=$(( $(budget_remaining) - TOOLS_SUITE_RESERVE ))' \
  '    SHELL_LIB_SUITE_LIMIT=""' \
  "--budget 30: exit 0, not 3"

assert_mutation_is_red \
  "6. preflight reading the suite's INCOMPLETE as a FAIL is caught" \
  "tools/preflight.sh" \
  '  GATE_INCOMPLETE_RC=$SHELL_LIB_SUITE_INCOMPLETE_STATUS' \
  '  GATE_INCOMPLETE_RC=""' \
  "--budget 30: suite row 'FAIL'"

assert_mutation_is_red \
  "7. preflight reading a later gate's exit 3 as INCOMPLETE is caught" \
  "tools/preflight.sh" \
  $'                  "tools/lib shell-lib tests" shell_lib_tests\n  GATE_INCOMPLETE_RC=""' \
  $'                  "tools/lib shell-lib tests" shell_lib_tests\n  :' \
  "another gate's exit 3 read 'INCOMPLETE'"

assert_mutation_is_red \
  "8. preflight exiting 0 when INCOMPLETE was all is caught" \
  "tools/preflight.sh" \
  'if [[ "$overall" == 0 && "$incomplete" == 1 ]]; then exit 3; fi' \
  ':' \
  "--budget 30: exit 0, not 3"

if [[ $fails -gt 0 ]]; then
  echo "shell-lib-suite-limit-mutations: $fails FAILED"
  exit 1
fi
echo "shell-lib-suite-limit-mutations: ALL PASS"
