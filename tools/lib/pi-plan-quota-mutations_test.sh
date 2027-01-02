#!/usr/bin/env bash
# pi-plan-quota-mutations_test.sh — the committed mutation fixtures for the Z.ai and
# Kimi plan quota on Pi sessions (issue #2396). A guard a change ADDS has no "before
# the fix" to run red (docs/testing-philosophy.md), so each one is broken on purpose
# here and its target test must go red with its own message.
#
# Phase 1 — which session, under which permission
#   P1  a Pi session bound by its adapter instead of the provider in its transcript
#   P2  Pi's login read while its permission is pending
#   P3  Pi's login read under the permission for Claude Code's settings files
#   P4  the sweep asking the settings key's permission for every source
#   P5  a session that left the provider keeping the reading
#   P6  a refused login keeping the last reading
#   P7  a refusal forgotten at the next failure of another kind
# Phase 2 — which login, for which address
#   L1  the login sent although Pi uses it at another host
#   L2  the login sent although Pi uses it at the pay-as-you-go path
#   L3  the address of a single model not looked at
#   L4  a models.json that does not parse taken for none
#   L5  a login replaced by a header in models.json sent
#   L6  an expired sign-in sent
#   L7  a key that is a command sent as text
# Phase 3 — the reading follows the provider
#   F1  a reading outliving the change to another provider
#   F2  the Codex stamp keeping the plan's reading out
#   F3  the Codex quota shared with a Pi session on another provider
#   F4  the provider forgotten at a restart
#
# Shape follows tools/lib/kimi-plan-quota-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: pi-plan-quota-mutations — $1 not found" >&2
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
  echo "FAIL: pi-plan-quota-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "pi-plan-quota-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/pi-plan-quota-mutations_test.sh" >&2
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

SWEEP_GO="core/application/services/routedaccountsweep.go"
POLL_GO="core/application/services/routedaccountpoll.go"
INHERIT_GO="core/application/services/quotainherit.go"
WIRING_GO="core/cmd/irrlichd/routedaccountapi_effects.go"
KEY_GO="core/adapters/outbound/routedkey/login.go"
METRICS_GO="core/adapters/outbound/metrics/adapter.go"
FITS_GO="core/domain/session/allowance_coverage.go"
LOGIN_GO="core/adapters/inbound/agents/pi/login.go"
PROVIDER_GO="core/adapters/inbound/agents/pi/provider.go"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"
KEY_PKG="./core/adapters/outbound/routedkey/"
PI_PKG="./core/adapters/inbound/agents/pi/"

# ── Phase 1 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "P1 binding by the adapter reddens the which-session test" \
  "$SWEEP_GO" \
  $'\t\tif st.Metrics == nil || st.Metrics.TranscriptProvider != s.account.key.ID {' \
  $'\t\tif st.Metrics == nil { // mutated: any Pi session (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedLogin_BindsByTheProviderTheTranscriptNames" \
  "want [\"/a-zai.jsonl\"]: another provider's session needs no key"

assert_go_test_goes_red \
  "P2 reading the login while its permission is pending reddens the permission test" \
  "$WIRING_GO" \
  $'\t\t\tGranted: granted(login.permission),' \
  $'\t\t\tGranted: func() bool { return true }, // mutated: pending counts as granted (#2396 fixture)' \
  "$DAEMON_PKG" \
  "TestPiPlanQuota_NothingIsReadBeforeItsOwnPermission" \
  "Pi's login was read before anyone granted zai-account-api-pi"

assert_go_test_goes_red \
  "P3 reading the login under Claude Code's permission reddens the permission test" \
  "$WIRING_GO" \
  $'\t\t\tGranted: granted(login.permission),' \
  $'\t\t\tGranted: granted(a.provider.permission), // mutated: the other row (#2396 fixture)' \
  "$DAEMON_PKG" \
  "TestPiPlanQuota_NothingIsReadBeforeItsOwnPermission" \
  "Pi's login was read before anyone granted kimi-account-api-pi"

assert_go_test_goes_red \
  "P4 asking one permission for both sources reddens the per-source test" \
  "$SWEEP_GO" \
  $'\t\tif !src.granted() {' \
  $'\t\tif !s.deps.Granted() { // mutated: one permission for every source (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedLogin_EachSourceNeedsItsOwnPermission" \
  "settings key granted: Pi's login was read = true, want false"

assert_go_test_goes_red \
  "P5 leaving the reading on a session that left the provider reddens its test" \
  "$SWEEP_GO" \
  $'\t\t\treturn keySource{granted: func() bool { return false }}, true' \
  $'\t\t\treturn keySource{}, false // mutated: nothing clears it (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedLogin_ASessionThatLeftTheProviderLosesTheReading" \
  'the session shows 99 after [], want nothing and no request'

assert_go_test_goes_red \
  "P6 keeping the last reading of a refused login reddens its test" \
  "$POLL_GO" \
  $'\tif p.ownLogin && !obs.RefusedAt.IsZero() {' \
  $'\tif false { // mutated: the last reading stays (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedLogin_ARefusedLoginTakesTheReadingAway" \
  'refused: Claude Code shows 10 and Pi 10, want 10 and nothing'

assert_go_test_goes_red \
  "P7 looking at the latest failure only reddens the refused-login test" \
  "$POLL_GO" \
  $'\tif p.ownLogin && !obs.RefusedAt.IsZero() {' \
  $'\tif p.ownLogin && obs.FailureReason == string(outbound.QuotaFailureAuthRejected) { // mutated (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedLogin_ARefusedLoginTakesTheReadingAway" \
  'a network failure after the refusal: Pi shows 10, want nothing'

# ── Phase 2 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "L1 accepting another host reddens the address test" \
  "$KEY_GO" \
  $' || !strings.EqualFold(u.Hostname(), p.Host)' \
  $' /* mutated: any host (#2396 fixture) */' \
  "$KEY_PKG" \
  "TestReader_ReadLogin_OnlyAtThePlansOwnAddress" \
  'https://proxy.example/api/coding/paas/v4: read, want login-is-used-at-an-address-that-is-not-the-plan-of-acme'

assert_go_test_goes_red \
  "L2 accepting any path of the host reddens the address test" \
  "$KEY_GO" \
  $'\t\tif strings.HasPrefix(below, plan) {' \
  $'\t\tif below != "" || plan == "" { // mutated: any path (#2396 fixture)' \
  "$KEY_PKG" \
  "TestReader_ReadLogin_OnlyAtThePlansOwnAddress" \
  'https://api.acme.test/api/paas/v4: read, want login-is-used-at-an-address-that-is-not-the-plan-of-acme'

assert_go_test_goes_red \
  "L3 overlooking a model's own address reddens the models.json test" \
  "$LOGIN_GO" \
  $'append([]modelSettings{provider.modelSettings}, provider.Models...)' \
  $'append([]modelSettings{provider.modelSettings}, provider.Models[:0]...) /* mutated (#2396 fixture) */' \
  "$PI_PKG" \
  "TestPlanLogin_AddressesFromModelsJSON" \
  "one of its models'"

assert_go_test_goes_red \
  "L4 taking a broken models.json for none reddens the models.json test" \
  "$LOGIN_GO" \
  $'&file) != nil {\n\t\treturn nil, reasonModelsFile\n' \
  $'&file) != nil {\n\t\treturn nil, nil // mutated: a broken file changes nothing (#2396 fixture)\n' \
  "$PI_PKG" \
  "TestPlanLogin_AddressesFromModelsJSON" \
  'does not parse: login'

assert_go_test_goes_red \
  "L5 overlooking a header that replaces the login reddens the models.json test" \
  "$LOGIN_GO" \
  $'\t\t\t\treturn nil, reasonOwnHeader' \
  $'\t\t\t\tcontinue // mutated: header not looked at (#2396 fixture)' \
  "$PI_PKG" \
  "TestPlanLogin_AddressesFromModelsJSON" \
  'a login of its own: login'

assert_go_test_goes_red \
  "L6 using an expired sign-in reddens the stored-entries test" \
  "$LOGIN_GO" \
  $' && float64(now.UnixMilli()) < entry.Expires:' \
  $' && !now.IsZero() /* mutated: its end not looked at (#2396 fixture) */ :' \
  "$PI_PKG" \
  "TestPlanLogin_StoredEntries" \
  'an expired sign-in: login'

assert_go_test_goes_red \
  "L7 taking a command for a key reddens the stored-entries test" \
  "$LOGIN_GO" \
  $'\tcase strings.HasPrefix(key, "!"), strings.ContainsFunc(key, func(r rune) bool { return r == \'$\' || r <= \' \' || r > \'~\' }):' \
  $'\tcase strings.ContainsFunc(key, func(r rune) bool { return r == \'$\' }): // mutated (#2396 fixture)' \
  "$PI_PKG" \
  "TestPlanLogin_StoredEntries" \
  'a command: login'

# ── Phase 3 ───────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "F1 letting a reading outlive its provider reddens the switch test" \
  "$FITS_GO" \
  $'\t\tif m.TranscriptProvider != "" && m.TranscriptProvider != snap.Provider {' \
  $'\t\tif false { // mutated: the provider not compared (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestSetProviderRateLimit_RefusesAReadingOfAProviderTheSessionLeft" \
  'the reading was written to a session that has left the provider'

assert_go_test_goes_red \
  "F2 keeping the stamp of the provider before reddens the switch test" \
  "$METRICS_GO" \
  $'own != nil && session.ReadingFits(own, result) {' \
  $'own != nil { // mutated: the old stamp stays (#2396 fixture)' \
  "$DAEMON_PKG" \
  "TestPiPlanQuota_TheReadingFollowsTheProvider" \
  'the reading zai, 300 min 1%, 10080 min 1%: not seen within 5s'

assert_go_test_goes_red \
  "F3 sharing the Codex quota with any Pi session reddens the inheritance test" \
  "$INHERIT_GO" \
  $'\t\t\tif !session.ReadingFits(d.snapshot, s.Metrics) {' \
  $'\t\t\tif false { // mutated: the transcript not asked (#2396 fixture)' \
  "$SERVICES_PKG" \
  "TestInheritRateLimits_PiOnAnotherProviderDoesNotShowTheCodexQuota" \
  'provider "zai": shows the Codex quota = true, want false'

assert_go_test_goes_red \
  "F4 losing the provider at a restart reddens the restart test" \
  "$PROVIDER_GO" \
  $'tailer.ParserLedger{Provider: p.provider}' \
  $'tailer.ParserLedger{} /* mutated (#2396 fixture) */' \
  "$PI_PKG" \
  "TestParser_TheProviderSurvivesARestartAndNotARewrite" \
  'after the restart the provider is "", want "zai"'

if [[ $fails -gt 0 ]]; then
  echo "pi-plan-quota-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "pi-plan-quota-mutations: ok"
