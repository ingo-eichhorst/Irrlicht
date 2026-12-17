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
#      → TestRecordCheckUnreadableEventLineIsUngradable/event_with_no_ts.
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

[[ $fails -gt 0 ]] && exit 1
echo "record-check-mutations: all mutations went red"
