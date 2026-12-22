#!/usr/bin/env bash
# swift-fixture-xctest-skip-mutations_test.sh — the committed mutation fixtures
# for the no-XCTest skip of the tools/lib Swift mutation fixtures (follow-up to
# #2202): tools/lib/swift-fixture-xctest-skip_test.sh and
# tools/lib/shell-lib-self-skip_test.sh.
#
# Everything those two files check is something this change ADDS — a helper, a
# runner status, a tripwire, a summary row — so per AGENTS.md each earns its
# place only by being seen to fail when what it protects is broken. Each row
# below breaks one thing through the real tools/mutate.sh (via
# tools/lib/mutation-assert.sh, which owns the stale-anchor guard and the
# byte-for-byte restore) and requires the named lock to go red, for the
# reason given:
#
#   the helper                        1. skips on `unknown` too (an Xcode host must not skip)
#                                     2. is never called (the fixture runs and fails again)
#                                     3. ...and the tripwire sees that
#                                     4. skips under CI
#                                    17. runs with no fixture name
#                                    18. runs with no probe loaded
#                                    19. ignores a skip note it could not write
#   the tripwire                      5. ignores one of the five
#                                    12. accepts a call placed after a line that can exit
#                                    13. keeps an exemption the scan no longer matches
#                                    14. keeps an exemption naming no file
#                                    15. finds nothing at all
#                                    16. accepts one of the five as exempt
#                                        (16b: ...and checks fewer than five)
#   the runner (shell-lib-suite.sh)   6. takes a bare 77 as a skip
#                                     7. reads a self-skip as a plain pass
#                                     8. lets a nested runner write the caller's ledger
#                                        (preflight does not export the ledger; this
#                                        guards a caller that passes it in the env)
#                                     9. drops a skip it cannot record
#                                    20. runs without a skip note
#   preflight's tools gate           10. records no SKIP row
#                                    11. prints no closing note
#                                    21. runs the gate without a ledger
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
FIXTURE_LOCK="tools/lib/swift-fixture-xctest-skip_test.sh"
RUNNER_LOCK="tools/lib/shell-lib-self-skip_test.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: swift-fixture-xctest-skip-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: swift-fixture-xctest-skip-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree cannot be mutated. Unlike the older fixtures' `exit 0` here,
# this one SKIPS ITSELF through the runner's self-skip status (the protocol
# this change adds), so the gate lists it as not graded instead of reading it
# as a pass. CI and strict mode still fail.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "swift-fixture-xctest-skip-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/swift-fixture-xctest-skip-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  if [[ -n "${SHELL_LIB_SUITE_SKIP_NOTE:-}" ]] &&
     ! printf '%s\n' "the worktree is dirty, and mutate.sh needs a clean tree" >"$SHELL_LIB_SUITE_SKIP_NOTE"; then
    echo "FAIL: swift-fixture-xctest-skip-mutations — could not write the skip reason to $SHELL_LIB_SUITE_SKIP_NOTE" >&2
    exit 1
  fi
  exit 77
fi

fails=0

# ── the helper ────────────────────────────────────────────────────────────
# shellcheck disable=SC2034  # LOCK_TEST is read by assert_mutation_is_red in the sourced mutation-assert.sh
LOCK_TEST="$FIXTURE_LOCK"

assert_mutation_is_red \
  "1. the helper skipping on a probe answer of unknown is caught" \
  "tools/lib/swift-mutation-assert.sh" \
  '  if [[ "$answer" != absent ]]; then' \
  '  if [[ "$answer" != absent && "$answer" != unknown ]]; then' \
  "skipped itself on a host whose probe answered unknown"

assert_mutation_is_red \
  "2. a fixture that never calls the helper runs, and fails again, on a no-XCTest host" \
  "tools/lib/quotachiplayout-mutations_test.sh" \
  'swift_mutation_skip_without_xctest quotachiplayout-mutations' \
  ': swift_mutation_skip_without_xctest quotachiplayout-mutations' \
  "quotachiplayout-mutations_test.sh did not skip itself on a host with no XCTest"

assert_mutation_is_red \
  "3. ...and the tripwire names the fixture that dropped the call" \
  "tools/lib/quotachiplayout-mutations_test.sh" \
  'swift_mutation_skip_without_xctest quotachiplayout-mutations' \
  ': swift_mutation_skip_without_xctest quotachiplayout-mutations' \
  "quotachiplayout-mutations_test.sh builds Swift but never calls swift_mutation_skip_without_xctest"

assert_mutation_is_red \
  "4. the helper skipping under CI, where a skip reads as a pass, is caught" \
  "tools/lib/swift-mutation-assert.sh" \
  '  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then' \
  '  if false; then' \
  "skipped itself under CI=true"

# ── the tripwire ──────────────────────────────────────────────────────────
assert_mutation_is_red \
  "5. a tripwire that ignores one of the five is caught by its own floor" \
  "$FIXTURE_LOCK" \
  '  if [[ -n "$(swift_lines "$f")" ]]; then' \
  '  if [[ -n "$(swift_lines "$f")" && "$f" != */quotachiplayout-mutations_test.sh ]]; then' \
  "quotachiplayout-mutations_test.sh is not detected as building Swift"

# ── the runner ────────────────────────────────────────────────────────────
# shellcheck disable=SC2034  # read by assert_mutation_is_red, as above
LOCK_TEST="$RUNNER_LOCK"

assert_mutation_is_red \
  "6. the runner taking the skip status with no reason as a skip is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '        if [ -z "$SHELL_LIB_SUITE_EXEC_SKIP_REASON" ]; then' \
  '        if false; then' \
  "a file that exited 77 without a reason was not counted as a failure"

assert_mutation_is_red \
  "7. the runner reading a self-skip as a plain pass is caught" \
  "tools/lib/shell-lib-suite.sh" \
  $'  rm -f "$note"\n  return "$st"' \
  $'  rm -f "$note"\n  [ "$st" -eq 77 ] && st=0\n  return "$st"' \
  "the census does not name the self-skip in its own column"

assert_mutation_is_red \
  "8. a nested runner writing its caller's ledger is caught" \
  "tools/lib/shell-lib-suite.sh" \
  'SHELL_LIB_SUITE_SKIP_LOG="" SHELL_LIB_SUITE_SKIP_NOTE="$note" bash "$file" || st=$?' \
  'SHELL_LIB_SUITE_SKIP_NOTE="$note" bash "$file" || st=$?' \
  "a nested runner's self-skip leaked into the caller's ledger"

assert_mutation_is_red \
  "9. the runner dropping a skip it could not record is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '        elif [ -n "${SHELL_LIB_SUITE_SKIP_LOG:-}" ] &&' \
  '        elif false &&' \
  "an unwritable ledger did not fail the self-skipping file"

# ── preflight's tools gate ────────────────────────────────────────────────
assert_mutation_is_red \
  "10. preflight recording no SKIP row for a self-skip is caught" \
  "tools/preflight.sh" \
  $'  if [[ -n "$SHELL_LIB_SELF_SKIPS" ]]; then\n    self_skip_count=' \
  $'  if false; then\n    self_skip_count=' \
  "no 'tools/lib fixtures that skipped themselves  SKIP' row in the summary"

assert_mutation_is_red \
  "11. preflight printing no closing note for a self-skip is caught" \
  "tools/preflight.sh" \
  $'if [[ -n "$SHELL_LIB_SELF_SKIPS" ]]; then\n  echo\n' \
  $'if false; then\n  echo\n' \
  "the closing note does not name the Swift fixture skipped for want of XCTest"

# ── checks added after review: each is proven red the same way ───────────
# shellcheck disable=SC2034  # read by assert_mutation_is_red, as above
LOCK_TEST="$FIXTURE_LOCK"

assert_mutation_is_red \
  "12. a helper call placed after the fixture's own exit lines is caught" \
  "tools/lib/quotachiplayout-mutations_test.sh" \
  $'swift_mutation_skip_without_xctest quotachiplayout-mutations\n\nneed() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: quotachiplayout-mutations — $1 not found" >&2; exit 1; }; }\nneed swift\nneed git\n' \
  $'\nneed() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: quotachiplayout-mutations — $1 not found" >&2; exit 1; }; }\nneed swift\nneed git\nswift_mutation_skip_without_xctest quotachiplayout-mutations\n' \
  "can already exit or reach swift before it"

assert_mutation_is_red \
  "13. an exemption the scan no longer matches is caught" \
  "$FIXTURE_LOCK" \
  '  "test-mac-script_test.sh|stubs swift on PATH; never builds the app"' \
  '  "ref-exists_test.sh|stubs swift on PATH; never builds the app"' \
  "the exemption for ref-exists_test.sh is stale"

assert_mutation_is_red \
  "14. an exemption naming no file is caught" \
  "$FIXTURE_LOCK" \
  '  "test-mac-script_test.sh|stubs swift on PATH; never builds the app"' \
  '  "no-such-fixture_test.sh|stubs swift on PATH; never builds the app"' \
  "the exemption for no-such-fixture_test.sh names no file"

assert_mutation_is_red \
  "15. a scan that finds nothing at all is caught" \
  "$FIXTURE_LOCK" \
  "SWIFT_RE='(^|[^[:alnum:]_.-])swift[[:space:]]+(test|build)([^[:alnum:]_-]|\$)|swift-mutation-assert\\.sh|assert_swift_test_goes_red'" \
  "SWIFT_RE='a^b'" \
  "the scan found no Swift-building file"

assert_mutation_is_red \
  "16. one of the five exempted from the tripwire is caught" \
  "$FIXTURE_LOCK" \
  $'EXEMPT=(\n' \
  $'EXEMPT=(\n  "quotachiplayout-mutations_test.sh|exempted by mistake"\n' \
  "quotachiplayout-mutations_test.sh is exempted from the tripwire, but it builds the real app"

assert_mutation_is_red \
  "16b. ...and the count of fixtures actually checked falls below the five" \
  "$FIXTURE_LOCK" \
  $'EXEMPT=(\n' \
  $'EXEMPT=(\n  "quotachiplayout-mutations_test.sh|exempted by mistake"\n' \
  "were checked for the call, fewer than the 5 known"

assert_mutation_is_red \
  "17. the helper running with no fixture name is caught" \
  "tools/lib/swift-mutation-assert.sh" \
  '  if [[ -z "$fixture" ]]; then' \
  '  if false; then' \
  "the helper called without a fixture name did not refuse"

assert_mutation_is_red \
  "18. the helper running with no probe loaded is caught" \
  "tools/lib/swift-mutation-assert.sh" \
  '  if ! declare -F swift_xctest_probe >/dev/null; then' \
  '  if false; then' \
  "the helper with no swift_xctest_probe loaded did not refuse"

assert_mutation_is_red \
  "19. the helper ignoring a skip note it could not write is caught" \
  "tools/lib/swift-mutation-assert.sh" \
  '  if [[ -n "${SHELL_LIB_SUITE_SKIP_NOTE:-}" ]] &&' \
  '  if false &&' \
  "the helper whose skip note could not be written did not refuse"

# shellcheck disable=SC2034  # read by assert_mutation_is_red, as above
LOCK_TEST="$RUNNER_LOCK"

assert_mutation_is_red \
  "20. the runner running a file without a skip note is caught" \
  "tools/lib/shell-lib-suite.sh" \
  '  if ! note=$(mktemp "${TMPDIR:-/tmp}/shell-lib-suite-note.XXXXXX"); then' \
  '  if ! note=$(mktemp "${TMPDIR:-/tmp}/shell-lib-suite-note.XXXXXX") && false; then' \
  "a runner with no skip-note file did not refuse"

assert_mutation_is_red \
  "21. preflight running the tools gate without a ledger is caught" \
  "tools/preflight.sh" \
  $'refusing to run a tools gate whose skips would read as passes" >&2\n      exit 2' \
  $'refusing to run a tools gate whose skips would read as passes" >&2\n      :' \
  "preflight ran the tools gate without a self-skip ledger"

if [[ $fails -gt 0 ]]; then
  echo "swift-fixture-xctest-skip-mutations: $fails FAILED"
  exit 1
fi
echo "swift-fixture-xctest-skip-mutations: ALL PASS"
