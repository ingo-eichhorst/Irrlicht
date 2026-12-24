#!/usr/bin/env bash
# nightly-mutations_test.sh — committed mutation fixture for #2231 phases N1 and
# N2: the nightly re-verification's judge (`of nightly report|grade|control|
# select`), its detect step (`of release latest`) and its driver
# (scripts/nightly.sh).
#
# Everything these phases add is a new check, so none of it has a "before the fix" to run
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
#   The version check and the control run (N2; cmd/of/nightly_control.go,
#   TestNightlyLatestJudge, rows in testdata/nightly/latest-cases.json):
#    25. the version check is dropped;
#    26. "unknown" is read as a version rather than as unreadable;
#    27. the control's green and red readings are swapped;
#    28. a green control turns the red cell green;
#    29. a control that ran on another version counts;
#    30. an attempt off the requested version earns a control;
#    31. a control stopped at the time limit counts as red on both;
#    32. a night newer than the judge is judged anyway;
#    33. a latest night that names no version under test is judged anyway.
#
#   The driver's --versions latest half (N2; scripts/lib/nightly_test.sh):
#    34. a failed install falls back to the installed version;
#    35. a failed lookup falls back to the installed version;
#    36. a control that was due is driven after a halt;
#    37. a control that dirties the host does not halt the night;
#    38. an agent --shared-host refuses is installed;
#    39. the prefix goes last on PATH;
#    40. the self-update switches are not exported;
#    41. the cells share the host's tmux server;
#    42. --dry-run installs;
#    43. a column that drives a running service is tested anyway;
#    44. a red cell gets no control.
#
#   The version that wrote the sessions (#2233):
#    45. the judge does not compare it;
#    46. the judge reads an unreadable one as fine;
#    47. the driver does not record it;
#    48. the driver records nothing when it could not be read.
#
#   What a stock Mac needs (#2233):
#    49. the cells read the host's Claude history;
#    50. a claudecode cell loses the host's Claude folder too;
#    51. run-cell.sh leaves a host without timeout(1) without one;
#    52. the stand-in goes ahead of a real timeout;
#    53. the stand-in signals the command alone, not what it started;
#    54. the stand-in never kills a command that ignores the signal;
#    55. the stand-in hands on an ignored signal;
#    56. the stand-in guesses at an option it does not know.
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore that never touches git state.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="nightly-mutations"

NIGHTLY_GO="tools/onboarding-factory/cmd/of/nightly.go"
CONTROL_GO="tools/onboarding-factory/cmd/of/nightly_control.go"
RELEASE_GO="tools/onboarding-factory/cmd/of/release.go"
NIGHTLY_SH="tools/onboarding-factory/scripts/nightly.sh"
# Each driver row runs the half of the driver test that names its rule.
NIGHTLY_SH_TEST="tools/onboarding-factory/scripts/lib/nightly_test.sh installed"
NIGHTLY_SH_LATEST="tools/onboarding-factory/scripts/lib/nightly_test.sh latest"
RUN_CELL_SH="tools/onboarding-factory/scripts/run-cell.sh"
STAND_IN="tools/onboarding-factory/scripts/lib/timeout-fallback/timeout"
STAND_IN_SH="tools/onboarding-factory/scripts/lib/timeout-fallback.sh"
STAND_IN_TEST="tools/onboarding-factory/scripts/lib/timeout-fallback_test.sh"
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
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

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

assert_sh_red() { # <label> <file> <anchor> <replacement> <"test-file half"> <want>...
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

LATEST='^TestNightlyLatestJudge$'
L="--- FAIL: TestNightlyLatestJudge/"

# ── 25. the version check dropped ──
assert_go_red "the version check dropped" "$CONTROL_GO" \
  $'\tif p == "" {\n\t\treturn v' $'\tif true {\n\t\treturn v' \
  "$LATEST" "${L}a_run_that_started_on_another_version_is_never_green" "${L}a_run_that_ended_on_another_version_is_never_green" \
  "${L}a_version_the_manifest_does_not_carry_is_never_green"

# ── 26. "unknown" read as a version ──
assert_go_red "an unknown version not named unreadable" "$CONTROL_GO" \
  $'return v == "" || v == versionUnknown }' $'return v == "" }' \
  "$LATEST" "${L}an_unknown_version_is_never_green_and_is_named_unreadable"

# ── 27. the control's green/red reading swapped ──
assert_go_red "the control's reading swapped" "$CONTROL_GO" \
  $'\tif g.Outcome == verdictRed {\n\t\treturn attributionNotAttributable' $'\tif g.Outcome != verdictRed {\n\t\treturn attributionNotAttributable' \
  "$LATEST" "${L}red_on_the_new_version_and_green_on_the_control_is_drift" "${L}red_on_both_versions_is_not_attributable_to_the_version"

# ── 28. a green control turns the red cell green ──
assert_go_red "the control changing the red verdict" "$CONTROL_GO" \
  $'\tcv.Attribution, cv.AttributionReason = readControl(c, g, ag.Tested, d.Version)' \
  $'\tcv.Attribution, cv.AttributionReason = readControl(c, g, ag.Tested, d.Version)\n\tif g.Outcome == verdictGreen {\n\t\tcv.Verdict = verdictGreen\n\t}' \
  "$LATEST" "${L}red_on_the_new_version_and_green_on_the_control_is_drift"

# ── 29. a control on another version counts ──
assert_go_red "a control on another version counts" "$CONTROL_GO" \
  $'\tif p := versionProblem(c, control); p != "" {' $'\tif p := versionProblem(c, control); p != "" && false {' \
  "$LATEST" "${L}a_control_on_another_version_is_no_evidence"

# ── 30. an attempt off the requested version earns a control ──
assert_go_red "an off-version attempt earns a control" "$CONTROL_GO" \
  $'\t\tif p := versionProblem(a, tested); p != "" {' $'\t\tif p := versionProblem(a, tested); p != "" && false {' \
  "$LATEST" "${L}a_run_that_started_on_another_version_is_never_green"

# ── 31. a timed-out control counts ──
assert_go_red "a timed-out control counts" "$CONTROL_GO" \
  $'\tif c.RunRC != nil && *c.RunRC == timeoutRC {' $'\tif false {' \
  "$LATEST" "${L}a_control_stopped_at_the_time_limit_is_no_evidence"

# ── 32, 33. version fields the judge cannot trust ──
REFUSE='^TestNightlyRefusesVersionFieldsItCannotRead$'
R="--- FAIL: TestNightlyRefusesVersionFieldsItCannotRead/"
assert_go_red "a schema newer than the judge accepted" "$CONTROL_GO" \
  $'\tif m.Schema > nightSchema {' $'\tif false {' \
  "$REFUSE" "${R}a_schema_newer_than_the_judge"
assert_go_red "a ready agent with no version under test accepted" "$CONTROL_GO" \
  $'\t\tif ag.Status != agentStatusNotRun && ag.Tested == "" {' $'\t\tif false {' \
  "$REFUSE" "${R}a_ready_agent_with_no_version_under_test"

# ── 34. a failed install falls back to the installed version ──
assert_sh_red "a failed install falls back to the installed version" "$NIGHTLY_SH" \
  $'    if ! prepare_version "$agent" "$latest"; then PF_REASON="$PV_REASON"; return 0; fi\n    load_env "$(env_file "$agent" "$latest")"' \
  $'    if prepare_version "$agent" "$latest"; then load_env "$(env_file "$agent" "$latest")"; else PF_TESTED="$PF_INSTALLED"; echo "PATH=$PATH" > "$(env_file "$agent" "$PF_TESTED")"; fi' \
  "$NIGHTLY_SH_LATEST" "FAIL: a failed install is NOT RUN — expected [not_run] got [ready]" \
  "FAIL: and never driven on the installed version — expected [0] got ["

# ── 35. a failed lookup falls back to the installed version ──
assert_sh_red "a failed lookup falls back to the installed version" "$NIGHTLY_SH" \
  $'  if [[ -z "$latest" ]]; then' $'  latest="${latest:-$PF_INSTALLED}"\n  if [[ -z "$latest" ]]; then' \
  "$NIGHTLY_SH_LATEST" "FAIL: a failed lookup installs nothing — expected [0] got [1]" \
  "FAIL: a failed lookup is never driven — expected [0] got [1]"

# ── 36. a control that was due driven after a halt ──
assert_sh_red "a control driven after a halt" "$NIGHTLY_SH" \
  $'  if [[ -n "$HALT_REASON" ]]; then record_control_not_run' $'  if false; then record_control_not_run' \
  "$NIGHTLY_SH_LATEST" "FAIL: a halt prevents the control that was due — expected [2] got [3]"

# ── 37. a control that dirties the host does not halt the night ──
assert_sh_red "a control's halt ignored" "$NIGHTLY_SH" \
  $'  check_halt "$agent" "$cell (control on $version)"' $'  true' \
  "$NIGHTLY_SH_LATEST" "FAIL: a control that dirties the host halts the next cell — expected [0] got [" \
  "FAIL: and the next agent — expected [0] got [1]"

# ── 38. an agent --shared-host refuses is installed ──
assert_sh_red "a shared-host agent installed" "$NIGHTLY_SH" \
  $'  if [[ "$SHARED_HOST" == 1 ]] && printf \'%s\\n\' "$UNISOLATABLE"' \
  $'  if [[ "$SHARED_HOST" == 1 && "$VERSIONS" == installed ]] && printf \'%s\\n\' "$UNISOLATABLE"' \
  "$NIGHTLY_SH_LATEST" "FAIL: only codex was installed"

# ── 39. the prefix last on PATH ──
assert_sh_red "the prefix last on PATH" "$NIGHTLY_SH" \
  $'"$bindir" "$PATH" > "$envf"' $'"$PATH" "$bindir" > "$envf"' \
  "$NIGHTLY_SH_LATEST" "FAIL: preflight saw the version under test" \
  "FAIL: the run asked for it, started and ended on it — expected [0.180.0 0.180.0 0.180.0] got [0.180.0 0.179.0 0.179.0"

# ── 40. the self-update switches not exported ──
assert_sh_red "the self-update switches not exported" "$NIGHTLY_SH" \
  $'    printf \'%s\\n\' "$kv" >> "$envf" || die' $'    true || die' \
  "$NIGHTLY_SH_LATEST" "FAIL: the self-update switch reached the run"

# ── 41. the cells share the host's tmux server ──
assert_sh_red "the host's tmux server shared" "$NIGHTLY_SH" \
  $'    RUN_ENV+=("TMUX_TMPDIR=$OWN_TMUX")' $'    true' \
  "$NIGHTLY_SH_LATEST" "FAIL: the run has a tmux directory of its own"

# ── 42. --dry-run installs ──
assert_sh_red "--dry-run installs" "$NIGHTLY_SH" \
  $'  if [[ "$DRY_RUN" == 1 ]]; then\n    if ! agent_install_recipe' $'  if false; then\n    if ! agent_install_recipe' \
  "$NIGHTLY_SH_LATEST" "FAIL: dry run installs nothing — expected [0] got ["

# ── 43. a column that drives a running service is tested anyway ──
assert_sh_red "a running service's column tested anyway" "$NIGHTLY_SH" \
  $'  if [[ "$bin" == "$CLI_VERSION_FROM_STORE" ]]; then' $'  if false; then' \
  "$NIGHTLY_SH_LATEST" "FAIL: a column that drives a running service is NOT RUN" "FAIL: and not installed — expected [0] got [1]"

# ── 44. a red cell gets no control ──
assert_sh_red "a red cell gets no control" "$NIGHTLY_SH" \
  $'      if [[ "$VERSIONS" == latest ]]; then control_run' $'      if false; then control_run' \
  "$NIGHTLY_SH_LATEST" "FAIL: two attempts and one control — expected [3] got [2]"

# ── 45, 46. the version that wrote the sessions, in the judge ──
assert_go_red "a session's version not compared" "$CONTROL_GO" \
  $'\t\tif v != want {' $'\t\tif false {' \
  "$LATEST" "${L}a_session_written_by_another_version_is_never_green_and_has_no_control" \
  "${L}a_control_whose_session_another_version_wrote_is_no_evidence"
assert_go_red "an unreadable session version not named" "$CONTROL_GO" \
  $'\t\tif unreadable(v) {' $'\t\tif false {' \
  "$LATEST" "${L}a_session_whose_version_is_unreadable_is_never_green"

# ── 47, 48. the version that wrote the sessions, in the driver ──
assert_sh_red "a session's version not recorded" "$NIGHTLY_SH" \
  $'    svers="$(session_versions "$agent" "$bundle" "$tag")"' $'    true' \
  "$NIGHTLY_SH_LATEST" "FAIL: the session's version is recorded"
assert_sh_red "an unreadable session version not recorded" "$NIGHTLY_SH" \
  $'    out="unknown"' $'    out=""' \
  "$NIGHTLY_SH_LATEST" "FAIL: one that cannot be read is recorded as unknown"

# ── 49, 50. whose Claude history the recording daemon reads ──
assert_sh_red "the cells read the host's Claude history" "$NIGHTLY_SH" \
  $'  [[ "$agent" == claudecode ]] || RUN_ENV+=("CLAUDE_CONFIG_DIR=' $'  true || RUN_ENV+=("CLAUDE_CONFIG_DIR=' \
  "$NIGHTLY_SH_TEST" "FAIL: and holds nothing"
assert_sh_red "a claudecode cell loses the host's folder too" "$NIGHTLY_SH" \
  $'  [[ "$agent" == claudecode ]] || RUN_ENV+=("CLAUDE_CONFIG_DIR=' $'  false || RUN_ENV+=("CLAUDE_CONFIG_DIR=' \
  "$NIGHTLY_SH_TEST" "FAIL: a claudecode cell keeps the host's own"

# ── 51. run-cell.sh on a host without timeout(1) ──
# The host this runs on may have one; there the row could not go red, so it is
# judged only where the rule matters.
if type -P timeout >/dev/null; then
  echo "ok  a host without timeout: not judged here, this host has $(type -P timeout)"
else
  RUN_BUNDLE_E2E_ONLY=timeout assert_sh_red "a host without timeout left without one" "$RUN_CELL_SH" \
    $'\ntimeout_fallback_path\n' $'\n: timeout_fallback_path\n' \
    "tools/onboarding-factory/scripts/lib/run-cell-bundle_test.sh" "FAIL: the driver's timeout ran its command — expected [0] got [127]"
fi

# ── 52. the stand-in ahead of a real timeout ──
assert_sh_red "the stand-in ahead of a real timeout" "$STAND_IN_SH" \
  $'  type -P timeout >/dev/null && return 0\n  dir="$(cd "${BASH_SOURCE[0]%/*}" && pwd)" || return 1\n  export PATH="$PATH:$dir/timeout-fallback"' \
  $'  dir="$(cd "${BASH_SOURCE[0]%/*}" && pwd)" || return 1\n  export PATH="$dir/timeout-fallback:$PATH"' \
  "$STAND_IN_TEST" "FAIL: a host with a timeout keeps its own"

# ── 53 to 56. what the stand-in does ──
assert_sh_red "only the command itself signalled" "$STAND_IN" \
  $'\'IGNORE\'; kill $_[0], 0 }' $'\'IGNORE\'; kill $_[0], $pid }' \
  "$STAND_IN_TEST" "FAIL: what it started is stopped too"
assert_sh_red "a command that ignores the signal never killed" "$STAND_IN" \
  $'    alarm $grace if $grace;' $'    alarm 0;' \
  "$STAND_IN_TEST" "FAIL: is killed after the grace time: 137"
assert_sh_red "an ignored signal handed on" "$STAND_IN" \
  $'    $SIG{$signal} = \'DEFAULT\';\n' '' \
  "$STAND_IN_TEST" "FAIL: it got the signal asked for, though started in the background"
assert_sh_red "an unknown option guessed at" "$STAND_IN" \
  $'    else  { refuse("\'$option\' is not supported") }' $'    else  { }' \
  "$STAND_IN_TEST" "FAIL: an unknown option is 125"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
