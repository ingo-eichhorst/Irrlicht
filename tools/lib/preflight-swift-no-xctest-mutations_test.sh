#!/usr/bin/env bash
# preflight-swift-no-xctest-mutations_test.sh — the committed mutation fixtures
# for tools/lib/preflight-swift-no-xctest_test.sh.
#
# That test is a check the no-XCTest change ADDS, so per AGENTS.md and
# docs/testing-philosophy.md it earns its place only by being seen to fail when
# what it protects is broken. Three independent breakages, each proven on its
# own:
#
#   1. THE SKIP NEVER FIRES — the swift group stops recognising `absent`, so a
#      CLT-only host is back to failing every platforms/macos push on a suite it
#      cannot run (the defect this change exists to remove).
#   2. THE PROBE FALSELY SAYS `absent` ON XCODE — the platform-path half of
#      swift_xctest_probe is lost, so an Xcode host skips its own suite. This
#      is the expensive direction: the reference host is the only machine that
#      grades the seven image-snapshot suites.
#   3. THE BUILD HALF IS DECORATION — the build gate on a CLT-only host stops
#      running `swift build`, so a compile break pushes green.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/preflight-swift-no-xctest_test.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: preflight-swift-no-xctest-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: preflight-swift-no-xctest-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "preflight-swift-no-xctest-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/preflight-swift-no-xctest-mutations_test.sh" >&2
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
  "catches the swift group never taking the no-XCTest branch" \
  "tools/preflight.sh" \
  '[[ "$(swift_xctest_probe)" == absent ]]' \
  '[[ "$(swift_xctest_probe)" == never-absent ]]' \
  "a 'macOS Swift build + test' row was recorded on a host with no XCTest"

assert_mutation_is_red \
  "catches the probe answering absent on an Xcode host" \
  "tools/lib/swift-suite.sh" \
  'if plat=$(xcrun --sdk macosx --show-sdk-platform-path 2>/dev/null) && [[ -n "$plat" ]]; then' \
  'if false; then' \
  "the no-XCTest SKIP row appeared on a host with XCTest"

assert_mutation_is_red \
  "catches a build half that no longer builds" \
  "tools/preflight.sh" \
  'run_gate "macOS Swift build" swift_build' \
  'run_gate "macOS Swift build" true' \
  "a broken build must refuse the run"

assert_mutation_is_red \
  "catches a build half that leaves the tests out on an Xcode host" \
  "tools/preflight.sh" \
  '  swift_build --build-tests || return 1' \
  '  swift_build || return 1' \
  "it is not CI's swift-build"

if [[ $fails -gt 0 ]]; then
  echo "preflight-swift-no-xctest-mutations: $fails FAILED"
  exit 1
fi
echo "preflight-swift-no-xctest-mutations: ALL PASS"
