#!/usr/bin/env bash
# deepseek-balance-sweep-mutations_test.sh — the committed mutation fixtures
# for issue #2009: the DeepSeek prepaid balance reaching a session through the
# routed-account sweep. A guard a change ADDS has no "before the fix" to run
# red (docs/testing-philosophy.md), so each one is broken on purpose here and
# its target test must go red with its own message.
#
#   D1  the grant read once per sweep instead of before every key read
#   D2  the poll keyed provider-wide instead of by credential
#   D3a session.BalanceCovers bypassed
#   D3b the balance scoped to the session's key instead of the key it was
#       fetched with, which makes BalanceCovers compare a key with itself
#   D4  the route matched by substring instead of exact hostname
#   D5  the key used after its settings file stopped naming api.deepseek.com
#   D6  an old key's balance left on the session after a key change
#   D7  a failed first poll published as an observed zero
#   D8  a two-currency refusal swallowed by an earlier failure streak
#   D9  the first of two currencies shown instead of refusing both
#   D10a the DeepSeek consent row's revoke wired to Z.ai's
#   D10b the DeepSeek effects declared under another billing provider
#
# The guards themselves are provider-neutral (routedkey, routedaccount*.go),
# so tools/lib/zai-coding-plan-mutations_test.sh breaks some of the same lines
# and requires Z.ai's tests to go red. The currency, the observed zero and
# BalanceCovers' own rules have their fixtures in
# deepseekaccountapi-*-mutations_test.sh and balance-coverage-*-mutations_test.sh.
#
# Shape follows tools/lib/zai-coding-plan-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: deepseek-balance-sweep-mutations — $1 not found" >&2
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
  echo "FAIL: deepseek-balance-sweep-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "deepseek-balance-sweep-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/deepseek-balance-sweep-mutations_test.sh" >&2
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

KEY_GO="core/adapters/outbound/routedkey/routedkey.go"
POLL_GO="core/application/services/routedaccountpoll.go"
SWEEP_GO="core/application/services/routedaccountsweep.go"
PARSER_GO="core/adapters/outbound/deepseekaccountapi/parser.go"
DEEPSEEK_PKG="./core/adapters/outbound/deepseekaccountapi/"
SERVICES_PKG="./core/application/services/"
CATALOG_GO="core/cmd/irrlichd/consentcatalog.go"
EFFECTS_GO="core/cmd/irrlichd/deepseekaccountapi_effects.go"
DAEMON_PKG="./core/cmd/irrlichd/"

assert_go_test_goes_red \
  "D1 reading the grant once per sweep reddens the revoke-mid-sweep test" \
  "$SWEEP_GO" \
  $'\tfor _, st := range sessions {\n\t\tif ctx.Err() != nil {\n\t\t\treturn\n\t\t}\n\t\tsrc, bound := s.binding(st)\n\t\tif !bound {\n\t\t\tcontinue\n\t\t}\n\t\tseen[st.SessionID] = true\n\t\tlisted := listedProviderSnapshot(st, s.account.key.ID)\n\t\t// Read live for every session, immediately before its key read: a\n\t\t// fetch can block for the transport timeout, and a revoke that lands\n\t\t// meanwhile must stop the next key read, not the next sweep\'s\n\t\t// (#2161 review; TestZaiAccountSweep_RevokeMidSweepStopsTheNextKeyRead\n\t\t// was seen red against a once-per-sweep read).\n\t\tif !src.granted() {' \
  $'\tgrantedOnce := s.deps.Granted() // mutated: grant read once per sweep (#2009 fixture)\n\tfor _, st := range sessions {\n\t\tif ctx.Err() != nil {\n\t\t\treturn\n\t\t}\n\t\tsrc, bound := s.binding(st)\n\t\tif !bound {\n\t\t\tcontinue\n\t\t}\n\t\tseen[st.SessionID] = true\n\t\tlisted := listedProviderSnapshot(st, s.account.key.ID)\n\t\tif !grantedOnce {' \
  "$SERVICES_PKG" \
  "TestDeepSeekAccountSweep_RevokeMidSweepStopsTheNextKeyRead" \
  'the second session'"'"'s key was read after the permission was revoked'

assert_go_test_goes_red \
  "D2 keying the poll provider-wide reddens the different-keys test" \
  "$POLL_GO" \
  $'\t\tAccount:  "credential:" + fingerprint,' \
  $'\t\tAccount:  "provider-wide", // mutated: one key for every credential (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestDeepSeekAccountSweep_DifferentKeysNeverShareABalance" \
  'want one per key: two keys are two polls'

assert_go_test_goes_red \
  "D3a bypassing BalanceCovers reddens the fetched-with-another-key test" \
  "$SWEEP_GO" \
  $'\tif !session.BalanceCovers(r.snapshot, use) {' \
  $'\tif false && !session.BalanceCovers(r.snapshot, use) { // mutated: any balance attached (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedAccountSweep_BalanceFetchedWithAnotherKeyIsNeverAttached" \
  'the balance of another key was attached to this session'

assert_go_test_goes_red \
  "D3a bypassing BalanceCovers reddens the own-credits test" \
  "$SWEEP_GO" \
  $'\tif !session.BalanceCovers(r.snapshot, use) {' \
  $'\tif false && !session.BalanceCovers(r.snapshot, use) { // mutated: any balance attached (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedAccountSweep_AttachesOnlyTheProvidersOwnCredits" \
  'arrangement "byok": balance attached = true, want false'

assert_go_test_goes_red \
  "D3b scoping the balance to the session's own key reddens the fetched-with-another-key test" \
  "$POLL_GO" \
  $'\t\tsnap.QuotaID = obs.CredentialRef' \
  $'\t\tsnap.QuotaID = p.cred.Ref() // mutated: both sides from one key (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedAccountSweep_BalanceFetchedWithAnotherKeyIsNeverAttached" \
  'the balance of another key was attached to this session'

assert_go_test_goes_red \
  "D4 matching the route by substring reddens the exact-host test" \
  "$KEY_GO" \
  $'\treturn strings.EqualFold(u.Hostname(), p.Host)' \
  $'\treturn strings.Contains(u.String(), p.Host) // mutated: substring match (#2009 fixture)' \
  "$DEEPSEEK_PKG" \
  "TestKeyProvider_RoutesOnlyDeepSeeksHost" \
  'Routes("https://api.deepseek.com.example.com/anthropic") = true, want false'

assert_go_test_goes_red \
  "D5 dropping the route-file host re-check reddens the still-routes-to-DeepSeek test" \
  "$KEY_GO" \
  $'\tif !r.provider.Routes(env[keyBaseURL]) {' \
  $'\tif false { // mutated: key used whatever the file now routes to (#2009 fixture)' \
  "$DEEPSEEK_PKG" \
  "TestKey_UsedOnlyWhileTheFileRoutesToDeepSeek" \
  'file now names https://openrouter.ai/api: err = <nil>, want settings-file-no-longer-routes-to-deepseek and no key'

assert_go_test_goes_red \
  "D6 keeping a balance the poller has none for reddens the key-change test" \
  "$SWEEP_GO" \
  $'\tcase listed != nil:' \
  $'\tcase listed != nil && false: // mutated: old reading kept (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestDeepSeekAccountSweep_KeyChangeClearsTheOldKeysBalance" \
  'the old key'"'"'s balance is still shown after the key changed'

# The manufactured zero carries every stamp BalanceCovers asks for, so the
# test has to catch the zero itself.
assert_go_test_goes_red \
  "D7 publishing a failed first poll as zero reddens the publishes-nothing test" \
  "$POLL_GO" \
  $'\tif !obs.HasValue {\n\t\treturn nil, err\n\t}' \
  $'\tif !obs.HasValue { // mutated: a failure published as an observed zero (#2009 fixture)\n\t\treturn &session.RateLimitSnapshot{Provider: p.account.key.ID, AttributionQuality: session.AttributionQualityConfirmed,\n\t\t\tQuotaScope: session.BalanceScopeAPIKey, QuotaID: p.cred.Ref(),\n\t\t\tCredits: &session.CreditsSnapshot{BalanceObserved: true}}, err\n\t}' \
  "$SERVICES_PKG" \
  "TestDeepSeekAccountSweep_FailedFirstPollPublishesNothing" \
  'a failed first poll published'

assert_go_test_goes_red \
  "D8 folding a refusal into the failure streak before it reddens the refusal-is-named test" \
  "$SWEEP_GO" \
  $'\tcase errors.Is(err, errResponseRefused):' \
  $'\tcase false && errors.Is(err, errResponseRefused): // mutated: one streak for every cause (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestDeepSeekAccountSweep_RefusalIsNamedInsideAFailureStreak" \
  'the refusal was logged 0 time(s) after a network failure, want 1'

assert_go_test_goes_red \
  "D9 showing the first of two currencies reddens the two-currencies test" \
  "$PARSER_GO" \
  $'\tdefault:\n\t\treturn session.RateLimitSnapshot{}, ErrMultipleCurrencies' \
  $'\tdefault: // mutated: the first currency stands for all (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestDeepSeekAccountSweep_TwoCurrenciesShowNothingAndAreLoggedOnce" \
  'a balance in two currencies left'

assert_go_test_goes_red \
  "D10a wiring the DeepSeek row's revoke to Z.ai reddens the own-provider-only test" \
  "$CATALOG_GO" \
  $'\t\tcatalog = append(catalog, api.provider.declarations(api.Start, api.Stop)...)' \
  $'\t\tcatalog = append(catalog, api.provider.declarations(api.Start, fx.RoutedAccounts[0].Stop)...) // mutated: Z.ai\'s revoke on every row (#2009 fixture)' \
  "$DAEMON_PKG" \
  "TestRoutedAccountAPI_StopRevokesItsOwnProviderOnly" \
  'after revoking deepseek-account-api, deepseek-account-api: fetches = 1, want 2'

# Host and Package stay DeepSeek's, so only the revoke can tell.
assert_go_test_goes_red \
  "D10b declaring the DeepSeek effects under Z.ai's id reddens the own-provider-only test" \
  "$EFFECTS_GO" \
  $'\tkey:          deepseekaccountapi.KeyProvider,' \
  $'\tkey:          routedkey.Provider{ID: "zai", Package: "deepseekaccountapi", Host: deepseekaccountapi.Host}, // mutated (#2009 fixture)' \
  "$DAEMON_PKG" \
  "TestRoutedAccountAPI_StopRevokesItsOwnProviderOnly" \
  'after revoking deepseek-account-api, deepseek-account-api: fetches = 1, want 2'

if [[ $fails -gt 0 ]]; then
  echo "deepseek-balance-sweep-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "deepseek-balance-sweep-mutations: ok"
