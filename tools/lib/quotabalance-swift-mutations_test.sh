#!/usr/bin/env bash
# quotabalance-swift-mutations_test.sh — committed mutation fixtures for the
# macOS app's prepaid-balance chip (#2009): QuotaBalance.swift, its callers in
# SessionListView.swift and SettingsView.swift, the drawn body in
# QuotaChipParts.swift, and the bucket key in SessionState.swift.
#
# Each mutation undoes one rule and requires the QuotaBalanceTests case that
# owns it to go red, naming the wire case it got wrong. The web dashboard's
# copies of the same mutations run in-language, in
# platforms/web/quotaBalance.test.js; both clients read one table,
# platforms/web/snapshots/quotaBalanceCases.json.
#
# tools/mutate.sh applies and restores each mutation byte for byte, and
# tools/lib/swift-mutation-assert.sh refuses to read a build break as a catch.
# Runs on macOS only: swift is not installed on the Linux job.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck source=tools/lib/swift-mutation-assert.sh
. "$DIR/swift-mutation-assert.sh"
# First, before any check that needs a toolchain: on a Mac with no XCTest this
# fixture SKIPS ITSELF by name (exit 77).
swift_mutation_skip_without_xctest quotabalance-swift-mutations

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: quotabalance-swift-mutations — $1 not found" >&2; exit 1; }; }
need swift
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: quotabalance-swift-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# mutate.sh refuses an already-dirty tree. A skip must not read as a pass where
# the answer is load-bearing (see execution-confidence-swift-mutations_test.sh).
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "quotabalance-swift-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/quotabalance-swift-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0
BALANCE="platforms/macos/Irrlicht/Models/QuotaBalance.swift"
STATE="platforms/macos/Irrlicht/Models/SessionState.swift"
LIST="platforms/macos/Irrlicht/Views/SessionListView.swift"
SETTINGS="platforms/macos/Irrlicht/Views/SettingsView.swift"
PARTS="platforms/macos/Irrlicht/Views/QuotaChipParts.swift"
LAYOUT="platforms/macos/Irrlicht/Views/QuotaChipLayout.swift"

assert_swift_test_goes_red \
  "dropping the currency shows CNY as dollars" \
  "$BALANCE" \
  'if let currency, !currency.isEmpty, currency != "USD" {' \
  'if let currency, currency.isEmpty {' \
  "QuotaBalanceTests/testTheTooltip" \
  'Left to spend: $110.00'

assert_swift_test_goes_red \
  "folding an observed zero into missing loses its credits line" \
  "$STATE" \
  '{ balance ?? (balanceObserved == true ? 0 : nil) }' \
  '{ balance }' \
  "QuotaBalanceTests/testTheTooltip" \
  ' - zero'

assert_swift_test_goes_red \
  "folding an observed zero into missing puts the spend back in the body" \
  "$STATE" \
  '{ balance ?? (balanceObserved == true ? 0 : nil) }' \
  '{ balance }' \
  "QuotaBalanceTests/testTheBodyAtEveryDensity" \
  'zero, regular'

assert_swift_test_goes_red \
  "folding unknown into missing drops its credits line" \
  "$LIST" \
  'return "Credits balance: not reported"' \
  'return nil' \
  "QuotaBalanceTests/testTheTooltip" \
  ' - unknown'

assert_swift_test_goes_red \
  "leaving the quota id out of the bucket key merges two keys" \
  "$STATE" \
  'keyQuotaID.isEmpty ? accountRef : Self.keyQuotaPrefix + keyQuotaID' \
  'accountRef' \
  "QuotaBalanceTests/testEachKeyHasItsOwnChip" \
  ' - two keys of one provider'

assert_swift_test_goes_red \
  "listing a hidden key that is gone brings the permanent \"no data\" row back" \
  "$SETTINGS" \
  ' && !HiddenQuotaAccounts.isKeyQuotaBucket(key) {' \
  ' {' \
  "QuotaBalanceTests/testAHiddenKeyThatStoppedReportingGetsNoRowButAnAccountDoes" \
  'deepseek|api_key:000000dead'

assert_swift_test_goes_red \
  "a chip that draws the spend instead of the balance is noticed" \
  "$LIST" \
  'if let balance = QuotaBalance.bodyLines(d.snapshot, density: density) {' \
  'if false, let balance = QuotaBalance.bodyLines(d.snapshot, density: density) {' \
  "QuotaBalanceTests/testTheChipDrawsTheBalanceAndItsUnit" \
  'the chip does not draw the balance'

assert_swift_test_goes_red \
  "removing the note of a failed retrieval is noticed" \
  "$LIST" \
  'if let failure = Self.retrievalFailureLine(d.snapshot) { lines.append(failure) }' \
  '' \
  "QuotaBalanceTests/testAFailedRetrievalAddsItsNoteToEveryKindOfReading" \
  'http_status, 1 windows'

assert_swift_test_goes_red \
  "removing the dimming of a failed reading is noticed" \
  "$PARTS" \
  'if SessionListView.retrievalFailureLine(snapshot) != nil { return Self.failedOpacity }' \
  '' \
  "QuotaBalanceTests/testAFailedReadingIsDrawnDimmer" \
  'a failed balance is not dimmed'

assert_swift_test_goes_red \
  "staleness deciding the strength of a failed chip is noticed" \
  "$PARTS" \
  'if SessionListView.retrievalFailureLine(snapshot) != nil { return Self.failedOpacity }' \
  'if SessionListView.retrievalFailureLine(snapshot) != nil, !SessionListView.snapshotIsStale(snapshot, now: formatNow()) { return Self.failedOpacity }' \
  "QuotaBalanceTests/testAFailedReadingIsDrawnDimmer" \
  'a stale failed chip is drawn as merely stale'

assert_swift_test_goes_red \
  "calling a key's amount old again after a failed refresh is noticed" \
  "$LIST" \
  'return "⚠️ last refresh failed (\(failure)) — this may be out of date or incomplete"' \
  'return "⚠️ retrieval failed (\(failure)) — showing the last known reading"' \
  "QuotaBalanceTests/testTheTooltip" \
  ' - a fresh OpenRouter key limit whose second request failed'

assert_swift_test_goes_red \
  "calling what a key has left a balance is noticed" \
  "$LIST" \
  '(scope == RateLimitInfo.quotaScopeAPIKey ? "Left to spend: " : "Credits balance: ")' \
  '"Credits balance: "' \
  "QuotaBalanceTests/testTheTooltip" \
  ' - OpenRouter key limit'

assert_swift_test_goes_red \
  "title-casing a product that is already a name is noticed" \
  "$STATE" \
  'p.contains(where: \.isUppercase) ? p : p.replacing' \
  'p.replacing' \
  "QuotaBalanceTests/testTheSettingsRowAndTheOverflowLineNameTheKey" \
  'Openrouter Key Limit'

assert_swift_test_goes_red \
  "a headline that may be cut off gives its width back" \
  "$PARTS" \
  $'                .foregroundColor(.primary)\n                .lineLimit(1)\n                .fixedSize()' \
  $'                .foregroundColor(.primary)\n                .lineLimit(1)' \
  "QuotaBalanceTests/testABalanceNeverGivesItsWidthBack" \
  'gave width back'

assert_swift_test_goes_red \
  "letting a dense chip hold six characters overruns the header" \
  "$LAYOUT" \
  'case .dense: return 5' \
  'case .dense: return 6' \
  "QuotaBalanceTests/testARowOfBalancesFitsTheHeaderBudget" \
  '5 keys overrun the header'

if [[ $fails -gt 0 ]]; then
  echo "quotabalance-swift-mutations: $fails FAILED"
  exit 1
fi
echo "quotabalance-swift-mutations: ALL PASS"
