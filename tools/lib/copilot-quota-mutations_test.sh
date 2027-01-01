#!/usr/bin/env bash
# copilot-quota-mutations_test.sh — the committed mutation fixtures for the
# GitHub Copilot plan quota (issue #2011). A guard a change ADDS has no "before
# the fix" to run red (docs/testing-philosophy.md), so each one is broken on
# purpose here and its target test must go red with its own message.
#
# Phase 1 — which plan (copilotaccountapi/parser.go)
#   P1 the plan taken from copilot_plan alone
#   P2 the plan taken from a tier word
#   P3 Copilot Free read from the premium_interactions bucket
#   P4 a plan let through although the answer names another payer
# Phase 2 — what the window says
#   U1 the unit left out
#   U2 the unit taken from the bucket's name
#   U3 a unit published although the account and the bucket disagree
#   U4 a window without a unit covering a session (allowance_coverage.go)
#   R1 quota_reset_at: 0 published as the reset
#   R2 quota_reset_at: 0 not falling back to the account's reset
# Phase 3 — which session
#   B1 the plan covering a session on the user's own key
#   B2 the plan covering a session with no evidence of who paid
#   B3 the sweep not asking the rule
#   E1 any total above zero taken as evidence (agents/copilot/billing.go)
#   E2 the evidence kept over a model change
#   E3 a charge from before the model change counted for the model after it
#   E4 a subagent's charge counted for the main model
#   M1 the plan kept on the session by the pass that read the model change
#   M2 the plan saved on a session that moved on during the request
#   Z1 a failed poll shown as nothing used
# Phase 4 — the login
#   L1 a token from the environment used in place of the stored login
#   L2 gh looked up through PATH
#   L3 grant-all granting the permission; end to end
#   L4 a failed read of the login repeated on the poll's schedule
#   L5 the daemon offering the row and not starting the sweep
#   L6 a new grant that fails like the last one logging nothing
#
# Shape follows tools/lib/minimax-coding-plan-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: copilot-quota-mutations — $1 not found" >&2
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
  echo "FAIL: copilot-quota-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "copilot-quota-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/copilot-quota-mutations_test.sh" >&2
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

PARSER_GO="core/adapters/outbound/copilotaccountapi/parser.go"
LOGIN_GO="core/adapters/outbound/copilotaccountapi/ghlogin.go"
PERMISSION_GO="core/adapters/outbound/copilotaccountapi/permission.go"
COVERAGE_GO="core/domain/session/allowance_coverage.go"
EVIDENCE_GO="core/adapters/inbound/agents/copilot/billing.go"
REFRESH_GO="core/application/services/accountrefresh.go"
SWEEP_GO="core/application/services/copilotaccountsweep.go"
STARTUP_GO="core/cmd/irrlichd/startup.go"
METRICS_GO="core/domain/session/metrics_merge.go"
WRITER_GO="core/application/services/session_detector_ratelimit.go"
ACCOUNT_PKG="./core/adapters/outbound/copilotaccountapi/"
DOMAIN_PKG="./core/domain/session/"
AGENT_PKG="./core/adapters/inbound/agents/copilot/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

# P1: copilot_plan is "individual" on Copilot Free and on Copilot Pro.
assert_go_test_goes_red \
  "P1 a plan taken from copilot_plan alone is the wrong product" \
  "$PARSER_GO" \
  $'\t\tif p.sku == u.AccessTypeSKU && slices.Contains(p.copilotPlans, u.CopilotPlan) {' \
  $'\t\tif slices.Contains(p.copilotPlans, u.CopilotPlan) { // mutated: sku ignored (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_RefusesAPlanItDoesNotKnow" \
  'sku "yearly_subscriber_quota" with copilot_plan "individual": err = copilotaccountapi: no quota window to show: chat'

# P2: "pro" is a word three providers use.
assert_go_test_goes_red \
  "P2 a plan taken from a tier word is accepted without a sku" \
  "$PARSER_GO" \
  $'\t\tif p.sku == u.AccessTypeSKU && slices.Contains(p.copilotPlans, u.CopilotPlan) {' \
  $'\t\tif (p.sku == u.AccessTypeSKU && slices.Contains(p.copilotPlans, u.CopilotPlan)) || (p.product == "Copilot Pro" && u.CopilotPlan == "pro") { // mutated: a tier word is a plan (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_RefusesAPlanItDoesNotKnow" \
  'sku "" with copilot_plan "pro": err = <nil>, want the body refused as an unknown plan'

# P3: the recorded Free answer has 200 credits in chat and none in
# premium_interactions.
assert_go_test_goes_red \
  "P3 Copilot Free read from premium_interactions has nothing in it" \
  "$PARSER_GO" \
  $'"Copilot Free", bucketChat}' \
  $'"Copilot Free", bucketPremium} /* mutated: the other bucket (#2011 fixture) */' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_TheRecordedFreeAnswer" \
  'BuildSnapshot: copilotaccountapi: no quota window to show: premium_interactions has nothing in it'

# P4: whose quota it is comes before which plan it is.
assert_go_test_goes_red \
  "P4 a named payer on an individual plan is let through" \
  "$PARSER_GO" \
  $'\tif u.BillableOwner != nil || slices.Contains(organizationPlans, u.CopilotPlan) {' \
  $'\tif slices.Contains(organizationPlans, u.CopilotPlan) { // mutated: payer ignored (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_RefusesAPlanSomebodyElsePaysFor" \
  "a named payer on an individual plan (user-copilot-free.redacted.json): err = <nil>, want it refused as somebody else's plan"

# ── Phase 2 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "U1 a window that does not name its unit is published" \
  "$PARSER_GO" \
  $'\t\tMeasure:       measure,\n' \
  $'\t\tMeasure:       "", // mutated: unit dropped (#2011 fixture)\n' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_UnitComesFromTheBillingFlagAlone" \
  'premium_interactions counting AI credits: a window without a unit was published'

# U2: premium_interactions counts AI credits on a plan billed in them.
assert_go_test_goes_red \
  "U2 a unit taken from the bucket's name is the wrong one" \
  "$PARSER_GO" \
  $'\tmeasure := measureOf(b.TokenBasedBilling, u.TokenBasedBilling)\n' \
  $'\tmeasure := map[string]string{bucketChat: session.MeasureAICredits, bucketPremium: session.MeasurePremiumRequests}[name] // mutated: unit from the name (#2011 fixture)\n' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_UnitComesFromTheBillingFlagAlone" \
  'premium_interactions counting AI credits: unit = "premium_requests", want "ai_credits"'

assert_go_test_goes_red \
  "U3 a unit is published although the answer contradicts itself" \
  "$PARSER_GO" \
  $'\tif bucket == nil || (account != nil && *account != *bucket) {' \
  $'\tif bucket == nil { // mutated: disagreement ignored (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_UnitComesFromTheBillingFlagAlone" \
  'the two disagree: unit = "ai_credits", want ""'

assert_go_test_goes_red \
  "U4 a window without a unit covers a session" \
  "$COVERAGE_GO" \
  $' || snap.Windows[i].Measure == "" {' \
  $' { // mutated: unit not required (#2011 fixture)' \
  "$DOMAIN_PKG" \
  "TestAllowanceCovers" \
  'a window that names no unit'

# R1 takes away both guards at once, because either one alone keeps 0 out.
assert_go_test_goes_red \
  "R1 quota_reset_at: 0 is published as 1970" \
  "$PARSER_GO" \
  $'\treset, err := u.resetOf(b)\n\tif err != nil {\n\t\treturn session.RateLimitWindow{}, err\n\t}\n\tif !reset.After(fetchedAt) {' \
  $'\treset := time.Unix(int64(*b.QuotaResetAt), 0).UTC() // mutated: reset read as sent (#2011 fixture)\n\tif fetchedAt.IsZero() {' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_TheRecordedFreeAnswer" \
  'window = {UsedPercent:0 WindowMinutes:44640 ResetsAt:0 '

assert_go_test_goes_red \
  "R2 quota_reset_at: 0 hides the account's own reset" \
  "$PARSER_GO" \
  $'\tif b.QuotaResetAt != nil && *b.QuotaResetAt > 0 {' \
  $'\tif b.QuotaResetAt != nil { // mutated: 0 is a time (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestBuildSnapshot_ResetFallsBackAndZeroIsMissing" \
  'a bucket time of 0 falls back to the UTC time: copilotaccountapi: no quota window to show: premium_interactions has no reset to come'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "B1 the plan covers a session on the user's own key" \
  "$COVERAGE_GO" \
  $' || use.Arrangement != BillingArrangementPlanAllowance {' \
  $' || (use.Arrangement != BillingArrangementPlanAllowance && use.Arrangement != BillingArrangementBYOK) { // mutated (#2011 fixture)' \
  "$DOMAIN_PKG" \
  "TestAllowanceCovers" \
  "the plan never covers a session on the user's own key"

assert_go_test_goes_red \
  "B2 the plan covers a session with no evidence of who paid" \
  "$COVERAGE_GO" \
  $' || use.Arrangement != BillingArrangementPlanAllowance {' \
  $' || (use.Arrangement != BillingArrangementPlanAllowance && use.Arrangement != "") { // mutated (#2011 fixture)' \
  "$DOMAIN_PKG" \
  "TestAllowanceCovers" \
  "the plan never covers a session with no evidence of who paid"

# B3: against a writer that takes everything. The real one refuses too (M2).
assert_go_test_goes_red \
  "B3 a sweep that does not ask the rule shows the plan on the user's own model" \
  "$SWEEP_GO" \
  $'\tcase session.AllowanceCovers(snap, copilotUse(st)):' \
  $'\tcase snap != nil: // mutated: every Copilot session (#2011 fixture)' \
  "$SERVICES_PKG" \
  "TestCopilotAccountSweep_ShowsThePlanOnChargedSessionsOnly" \
  'the sweep wrote ["charged Copilot Free" "charged-too Copilot Free" "no-evidence Copilot Free"'

assert_go_test_goes_red \
  "E1 a total above zero is taken as a charge for the model in use" \
  "$EVIDENCE_GO" \
  $'\tcase total > b.Total:' \
  $'\tcase total > 0: // mutated: no rise needed (#2011 fixture)' \
  "$AGENT_PKG" \
  "TestBillingEvidence_NeedsARiseSinceTheLastModelChange" \
  "a total above zero after a switch to the user's own model: arrangement = \"plan-allowance\", want \"\""

assert_go_test_goes_red \
  "E2 the evidence outlives the model it is about" \
  "$EVIDENCE_GO" \
  $'func (b *billingEvidence) modelChanged() {\n\tb.Charged = false\n' \
  $'func (b *billingEvidence) modelChanged() {\n\t// mutated: evidence kept (#2011 fixture)\n' \
  "$AGENT_PKG" \
  "TestBillingEvidence_NeedsARiseSinceTheLastModelChange" \
  'right after a model change: arrangement = "plan-allowance", want ""'

assert_go_test_goes_red \
  "E3 the last model's charge counts for the next one" \
  "$EVIDENCE_GO" \
  $'\tif b.Used {\n\t\tb.Known, b.Used = false, false\n\t}\n' \
  $'\tb.Used = false // mutated: open call forgotten (#2011 fixture)\n' \
  "$AGENT_PKG" \
  "TestBillingEvidence_NeedsARiseSinceTheLastModelChange" \
  'a charge that belongs to the model before the change: arrangement = "plan-allowance", want ""'

# E4: the total is the whole session's, subagents included.
assert_go_test_goes_red \
  "E4 a subagent's charge counts for the main model" \
  "$EVIDENCE_GO" \
  $'\t\tb.Charged = b.Charged || !b.Subagent\n' \
  $'\t\tb.Charged = true // mutated: subagents ignored (#2011 fixture)\n' \
  "$AGENT_PKG" \
  "TestBillingEvidence_NeedsARiseSinceTheLastModelChange" \
  "a subagent's charge while the main model may be the user's own: arrangement = \"plan-allowance\", want \"\""

# M1: from a recording of the CLI, through the daemon's own metrics collector.
assert_go_test_goes_red \
  "M1 the plan outlives the switch to the user's own model until the next sweep" \
  "$METRICS_GO" \
  $'\tif ReadingFits(oldM.RateLimit, merged.BillingArrangement) {' \
  $'\tif true { // mutated: reading always carried (#2011 fixture)' \
  "$DAEMON_PKG" \
  "TestCopilotPlan_EndToEnd" \
  "the pass that read the switch left the Copilot plan on the session"

assert_go_test_goes_red \
  "M2 the plan is saved on a session that moved to the user's own model meanwhile" \
  "$WRITER_GO" \
  $'\t\tif !session.ReadingFits(snap, arrangement) {' \
  $'\t\tif false && !session.ReadingFits(snap, arrangement) { // mutated (#2011 fixture)' \
  "$SERVICES_PKG" \
  "TestSetProviderRateLimit_CopilotNeedsTheStoredSessionsEvidence" \
  "switched: the plan was written to a session without evidence"

# Z1: the made-up reading passes every rule of AllowanceCovers, so only the
# poll itself keeps a failure from reading as an unused plan.
assert_go_test_goes_red \
  "Z1 a failed poll is shown as nothing used" \
  "$REFRESH_GO" \
  $'\t\t\treturn nil, fmt.Errorf("services: polling %s: %w", what, err)\n' \
  $'\t\t\treturn &session.RateLimitSnapshot{Provider: session.ProviderGitHubCopilot, Product: "a zero", AttributionQuality: session.AttributionQualityConfirmed, Windows: []session.RateLimitWindow{{Measure: session.MeasureAICredits, LimitKind: session.LimitKindAllowance}}}, fmt.Errorf("services: polling %s: %w", what, err) // mutated (#2011 fixture)\n' \
  "$SERVICES_PKG" \
  "TestCopilotAccountSweep_AFailureIsNeverAReading" \
  'a refused login: the sweep wrote ["charged a zero" "showing a zero"], want ["showing cleared"]'

# ── Phase 4 ─────────────────────────────────────────────────────────────────

# L1: gh answers with GH_TOKEN before the login it stores.
assert_go_test_goes_red \
  "L1 gh given the environment's token" \
  "$LOGIN_GO" \
  $'\tcmd.Env = loginEnvironment(os.Environ())\n' \
  $'\tcmd.Env = append(os.Environ(), quietVariables...) // mutated: nothing removed (#2011 fixture)\n' \
  "$ACCOUNT_PKG" \
  "TestGHLogin_ReadsTheStoredLogin" \
  'gh got GH_TOKEN, which it answers with instead of the stored login'

assert_go_test_goes_red \
  "L2 gh looked up through PATH" \
  "$LOGIN_GO" \
  $'func InstalledGH() (string, error) { return pathutil.Resolve("gh") }' \
  $'func InstalledGH() (string, error) { _ = pathutil.Resolve; return exec.LookPath("gh") } // mutated (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestInstalledGH_NeverSearchesPATH" \
  ', found through PATH'

# L3: the grant is the user's word for the account link.
assert_go_test_goes_red \
  "L3 a grant-all daemon reads the user's login" \
  "$PERMISSION_GO" \
  $'\t\t\tRequiresExplicitGrant: true,\n' \
  $'\t\t\tRequiresExplicitGrant: false, // mutated (#2011 fixture)\n' \
  "$DAEMON_PKG" \
  "TestCopilotPlan_GrantAllGrantsNothing" \
  'a grant-all daemon ran gh 1 times'

assert_go_test_goes_red \
  "L4 a failed read is repeated, with a Keychain question each time" \
  "$LOGIN_GO" \
  $'func KeepFailure(err error) bool { return !errors.Is(err, ErrNoGH) }' \
  $'func KeepFailure(err error) bool { return false && err != nil } // mutated (#2011 fixture)' \
  "$ACCOUNT_PKG" \
  "TestGHLogin_FailuresSayWhatIsMissingAndNothingElse" \
  'no login: gh would be started again on every retry'

# L5 builds and boots the daemon.
assert_go_test_goes_red \
  "L5 the consent row is offered and no sweep runs" \
  "$STARTUP_GO" \
  $'\t\t\tgo deps.CopilotAccountSweeper.Run(detectorCtx)\n' \
  $'\t\t\t_ = deps.CopilotAccountSweeper.Run // mutated: never started (#2011 fixture)\n' \
  "$DAEMON_PKG" \
  "TestDaemonStartupSmoke" \
  'the github-copilot-account-api consent row is offered, but no sweep runs'

# L6: the logged line is what asks the user to grant again.
assert_go_test_goes_red \
  "L6 a second grant that fails like the first says nothing" \
  "$SWEEP_GO" \
  $'\tif n := s.deps.Grants(); n != s.grants {' \
  $'\tif n := s.deps.Grants(); false && n != s.grants { // mutated (#2011 fixture)' \
  "$DAEMON_PKG" \
  "TestCopilotPlan_EveryGrantLogsItsOwnFailure" \
  'after grant 2 and two ticks: 1 failures logged, want 2'

if [[ $fails -gt 0 ]]; then
  echo "copilot-quota-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "copilot-quota-mutations: ok"
