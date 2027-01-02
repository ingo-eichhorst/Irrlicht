#!/usr/bin/env bash
# quota-history-mutations_test.sh — the committed mutation fixtures for the past
# use of each subscription, the chart "Plans" (issue #2378). A rule a change ADDS
# has no "before the fix" to run red (docs/testing-philosophy.md), so each one is
# broken on purpose here and its target test must go red with its own message.
#
# Phase 1 — the windows (session/plan_history.go, plan_usage.go)
#   W1 an early reset not seen as a new window
#   W2 a window drawn on past the start of the next one
#   W3 a time without a window not sent as a gap
#   W4 a gap drawn into the future
#   W5 a window seen only from a shorter one it lies in kept
#   W6 a reading from a wrong clock counted
#   W7 a reading with an impossible reset counted
# Phase 2 — the figures
#   F1 the running window in the average
#   F2 the average not weighted by length
#   F3 99.96% shown as full
#   F4 a window that nobody watched to its end shown as complete
#   F5 a repeated lower percentage taken for a look at the end
#   F6 a full window shown as at least full
#   F7 today counted as a day without a reading
#   F8 a day with only a shorter window counted as one without a reading
#   F9 a day with only an earlier window counted as one with a reading
# Phase 3 — whose past it is
#   I1 two accounts drawn as one
#   I2 the twin without an account drawn as a second subscription
#   I3 a genuine reading without an account taken for a twin
# Phase 4 — the way to the client
#   E1 an unreadable file of the log passed over
#   E2 a log that cannot be read answered like an empty one
#   E3 a daemon without a log saying that it records
#   E4 the daemon not connecting the log to the route; end to end
#
# Shape follows tools/lib/quota-log-mutations_test.sh: tools/mutate.sh applies
# each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: quota-history-mutations — $1 not found" >&2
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
  echo "FAIL: quota-history-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "quota-history-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/quota-history-mutations_test.sh" >&2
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

PAST_GO="core/domain/session/plan_history.go"
STEP_GO="core/domain/session/plan_usage.go"
LOG_GO="core/adapters/outbound/filesystem/quota_log.go"
PLANS_GO="core/cmd/irrlichd/history_plans.go"
MAIN_GO="core/cmd/irrlichd/main.go"
DOMAIN_PKG="./core/domain/session/"
LOG_PKG="./core/adapters/outbound/filesystem/"
DAEMON_PKG="./core/cmd/irrlichd/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "W1 an early reset is not seen as a new window" \
  "$STEP_GO" \
  $'\t\treturn planStepNext\n' \
  $'\t\treturn planStepSame\n' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/an_early_reset" \
  'drawn   0-168 80%+, 168-210 gap'

assert_go_test_goes_red \
  "W2 a window goes on past the start of the next one" \
  "$PAST_GO" \
  'w.End = min(w.End, limit)' \
  'w.End = min(w.End, max(w.End, limit))' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/an_early_reset" \
  'drawn   0-168 80%'

assert_go_test_goes_red \
  "W3 a time without a window is not sent as a gap" \
  "$PAST_GO" \
  'if end-start > planResetTolerance {' \
  'if end-start < 0 {' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/a_time_without_a_window" \
  'drawn   0-168 40%+, 290-458 7%…'

assert_go_test_goes_red \
  "W4 a gap reaches into the future" \
  "$PAST_GO" \
  'h.addGap(covered, min(end, now.Unix()))' \
  'h.addGap(covered, end)' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/a_gap_ends_now" \
  '168-400 gap'

assert_go_test_goes_red \
  "W5 a short window seen before the long one is kept" \
  "$PAST_GO" \
  'if w.End <= w.Start {' \
  'if w.End < 0 {' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_WindowsAndGapsCoverTheRange" \
  'or is empty'

assert_go_test_goes_red \
  "W6 a reading from a wrong clock counts" \
  "$PAST_GO" \
  'if r.TS > now.Unix() {' \
  'if r.TS < 0 {' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/a_reading_from_a_wrong_clock" \
  'drawn   0-168 90%…'

assert_go_test_goes_red \
  "W7 a reading with an impossible reset counts" \
  "$PAST_GO" \
  ' || ResetTooFarAhead(window.ResetsAt, time.Unix(r.TS, 0)) {' \
  ' {' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/nor_does_one" \
  'drawn   1-20000 90%…'


# ── Phase 2 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "F1 the running window is in the average" \
  "$PAST_GO" \
  'if !w.Running {' \
  'if w.End > 0 {' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/the_running_window" \
  'of 2, full 0'

assert_go_test_goes_red \
  "F2 the average does not weigh by length" \
  "$PAST_GO" \
  'length := float64(w.End - w.Start)' \
  'length := min(float64(w.End-w.Start), 1)' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/an_early_reset" \
  'average 50% of 2'

assert_go_test_goes_red \
  "F3 99.96% is shown as full" \
  "$PAST_GO" \
  'return math.Floor((percent+minPlanRise)*10) / 10' \
  'return math.Round(percent*10) / 10' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/99.96" \
  'drawn   0-168 100%'

assert_go_test_goes_red \
  "F4 a window that nobody watched to its end is complete" \
  "$PAST_GO" \
  ' && w.End-w.LastReading > QuotaRepeatSeconds' \
  ' && w.LastReading < 0' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/last_seen_earlier" \
  'want    0-168 40%+'

assert_go_test_goes_red \
  "F5 a repeated lower percentage is a look at the end" \
  "$PAST_GO" \
  'if window.UsedPercent > highest-minPlanRise {' \
  'if highest >= 0 {' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/a_repeated_old" \
  'want    0-168 40%+'

assert_go_test_goes_red \
  "F6 a full window is shown as at least full" \
  "$PAST_GO" \
  '!w.Running && !w.full() && ' \
  '!w.Running && ' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_Windows/a_full_window" \
  'drawn   0-168 100%+'

assert_go_test_goes_red \
  "F7 today is a day without a reading" \
  "$PAST_GO" \
  'end = min(end, time.Date(y, m, d, 0, 0, 0, 0, time.Local).Unix())' \
  'end = min(end, now.Unix())' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_DaysWithoutAReading" \
  '4 days without a reading, want 3'

assert_go_test_goes_red \
  "F8 a day with only a shorter window counts as one without a reading" \
  "$PAST_GO" \
  $'\t\tif window.Minutes < p.current.Minutes-1 {\n' \
  $'\t\tif window.Minutes < 0 {\n' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_DaysWithoutAReading" \
  'not today: 4 days without a reading, want 3'

assert_go_test_goes_red \
  "F9 a day with only an earlier window counts as one with a reading" \
  "$PAST_GO" \
  $'\t\tif window.Minutes < p.current.Minutes-1 {\n' \
  $'\t\tif window.Minutes > 0 {\n' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_DaysWithoutAReading" \
  'not today: 2 days without a reading, want 3'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "I1 two accounts are drawn as one" \
  "$PAST_GO" \
  $'past := bySubscription[r.Subscription()]\n' \
  $'r.AccountRef = ""\n\t\tpast := bySubscription[r.Subscription()]\n' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_NeverMixesSubscriptions" \
  'anthropic//: 0-168 40%…'

assert_go_test_goes_red \
  "I2 the twin without an account is a second subscription" \
  "$PAST_GO" \
  'return ok && first <= r.TS' \
  'return ok && first < 0' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_LeavesOutTheTwinWithoutAnAccount" \
  'anthropic//: 0-168 40%…'

assert_go_test_goes_red \
  "I3 a reading from before the consent is taken for a twin" \
  "$PAST_GO" \
  'return ok && first <= r.TS' \
  'return ok && first > 0' \
  "$DOMAIN_PKG" \
  "TestPlanHistories_LeavesOutTheTwinWithoutAnAccount/one_from_before_the_consent" \
  'anthropic//: 0-168 40%…'


# ── Phase 4 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "E1 an unreadable file of the log is passed over" \
  "$LOG_GO" \
  $'\t\t\treturn nil, fmt.Errorf("read quota log: %w", err)\n' \
  $'\t\t\tcontinue\n' \
  "$LOG_PKG" \
  "TestQuotaLog_Readings" \
  'with an unreadable file'

assert_go_test_goes_red \
  "E2 a log that cannot be read is answered like an empty one" \
  "$PLANS_GO" \
  'if err != nil {' \
  'if err != nil && len(readings) > 0 {' \
  "$DAEMON_PKG" \
  "TestHistoryPlans_AnUnreadableLogIsAnError" \
  'want 500'

assert_go_test_goes_red \
  "E3 a daemon without a log says that it records" \
  "$PLANS_GO" \
  'Subscriptions: []session.PlanHistory{}}' \
  'RecordingSince: 1, Subscriptions: []session.PlanHistory{}}' \
  "$DAEMON_PKG" \
  "TestHistoryPlans_WithoutALog" \
  '"recording_since":1,'

assert_go_test_goes_red \
  "E4 the daemon does not connect the log to the route; end to end" \
  "$MAIN_GO" \
  $'\t\tQuotaLog:          quotaLog,\n' \
  $'\t\tQuotaLog:          nil,\n' \
  "$DAEMON_PKG" \
  "TestDaemonStoresQuotaReadings" \
  'chart=plans shows'

if [[ $fails -gt 0 ]]; then
  echo "quota-history-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "quota-history-mutations: ok"
