#!/usr/bin/env bash
# minimax-coding-plan-mutations_test.sh — the committed mutation fixtures for
# MiniMax's coding-plan quota (issue #2010). A guard a change ADDS has no
# "before the fix" to run red (docs/testing-philosophy.md), so each one is
# broken on purpose here and its target test must go red with its own message.
#
# Phase 1 — windows (minimaxaccountapi/parser.go)
#   W1 a used percentage read as the share that is left
#   W2 a window without a limit (status 3) shown as 0 %
#   W3 a total other than 100 % ignored
#   W4 an allowance hardcoded where the response omits it
#   W5 a window that has already reset published
#   W6 a malformed percentage skipped instead of refusing the body
# Phase 2 — which key goes where
#   K1 a pay-as-you-go key sent anyway (the shared reader ignores the prefix)
#   K2 the same, because MiniMax's declaration names no prefix; end to end
#   K3 the key of one region used on a route to the other
#   K4 every key sent to the international region
#   K5 the pay-as-you-go host bound as a region
# Phase 3 — a refusal that arrives as HTTP 200
#   C1 the poller ignoring PollRequest.CheckBody
#   C2 MiniMax's sweep not passing its check: the last good reading is replaced
#   C3 the same: the backoff is lost
#   C4 status_code 1016 not reported as a rejected key
# K1 and K3 mutate routedkey and C1 the poller, which every routed provider
# shares; each requires a test over MiniMax's own check, region or prefix to go
# red. The other providers' suites guard their side of the same files.
#
# Shape follows tools/lib/zai-coding-plan-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: minimax-coding-plan-mutations — $1 not found" >&2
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
  echo "FAIL: minimax-coding-plan-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "minimax-coding-plan-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/minimax-coding-plan-mutations_test.sh" >&2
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

PARSER_GO="core/adapters/outbound/minimaxaccountapi/parser.go"
DESTINATION_GO="core/adapters/outbound/minimaxaccountapi/destination.go"
ROUTEDKEY_GO="core/adapters/outbound/routedkey/routedkey.go"
POLLER_GO="core/application/services/accountpoller.go"
SWEEP_GO="core/application/services/minimaxaccountsweep.go"
MINIMAX_PKG="./core/adapters/outbound/minimaxaccountapi/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

# W1: the route's name says "remains"; its percentages are used ones.
assert_go_test_goes_red \
  "W1 reading the used percentage as what is left reddens the documented example" \
  "$PARSER_GO" \
  $'UsedPercent: used,\n' \
  $'UsedPercent: 100 - used, // mutated: used read as remaining (#2010 fixture)\n' \
  "$MINIMAX_PKG" \
  "TestBuildSnapshot_DocumentedExample" \
  'windows (minutes:used) = 300:92 10080:81, want 300:8 10080:19'

# W2: "no limit" is not an empty window.
assert_go_test_goes_red \
  "W2 showing a window without a limit as 0 % reddens the unpublished-window test" \
  "$PARSER_GO" \
  $'\tif r.status != nil && *r.status == windowNoLimit {\n\t\treturn Window{}, false, nil' \
  $'\tif r.status != nil && *r.status == windowNoLimit { // mutated: no limit read as 0 % (#2010 fixture)\n\t\treturn Window{ID: r.id, Minutes: r.minutes, ResetsAt: time.UnixMilli(*r.endMilli)}, true, nil' \
  "$MINIMAX_PKG" \
  "TestBuildSnapshot_WindowsItDoesNotPublish" \
  '5h has no limit: windows (minutes:used) = 300:0 10080:19, want 10080:19'

# W3: what a used figure means under a total of 150 % is not documented.
assert_go_test_goes_red \
  "W3 ignoring the total reddens the unpublished-window test" \
  "$PARSER_GO" \
  $'\tif total != 100 {' \
  $'\tif total < 0 { // mutated: total ignored (#2010 fixture)' \
  "$MINIMAX_PKG" \
  "TestBuildSnapshot_WindowsItDoesNotPublish" \
  'total 150%: windows (minutes:used) = 300:8 10080:19, want 300:8'

# W4: no allowance is written down in this package, 100 % included.
assert_go_test_goes_red \
  "W4 hardcoding an allowance the response omits reddens the unpublished-window test" \
  "$PARSER_GO" \
  $'\tif r.used == nil || r.total == nil {' \
  $'\tif allowance := "100%"; r.total == nil { // mutated: hardcoded allowance (#2010 fixture)\n\t\tr.total = &allowance\n\t}\n\tif r.used == nil || r.total == nil {' \
  "$MINIMAX_PKG" \
  "TestBuildSnapshot_WindowsItDoesNotPublish" \
  'total missing: windows (minutes:used) = 300:8 10080:19, want 10080:19'

# W5: both clients read a past reset as a stale snapshot.
assert_go_test_goes_red \
  "W5 publishing a window that has reset reddens the unpublished-window test" \
  "$PARSER_GO" \
  $'\tif r.endMilli == nil || *r.endMilli <= fetchedAt.UnixMilli() {' \
  $'\tif r.endMilli == nil { // mutated: past reset published (#2010 fixture)' \
  "$MINIMAX_PKG" \
  "TestBuildSnapshot_WindowsItDoesNotPublish" \
  'reset past: windows (minutes:used) = 300:8 10080:19, want 300:8'

assert_go_test_goes_red \
  "W6 skipping a malformed percentage reddens the refusal test" \
  "$PARSER_GO" \
  $'\t\t\treturn Window{}, false, fmt.Errorf("minimaxaccountapi: the %s window reports a malformed percentage", r.id)' \
  $'\t\t\treturn Window{}, false, nil // mutated: malformed percentage skipped (#2010 fixture)' \
  "$MINIMAX_PKG" \
  "TestBuildSnapshot_MalformedPercentageRefusesTheBody" \
  'current_interval_used_percent = "8" was accepted: 10080:19'

# ── Phase 2 ─────────────────────────────────────────────────────────────────

# K1: the prefix is what tells the plan from the pay-as-you-go API, and it has
# to be read before the request, not from the answer.
assert_go_test_goes_red \
  "K1 a reader that ignores the prefix sends a pay-as-you-go key" \
  "$ROUTEDKEY_GO" \
  $'\tif !strings.HasPrefix(key, r.provider.KeyPrefix) {' \
  $'\tif false { // mutated: any key accepted (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestMinimaxAccountSweep_SendsNothingForAnyOtherKey" \
  'pay-as-you-go key: requests = ["minimax-account-api sk-api-SECRET"], want none'

# K2: the reader checks only what the declaration asks for. The session starts
# with a leftover balance, so the row requires the MiniMax reading by name.
assert_go_test_goes_red \
  "K2 a declaration without the prefix shows a quota for a pay-as-you-go key" \
  "$DESTINATION_GO" \
  $', KeyPrefix: PlanKeyPrefix}' \
  $'} // mutated: no prefix required (#2010 fixture)' \
  "$DAEMON_PKG" \
  "TestMinimaxAccountAPI_PayAsYouGoKeySendsNothing" \
  'the session never showed its leftover reading cleared within 10s; rate_limit = map[attribution_evidence:minimax_account_api'

# K3: the settings file changed after the route was observed.
assert_go_test_goes_red \
  "K3 using a key whose file names the other region reddens the sends-nothing test" \
  "$ROUTEDKEY_GO" \
  $'\tif len(r.provider.RegionHosts) > 0 && host != hostOf(route.Endpoint) {' \
  $'\tif false { // mutated: region of the file not compared with the route (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestMinimaxAccountSweep_SendsNothingForAnyOtherKey" \
  'file names another region: requests = ["minimax-account-api-china sk-cp-SECRET"], want none'

# K4: a Chinese key must not reach the international service.
assert_go_test_goes_red \
  "K4 one destination for both regions sends the key to the other region" \
  "$SWEEP_GO" \
  $'minimaxaccountapi.DestinationKeyFor(p.cred.Host),' \
  $'minimaxaccountapi.DestinationKey, // mutated: one region for every key (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestMinimaxAccountSweep_AKeyGoesOnlyToItsOwnRegion" \
  'requests = ["minimax-account-api sk-cp-c" "minimax-account-api sk-cp-g" "minimax-account-api sk-cp-u"], want'

assert_go_test_goes_red \
  "K5 binding the pay-as-you-go host reddens the routing test" \
  "$DESTINATION_GO" \
  $'RegionHosts: []string{HostChina}' \
  $'RegionHosts: []string{HostChina, "api-us.minimax.io"} /* mutated (#2010 fixture) */' \
  "$MINIMAX_PKG" \
  "TestKeyProvider_RoutesOnlyThePlansTwoHosts" \
  'Routes("https://api-us.minimax.io/anthropic") = true, want false'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

# C1: the transport sees HTTP 200, so only this check can tell a refusal.
assert_go_test_goes_red \
  "C1 a poller that ignores CheckBody reports a refused key as accepted" \
  "$POLLER_GO" \
  $'\tif err == nil && req.CheckBody != nil {' \
  $'\tif false { // mutated: every 200 is a success (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestAccountPoller_CheckBodyIsTheFetchesOwnVerdict" \
  'refuses the key: the resolver was told accepted 1, rejected 0 times, want 0 and 1'

# C2 and C3 are one mutation with two consequences, one row each.
assert_go_test_goes_red \
  "C2 a refusal taken as a success replaces the last good reading" \
  "$SWEEP_GO" \
  $'\t\t\tcheck: minimaxaccountapi.CheckBody,' \
  $'\t\t\tcheck: nil, // mutated: a 200 is always a success (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestMinimaxAccountSweep_ARefusalInA200IsA401" \
  'after the refusals the session shows nothing, want the last good reading 8/19'

assert_go_test_goes_red \
  "C3 a refusal taken as a success loses the backoff" \
  "$SWEEP_GO" \
  $'\t\t\tcheck: minimaxaccountapi.CheckBody,' \
  $'\t\t\tcheck: nil, // mutated: a 200 is always a success (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestMinimaxAccountSweep_ARefusalInA200IsA401" \
  'a refusal in a 200 sent 13 requests at'

assert_go_test_goes_red \
  "C4 1016 not classified as a rejected key reddens the 401 comparison" \
  "$PARSER_GO" \
  $'\tcase statusKeyNotAllowed, statusInvalidKey:' \
  $'\tcase statusKeyNotAllowed: // mutated: 1016 is some other failure (#2010 fixture)' \
  "$SERVICES_PKG" \
  "TestMinimaxAccountSweep_ARefusalInA200IsA401" \
  'retrieval failure = "provider_error", want auth_rejected'

if [[ $fails -gt 0 ]]; then
  echo "minimax-coding-plan-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "minimax-coding-plan-mutations: ok"
