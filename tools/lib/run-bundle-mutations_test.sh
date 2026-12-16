#!/usr/bin/env bash
# run-bundle-mutations_test.sh — committed mutation fixture for #2223's durable
# run bundle (tools/onboarding-factory/scripts/lib/run-bundle.sh) and its
# per-step marks (replaydata/_lib/drive/steps.sh). Each row breaks one thing the
# change added and requires the test that owns it to go red with the named
# message:
#
# The runner end to end (run-cell-bundle_test.sh, a stub-driver run-cell.sh
# whose replay fails):
#   1. the EXIT handler never armed → the run leaves no verdict anywhere;
#   2. the handler's staging copy deleted → the bundle holds no evidence;
#   3. spawn-record-daemon.sh's disarm clearing the EXIT trap again (the
#      pre-#2223 `trap - EXIT`) → an exit after the explicit daemon stop runs
#      no handler, so no verdict — the defect this ticket was filed for;
# The lib's own guards (run-bundle_test.sh):
#   4. prune ignoring find's exit status → a find that failed reads as
#      "nothing to prune";
#   5. prune not removing what it found → an expired bundle stays;
#   6. an empty KEEP_DAYS defaulting to 30 → it is no longer refused;
#   7. prune's current-run guard dropped → the current run's bundle goes;
#   8. arm merging into a bundle path that already exists → two runs mixed;
#   9. the agent homes and the config backup copied → credentials in the
#      bundle;
#  10. a teardown failing on a clean exit returning 0 → it reads as success;
# The step marks:
#  11. one driver's drive_step_mark removed → recipe-lint_test.sh's fleet rule
#      names that driver;
#  12. a failed capture leaving its empty snapshot file → steps_test.sh;
# The verdict code:
#  13. classify-failure.sh's exited_without_verdict arm deleted →
#      classify-failure_test.sh's writer tripwire names the code.
# The review's findings (PR #2242), each fix mutated away:
#  14. no-verdict-with-status-0 exiting 0 again → a set -u abort after staging
#      reads as success (F1);
#  15. the handler keeping the runner's stdout → a dead stdout pipe leaks into
#      the handler's captures and the manifest comes out empty (F2);
#  16. failed_at always claiming an exact line → a set -e abort inside a
#      function names the function's definition line as the culprit (F3);
#  17. prune trusting the file name alone → a hand-copied staging dir is
#      deleted (F4);
#  18. start_recipe_mock not handing its teardown to the handler → a TERMed
#      mock-backed run leaves the mock running (F5).
# The teardown list (the /simplify pass):
#  19. run_bundle_add_teardown accepting a teardown with no handler armed → a
#      teardown nothing will run is registered silently.
#
# Each row runs only the section of its test that proves it (the tests'
# *_ONLY selectors): the whole file took 15.3 s on the reference host
# (`time bash tools/lib/run-bundle-mutations_test.sh`, 2026-12-17).

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
LIB_DIR="tools/onboarding-factory/scripts/lib"
E2E_TEST="$LIB_DIR/run-cell-bundle_test.sh"
LIB_TEST="$LIB_DIR/run-bundle_test.sh"

[[ -x "$MUTATE_SH" ]] || { echo "FAIL: run-bundle-mutations — $MUTATE_SH is missing or not executable" >&2; exit 1; }

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "run-bundle-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/run-bundle-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0
quote_output() { sed 's/^/      | /'; return 0; }

# assert_red <label> <file> <anchor> <replacement> <want> <test-cmd>
#   <test-cmd> is one shell string run from the repo root under the mutation.
assert_red() {
  local label="$1" out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "$6 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc): a STALE or ambiguous anchor, not a clean guard."
    echo "$out" | quote_output; fails=$((fails + 1)); return 0
  fi
  if grep -q 'SH_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation."
    echo "$out" | quote_output; fails=$((fails + 1)); return 0
  fi
  if ! grep -q 'FAIL:' <<<"$out"; then
    echo "FAIL: $label — the test exited non-zero WITHOUT reporting a failure: it could"
    echo "      not run under the mutation, which is not evidence about the guard."
    echo "$out" | quote_output; fails=$((fails + 1)); return 0
  fi
  if grep -q 'syntax error' <<<"$out"; then
    echo "FAIL: $label — the mutation broke a parse, not the guard."
    echo "$out" | quote_output; fails=$((fails + 1)); return 0
  fi
  if ! grep -qF -- "$5" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $5"
    echo "$out" | quote_output; fails=$((fails + 1)); return 0
  fi
  echo "ok  $label"
  return 0
}

# The selectors themselves: a name a test does not have must fail it, with no
# FAIL: line, so a typo in a row below reads as "could not run", never green.
for sel in "RUN_BUNDLE_E2E_ONLY $E2E_TEST" "RUN_BUNDLE_TEST_ONLY $LIB_TEST"; do
  var="${sel%% *}" t="${sel#* }"
  out="$(cd "$REPO_ROOT" && env "$var=no-such-section" bash "$t" 2>&1)"; rc=$?
  if [[ $rc -eq 0 ]] || grep -q 'FAIL:' <<<"$out" || ! grep -q "matched no" <<<"$out"; then
    echo "FAIL: $t accepted a section it does not have (rc $rc)"
    echo "$out" | quote_output; fails=$((fails + 1))
  else
    echo "ok  $t refuses an unknown section"
  fi
done

LIB="$LIB_DIR/run-bundle.sh"
SRD="$LIB_DIR/spawn-record-daemon.sh"
E2E="RUN_BUNDLE_E2E_ONLY=replay bash $E2E_TEST"

# ── 1-3: the runner end to end ──
assert_red "the EXIT handler never armed" "$LIB" \
  '  trap run_bundle_on_exit EXIT' '  : trap never armed' \
  "FAIL: the STAGING dir now has a verdict too" "$E2E"
assert_red "the staging copy deleted" "$LIB" \
  '  if ! _run_bundle_copy_tree "$RUN_BUNDLE_STAGING" "$RUN_BUNDLE_DIR" 0 ""; then' '  if false; then' \
  "FAIL: bundle holds daemon.log" "$E2E"
assert_red "the daemon lib's disarm clears the trap again (the pre-#2223 bug)" "$SRD" \
  '  [[ -n "$RECORD_DAEMON_EXIT_HANDLER" ]] || trap - EXIT' '  trap - EXIT' \
  "FAIL: the STAGING dir now has a verdict too" "$E2E"

# ── 4-10: the lib's own guards ──
assert_red "prune ignores find's exit status" "$LIB" \
  $'  rc=$?\n  if [[ "$rc" -ne 0 ]]; then\n    echo "run-bundle: WARNING — prune could not look' \
  $'  rc=$?\n  if false; then\n    echo "run-bundle: WARNING — prune could not look' \
  "FAIL: the failure is reported with find's own words" "RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "prune does not remove what it found" "$LIB" \
  '    if rm -rf "$d"; then' '    if true; then' \
  "FAIL: the expired bundle is GONE" "RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "an empty KEEP_DAYS defaults instead of being refused" "$LIB" \
  'keep="${IRRLICHT_ONBOARD_RUNS_KEEP_DAYS-30}"' 'keep="${IRRLICHT_ONBOARD_RUNS_KEEP_DAYS:-30}"' \
  "FAIL: an EMPTY KEEP_DAYS is refused too" "RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "prune's current-run guard dropped" "$LIB" \
  '    [[ "$d" == "$RUN_BUNDLE_DIR" ]] && continue' '    :' \
  "FAIL: the current run's bundle is kept" "RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "arm merges into a bundle path that already exists" "$LIB" \
  '  if [[ -e "$RUN_BUNDLE_DIR" ]]; then' '  if false; then' \
  "FAIL: arm refuses" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"
assert_red "the agent homes and the config backup are copied" "$LIB" \
  '    [[ "$name" == "managed-file-backup" || "$name" == *-home ]] && return 0' '    false && return 0' \
  "FAIL: <adapter>-home is left out" "RUN_BUNDLE_TEST_ONLY=exclude bash $LIB_TEST"
assert_red "a teardown failing on a clean exit returns 0" "$LIB" \
  $'    if [[ "$teardown_rc" -ne 0 ]]; then\n      final="$teardown_rc"' $'    if false; then\n      final="$teardown_rc"' \
  "FAIL: status is the teardown's" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"

# ── 14-18: the review's findings ──
assert_red "status 0 with no verdict exits 0 again (F1)" "$LIB" \
  $'    elif ! _run_bundle_has_verdict; then\n      final=1\n' $'    elif false; then\n      final=1\n' \
  "FAIL: the runner exits 1" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"
assert_red "the handler keeps a dead stdout (F2)" "$LIB" \
  '    exec >>"$RUN_BUNDLE_STAGING/exit-handler.log"' '    :' \
  "FAIL: IGNORE: the bundle manifest parses, with the fallback verdict" "RUN_BUNDLE_TEST_ONLY=pipe bash $LIB_TEST"
assert_red "failed_at always claims an exact line (F3)" "$LIB" \
  '    line_kind=enclosing' '    line_kind="exit"' \
  "FAIL: failed_at.line_kind is enclosing" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"
assert_red "prune trusts the file name alone (F4)" "$LIB" \
  '      "$d/run-manifest.json" >/dev/null 2>&1 || continue' '      "$d/run-manifest.json" >/dev/null 2>&1 || :' \
  "FAIL: an expired staging copy (a run-manifest.json, no bundle_dir) is kept" "RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "the mock's teardown never reaches the handler (F5)" "tools/onboarding-factory/scripts/run-cell.sh" \
  '  run_bundle_add_teardown stop_recipe_mock || {' '  true || {' \
  "FAIL: the handler stopped the mock" "RUN_BUNDLE_E2E_ONLY=mock bash $E2E_TEST"

# ── 19: the teardown list ──
assert_red "a teardown is registered with no handler armed" "$LIB" \
  $'  if [[ "$armed" != "trap -- \'run_bundle_on_exit\' EXIT" ]]; then' '  if false; then' \
  "FAIL: it is refused" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"

# ── 11-12: the step marks ──
assert_red "one driver's drive_step_mark removed" "replaydata/agents/pi/driver-interactive.sh" \
  $'  drive_step_mark "$type" "$SESSION"\n  case "$type" in' '  case "$type" in' \
  "FAIL: step marks: replaydata/agents/pi/driver-interactive.sh" "bash $LIB_DIR/recipe-lint_test.sh"
assert_red "a failed capture leaves its empty snapshot" "replaydata/_lib/drive/steps.sh" \
  '    rm -f "$dir/$p"' '    :' \
  "FAIL: no file is left for the failed capture" "bash replaydata/_lib/drive/steps_test.sh"

# ── 13: the verdict code ──
assert_red "classify-failure.sh's exited_without_verdict arm deleted" "$LIB_DIR/classify-failure.sh" \
  '    exited_without_verdict) ;;' '    # (arm removed)' \
  "FAIL: run-bundle.sh: nothing unclassified" "bash $LIB_DIR/classify-failure_test.sh"

if [[ $fails -gt 0 ]]; then
  echo "run-bundle-mutations: $fails FAILED"
  exit 1
fi
echo "run-bundle-mutations: ALL PASS"
