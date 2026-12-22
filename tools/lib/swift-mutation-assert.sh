#!/usr/bin/env bash
# swift-mutation-assert.sh — sourced by Swift mutation fixtures: applies one
# mutation through tools/mutate.sh and requires a named Swift test to FAIL
# under it, for the right reason — a build break must not read as a catch.
#
# Extracted for #2145 from the copy that execution-confidence-swift-mutations,
# quotachiplayout-mutations and sessionlistview-resolvechipmode-mutations each
# still carry byte for byte; those three are not migrated here.
#
# The caller sets REPO_ROOT, MUTATE_SH and a `fails` counter, runs under
# `set -uo pipefail` (never `-e`), and keeps its own dirty-tree preamble:
# mutate.sh refuses a dirty tree. Not routed through tools/lib/mutation-assert.sh,
# whose LOCK_TEST contract runs a shell test; a compiled XCTest needs the
# build-break check below.
#
# Every tools/lib fixture that builds Swift sources this file for
# swift_mutation_skip_without_xctest (below), and calls it before anything
# else — including the four that still carry their own copy of
# assert_swift_test_goes_red, which shadows this one when they define it.
# tools/lib/swift-fixture-xctest-skip_test.sh fails a Swift-building fixture
# that does not.

# The probe preflight's swift gate asks, so the two decide "this Mac has no
# XCTest" by one rule. A failed load is caught by the helper below, by name.
# shellcheck source=tools/lib/swift-suite.sh
. "$(dirname "${BASH_SOURCE[0]}")/swift-suite.sh"

# The workflow that grades these fixtures wherever they skip themselves. Named in
# every SKIP line, so the reader knows where the answer will come from.
SWIFT_MUTATION_GRADED_BY='.github/workflows/mutation-suites.yml (macos-latest, nightly or dispatched)'

# swift_mutation_skip_without_xctest <fixture> — the first statement of a
# Swift mutation fixture. On a Mac with the Command Line Tools and no
# XCTest.framework (the Factory build host) every `swift test` dies at
# "no such module 'XCTest'", so each mutation would be reported as "broke the
# BUILD rather than the assertion" — a red that says nothing about the guard.
# There, and only there, this prints one SKIP line and EXITS the fixture with
# the shared runner's self-skip status (77, tools/lib/shell-lib-suite.sh),
# after writing the reason into $SHELL_LIB_SUITE_SKIP_NOTE when the runner
# provides one. Everywhere else it returns 0 and the fixture runs as before.
#
#   absent     skip — unless CI or MUTATION_FIXTURES_STRICT is set, where it
#              FAILS instead: those are the callers for which a skip is
#              indistinguishable from a pass (the same rule as the fixtures'
#              own dirty-tree preamble), and CI is the one place these
#              fixtures are graded at all.
#   unknown    run. swift_xctest_probe answers `absent` only on a POSITIVE
#   available  finding; a layout it was not written against must fail loudly
#              on a host that might have XCTest, never skip quietly on it.
#
# Exits rather than returns on the skip and fail paths, so a caller cannot
# forget to act on the answer. tools/lib/swift-fixture-xctest-skip_test.sh
# drives each branch below against stubbed xcode-select/xcrun/swift: the three
# refusals (no name, no probe, unwritable note), absent with and without a
# note, absent under CI and under strict, unknown and available.
# shell-lib-errexit_test.sh drives the returning path under a caller's `-e`.
swift_mutation_skip_without_xctest() {
  local fixture="${1:-}" answer reason
  if [[ -z "$fixture" ]]; then
    echo "FAIL: swift_mutation_skip_without_xctest was called without the fixture's name, so its SKIP line could not say what it skipped" >&2
    exit 1
  fi
  if ! declare -F swift_xctest_probe >/dev/null; then
    echo "FAIL: $fixture — swift_xctest_probe is not defined (tools/lib/swift-suite.sh did not load), so whether this host has XCTest could not be asked" >&2
    exit 1
  fi
  answer=$(swift_xctest_probe)
  if [[ "$answer" != absent ]]; then
    return 0
  fi
  reason="no XCTest on this host (swift_xctest_probe=$answer); graded by CI's $SWIFT_MUTATION_GRADED_BY"
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "FAIL: $fixture — $reason, and CI/strict mode refuses to skip: there a skip is" >&2
    echo "      indistinguishable from a pass, and CI is the only place these mutations are graded." >&2
    exit 1
  fi
  echo "SKIP: $fixture — $reason"
  echo "      $(xcode-select -p 2>/dev/null) ships no XCTest.framework, so \`swift test\` cannot build"
  echo "      here; every mutation would read as a build break. To grade a branch:"
  echo "      gh workflow run mutation-suites.yml --ref <branch>"
  if [[ -n "${SHELL_LIB_SUITE_SKIP_NOTE:-}" ]] &&
     ! printf '%s\n' "$reason" >"$SHELL_LIB_SUITE_SKIP_NOTE"; then
    echo "FAIL: $fixture — could not write the skip reason to $SHELL_LIB_SUITE_SKIP_NOTE" >&2
    exit 1
  fi
  exit 77
}

# assert_swift_test_goes_red <label> <file> <anchor> <replacement> <test-id> <want-in-output>
#
# Applies one mutation and requires the named Swift test (a full
# <TestClass>/<testMethod> id, as `swift test --filter` takes) to FAIL under
# it, and to fail for the right reason — a build break must not read as
# success, the same distinction assert_go_test_goes_red draws for `go test`.
assert_swift_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" test_id="$5" want="$6"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "cd platforms/macos && swift test --filter '$test_id' 2>&1; echo SWIFT_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE anchor means the surrounding text"
    echo "      moved and this fixture needs its anchor updated; it does NOT mean the guard is fine."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  if grep -q 'SWIFT_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so it does not reach"
    echo "      what it claims to protect."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  # A build failure must not read as the test catching the mutation: no
  # "Executed N tests" summary line means the bundle never ran at all.
  if ! grep -q 'Executed [0-9]* tests\?,' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the assertion (no \"Executed N"
    echo "      tests\" summary appeared). A fixture that cannot compile proves nothing about the"
    echo "      behavior it is meant to exercise."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}
