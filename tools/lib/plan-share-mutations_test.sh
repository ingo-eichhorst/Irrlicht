#!/usr/bin/env bash
# plan-share-mutations_test.sh — breaks the rules behind a subscription
# session's share of the plan's price (#2369) one at a time and requires the
# test that judges each to go red, for the expected reason:
#
#   - only a rise above the highest value of the window counts, once
#   - a share belongs to one account, and only to sessions that its plan pays for
#   - a rise is split by the cost each session added since the last split
#   - time and sessions without a priced share keep the API token price, and the
#     row, the yield chart and the totals say the same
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
  'a reading sampled earlier is ignored' \
  'core/domain/session/plan_usage.go' \
  'if next.SampledAt < w.SampledAt {' \
  'if next.SampledAt < 0 {' \
  ./core/domain/session TestPlanWindowAdvance \
  'an_older_reading_is_ignored,_higher_or_not'
assert_go_test_goes_red \
  'a reading of the same second is not an older one' \
  'core/domain/session/plan_usage.go' \
  'if next.SampledAt < w.SampledAt {' \
  'if next.SampledAt <= w.SampledAt {' \
  ./core/domain/session TestPlanWindowAdvance \
  'of_two_readings_in_one_second_the_higher_one_counts'
assert_go_test_goes_red \
  'a reading from a wrong clock is ignored' \
  'core/application/services/plan_usage.go' \
  'if reading.SampledAt > now.Add(planClockSkew).Unix() || session' \
  'if session' \
  ./core/application/services TestPlanUsage_IgnoresAReadingFromTheFuture \
  'sampled_ten_minutes_ahead'
assert_go_test_goes_red \
  'a reading with an impossible reset is ignored' \
  'core/application/services/plan_usage.go' \
  ' || session.ResetTooFarAhead(reading.ResetsAt, now) {' \
  ' {' \
  ./core/application/services TestPlanUsage_IgnoresAReadingFromTheFuture \
  'reset_two_years_ahead'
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
  'if moved > planResetTolerance {' \
  'if moved > 0 {' \
  ./core/domain/session TestPlanWindowAdvance \
  'a_jittering_reset_time_is_the_same_window'
assert_go_test_goes_red \
  'a window that ended early is over' \
  'core/domain/session/plan_usage.go' \
  'if moved > planResetTolerance {' \
  'if moved >= int64(w.Minutes)*60/2 {' \
  ./core/domain/session TestPlanWindowAdvance \
  'a_window_that_ended_early_is_over'
assert_go_test_goes_red \
  'and does not come back' \
  'core/domain/session/plan_usage.go' \
  'if moved < -planResetTolerance {' \
  'if moved <= -int64(w.Minutes)*60/2 {' \
  ./core/domain/session TestPlanWindowAdvance \
  'the_window_that_ended_early_does_not_come_back'
assert_go_test_goes_red \
  'only the longest window counts' \
  'core/domain/session/plan_usage.go' \
  '|| w.WindowMinutes <= longest.Minutes {' \
  '|| (longest.Minutes > 0 && w.WindowMinutes >= longest.Minutes) {' \
  ./core/domain/session TestPlanWindowOf_LongestSubscriptionAllowance \
  '--- FAIL: TestPlanWindowOf_LongestSubscriptionAllowance'
assert_go_test_goes_red \
  'a limit for some models is not the limit of the plan' \
  'core/domain/session/plan_usage.go' \
  'if s == nil || s.QuotaScope != "" {' \
  'if s == nil {' \
  ./core/domain/session TestPlanWindowOf_LongestSubscriptionAllowance \
  'separate limit reading gave a window'
assert_go_test_goes_red \
  'a monthly window is worth one month' \
  'core/domain/session/plan_usage.go' \
  'if w.Minutes >= fullMonthMinutes {' \
  'if w.Minutes > minutesPerMonth {' \
  ./core/domain/session TestPlanWindowAdvance \
  '1%_of_a_monthly_window_is_$1.00'

# ── One account ──
# The mutation takes a login for another one of its provider, the one with the
# smallest ref, and leaves every other provider alone.
assert_go_test_goes_red \
  'two accounts of one provider stay apart' \
  'core/application/services/plan_usage.go' \
  $'\ta := t.accounts[account]\n\tif a == nil {\n\t\ta = &planAccount{costs' \
  $'\tfor k := range t.accounts {\n\t\tif k.Provider == account.Provider && k.Ref < account.Ref {\n\t\t\taccount = k\n\t\t}\n\t}\n\ta := t.accounts[account]\n\tif a == nil {\n\t\ta = &planAccount{costs' \
  ./core/application/services TestPlanUsage_TwoAccountsNeverMix \
  'share of b = 0.018, want 0'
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

# ── Who is on the account ──
assert_go_test_goes_red \
  'a session'\''s own quota outweighs every other sign' \
  'core/application/services/account_binder.go' \
  'case m != nil && m.RateLimit != nil && m.RateLimit.Provider != "":' \
  'case m != nil && m.RateLimit != nil && m.BillingArrangement == "":' \
  ./core/application/services TestAccountBinder_PlanAccountOf \
  'own_quota_beats_the_key'
assert_go_test_goes_red \
  'codex is on the account only with its own quota' \
  'core/application/services/account_binder.go' \
  'case provider != session.ProviderAnthropic:' \
  'case provider == "":' \
  ./core/application/services TestAccountBinder_PlanAccountOf \
  'codex_without_a_quota'
assert_go_test_goes_red \
  'a session billed to a key is off the account' \
  'core/application/services/account_binder.go' \
  'case m != nil && m.BillingArrangement == session.BillingArrangementBYOK:' \
  'case m != nil && m.BillingArrangement == "none":' \
  ./core/application/services TestAccountBinder_PlanAccountOf \
  'billed_to_a_key'
assert_go_test_goes_red \
  'a child follows its parent off the account' \
  'core/application/services/account_binder.go' \
  'return paidByPlan(parent, nil, provider)' \
  'return true' \
  ./core/application/services TestDetector_ChildOfAnAPIBilledSessionHasNoShare \
  'plan usage of child ='
assert_go_test_goes_red \
  'a cloud'\''s model name is a sign' \
  'core/adapters/inbound/agents/claudecode/billing.go' \
  'strings.HasPrefix(model, "claude-") && strings.Contains(model, "@")' \
  'strings.HasPrefix(model, "claude-") && strings.Contains(model, "@@")' \
  ./core/adapters/outbound/metrics TestClaudeCodeBilling_NotOnThePlan \
  'Vertex'\''s_name'
assert_go_test_goes_red \
  'a cloud'\''s message id is a sign' \
  'core/adapters/inbound/agents/claudecode/billing.go' \
  'strings.HasPrefix(id, "msg_vrtx_")' \
  'strings.HasPrefix(id, "msg_vrtx__")' \
  ./core/adapters/outbound/metrics TestClaudeCodeBilling_NotOnThePlan \
  'Vertex'\''s_message_id,_plain_name'
assert_go_test_goes_red \
  'a statusline without a quota is a sign' \
  'core/adapters/outbound/metrics/ingest.go' \
  $'\t\to.ObserveNoQuota()\n' \
  $'\t\t_ = o\n' \
  ./core/adapters/outbound/metrics TestClaudeCodeBilling_NotOnThePlan \
  'no_quota_after_its_next_answer'
assert_go_test_goes_red \
  'but not before an answer' \
  'core/adapters/inbound/agents/claudecode/billing.go' \
  'p.offPlan = p.offPlan || p.lastRequestID != *p.noQuotaSince' \
  'p.offPlan = true' \
  ./core/adapters/outbound/metrics TestClaudeCodeBilling_NotOnThePlan \
  'no_quota_before_the_first_answer'
assert_go_test_goes_red \
  'and the answers of a resumed session do not count' \
  'core/adapters/inbound/agents/claudecode/billing.go' \
  'p.lastRequestID != *p.noQuotaSince' \
  'p.lastRequestID != ""' \
  ./core/adapters/outbound/metrics TestClaudeCodeBilling_NotOnThePlan \
  'no_quota_in_a_resumed_session'
assert_go_test_goes_red \
  'the sign outlives a daemon restart' \
  'core/adapters/inbound/agents/claudecode/parser.go' \
  $'\tp.offPlan = l.OffPlan\n' \
  '' \
  ./core/adapters/outbound/metrics TestClaudeCodeBilling_NotOnThePlan \
  'after a restart: billing_arrangement = "", want "byok"'

# ── The split ──
assert_go_test_goes_red \
  'a new session has added all the cost it is first seen with' \
  'core/application/services/plan_usage.go' \
  '|| began < a.window.SampledAt {' \
  '|| true {' \
  ./core/application/services TestDetector_CostOfASessionFirstSeenWithATurn \
  'began_after_the_reading'
assert_go_test_goes_red \
  'nor is a session that began in the second of the reading an old one' \
  'core/application/services/plan_usage.go' \
  '|| began < a.window.SampledAt {' \
  '|| began <= a.window.SampledAt {' \
  ./core/application/services TestDetector_CostOfASessionFirstSeenWithATurn \
  'began_in_the_second_of_the_reading'
assert_go_test_goes_red \
  'an old session has not' \
  'core/application/services/plan_usage.go' \
  '|| began < a.window.SampledAt {' \
  '|| began < 0 {' \
  ./core/application/services TestDetector_CostOfASessionFirstSeenWithATurn \
  'an_old_session_continued'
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
  'if cost := apiCostOf(state); cost > 0 {' \
  'if cost := apiCostOf(state); cost > s.cost {' \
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
  'r.Uncovered, r.Share = r.Cost, m.share' \
  'r.Uncovered, r.Share = m.uncovered, m.share' \
  ./core/adapters/outbound/filesystem TestPlanBasis_MixesRowsWithAndWithoutAShare \
  'plan total ='
assert_go_test_goes_red \
  'a total holds the cost no share covers' \
  'core/adapters/outbound/filesystem/cost_timeframes.go' \
  'added := (r.Share-m.share)*monthly + r.Uncovered - m.uncovered' \
  'added := (r.Share - m.share) * monthly' \
  ./core/cmd/irrlichd TestPlanCost_RowYieldAndTotalAgree \
  'when it lost the account: project total ='
assert_go_test_goes_red \
  'a row and the yield chart hold it too' \
  'core/domain/session/plan_usage.go' \
  'usd := u.UncoveredUSD' \
  'usd := 0.0' \
  ./core/cmd/irrlichd TestPlanCost_RowYieldAndTotalAgree \
  'after a rise of 4%: yield ='
assert_go_test_goes_red \
  'a lost account leaves the cost that waited for a share uncovered' \
  'core/application/services/plan_usage.go' \
  $'added += a.costs[state.SessionID] // no share will come for it\n' \
  '' \
  ./core/cmd/irrlichd TestPlanCost_RowYieldAndTotalAgree \
  'when it lost the account: row ='
assert_go_test_goes_red \
  'a lost account leaves the share counted so far' \
  'core/application/services/plan_usage.go' \
  'if s.usage.MonthShare == 0 {' \
  'if s.usage.MonthShare >= 0 {' \
  ./core/cmd/irrlichd TestPlanCost_RowYieldAndTotalAgree \
  'when it lost the account: row ='
assert_go_test_goes_red \
  'a session continued after a restart keeps its share' \
  'core/application/services/session_detector_plan_usage.go' \
  'state.PlanUsage = usage' \
  '_ = usage' \
  ./core/application/services TestDetector_ContinuedSessionKeepsItsShare \
  'plan total = 53, want 5'
assert_go_test_goes_red \
  'api_total leaves out the part that total leaves out' \
  'core/cmd/irrlichd/history_response.go' \
  'delete(s.APITotals, "")' \
  '_ = s.APITotals' \
  ./core/cmd/irrlichd TestHistory_APITotalLeavesOutTheSameUnknownPart \
  'want 97 and 100'
assert_go_test_goes_red \
  'a session without a priced share costs the same on both bases' \
  'core/adapters/outbound/filesystem/cost_timeframes.go' \
  'case s.meter.priced:' \
  'case s.meter.seen:' \
  ./core/adapters/outbound/filesystem TestPlanBasis_LeavesAPISessionsAlone \
  'differ from API costs'
assert_go_test_goes_red \
  'a row the question leaves out still moves the share' \
  'core/adapters/outbound/filesystem/cost_series.go' \
  'if f.planPrice != nil {' \
  'if f.planPrice != nil && !scanSeriesRowExcluded(r, q, f, fallback) {' \
  ./core/adapters/outbound/filesystem TestPlanBasis_RowsLeftOutStillMoveTheShare \
  'plan total of one model = 30, want 20'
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
