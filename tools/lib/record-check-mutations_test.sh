#!/usr/bin/env bash
# record-check-mutations_test.sh — committed mutation fixture for #2229's
# `of record check` (tools/onboarding-factory/cmd/of/check.go).
#
# The verb is new, so most of its tests have no "before the fix" beyond the
# absent verb, and several are locks that pin parity with `of record verify`.
# Each mutation below breaks one thing a test claims to protect and requires
# that test to go red with its own message:
#
#   1. the observations axis reports pass without grading
#      → TestRecordCheckRedOnPerturbedObservation;
#   2. a known_failing cell's failing phase is no longer accepted
#      → TestRecordCheckKnownFailingMatchesVerify/known_failing_cell_...;
#   3. an event assertion marked known_failing that passes is no longer red
#      → TestRecordCheckKnownFailingMatchesVerify/event_waiver_on_a_passing_...;
#   4. the transcript axis honours known_failing, which verify does not
#      → TestRecordCheckKnownFailingMatchesVerify/transcript_waiver_on_a_failing_...;
#   5. the plain-name guard on the manifest's adapter and scenario is dropped
#      → TestRecordCheckRunLevelRefusals/scenario_escapes_the_cell;
#   6. ungradable outranks red
#      → TestRecordCheckRedOutranksUngradable;
#   7. a staged events.jsonl line the phase validator drops is not refused
#      → TestRecordCheckUnreadableEventLineIsUngradable/event_with_no_ts;
#   8. run-cell.sh's replay_one no longer sets the price list, so the staged
#      report check grades would price from the host's LiteLLM cache alone
#      → scripts/lib/replay-pricing-pin_test.sh, replay_one;
#   9. the same for run-cell-multi.sh's replay line
#      → scripts/lib/replay-pricing-pin_test.sh, multi replay;
#  10. run-cell.sh exports the variable at script level, where the rig's
#      irrlichd would inherit it and its LiteLLM refresh would overwrite the
#      list
#      → scripts/lib/replay-pricing-pin_test.sh, "only on its replay line";
#  11. an unreadable transcript golden is reported as unparsable
#      → TestRecordCheckSaysWhenTheSoftDiffCouldNotRun/transcript_golden_unreadable;
#  12. the host's price list is not added, so a new model costs 0 (#2233)
#      → scripts/lib/replay-pricing-pin_test.sh, "a model only the host's list has";
#  13. the host's price wins over the snapshot's
#      → scripts/lib/replay-pricing-pin_test.sh, "a model both lists have";
#  14. same_session_as no longer follows a placeholder (#2233)
#      → TestSameSessionAsFollowsAPlaceholderToItsReplacement;
#  15. it follows to a session that has another PID
#  16. ... that appeared after the placeholder was gone
#  17. ... that is one of two candidates
#  18. ... although the placeholder was never replaced
#      → TestSameSessionAsStaysRedWhenNothingProvesTheReplacement, one case each;
#  19. a session whose PID is reported twice counts as two candidates
#      → TestSameSessionAsFollowsAPlaceholderToItsReplacement, "reported twice";
#  20. the placeholder's old row still counts after the swap
#      → TestSameSessionAsIgnoresThePlaceholderAfterTheSwap;
#  21. a runner's call that builds the price list is commented out
#      → scripts/lib/replay-pricing-pin_test.sh, "builds the price list before";
#  22. the snapshot is not checked, so with an empty one the host's list alone
#      decides
#      → scripts/lib/replay-pricing-pin_test.sh, "an empty snapshot";
#  23. pi's basic-turn spec accepts the PID of any session
#      → TestPiBasicTurnWantsThePIDAndTheExitOnTheSessionThatWorked.
#
# Parity cases 2-4 run `of record verify` on the same evidence, so they compare
# check with verify itself rather than with a belief about it.
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore. Modeled on kiroide-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

for tool in go git; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: record-check-mutations — $tool not found" >&2
    exit 1
  fi
done
if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: record-check-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "record-check-mutations: CANNOT RUN — the worktree is dirty; mutate.sh needs a clean tree." >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

quote_output() { sed 's/^/      | /'; return 0; }
fails=0

assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc); a STALE anchor needs updating, it does not mean the guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the behaviour."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

# assert_shell_test_goes_red is assert_go_test_goes_red for a plain-bash test
# file: exit 0 is green, exit 2 is that file refusing to run (not red), and
# any other exit must carry the test's own failure line.
assert_shell_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" test="$5" want="$6"
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "bash '$test' 2>&1; echo SHELL_TEST_RC=\$?" 2>&1)"
  rc=$?
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc); a STALE anchor needs updating, it does not mean the guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'SHELL_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'SHELL_TEST_RC=2' <<<"$out"; then
    echo "FAIL: $label — the test REFUSED to run under the mutation rather than going red."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

CHECK_GO="tools/onboarding-factory/cmd/of/check.go"
STAGED_GO="tools/onboarding-factory/internal/validate/staged.go"
CHECK_PKG="./tools/onboarding-factory/cmd/of/"

assert_go_test_goes_red "observations axis passes without grading" \
  "$CHECK_GO" \
  'observationsAxis(obs, err)' \
  'checkAxis{Axis: "observations", Verdict: axisPass}' \
  "$CHECK_PKG" \
  '^TestRecordCheckRedOnPerturbedObservation$' \
  'perturbed observation: exit=0'

assert_go_test_goes_red "known_failing state no longer accepted" \
  "$CHECK_GO" \
  $'\tcase report.Meta.KnownFailing:\n\t\taxis.Verdict = axisKnownFailing' \
  $'\tcase report.Meta.KnownFailing:\n\t\taxis.Verdict = axisFail' \
  "$CHECK_PKG" \
  '^TestRecordCheckKnownFailingMatchesVerify$/^known_failing_cell_with_a_failing_phase$' \
  'axis state: of record check says "fail", of record verify says ok=true'

assert_go_test_goes_red "a passing known_failing event assertion is not red" \
  "$CHECK_GO" \
  $'\tcase !accepted:\n\t\taxis.Verdict = axisFail' \
  $'\tcase !accepted:\n\t\taxis.Verdict = axisPass' \
  "$CHECK_PKG" \
  '^TestRecordCheckKnownFailingMatchesVerify$/^event_waiver_on_a_passing_assertion$' \
  'axis events: of record check says "pass", of record verify says ok=false'

assert_go_test_goes_red "the transcript axis honours known_failing" \
  "$CHECK_GO" \
  'recordAxis("transcript", "transcript", transcript, err, false)' \
  'recordAxis("transcript", "transcript", transcript, err, true)' \
  "$CHECK_PKG" \
  '^TestRecordCheckKnownFailingMatchesVerify$/^transcript_waiver_on_a_failing_assertion$' \
  'axis transcript: of record check says "known_failing", of record verify says ok=false'

assert_go_test_goes_red "the plain-name guard is dropped" \
  "$CHECK_GO" \
  'if !isPlainName(field.value) {' \
  'if field.value == "" {' \
  "$CHECK_PKG" \
  '^TestRecordCheckRunLevelRefusals$/^scenario_escapes_the_cell$' \
  'is not a plain directory name'

assert_go_test_goes_red "ungradable outranks red" \
  "$CHECK_GO" \
  $'\tcase len(result.axesWith(axisFail)) > 0:\n\t\tresult.Verdict = checkRed\n\tcase len(result.axesWith(axisUngradable)) > 0:\n\t\tresult.Verdict = checkUngradable' \
  $'\tcase len(result.axesWith(axisUngradable)) > 0:\n\t\tresult.Verdict = checkUngradable\n\tcase len(result.axesWith(axisFail)) > 0:\n\t\tresult.Verdict = checkRed' \
  "$CHECK_PKG" \
  '^TestRecordCheckRedOutranksUngradable$' \
  'a red axis beside an ungradable one: exit=2'

assert_go_test_goes_red "an event line the phase validator drops is not refused" \
  "$STAGED_GO" \
  'if report.skippedEventLines > 0 {' \
  'if report.skippedEventLines < 0 {' \
  "$CHECK_PKG" \
  '^TestRecordCheckUnreadableEventLineIsUngradable$/^event_with_no_ts$' \
  'an unreadable event line: exit=0'

PIN_TEST="tools/onboarding-factory/scripts/lib/replay-pricing-pin_test.sh"
PIN_ENV='IRRLICHT_MODEL_CAPACITY_CACHE="$STAGING/reports/prices.json" '
PRICES_LIB="tools/onboarding-factory/scripts/lib/replay-prices.sh"

assert_shell_test_goes_red "run-cell.sh replay_one drops the pricing pin" \
  "tools/onboarding-factory/scripts/run-cell.sh" \
  "&& ${PIN_ENV}\"\$REPLAY_BIN\" --quiet --out \"\$out\"" \
  '&& "$REPLAY_BIN" --quiet --out "$out"' \
  "$PIN_TEST" \
  'FAIL: replay_one, caller exports a host cache path'

assert_shell_test_goes_red "run-cell-multi.sh's replay line drops the pricing pin" \
  "tools/onboarding-factory/scripts/run-cell-multi.sh" \
  "&& ${PIN_ENV}\"\$REPLAY_BIN\" --quiet --out \"\$STAGING" \
  '&& "$REPLAY_BIN" --quiet --out "$STAGING' \
  "$PIN_TEST" \
  'FAIL: multi replay, caller exports a host cache path'

assert_shell_test_goes_red "run-cell.sh exports the pricing variable to the whole rig" \
  "tools/onboarding-factory/scripts/run-cell.sh" \
  'REPLAY_BIN="$REPO_ROOT/.build/refresh/bin/replay"' \
  "REPLAY_BIN=\"\$REPO_ROOT/.build/refresh/bin/replay\""$'\n'"export ${PIN_ENV% }" \
  "$PIN_TEST" \
  'FAIL: run-cell.sh names IRRLICHT_MODEL_CAPACITY_CACHE only on its replay line'

assert_shell_test_goes_red "the host's price list is not added" \
  "$PRICES_LIB" \
  '($newer + .config.models)' \
  '(.config.models)' \
  "$PIN_TEST" \
  "FAIL: a model only the host's list has is priced from it"

assert_shell_test_goes_red "the host's price wins over the snapshot's" \
  "$PRICES_LIB" \
  '($newer + .config.models)' \
  '(.config.models + $newer)' \
  "$PIN_TEST" \
  "FAIL: a model both lists have keeps the snapshot's price"

EXPECTED_GO="tools/onboarding-factory/internal/validate/expected.go"
VALIDATE_PKG="./tools/onboarding-factory/internal/validate/"
STAYS_RED='^TestSameSessionAsStaysRedWhenNothingProvesTheReplacement$'

assert_go_test_goes_red "same_session_as does not follow a placeholder" \
  "$EXPECTED_GO" \
  'sc.RequireSID, sc.Replacement = sid, replacedBy[sid]' \
  'sc.RequireSID, sc.Replacement = sid, replacement{}' \
  "$VALIDATE_PKG" \
  '^TestSameSessionAsFollowsAPlaceholderToItsReplacement$' \
  'no event matching "working" found for session "proc-80266"'

assert_go_test_goes_red "a placeholder is followed to another process's session" \
  "$EXPECTED_GO" \
  'placeholder := fmt.Sprintf("proc-%d", ev.PID)' \
  'placeholder := "proc-80266"' \
  "$VALIDATE_PKG" \
  "$STAYS_RED/^the_session_belongs_to_another_process\$" \
  'want turn_start red'

assert_go_test_goes_red "a placeholder is followed to a session that came after it was gone" \
  "$EXPECTED_GO" \
  'return born[sid] > i' \
  'return false && born[sid] > i' \
  "$VALIDATE_PKG" \
  "$STAYS_RED/^only_a_later_session_of_the_same_process_works\$" \
  'want turn_start red'

assert_go_test_goes_red "a placeholder is followed to one of two candidates" \
  "$EXPECTED_GO" \
  'if len(there) == 1 {' \
  'if len(there) >= 1 {' \
  "$VALIDATE_PKG" \
  "$STAYS_RED/^two_sessions_of_the_process_were_there_at_the_swap\$" \
  'want turn_start red'

assert_go_test_goes_red "a placeholder that was never replaced is followed" \
  "$EXPECTED_GO" \
  'if ev.Kind != string(lifecycle.KindPreSessionRemoved) {' \
  'if false {' \
  "$VALIDATE_PKG" \
  "$STAYS_RED/^the_placeholder_was_never_replaced\$" \
  'want turn_start red'

assert_go_test_goes_red "a PID reported twice counts as two candidates" \
  "$EXPECTED_GO" \
  '!slices.Contains(byPID[placeholder], ev.SessionID)' \
  'true' \
  "$VALIDATE_PKG" \
  '^TestSameSessionAsFollowsAPlaceholderToItsReplacement$/^its_PID_is_reported_twice$' \
  'want every phase to pass'

assert_go_test_goes_red "the placeholder's old row still counts after the swap" \
  "$EXPECTED_GO" \
  'ev.SessionID == sc.RequireSID && !ev.Ts.After(sc.Replacement.At)' \
  'ev.SessionID == sc.RequireSID' \
  "$VALIDATE_PKG" \
  '^TestSameSessionAsIgnoresThePlaceholderAfterTheSwap$/^the_real_session_never_exits$' \
  'first red phase: want "teardown", got ""'

assert_go_test_goes_red "pi's basic-turn accepts the PID of any session" \
  replaydata/agents/pi/scenarios/2-1_basic-turn/expected.jsonl \
  '"relative_to":"turn_start","same_session_as":"turn_start"' \
  '"relative_to":"turn_start"' \
  "$VALIDATE_PKG" \
  '^TestPiBasicTurnWantsThePIDAndTheExitOnTheSessionThatWorked$/^only_another_session_gets_a_PID$' \
  'first red phase: want "pid_bind", got ""'

for runner in run-cell.sh run-cell-multi.sh; do
  assert_shell_test_goes_red "$runner's call that builds the price list is commented out" \
    "tools/onboarding-factory/scripts/$runner" \
    'write_replay_prices "$REPO_ROOT"' \
    ': # write_replay_prices "$REPO_ROOT"' \
    "$PIN_TEST" \
    "FAIL: $runner builds the price list before its replay"
done

assert_shell_test_goes_red "an empty snapshot is not noticed" \
  "$PRICES_LIB" \
  'if ! has_prices "$snapshot"; then' \
  'if false; then' \
  "$PIN_TEST" \
  "FAIL: an empty snapshot is a failure"

assert_go_test_goes_red "an unreadable transcript golden reads as unparsable" \
  "$STAGED_GO" \
  'case errors.As(err, &pathErr):' \
  'case false && errors.As(err, &pathErr):' \
  "$CHECK_PKG" \
  '^TestRecordCheckSaysWhenTheSoftDiffCouldNotRun$/^transcript_golden_unreadable$' \
  'want "soft diff not run" and "transcript golden could not be read"'

[[ $fails -gt 0 ]] && exit 1
echo "record-check-mutations: all mutations went red"
