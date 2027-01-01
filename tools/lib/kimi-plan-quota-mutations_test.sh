#!/usr/bin/env bash
# kimi-plan-quota-mutations_test.sh — the committed mutation fixtures for the Kimi
# Code plan quota (issue #2367). A guard a change ADDS has no "before the fix" to
# run red (docs/testing-philosophy.md), so each one is broken on purpose here and
# its target test must go red with its own message.
#
# Phase 1 — windows (kimiaccountapi/parser.go, answer.go)
#   P1  a used ratio read as the share that is left
#   P2  the coding part of the month shown instead of the month total
#   P3  a month published without its length
#   P4  a counter's remaining part read as its used one
#   P5  a missing ratio shown as 0 %
#   P6  a ratio above 1 clamped to 100 %
#   P7  a window that has already reset published
#   P8  a reset two years ahead published
#   P9  a counter of any length shown as the 5-hour one
#   P10 a counter's unreadable used figure replaced by what remains
#   P11 an answer with two 5-hour counters accepted
#   B1  a ratio of 0 shown beside a higher counter for the same limit
#   B2  a ratio and a counter of two periods compared
#   B3  a ratio shown although its counter is unreadable
# Phase 2 — what the redaction lets through
#   R1  a unit that is none of the known ones kept as sent
# Phase 3 — which key goes where
#   K1  every key sent to api.kimi.com
#   K2  a key used although its file names the other host
#   K3  the pay-as-you-go host bound to the plan
# K2 mutates routedkey, which every routed provider shares, and requires a test over
# Kimi's own two hosts to go red. The other providers' suites guard their side of it.
#
# Shape follows tools/lib/minimax-coding-plan-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: kimi-plan-quota-mutations — $1 not found" >&2
    exit 1
  fi
  return 0
}

quote_output() {
  sed 's/^/      | /'
  return 0
}
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: kimi-plan-quota-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "kimi-plan-quota-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/kimi-plan-quota-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkg> <run-regex> <want-in-output>
#
# The test must FAIL under the mutation, must not fail by breaking the build,
# and must print want — a red for the wrong reason is not evidence.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE anchor means the surrounding text"
    echo "      moved and this fixture needs its anchor updated; it does NOT mean the guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the guard."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

PARSER_GO="core/adapters/outbound/kimiaccountapi/parser.go"
ANSWER_GO="core/adapters/outbound/kimiaccountapi/answer.go"
DESTINATION_GO="core/adapters/outbound/kimiaccountapi/destination.go"
ROUTEDKEY_GO="core/adapters/outbound/routedkey/routedkey.go"
SWEEP_GO="core/application/services/kimiaccountsweep.go"
KIMI_PKG="./core/adapters/outbound/kimiaccountapi/"
SERVICES_PKG="./core/application/services/"

# ── Phase 1 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "P1 reading the ratio as what is left reddens the ratios fixture" \
  "$PARSER_GO" \
  $'\tused, known := r.UsedRatio.value()\n' \
  $'\tused, known := r.UsedRatio.value()\n\tused = 1 - used // mutated: used read as remaining (#2367 fixture)\n' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_Ratios" \
  'windows (minutes:used) = 300:70 10080:80 43200:60, want 300:30 10080:20 43200:40'

# P2: limit_month_code is a part of the total, so it says less than is used.
assert_go_test_goes_red \
  "P2 showing the coding part of the month reddens the ratios fixture" \
  "$ANSWER_GO" \
  $'`json:"limit_month_total,omitempty"`' \
  $'`json:"limit_month_code,omitempty"` // mutated: a part shown as the total (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_Ratios" \
  'windows (minutes:used) = 300:30 10080:20 43200:25, want 300:30 10080:20 43200:40'

assert_go_test_goes_red \
  "P3 a month without its length reddens the ratios fixture" \
  "$PARSER_GO" \
  $'\tif minutes == oneMonth {' \
  $'\tif false { // mutated: no length for a month (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_Ratios" \
  'windows (minutes:used) = 300:30 10080:20 0:40, want 300:30 10080:20 43200:40'

assert_go_test_goes_red \
  "P4 reading what remains as used reddens the counters fixture" \
  "$PARSER_GO" \
  $'\t\tused = allowed - left\n' \
  $'\t\tused = left // mutated: remaining read as used (#2367 fixture)\n' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_Counters" \
  'windows (minutes:used) = 300:100 10080:5, want 300:0 10080:5'

# P5: an unknown figure is not an unused quota.
assert_go_test_goes_red \
  "P5 showing a missing ratio as 0 % reddens the 5-hour table" \
  "$PARSER_GO" \
  $'\tif !f.known || f.used < 0 || f.used > 1 {' \
  $'\tif f.used < 0 || f.used > 1 { // mutated: missing read as 0 (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_FiveHourLimit" \
  'ratio missing: windows (minutes:used) = 300:0 10080:20, want 10080:20'

assert_go_test_goes_red \
  "P6 clamping a ratio above 1 reddens the 5-hour table" \
  "$PARSER_GO" \
  $'\tif !f.known || f.used < 0 || f.used > 1 {' \
  $'\tf.used = min(f.used, 1) // mutated: clamped (#2367 fixture)\n\tif !f.known || f.used < 0 {' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_FiveHourLimit" \
  'ratio above 1: windows (minutes:used) = 300:100 10080:20, want 10080:20'

assert_go_test_goes_red \
  "P7 publishing a window that has reset reddens the 5-hour table" \
  "$PARSER_GO" \
  $'\tif !ok || !reset.After(fetchedAt) || ' \
  $'\tif !ok || /* mutated: past reset published (#2367 fixture) */ ' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_FiveHourLimit" \
  'reset past: windows (minutes:used) = 300:30 10080:20, want 10080:20'

assert_go_test_goes_red \
  "P8 publishing a reset two years ahead reddens the 5-hour table" \
  "$PARSER_GO" \
  $' || session.ResetTooFarAhead(reset.Unix(), fetchedAt) {' \
  $' { // mutated: any reset accepted (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_FiveHourLimit" \
  'reset in two years: windows (minutes:used) = 300:30 10080:20, want 10080:20'

assert_go_test_goes_red \
  "P9 showing a limit of any length as the 5-hour one reddens the 5-hour table" \
  "$PARSER_GO" \
  $'\t\tif l.Window.minutes() != fiveHours || l.Detail == nil {' \
  $'\t\tif l.Detail == nil { // mutated: any length is 5 hours (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_FiveHourLimit" \
  '1 hour: windows (minutes:used) = 300:20 10080:20, want 10080:20'

assert_go_test_goes_red \
  "P10 replacing an unreadable used figure reddens the 5-hour table" \
  "$PARSER_GO" \
  $'\tif c.Used == nil {' \
  $'\tif !known { // mutated: unreadable read as absent (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_FiveHourLimit" \
  'used empty, remaining given: windows (minutes:used) = 300:80 10080:20, want 10080:20'

assert_go_test_goes_red \
  "P11 accepting two 5-hour counters reddens the refusal test" \
  "$PARSER_GO" \
  $'\t\tif found != nil {' \
  $'\t\tif false { // mutated: two 5-hour counters accepted (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_RefusesTheAnswer" \
  'two 5-hour limits: <nil> with windows "300:20 10080:20", want kimiaccountapi: the answer has two 5-hour limits and none'

# B1: the published answers have a ratio of 0 beside a counter that is not.
assert_go_test_goes_red \
  "B1 showing the ratio beside a higher counter reddens the ratio-and-counter table" \
  "$PARSER_GO" \
  $'\t\tif w.UsedPercent > shown.UsedPercent {' \
  $'\t\tif false { // mutated: the ratio always wins (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_ALimitWithRatioAndCounter" \
  'ratio 0, counter not: windows (minutes:used) = 10080:0 43200:40, <nil>, want 10080:19 43200:40'

assert_go_test_goes_red \
  "B2 comparing figures of two periods reddens the ratio-and-counter table" \
  "$PARSER_GO" \
  $'apart > sameReset || apart < -sameReset {' \
  $'apart != apart { // mutated: resets not compared (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_ALimitWithRatioAndCounter" \
  'another period: windows (minutes:used) = 10080:19 43200:40, <nil>, want 43200:40'

# B3: with its counter unreadable, a ratio of 0 is not known to be true.
assert_go_test_goes_red \
  "B3 showing a ratio whose counter is unreadable reddens the ratio-and-counter table" \
  "$PARSER_GO" \
  $'\t\tif !ok {\n\t\t\treturn session.RateLimitWindow{}, false\n\t\t}\n\t\tif i == 0 {' \
  $'\t\tif !ok {\n\t\t\tcontinue // mutated: an unreadable figure ignored (#2367 fixture)\n\t\t}\n\t\tif i == 0 {' \
  "$KIMI_PKG" \
  "TestBuildSnapshot_ALimitWithRatioAndCounter" \
  'counter unreadable: windows (minutes:used) = 10080:0 43200:40, <nil>, want 43200:40'

# ── Phase 2 ───────────────────────────────────────────────────────────────────

# R1: the live probe writes this text to disk.
assert_go_test_goes_red \
  "R1 keeping an unknown unit reddens the redaction test" \
  "$ANSWER_GO" \
  $' || unitMinutes[v] == 0 {' \
  $' { // mutated: any text kept (#2367 fixture)' \
  "$KIMI_PKG" \
  "TestRedactUsages" \
  '"timeUnit": "w-1"'

# ── Phase 3 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "K1 one destination for both hosts sends the key to the other host" \
  "$SWEEP_GO" \
  $'kimiaccountapi.DestinationKeyFor(p.cred.Host),' \
  $'kimiaccountapi.DestinationKey, // mutated: one host for every key (#2367 fixture)' \
  "$SERVICES_PKG" \
  "TestKimiAccountSweep_AKeyGoesOnlyToItsOwnHost" \
  'requests = ["kimi-account-api key-com" "kimi-account-api key-global" "kimi-account-api key-upper"], want'

# K2: the settings file changed after the route was observed.
assert_go_test_goes_red \
  "K2 using a key whose file names the other host reddens the sends-nothing test" \
  "$ROUTEDKEY_GO" \
  $'\tif len(r.provider.RegionHosts) > 0 && host != hostOf(route.Endpoint) {' \
  $'\tif false { // mutated: region of the file not compared with the route (#2367 fixture)' \
  "$SERVICES_PKG" \
  "TestKimiAccountSweep_SendsNothingForAnyOtherRoute" \
  'file names the other host: requests = ["kimi-account-api not-a-real-kimi-key"], want none'

assert_go_test_goes_red \
  "K3 binding the pay-as-you-go host reddens the routing test" \
  "$DESTINATION_GO" \
  $'RegionHosts: []string{HostGlobal}' \
  $'RegionHosts: []string{HostGlobal, "api.moonshot.ai"} /* mutated (#2367 fixture) */' \
  "$KIMI_PKG" \
  "TestKeyProvider_RoutesOnlyThePlansTwoHosts" \
  'Routes("https://api.moonshot.ai/anthropic") = true, want false'

if [[ $fails -gt 0 ]]; then
  echo "kimi-plan-quota-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "kimi-plan-quota-mutations: ok"
