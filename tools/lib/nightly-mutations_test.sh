#!/usr/bin/env bash
# nightly-mutations_test.sh — committed mutation fixture for #2231 phase N1: the
# nightly re-verification's judge (`of nightly report|grade|select`), its detect
# step (`of release latest`) and its driver (scripts/nightly.sh).
#
# Everything N1 adds is a new check, so none of it has a "before the fix" to run
# red; each rule is protected by removing it and requiring the named test to go
# red with the named message (docs/testing-philosophy.md). A mutation that goes
# red for the wrong reason (a build break, a parse error, a different row) is a
# failure of this fixture, not a pass.
#
#   The judge (cmd/of/nightly.go; TestNightlyJudge, rows in
#   testdata/nightly/cases.json):
#     1. zero cells ran → the night is no longer red;
#     2. the complete marker is not looked for;
#     3. the ref moving is not noticed;
#     4. replaydata/ changing is not noticed;
#     5. an end ref that was never recorded is read as a moved ref (the wrong
#        reason) rather than as "not recorded";
#     6. a red first attempt that goes green on the retry stays red;
#     7. an ungradable run (`of record check` exit 2) is graded green;
#     8. a pre-staging exit is no longer NOT RUN;
#     9. a selected cell with no attempt is graded green;
#    10. cells.jsonl read leniently → an unknown field is accepted.
#
#   Detect (cmd/of/release.go; TestReleaseLatest*):
#    11. a lookup error is reported as success ("up to date") instead of exit 2;
#    12. the major filter off;
#    13. the prerelease exclusion off;
#    14. yanked PyPI releases counted;
#    15. kind none exits 0 instead of 3.
#
#   The driver (scripts/nightly.sh; scripts/lib/nightly_test.sh):
#    16. a red first attempt is not retried;
#    17. a not-run first attempt is retried too;
#    18. --shared-host stops skipping claudecode;
#    19. a preflight `not_run` is read as ready;
#    20. a missing preflight lib no longer refuses by name;
#    21. a dirty replaydata/agents/ no longer refuses;
#    22. the coexist env is set but not exported to run-cell;
#    23. the complete marker is never written;
#    24. replaydata/ changing during the night is never recorded.
#
#   25. tools/preflight.sh's fixture_gate line for this fixture dropping a file a row
#       mutates → preflight_trigger_check names it.
#
# preflight_trigger_check runs first, in every mode and on a dirty tree too (it
# mutates nothing): tools/preflight.sh --changed selects this fixture by a
# regex (its fixture_gate line, a selection edge of the mutation-suite gate
# since #2237), and a push editing only a file a row mutates would otherwise
# skip it, leaving a stranded anchor to fail first in CI (#1209).
# `--trigger-only` runs just that check; row 25 uses it.
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore that never touches git state.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="nightly-mutations"

NIGHTLY_GO="tools/onboarding-factory/cmd/of/nightly.go"
NIGHTLY_GO_TEST="tools/onboarding-factory/cmd/of/nightly_test.go"
NIGHTLY_CASES="tools/onboarding-factory/cmd/of/testdata/nightly/cases.json"
RELEASE_GO="tools/onboarding-factory/cmd/of/release.go"
RELEASE_GO_TEST="tools/onboarding-factory/cmd/of/release_test.go"
NIGHTLY_SH="tools/onboarding-factory/scripts/nightly.sh"
NIGHTLY_SH_TEST="tools/onboarding-factory/scripts/lib/nightly_test.sh"
# Every file a row below mutates (row 25's tools/preflight.sh aside: the suite
# gate's own trigger matches it), plus the test files whose names the rows are
# judged by. A row with a new target adds it here.
TRIGGER_PROBES=("$NIGHTLY_GO" "$NIGHTLY_GO_TEST" "$NIGHTLY_CASES" "$RELEASE_GO" "$RELEASE_GO_TEST" "$NIGHTLY_SH" "$NIGHTLY_SH_TEST")

# preflight_trigger_check: the "nightly mutation fixture" fixture_gate line in
# tools/preflight.sh (a selection edge since #2237) fires on every
# TRIGGER_PROBES file and still scopes.
preflight_trigger_check() {
  local pf="$REPO_ROOT/tools/preflight.sh" re probe bad=0
  re="$(grep -a -B1 -F '"nightly mutation fixture" bash tools/lib/nightly-mutations_test.sh' "$pf" \
        | sed -nE "s/^[[:space:]]*fixture_gate '([^']*)'.*/\1/p")"
  if [[ -z "$re" || "$re" == *$'\n'* ]]; then
    echo "FAIL: preflight-trigger: COULD NOT LOOK — want exactly one fixture_gate line for the"
    echo "      nightly mutation fixture in $pf; the scan has gone blind, not the trigger wrong"
    return 1
  fi
  for probe in "${TRIGGER_PROBES[@]}"; do
    if ! grep -qE -- "$re" <<<"$probe"; then
      echo "FAIL: preflight-trigger: the nightly gate does NOT fire on $probe — a push editing"
      echo "      only that file skips this fixture. Regex: $re"
      bad=1
    fi
  done
  # Vacuity guard: a regex matching everything would satisfy every probe above.
  if grep -qE -- "$re" <<<"tools/onboarding-factory/cmd/of/main.go"; then
    echo "FAIL: preflight-trigger: the nightly gate fires on cmd/of/main.go too — it has stopped scoping. Regex: $re"
    bad=1
  fi
  [[ $bad -eq 0 ]] && echo "ok  preflight-trigger (the gate fires on all ${#TRIGGER_PROBES[@]} files and still scopes)"
  return $bad
}

preflight_trigger_check
trigger_rc=$?
[[ "${1:-}" == "--trigger-only" ]] && exit "$trigger_rc"

for tool in git jq go; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: $NAME — $tool not found" >&2; exit 1; }
done
[[ -x "$MUTATE_SH" ]] || { echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2; exit 1; }

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (rows skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit "$trigger_rc"
fi

fails=$trigger_rc

# The driver rows reuse one unmutated `of`: they mutate nightly.sh, not Go.
OF_BIN="$(mktemp "${TMPDIR:-/tmp}/nightly-mut-of.XXXXXX")" || { echo "FAIL: $NAME — cannot create a temp file" >&2; exit 1; }
trap 'rm -f "$OF_BIN"' EXIT
(cd "$REPO_ROOT" && go build -o "$OF_BIN" ./tools/onboarding-factory/cmd/of) || { echo "FAIL: $NAME — cannot build of" >&2; exit 1; }
export NIGHTLY_TEST_REAL_OF="$OF_BIN"

# judge <label> <mutate-rc> <output> <red-marker> <want>...: mutate.sh applied
# and restored; the inner test went red (its own marker says so); and it went
# red for every named reason, not because the mutation broke the build or the
# parse.
judge() {
  local label="$1" rc="$2" out="$3" red="$4" want
  shift 4
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — not that the guard is fine."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if ! grep -qF -- "$red" <<<"$out"; then
    if grep -qE '(GO_TEST|SH_TEST)_RC=[1-9]' <<<"$out"; then
      echo "FAIL: $label — the test exited non-zero WITHOUT reporting a failure: it could not run"
      echo "      under the mutation, which is not evidence about the guard."
    else
      echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
      echo "      what it claims to protect."
    fi
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if grep -qE '^# |build failed|undefined:|syntax error' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD or the shell parse, not the guard."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL: $label — the test failed, but not with the expected message."
      echo "      wanted to find: $want"
      echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
    fi
  done
  echo "ok  $label ($# reason(s))"
  return 0
}

assert_sh_red() { # <label> <file> <anchor> <replacement> <test-file> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "bash $5 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "FAIL:" "${@:6}"
}

assert_go_red() { # <label> <file> <anchor> <replacement> <run> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "go test ./tools/onboarding-factory/cmd/of/ -run '$5' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "--- FAIL" "${@:6}"
}

JUDGE='^TestNightlyJudge$'
J="--- FAIL: TestNightlyJudge/"

# ── 1. zero cells ran no longer red ──
assert_go_red "zero cells ran no longer red" "$NIGHTLY_GO" \
  $'\tif ran == 0 {' $'\tif false {' \
  "$JUDGE" "${J}zero_cells_ran_is_a_red_night" "${J}a_night_that_selected_nothing_is_a_red_night"

# ── 2. the complete marker not looked for ──
assert_go_red "the complete marker not looked for" "$NIGHTLY_GO" \
  $'\tif !nd.complete {' $'\tif false {' \
  "$JUDGE" "${J}a_missing_complete_marker_is_a_red_night"

# ── 3. the ref moving not noticed ──
assert_go_red "the ref moving not noticed" "$NIGHTLY_GO" \
  $'\tcase m.RefEnd != m.Ref:' $'\tcase false:' \
  "$JUDGE" "${J}a_moved_ref_is_a_red_night"

# ── 4. replaydata/ changing not noticed ──
assert_go_red "replaydata changing not noticed" "$NIGHTLY_GO" \
  $'\tcase *m.ReplaydataChanged:' $'\tcase false:' \
  "$JUDGE" "${J}a_changed_replaydata_is_a_red_night"

# ── 5. an unrecorded end ref read as a moved one ──
assert_go_red "an unrecorded end ref not named as such" "$NIGHTLY_GO" \
  $'\tcase m.RefEnd == "":' $'\tcase false:' \
  "$JUDGE" "${J}an_end_ref_that_was_never_recorded_is_a_red_night"

# ── 6. a red cell that goes green on the retry stays red ──
assert_go_red "a retry that goes green stays red" "$NIGHTLY_GO" \
  $'\tif second.Outcome == verdictGreen || second.Outcome == verdictYellow {' $'\tif false {' \
  "$JUDGE" "${J}red_then_green_on_the_retry_is_a_flaky_green"

# ── 7. an ungradable run graded green ──
assert_go_red "an ungradable run graded green" "$NIGHTLY_GO" \
  $'\t\treturn attemptVerdict{verdictRed, "ungradable: "' $'\t\treturn attemptVerdict{verdictGreen, "ungradable: "' \
  "$JUDGE" "${J}an_ungradable_run_is_red,_never_green"

# ── 8. a pre-staging exit no longer NOT RUN ──
assert_go_red "a pre-staging exit no longer NOT RUN" "$NIGHTLY_GO" \
  $'\t\tif a.RunRC != nil && slices.Contains(preStagingRCs, *a.RunRC) {' $'\t\tif false {' \
  "$JUDGE" "${J}a_pre-staging_exit_is_NOT_RUN_carrying_the_reason,_and_is_not_retried"

# ── 9. a selected cell with no attempt graded green ──
assert_go_red "a selected cell with no attempt graded green" "$NIGHTLY_GO" \
  $'\t\tcv.Verdict, cv.Reason = verdictRed, "selected but no attempt was recorded"' \
  $'\t\tcv.Verdict, cv.Reason = verdictGreen, "selected but no attempt was recorded"' \
  "$JUDGE" "${J}a_selected_cell_with_no_attempt_is_red"

# ── 10. cells.jsonl read leniently ──
assert_go_red "an unknown field accepted" "$NIGHTLY_GO" \
  $'\tdec.DisallowUnknownFields()\n' $'\t_ = dec\n' \
  '^TestNightlyReportReadsOnlyWhatItCanTrust$' \
  "--- FAIL: TestNightlyReportReadsOnlyWhatItCanTrust/a_cells.jsonl_line_with_an_unknown_field"

# ── 11. a lookup error reported as success ──
assert_go_red "a lookup error reported as success" "$RELEASE_GO" \
  $'\tcands, err := listStableVersions(src)\n\tif err != nil {\n\t\tres.Reason = err.Error()\n\t\treturn res, exitUsage' \
  $'\tcands, err := listStableVersions(src)\n\tif err != nil {\n\t\tres.Reason = err.Error()\n\t\treturn res, exitOK' \
  '^(TestReleaseLatest|TestReleaseLatestRegistryErrors)$' \
  "--- FAIL: TestReleaseLatestRegistryErrors" "--- FAIL: TestReleaseLatest/a_registry_error_exits_2"

# ── 12. the major filter off ──
assert_go_red "the major filter off" "$RELEASE_GO" \
  $'\t\tif major != "" && strings.SplitN(c.Version, ".", 2)[0] != strings.TrimSuffix(major, ".x") {' \
  $'\t\tif false {' \
  '^TestReleaseLatest$' "--- FAIL: TestReleaseLatest/npm:_the_highest_stable"

# ── 13. the prerelease exclusion off ──
assert_go_red "the prerelease exclusion off" "$RELEASE_GO" \
  $'regexp.MustCompile(`^[0-9]+(\\.[0-9]+){1,3}$`)' $'regexp.MustCompile(`^[0-9]+(\\.[0-9]+){1,3}([-+].*)?$`)' \
  '^TestReleaseLatest$' "--- FAIL: TestReleaseLatest/npm:_the_highest_stable"

# ── 14. yanked PyPI releases counted ──
assert_go_red "yanked PyPI releases counted" "$RELEASE_GO" \
  $'\t\t\tif f.Yanked {\n\t\t\t\tcontinue\n\t\t\t}' $'\t\t\tif false {\n\t\t\t\tcontinue\n\t\t\t}' \
  '^TestReleaseLatest$' "--- FAIL: TestReleaseLatest/pypi:_yanked_and_release-candidate_versions_are_skipped"

# ── 15. kind none exits 0 ──
assert_go_red "kind none exits 0" "$RELEASE_GO" \
  $'\tif src.Kind == releaseKindNone {\n\t\treturn res, exitNoSource' $'\tif src.Kind == releaseKindNone {\n\t\treturn res, exitOK' \
  '^TestReleaseLatest$' "--- FAIL: TestReleaseLatest/kind_none_exits_3"

# ── 16. a red first attempt not retried ──
assert_sh_red "a red first attempt not retried" "$NIGHTLY_SH" \
  $'    if [[ -z "$HALT_REASON" && "$ATTEMPT_OUTCOME" == "red" ]]; then' $'    if false; then' \
  "$NIGHTLY_SH_TEST" "FAIL: run-cell called exactly twice — expected [2] got [1]"

# ── 17. a not-run first attempt retried too ──
assert_sh_red "a not-run first attempt retried" "$NIGHTLY_SH" \
  $'    if [[ -z "$HALT_REASON" && "$ATTEMPT_OUTCOME" == "red" ]]; then' $'    if [[ -z "$HALT_REASON" && "$ATTEMPT_OUTCOME" != "green" ]]; then' \
  "$NIGHTLY_SH_TEST" "FAIL: called once — expected [1] got [2]"

# ── 18. --shared-host no longer skips claudecode ──
assert_sh_red "--shared-host no longer skips claudecode" "$NIGHTLY_SH" \
  $'  if [[ "$SHARED_HOST" == 1 ]] && printf \'%s\\n\' "$UNISOLATABLE" | grep -qxF -- "$agent"; then' $'  if false; then' \
  "$NIGHTLY_SH_TEST" "FAIL: claudecode not run — expected [not_run] got [ready]"

# ── 18b. --shared-host skipping claudecode only, not the whole Unisolatable set ──
assert_sh_red "--shared-host skipping only claudecode" "$NIGHTLY_SH" \
  $'  if [[ "$SHARED_HOST" == 1 ]] && printf \'%s\\n\' "$UNISOLATABLE" | grep -qxF -- "$agent"; then' \
  $'  if [[ "$SHARED_HOST" == 1 && "$agent" == "claudecode" ]]; then' \
  "$NIGHTLY_SH_TEST" "FAIL: opencode (righome.Unisolatable) not run too — expected [not_run] got [ready]"

# ── 18c. the unisolatable list read short of righome.Unisolatable ──
assert_go_red "the unisolatable list not read from righome" "$NIGHTLY_GO" \
  $'slices.Sorted(maps.Keys(righome.Unisolatable))' \
  $'slices.DeleteFunc(slices.Sorted(maps.Keys(righome.Unisolatable)), func(k string) bool { return k == "opencode" })' \
  '^TestNightlyUnisolatableIsRighomesTable$' "--- FAIL: TestNightlyUnisolatableIsRighomesTable"

# ── 18d. a host-dirtying failure no longer halts the night ──
assert_sh_red "a host-dirtying failure no longer halts" "$NIGHTLY_SH" \
  $'HALT_REASON="halted after $1/$2: $why";' $'HALT_REASON="";' \
  "$NIGHTLY_SH_TEST" "FAIL: the next cell is never driven — expected [0] got [1]"

# ── 18e. a timeout not treated as a halt ──
assert_sh_red "a timeout not treated as a halt" "$NIGHTLY_SH" \
  $'if [[ "$ATTEMPT_RC" == 124 ]]; then why=timeout; else' $'if false; then why=timeout; else' \
  "$NIGHTLY_SH_TEST" "FAIL: no retry after a timeout — expected [1] got [2]"

# ── 18f. cells left undriven by a halt no longer NOT RUN ──
assert_go_red "halted cells no longer NOT RUN" "$NIGHTLY_GO" \
  $'\tif a.Halted != "" {' $'\tif false {' \
  "$JUDGE" "${J}cells_left_undriven_after_a_halt_are_NOT_RUN_with_the_halt_reason_and_the_night_is_red"

# ── 18g. a refused cell among green cells vanishing into a green night ──
assert_go_red "a refused cell vanishing into a green night" "$NIGHTLY_GO" \
  $'\t\t\tyellow = true\n\t\t\tif c.Halted {' $'\t\t\tif c.Halted {' \
  "$JUDGE" "${J}one_refused_cell_among_green_cells_makes_the_night_yellow"

# ── 18h. latest taken as the largest number, not the newest published ──
assert_go_red "latest taken as the largest number" "$RELEASE_GO" \
  $'\tcase !a.Published.Equal(b.Published):\n\t\treturn a.Published.After(b.Published)' $'\tcase false:\n\t\treturn false' \
  '^TestReleaseLatestIsTheNewestPublishedNotTheLargestNumber$' \
  "--- FAIL: TestReleaseLatestIsTheNewestPublishedNotTheLargestNumber"

# ── 19. a preflight not_run read as ready ──
assert_sh_red "a preflight not_run read as ready" "$NIGHTLY_SH" \
  $'    ok) PF_STATUS="ready" ;;' $'    ok|not_run*) PF_STATUS="ready" ;;' \
  "$NIGHTLY_SH_TEST" "FAIL: run-cell never called — expected [0] got [1]"

# ── 20. a missing preflight lib no longer refuses by name ──
assert_sh_red "a missing preflight lib no longer refused by name" "$NIGHTLY_SH" \
  $'[[ -f "$PREFLIGHT_LIB" ]] || die' $'[[ -f "$PREFLIGHT_LIB" ]] || true die' \
  "$NIGHTLY_SH_TEST" "FAIL: names the lib"

# ── 21. a dirty replaydata/agents/ no longer refuses ──
assert_sh_red "a dirty replaydata/agents no longer refuses" "$NIGHTLY_SH" \
  $'  if [[ -n "$dirty" ]]; then' $'  if false; then' \
  "$NIGHTLY_SH_TEST" "FAIL: exit 2 — expected [2] got [0]"

# ── 22. the coexist env not exported ──
assert_sh_red "the coexist env not exported" "$NIGHTLY_SH" \
  $'export IRRLICHT_ONBOARD_HOME IRRLICHT_ONBOARD_BIND_ADDR' $'true IRRLICHT_ONBOARD_HOME IRRLICHT_ONBOARD_BIND_ADDR' \
  "$NIGHTLY_SH_TEST" "FAIL: IRRLICHT_ONBOARD_HOME — expected [non-empty] got [empty]"

# ── 23. the complete marker never written ──
assert_sh_red "the complete marker never written" "$NIGHTLY_SH" \
  $': > "$NIGHT_DIR/complete" || die' $'true || die' \
  "$NIGHTLY_SH_TEST" "FAIL: complete marker — expected [present] got [absent]"

# ── 24. replaydata/ changing never recorded ──
assert_sh_red "replaydata changing never recorded" "$NIGHTLY_SH" \
  $'[[ -n "$rd_status" ]] && RD_CHANGED=true' $'[[ -n "$rd_status" ]] && RD_CHANGED=false' \
  "$NIGHTLY_SH_TEST" "FAIL: replaydata_changed recorded — expected [true] got [false]"

# ── 25. the preflight trigger losing a probed file ──
assert_sh_red "the preflight trigger losing release.go" tools/preflight.sh \
  'cmd/of/(nightly|release)(_test)?\.go' 'cmd/of/(nightly)(_test)?\.go' \
  "tools/lib/$NAME""_test.sh --trigger-only" \
  "FAIL: preflight-trigger: the nightly gate does NOT fire on $RELEASE_GO"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
