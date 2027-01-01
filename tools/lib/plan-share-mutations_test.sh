#!/usr/bin/env bash
# plan-share-mutations_test.sh — breaks the rules behind a subscription
# session's share of the plan's price (#2369) one at a time and requires the
# test that judges each to go red, for the expected reason:
#
#   - only a rise above the highest value of the window counts, once
#   - a share belongs to one account
#   - a rise is split by the cost each session added since the last split
#   - time and sessions without a priced share keep the API token price
#   - a share reaches the cost log, and only this machine may set a price
#
# The two clients choose between the figures the daemon sends. Their rule is
# held by platforms/web/snapshots/planCostCases.json, which planCost.test.js and
# PlanCostTests.swift both read, and not from here: this suite needs only go and
# git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

# A missing tool is a hard failure, not a skip — exiting 0 here would read as
# a PASS to preflight's shell_lib_tests, so the gate would go green having
# asserted nothing.
need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: plan-share-mutations — $tool not found" >&2
    exit 1
  fi
  return 0
}

# Indents captured output so it reads as a quoted block under its FAIL line.
quote_output() {
  sed 's/^/      | /'
  return 0
}
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: plan-share-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# mutate.sh refuses (exit 4) against an already-dirty tree, because its
# post-restore emptiness check could prove nothing then.
#
# A DIRTY TREE MUST NOT SILENTLY PASS: this suite's runner (shell-lib-suite.sh)
# judges a script by its EXIT STATUS and reads exit 0 as a pass, so an
# `exit 0` here would make "the guard was verified" and "the guard could not
# be checked at all" produce byte-identical results at the gate. So it is a
# HARD FAILURE wherever the answer is load-bearing (CI, and any caller that
# sets MUTATION_FIXTURES_STRICT=1), and a loud, non-silent skip on a
# developer's dirty worktree, where failing would only train people to delete
# the fixture.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "plan-share-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/plan-share-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkg> <run-regex> <want-in-output>
#
# Applies one mutation and requires the named Go test to FAIL under it, AND
# to fail for the right reason. Both halves matter: a mutation that leaves
# the test green means the guard does not reach what it claims to protect,
# and a mutation that goes red because the package no longer COMPILES (or,
# for the panic case below, produces the wrong panic) would otherwise read
# as success.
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
    echo "FAIL: $label — the mutation broke the BUILD rather than the guard. A fixture that"
    echo "      cannot compile proves nothing about the behavior it is meant to exercise."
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

# ── The highest value of a window counts once ──
assert_go_test_goes_red \
  'a value below the highest one is not taken as the new level' \
  'core/domain/session/plan_usage.go' \
  '} else if next.UsedPercent-counted < minPlanRise {' \
  '} else if next.UsedPercent == counted {' \
  ./core/domain/session TestPlanWindowAdvance \
  'a_lower_value_is_ignored_and_not_counted_again'
assert_go_test_goes_red \
  'a reading served again or sampled earlier is ignored' \
  'core/domain/session/plan_usage.go' \
  'if next.SampledAt <= w.SampledAt {' \
  'if next.SampledAt < 0 {' \
  ./core/domain/session TestPlanWindowAdvance \
  'an_older_reading_is_ignored,_higher_or_not'
assert_go_test_goes_red \
  'a new window counts from 0' \
  'core/domain/session/plan_usage.go' \
  $'\t\tcounted = 0\n' \
  $'\t\tcounted = min(counted, next.UsedPercent)\n' \
  ./core/domain/session TestPlanWindowAdvance \
  'after_a_reset_the_whole_new_value_counts'
assert_go_test_goes_red \
  'a shifting reset time is the same window' \
  'core/domain/session/plan_usage.go' \
  'if moved >= half {' \
  'if moved > 0 {' \
  ./core/domain/session TestPlanWindowAdvance \
  'a_jittering_reset_time_is_the_same_window'
assert_go_test_goes_red \
  'only the longest window counts' \
  'core/domain/session/plan_usage.go' \
  '|| w.WindowMinutes <= longest.Minutes {' \
  '|| (longest.Minutes > 0 && w.WindowMinutes >= longest.Minutes) {' \
  ./core/domain/session TestPlanWindowOf_LongestSubscriptionAllowance \
  '--- FAIL: TestPlanWindowOf_LongestSubscriptionAllowance'
assert_go_test_goes_red \
  'a monthly window is worth one month' \
  'core/domain/session/plan_usage.go' \
  'if w.Minutes >= fullMonthMinutes {' \
  'if w.Minutes > minutesPerMonth {' \
  ./core/domain/session TestPlanWindowAdvance \
  '1%_of_a_monthly_window_is_$1.00'

# ── One account ──
assert_go_test_goes_red \
  'two accounts of one provider stay apart' \
  'core/application/services/plan_usage.go' \
  $'a := t.accounts[account]\n\tif a == nil {\n\t\ta = &planAccount{costs' \
  $'account.Ref = ""\n\ta := t.accounts[account]\n\tif a == nil {\n\t\ta = &planAccount{costs' \
  ./core/application/services TestPlanUsage_TwoAccountsNeverMix \
  '--- FAIL: TestPlanUsage_TwoAccountsNeverMix'
assert_go_test_goes_red \
  'a reading confirmed for another login does not count' \
  'core/application/services/plan_usage.go' \
  'if !ok || (session.PlanAccount{Provider: rl.Provider, Ref: rl.ConfirmedAccountRef}) != account {' \
  'if !ok || rl.Provider != account.Provider {' \
  ./core/application/services TestPlanUsage_IgnoresAnUnconfirmedReading \
  'share of s1 = 0.2, want 0'
assert_go_test_goes_red \
  'a cost row names the account, not only the provider' \
  'core/domain/session/plan_usage.go' \
  'return a.Provider + "/" + a.Ref' \
  'return a.Provider' \
  ./core/adapters/outbound/filesystem TestRecordSnapshot_WritesANewShareAtOnce \
  'row account = "anthropic"'

# ── The split ──
assert_go_test_goes_red \
  'the cost each session added is its weight' \
  'core/domain/session/plan_usage.go' \
  'parts[id] = share * c / total' \
  'parts[id] = share * (c - c + 1) / float64(len(costs))' \
  ./core/application/services TestPlanUsage_TwoSessionsOfOneAccountSplitARise \
  '--- FAIL: TestPlanUsage_TwoSessionsOfOneAccountSplitARise'
assert_go_test_goes_red \
  'a split starts the weights anew' \
  'core/application/services/plan_usage.go' \
  $'\ta.rises = nil\n\tclear(a.costs)\n' \
  $'\ta.rises = nil\n' \
  ./core/application/services TestPlanUsage_TwoSessionsOfOneAccountSplitARise \
  '--- FAIL: TestPlanUsage_TwoSessionsOfOneAccountSplitARise'
assert_go_test_goes_red \
  'what a session adds after its cost fell still weighs' \
  'core/application/services/plan_usage.go' \
  'if cost > 0 {' \
  'if cost > s.cost {' \
  ./core/application/services TestPlanUsage_CostAddedAfterAFallWeighs \
  'share of s1 = 0.01, want 0.02'
assert_go_test_goes_red \
  'a rise nobody worked for is given up after the grace time' \
  'core/application/services/plan_usage.go' \
  'return now.Sub(r.at) > planRiseGrace' \
  'return now.Sub(r.at) > 10*planRiseGrace' \
  ./core/application/services TestPlanUsage_RiseWaitsForALateTranscript \
  'share of s1 = 0.02, want 0'

# ── The fallback to the API token price ──
assert_go_test_goes_red \
  'time without a priced share keeps the API token price' \
  'core/adapters/outbound/filesystem/cost_timeframes.go' \
  $'\tadded := r.Cost - m.cost\n' \
  $'\tadded := 0.0\n' \
  ./core/adapters/outbound/filesystem TestPlanBasis_MixesRowsWithAndWithoutAShare \
  'plan total ='
assert_go_test_goes_red \
  'a session without a priced share costs the same on both bases' \
  'core/adapters/outbound/filesystem/cost_timeframes.go' \
  'case s.meter.priced:' \
  'case s.meter.seen:' \
  ./core/adapters/outbound/filesystem TestPlanBasis_LeavesAPISessionsAlone \
  'differ from API costs'
assert_go_test_goes_red \
  'a group without a share yet is 0, not a missing price' \
  'core/cmd/irrlichd/handlers.go' \
  'g.PlanCosts = planGroupCosts(g, costs.PlanByProject)' \
  'g.PlanCosts = groupCosts(g, costs.PlanByProject)' \
  ./core/cmd/irrlichd TestAttachGroupCosts_ZeroShareIsNotAMissingPrice \
  '--- FAIL: TestAttachGroupCosts_ZeroShareIsNotAMissingPrice'
assert_go_test_goes_red \
  'history stays on the API token price unless asked' \
  'core/cmd/irrlichd/history_request.go' \
  $'\t\tPlanBasis:     planBasis,\n' \
  $'\t\tPlanBasis:     planBasis || true,\n' \
  ./core/cmd/irrlichd TestHistory_CostBasis \
  'changed with a price set'

# ── Storing it, and who may set a price ──
assert_go_test_goes_red \
  'a new share is written inside the write interval' \
  'core/adapters/outbound/filesystem/cost_tracker.go' \
  'if !hasPrev || !prev.samePlanUsage(row) {' \
  'if !hasPrev {' \
  ./core/adapters/outbound/filesystem TestRecordSnapshot_WritesANewShareAtOnce \
  'shares written ='
assert_go_test_goes_red \
  'the share of an ended session is written' \
  'core/application/services/session_detector_plan_usage.go' \
  '} else if d.costTracker != nil {' \
  '} else if d.costTracker == nil {' \
  ./core/application/services TestDetector_WritesTheShareOfAnEndedSession \
  'plan total = 1, want 4'
assert_go_test_goes_red \
  'another machine cannot set a price' \
  'core/cmd/irrlichd/plan_prices.go' \
  'mux.HandleFunc("PUT /api/v1/plan-prices", localhostOnly(func(w http.ResponseWriter, r *http.Request) {' \
  'mux.HandleFunc("PUT /api/v1/plan-prices", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {' \
  ./core/cmd/irrlichd TestPlanPrices_Refusals \
  'another machine: status 200, want 403'
assert_go_test_goes_red \
  'another website cannot set a price' \
  'core/cmd/irrlichd/plan_prices.go' \
  'if httputil.IsCrossOriginBrowserRequest(r) {' \
  'if httputil.IsCrossOriginBrowserRequest(r) && r.Body == nil {' \
  ./core/cmd/irrlichd TestPlanPrices_Refusals \
  'another site: status 200, want 403'

if [[ $fails -gt 0 ]]; then
  echo "plan-share-mutations: $fails FAILED"
  exit 1
fi
echo "plan-share-mutations: ALL PASS"
