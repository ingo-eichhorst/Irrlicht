#!/usr/bin/env bash
# openrouter-balance-mutations_test.sh — the committed mutation fixtures for
# OpenRouter's prepaid credits (issue #2009) and for the one table that drives
# every routed provider. A guard a change ADDS has no "before the fix" to run
# red (docs/testing-philosophy.md), so each one is broken on purpose here and
# its target test must go red with its own message.
#
#   O1  a key with BYOK usage treated as paying from OpenRouter's credits
#   O2  an absent byok_usage read as 0
#   O3  an unknown amount published as unlimited
#   O4  the loosest bound shown instead of the tightest
#   O5  the reading named after the credits whichever bound it shows
#   O6  an unknown amount folded into an observed zero
#   O7  a negative balance clamped to 0
#   O8  a refused /credits marked as a retrieval failure
#   O9  the route matched by substring instead of exact hostname
#   O10a an identifying field let through the parser
#   O10b an identifying field let through the redaction
#   O11 the budget ignored
#   O12 a tie decided for the later bound
#   O13 a failed /credits request left off the reading
#   O14 /credits not asked while /key fails
#   O15 one key's arrangement vouching for another key's credits
#   O16 a permission that goes away during a request leaving a stale balance
#   O17 a standing refusal forgotten when a later request fails otherwise
#   O18 an incomplete reading sharing its log streak with a refused one
#   O19 a refusal of /credits outliving its next success
#   R1  a declared provider left out of the sweeps that are built
#   R2  a declared provider left out of the sweeps that main.go starts
#   R3  a provider package missing from the table
#
# The shared key reader, poll key and BalanceCovers have their own rows in
# deepseek-balance-sweep-, zai-coding-plan- and balance-coverage-*-mutations.
# Shape follows deepseek-balance-sweep-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: openrouter-balance-mutations — $1 not found" >&2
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
  echo "FAIL: openrouter-balance-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "openrouter-balance-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/openrouter-balance-mutations_test.sh" >&2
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
PARSER_GO="core/adapters/outbound/openrouteraccountapi/parser.go"
REDACT_GO="core/adapters/outbound/openrouteraccountapi/redact.go"
SWEEP_GO="core/application/services/openrouteraccountsweep.go"
POLL_GO="core/application/services/routedaccountpoll.go"
SHARED_SWEEP_GO="core/application/services/routedaccountsweep.go"
POLLER_GO="core/application/services/accountpoller_outcome.go"
TABLE_GO="core/cmd/irrlichd/routedaccountapi_effects.go"
MAIN_GO="core/cmd/irrlichd/main.go"
OPENROUTER_PKG="./core/adapters/outbound/openrouteraccountapi/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"
TABLE="TestOpenRouterAccountSweep_Combinations"

assert_go_test_goes_red \
  "O1 a BYOK key treated as provider-credits" \
  "$PARSER_GO" \
  $'\tcase k.byokUsage.value == 0:' \
  $'\tcase k.byokUsage.value >= 0: // mutated: BYOK usage ignored (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^a_key_with_BYOK_usage\$" \
  'the session shows OpenRouter budget'

assert_go_test_goes_red \
  "O2 an absent byok_usage read as 0" \
  "$PARSER_GO" \
  $'\tcase !k.byokUsage.known || k.byokUsage.value < 0:' \
  $'\tcase k.byokUsage.value < 0: // mutated: absent is zero (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^byok_usage_is_absent\$" \
  'the session shows OpenRouter key limit'

assert_go_test_goes_red \
  "O3 an unknown amount published as unlimited" \
  "$PARSER_GO" \
  $'\tcredits := &session.CreditsSnapshot{}' \
  $'\tcredits := &session.CreditsSnapshot{Unlimited: !known} // mutated: no limit is unlimited (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^no_limit_and_no_budget,_credits_refused\$" \
  'the reading says unlimited'

assert_go_test_goes_red \
  "O4 the loosest bound shown" \
  "$PARSER_GO" \
  $'\t\tif b.Remaining < tightest.Remaining {' \
  $'\t\tif b.Remaining > tightest.Remaining { // mutated: the loosest (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^a_budget_tighter_than_the_key_limit\$" \
  'balance = 74.75, want 17.5'

assert_go_test_goes_red \
  "O5 the reading named after the wrong bound" \
  "$PARSER_GO" \
  $'\t\tproduct = bound.Product' \
  $'\t\tproduct = ProductCredits // mutated: always the credits (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^a_budget_tighter_than_the_key_limit\$" \
  'product = "OpenRouter credits", want "OpenRouter budget"'

assert_go_test_goes_red \
  "O6 an unknown amount folded into zero" \
  "$PARSER_GO" \
  $'\tif known {\n\t\tproduct = bound.Product' \
  $'\tif true { // mutated: unknown is zero (#2009 fixture)\n\t\tproduct = bound.Product' \
  "$SERVICES_PKG" \
  "$TABLE/^no_limit_and_no_budget,_credits_refused\$" \
  'balance observed = true, want false'

assert_go_test_goes_red \
  "O7 a negative balance clamped to 0" \
  "$PARSER_GO" \
  $'\treturn Bound{ProductCredits, left}, nil' \
  $'\treturn Bound{ProductCredits, max(0, left)}, nil // mutated: clamped (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^overspent_credits_stay_negative\$" \
  'balance = 0, want -4.25'

assert_go_test_goes_red \
  "O8 a refused /credits marked as a retrieval failure" \
  "$SWEEP_GO" \
  $'\t\tcreditsFailure = ""' \
  $'\t\tcreditsFailure = creditsObs.FailureReason // mutated: the refusal is a failure (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^key_limit_known,_credits_refused\$" \
  'retrieval failure = "auth_rejected", want ""'

assert_go_test_goes_red \
  "O9 the route matched by substring" \
  "$KEY_GO" \
  $'\treturn strings.EqualFold(u.Hostname(), p.Host)' \
  $'\treturn strings.Contains(u.String(), p.Host) // mutated: substring match (#2009 fixture)' \
  "$OPENROUTER_PKG" \
  "TestKeyProvider_RoutesOnlyOpenRoutersHost" \
  'Routes("https://openrouter.ai.example.com/api") = true, want false'

# The key's label becomes the name of the budget, as a leaked field would reach
# the session.
assert_go_test_goes_red \
  "O10a an identifying field let through the parser" \
  "$PARSER_GO" \
  $'\t\t\tEffectiveBudget effectiveBudget `json:"effective_budget"`\n\t\t} `json:"data"`\n\t}\n\tif err := json.Unmarshal(body, &resp); err != nil || resp.Data == nil {\n\t\treturn Key{}, ErrUnreadableKey\n\t}\n\tkey := Key{byokUsage: resp.Data.ByokUsage}\n\tif resp.Data.Limit.known && resp.Data.LimitRemaining.known {\n\t\tkey.Bounds = append(key.Bounds, Bound{ProductKeyLimit, resp.Data.LimitRemaining.value})\n\t}\n\tif budget := resp.Data.EffectiveBudget; budget.remaining.known {\n\t\tkey.Bounds = append(key.Bounds, Bound{budget.product(), budget.remaining.value})' \
  $'\t\t\tEffectiveBudget effectiveBudget `json:"effective_budget"`\n\t\t\tLabel string `json:"label"` // mutated: label kept (#2009 fixture)\n\t\t} `json:"data"`\n\t}\n\tif err := json.Unmarshal(body, &resp); err != nil || resp.Data == nil {\n\t\treturn Key{}, ErrUnreadableKey\n\t}\n\tkey := Key{byokUsage: resp.Data.ByokUsage}\n\tif resp.Data.Limit.known && resp.Data.LimitRemaining.known {\n\t\tkey.Bounds = append(key.Bounds, Bound{ProductKeyLimit, resp.Data.LimitRemaining.value})\n\t}\n\tif budget := resp.Data.EffectiveBudget; budget.remaining.known {\n\t\tkey.Bounds = append(key.Bounds, Bound{resp.Data.Label, budget.remaining.value})' \
  "$DAEMON_PKG" \
  "TestOpenRouterAccountAPI_ReadingReachesTheSessionJSON" \
  'the stored session names who owns the key'

assert_go_test_goes_red \
  "O10b an identifying field let through the redaction" \
  "$REDACT_GO" \
  $'\t\t\tLimit              scalar         `json:"limit,omitempty"`' \
  $'\t\t\tLabel json.RawMessage `json:"label,omitempty"` // mutated (#2009 fixture)\n\t\t\tLimit              scalar         `json:"limit,omitempty"`' \
  "$OPENROUTER_PKG" \
  "TestRedact_DropsEverythingIdentifying" \
  'the redacted response still carries "label"'

assert_go_test_goes_red \
  "O11 the budget ignored, in the table" \
  "$PARSER_GO" \
  $'budget.remaining.known {' \
  $'budget.remaining.known && false { // mutated: no budget (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^a_budget_tighter_than_the_key_limit\$" \
  'balance = 74.5, want 17.5'

assert_go_test_goes_red \
  "O11 the budget ignored, in the documented example" \
  "$PARSER_GO" \
  $'budget.remaining.known {' \
  $'budget.remaining.known && false { // mutated: no budget (#2009 fixture)' \
  "$OPENROUTER_PKG" \
  "TestParseKey_DocumentedExampleGivesBothBoundsAndNoArrangement" \
  'bounds = [{Product:OpenRouter key limit Remaining:74.5}], want'

assert_go_test_goes_red \
  "O12 a tie decided for the later bound" \
  "$PARSER_GO" \
  $'\t\tif b.Remaining < tightest.Remaining {' \
  $'\t\tif b.Remaining <= tightest.Remaining { // mutated: ties flip (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^a_tie_of_all_three_names_the_key_limit\$" \
  'product = "OpenRouter credits", want "OpenRouter key limit"'

assert_go_test_goes_red \
  "O13 a failed /credits request left off the reading" \
  "$SWEEP_GO" \
  $'\t\tsnap.RetrievalFailure, snap.LastAttemptAt = creditsFailure, creditsObs.LastAttempt.Unix()' \
  $'\t\tsnap.LastAttemptAt = creditsObs.LastAttempt.Unix() // mutated: not marked (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^credits_never_read,_key_limit_known\$" \
  'retrieval failure = "", want "network"'

assert_go_test_goes_red \
  "O14 /credits not asked while /key fails" \
  "$SWEEP_GO" \
  $'\t// Polled whatever /key answered:' \
  $'\tif keyErr != nil && !keyObs.HasValue { // mutated: one failure stops both (#2009 fixture)\n\t\treturn routedReading{}, keyErr\n\t}\n\t// Polled whatever /key answered:' \
  "$SERVICES_PKG" \
  "TestOpenRouterAccountSweep_AFailingEndpointKeepsTheOthersCacheAndItsOwnBackoff" \
  'openrouter-account-api-key down: requests = map[openrouter-account-api-key:2], want 2 to it and 1 to openrouter-account-api-credits'

assert_go_test_goes_red \
  "O15 one key vouching for the credits of another" \
  "$SWEEP_GO" \
  $'\tif creditsObs.HasValue && creditsObs.CredentialRef != keyObs.CredentialRef {' \
  $'\tif false { // mutated: the two keys are not compared (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestOpenRouterAccountSweep_CreditsReadWithAnotherKeyAreNeverAttached" \
  'the credits of another key were attached to this session'

assert_go_test_goes_red \
  "O16 a revoke during a request leaving a stale balance" \
  "$POLL_GO" \
  $'\tif errors.Is(err, errNotGranted) || errors.Is(err, errRevokedBeforePublish) {' \
  $'\tif errors.Is(err, errNotGranted) { // mutated: a revoke during the request ignored (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestRoutedAccountSweep_RevokeDuringTheRequestShowsNoStaleBalance" \
  'a balance of 5 is still shown after the permission went away'

assert_go_test_goes_red \
  "O17 a refusal forgotten when the next request fails otherwise" \
  "$POLLER_GO" \
  $'\t\te.obs.FailureReason = string(reason)' \
  $'\t\te.obs.FailureReason = string(reason)\n\t\te.obs.RefusedAt = time.Time{} // mutated: only the last failure counts (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^credits_refused_earlier,_then_the_request_fails,_key_limit_known\$" \
  'retrieval failure = "network", want ""'

assert_go_test_goes_red \
  "O17 a refusal forgotten when the key is revoked later" \
  "$POLLER_GO" \
  $'\t\te.obs.FailureReason = string(reason)' \
  $'\t\te.obs.FailureReason = string(reason)\n\t\te.obs.RefusedAt = time.Time{} // mutated: only the last failure counts (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^credits_read,_then_refused,_then_the_key_is_revoked\$" \
  'balance = 4.25, want 80'

assert_go_test_goes_red \
  "O18 an incomplete reading sharing its log streak with a refused one" \
  "$SHARED_SWEEP_GO" \
  $'\t\tkind = failureIncomplete' \
  $'\t\tkind = failureRefused // mutated: one streak for both (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^a_key_of_unknown_amount_starts_to_use_BYOK\$" \
  'logged [], want one line with'

assert_go_test_goes_red \
  "O19 a refusal outliving the next success, credits the tightest" \
  "$POLLER_GO" \
  $'e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef}' \
  $'e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef, RefusedAt: e.obs.RefusedAt} // mutated: a success does not end the refusal (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^credits_refused,_then_answered_again,_they_are_the_tightest\$" \
  'balance = 74.5, want 4.25'

assert_go_test_goes_red \
  "O19 a refusal outliving the next success, nothing else known" \
  "$POLLER_GO" \
  $'e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef}' \
  $'e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef, RefusedAt: e.obs.RefusedAt} // mutated: a success does not end the refusal (#2009 fixture)' \
  "$SERVICES_PKG" \
  "$TABLE/^credits_refused,_then_answered_again,_nothing_else_known\$" \
  'balance = 0, want 74.75'

assert_go_test_goes_red \
  "O19 a refusal outliving the next success, in the poller" \
  "$POLLER_GO" \
  $'e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef}' \
  $'e.obs = Observation{HasValue: true, Body: body, FetchedAt: now, LastAttempt: now, CredentialRef: inflight.credentialRef, RefusedAt: e.obs.RefusedAt} // mutated: a success does not end the refusal (#2009 fixture)' \
  "$SERVICES_PKG" \
  "TestAccountPoller_SuccessEndsARefusal" \
  'RefusedAt after a success = 2026-01-01 00:00:00 +0000 UTC, want 0001-01-01 00:00:00 +0000 UTC'

assert_go_test_goes_red \
  "R1 a declared provider left out of the sweeps that are built" \
  "$TABLE_GO" \
  $'\tfor _, api := range apis {\n\t\tsweepers = append' \
  $'\tfor _, api := range apis[:len(apis)-1] { // mutated: the last provider is not swept (#2009 fixture)\n\t\tsweepers = append' \
  "$DAEMON_PKG" \
  "TestRoutedAccountProviders_EachHasItsRowAndItsSweep" \
  'openrouter-account-api is declared, but no sweep polls openrouter.ai'

assert_go_test_goes_red \
  "R2 a declared provider left out of the sweeps main.go starts" \
  "$MAIN_GO" \
  $'routedAccountSweepers(routedAPIs, detector' \
  $'routedAccountSweepers(routedAPIs[:len(routedAPIs)-1], detector' \
  "$DAEMON_PKG" \
  "TestDaemonStartupSmoke/ask" \
  'the openrouter-account-api consent row is offered, but no sweep runs'

assert_go_test_goes_red \
  "R3 a provider package missing from the table" \
  "$TABLE_GO" \
  $'\tdeepSeekAccountProvider,\n\topenRouterAccountProvider,' \
  $'\tdeepSeekAccountProvider, // mutated: OpenRouter not listed (#2009 fixture)' \
  "$DAEMON_PKG" \
  "TestRoutedAccountProviders_ListEveryPackageThatDeclaresOne" \
  'openrouteraccountapi declares a routed provider that routedAccountProviders does not list'

if [[ $fails -gt 0 ]]; then
  echo "openrouter-balance-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "openrouter-balance-mutations: ok"
