#!/usr/bin/env bash
# snapshot-reference-set-swift-mutations_test.sh — the committed mutation
# fixtures for the rules that let the macOS app's tests pass on macOS 26 and
# macOS 27 alike: SnapshotReferenceSet (platforms/macos/Tests/
# SnapshotReferenceSet.swift), which grades an image snapshot against the set
# recorded on the running OS, and the row check of SettingsViewTests, which no
# longer asks for a private SwiftUI class by name.
#
# WHY THIS FILE EXISTS. Both ADD a rule with no "before the fix" to run red on
# every host: on macOS 26 the base set was green already. Each mutation breaks
# one rule and requires a named test to go red:
#   1. an image assertion reads the set of the OS it runs on. This is also the
#      proof that the call sites resolve to our assertSnapshot overload, not to
#      the snapshot library's own, which never sees the mutated line;
#   2. an OS with its own set reads from it;
#   3. an OS without its own set reads the base set;
#   4. a notification row that lost its sound picker is noticed;
#   5. a notification row that was never rendered is noticed.
#
# Runs on macOS only (tools/nightly-mutation-run.sh, nightly). The
# assert lives in swift-mutation-assert.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck source=tools/lib/swift-mutation-assert.sh
. "$DIR/swift-mutation-assert.sh"
# First, before any check that needs a toolchain: on a Mac with no XCTest this
# fixture SKIPS ITSELF by name (exit 77) rather than reporting every mutation
# as a build break. See tools/lib/swift-mutation-assert.sh.
swift_mutation_skip_without_xctest snapshot-reference-set-swift-mutations

for tool in swift git sw_vers; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: snapshot-reference-set-swift-mutations — $tool not found" >&2; exit 1; }
done
if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: snapshot-reference-set-swift-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# mutate.sh refuses a dirty tree; a dirty tree must not silently pass where
# the answer is load-bearing (see execution-confidence-swift-mutations_test.sh).
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "snapshot-reference-set-swift-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/snapshot-reference-set-swift-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

# Mutation 1 needs the OS this host is NOT: 26 stands for "no set of its own".
os_major=$(sw_vers -productVersion | cut -d. -f1)
case "$os_major" in
  ''|*[!0-9]*) echo "FAIL: snapshot-reference-set-swift-mutations — sw_vers answered no version ('$os_major')" >&2; exit 1 ;;
  *) ;; # a version
esac
if [[ "$os_major" -ge 27 ]]; then other_os=26; else other_os=27; fi

fails=0
REFSET="platforms/macos/Tests/SnapshotReferenceSet.swift"
SETTINGS="platforms/macos/Irrlicht/Views/SettingsView.swift"
SETTINGS_TEST="platforms/macos/Tests/SettingsViewTests.swift"
ROWS_TEST="SettingsViewTests/testNotificationSectionStaysInsideAScrollerNarrowedContentBox"

# ── 1. an image assertion is graded against the other OS's set ──────────────
assert_swift_test_goes_red \
  "grading an image against macOS $other_os's set on macOS $os_major is a mismatch" \
  "$REFSET" \
  '        osMajor: SnapshotReferenceSet.runningOSMajor,' \
  "        osMajor: $other_os," \
  "PermissionWizardEffectErrorRenderTests/testHealthyGrantRendersNoWarning" \
  'does not match reference'

# ── 2. an OS's own set is never read ────────────────────────────────────────
assert_swift_test_goes_red \
  "always reading the base set ignores an OS's own set" \
  "$REFSET" \
  '        return isDirectory(overlay.path) ? overlay.path : nil' \
  '        return isDirectory(overlay.path) ? nil : nil' \
  "SnapshotReferenceSetTests/testAnOSWithItsOwnSetReadsFromIt" \
  'XCTAssertEqual failed'

# ── 3. an OS without a set is pointed at a directory that does not exist ────
assert_swift_test_goes_red \
  "not checking that the set exists takes the base set away from macOS 26" \
  "$REFSET" \
  '        return isDirectory(overlay.path) ? overlay.path : nil' \
  '        return isDirectory(overlay.path) ? overlay.path : overlay.path' \
  "SnapshotReferenceSetTests/testAnOSWithoutItsOwnSetReadsTheBaseSet" \
  'XCTAssertNil failed'

# ── 4. the sound picker is gone from the row ────────────────────────────────
assert_swift_test_goes_red \
  "a notification row without its sound picker holds one control" \
  "$SETTINGS" \
  '                Picker("", selection: soundBinding) {' \
  '                ZStack {' \
  "$ROWS_TEST" \
  'holds 1 control(s)'

# ── 5. one row is not rendered ──────────────────────────────────────────────
assert_swift_test_goes_red \
  "rendering one notification row too few is noticed" \
  "$SETTINGS_TEST" \
  $'            ForEach(NotificationEvent.allCases, id: \\.self) { event in\n                NotificationEventRow(' \
  $'            ForEach(NotificationEvent.allCases.dropFirst(), id: \\.self) { event in\n                NotificationEventRow(' \
  "$ROWS_TEST" \
  'expected one row of controls per event'

if [[ $fails -gt 0 ]]; then
  echo "snapshot-reference-set-swift-mutations: $fails FAILED"
  exit 1
fi
echo "snapshot-reference-set-swift-mutations: ALL PASS"
