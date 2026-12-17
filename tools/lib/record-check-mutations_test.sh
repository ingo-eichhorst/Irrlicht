#!/usr/bin/env bash
# record-check-mutations_test.sh — committed mutation fixture for #2229's
# `of record check` (tools/onboarding-factory/cmd/of/check.go).
#
# The verb is new, so its tests have no "before the fix" beyond the absent
# verb. Each mutation below breaks one thing a test claims to protect and
# requires that test to go red with its own message:
#
#   1. the observations axis reports pass without grading
#      → TestRecordCheckRedOnPerturbedObservation;
#   2. a known_failing cell's failing phase is no longer accepted
#      → TestRecordCheckKnownFailingMirrorsVerify/state;
#   3. a known_failing record assertion that passes is no longer red
#      → TestRecordCheckKnownFailingMirrorsVerify/record_assertion...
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
  local label="$1" anchor="$2" replacement="$3" run="$4" want="$5"
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$CHECK_GO" "$anchor" "$replacement" \
    bash -c "go test ./tools/onboarding-factory/cmd/of/ -run '$run' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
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

assert_go_test_goes_red "observations axis passes without grading" \
  'observationsAxis(obs, err)' \
  'checkAxis{Axis: "observations", Verdict: axisPass}' \
  '^TestRecordCheckRedOnPerturbedObservation$' \
  'perturbed observation: exit=0'

assert_go_test_goes_red "known_failing state no longer accepted" \
  $'\tcase report.Meta.KnownFailing:\n\t\taxis.Verdict = axisKnownFailing' \
  $'\tcase report.Meta.KnownFailing:\n\t\taxis.Verdict = axisFail' \
  '^TestRecordCheckKnownFailingMirrorsVerify$/^state$' \
  'known_failing cell with a failing phase: exit=1'

assert_go_test_goes_red "a passing known_failing assertion is not red" \
  $'\tcase !report.ExpectedPass():\n\t\taxis.Verdict = axisFail' \
  $'\tcase !report.ExpectedPass():\n\t\taxis.Verdict = axisPass' \
  '^TestRecordCheckKnownFailingMirrorsVerify$/^record_assertion' \
  'an unexpectedly passing known_failing assertion: exit=0'

[[ $fails -gt 0 ]] && exit 1
echo "record-check-mutations: all mutations went red"
