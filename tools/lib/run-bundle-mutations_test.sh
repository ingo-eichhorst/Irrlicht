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
# The foreman's review of PR #2242, each fix mutated away:
#  20-23. the arm-time PIPE trap: dropped (bash 5: the e2e daemon outlives a
#      dead stdout and no bundle lands; the lib's pipe case loses its
#      manifest; on any bash exit_code stops reading 141), or turned into an
#      ignore (children inherit SIGPIPE ignored);
#  24-29. failed_at names a line only when it can check it: each check in
#      _run_bundle_failed_at and the probe's PIPESTATUS requirement;
#  25b. run_bundle_arm without its trace attribute (review of the rework) —
#      it cannot see a DEBUG trap the runner set, so it never warns (5.3 also
#      replaces the trap; 3.2 restores it on return, recorder-less);
#  30-31. the probe picking each bash's source (bash 5: debug_trap; bash 3:
#      bash_lineno) — without it h1's `exit 3` line is lost;
#  32-36. prune: exact bundle_dir, NUL-separated names, inside the root,
#      through a symlinked root, one spelling of the root.
#
# Some rows hold only under one bash: the 3.2 stale-buffer leak (15), and the
# 5.3 behaviours the review found (20, 21, 30), and the 3.2 source (31). Those
# rows pin `bash` to a located binary of that major version (assert_red_under)
# and print SKIP — never ok — when the host has none. CI's go-test job runs on
# macos-latest, which its "Set up job" log names as image macos-26-arm64, whose
# runner-images readme lists `Bash 3.2.57(1)-release` and no other bash (both
# read 2026-12-17), so the bash-5 rows skip
# there; MUTATION_FIXTURES_STRICT=1 turns a skip into a failure.
#
# Each row runs only the section of its test that proves it (the tests'
# *_ONLY selectors): the whole file took 15.3 s on the reference host
# (`time bash tools/lib/run-bundle-mutations_test.sh`, 2026-12-17) before the
# rows for PR #2242's review were added, and 43 s with them (37 rows, bash 3.2
# first on PATH; 41 s with bash 5.3 first — `MUTATION_FIXTURES_STRICT=1`, the
# same day, timed by the run's own start and end).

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
skipped=0
quote_output() { sed 's/^/      | /'; return 0; }

# find_bash <3|5> — a bash binary of that major version (5: 5 or later), from
# the usual install paths and every bash on PATH; nothing (status 1) if none.
find_bash() {
  local want="$1" c v
  while IFS= read -r c; do
    [[ -n "$c" && -x "$c" ]] || continue
    v="$("$c" -c 'printf %s "${BASH_VERSINFO[0]}"' 2>/dev/null)" || continue
    if [[ "$want" == 3 && "$v" == 3 ]] || [[ "$want" == 5 && "$v" =~ ^[0-9]+$ && "$v" -ge 5 ]]; then
      printf '%s\n' "$c"
      return 0
    fi
  done < <(printf '%s\n' /bin/bash /usr/local/bin/bash /opt/homebrew/bin/bash; type -ap bash)
  return 1
}

SHIM_ROOT="$(mktemp -d)"
trap 'rm -rf "$SHIM_ROOT"' EXIT

# assert_red_under <3|5> <label> <file> <anchor> <replacement> <want> <test-cmd>
#   assert_red with every `bash` the test starts pinned to that major version,
#   through a PATH shim. A host without one prints SKIP, never ok.
assert_red_under() {
  local n="$1" b; shift
  if ! b="$(find_bash "$n")"; then
    echo "SKIP $1 — no bash $n on this host (looked at /bin/bash, /usr/local/bin/bash, /opt/homebrew/bin/bash and PATH); this row proves its guard only under bash $n"
    skipped=$((skipped + 1))
    return 0
  fi
  mkdir -p "$SHIM_ROOT/$n" && ln -sf "$b" "$SHIM_ROOT/$n/bash"
  assert_red "$1 [bash $n]" "$2" "$3" "$4" "$5" "env PATH=$(printf %q "$SHIM_ROOT/$n"):\"\$PATH\" $6"
}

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
assert_red_under 3 "the handler keeps a dead stdout (F2)" "$LIB" \
  '    exec >>"$RUN_BUNDLE_STAGING/exit-handler.log"' '    :' \
  "FAIL: IGNORE: the bundle manifest parses, with the fallback verdict" "RUN_BUNDLE_TEST_ONLY=pipe bash $LIB_TEST"
assert_red "failed_at always claims an exact line (F3)" "$LIB" \
  'then line="$call_line"; kind=enclosing; fi' 'then line="$call_line"; kind="exit"; fi' \
  "FAIL: failed_at.line_kind is enclosing" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"
assert_red "prune trusts the file name alone (F4)" "$LIB" \
  $'jq -e --arg d "$d" \'.bundle_dir == $d\' "$d/run-manifest.json" >/dev/null 2>&1 || continue' \
  $'jq -e --arg d "$d" \'.bundle_dir == $d\' "$d/run-manifest.json" >/dev/null 2>&1 || :' \
  "FAIL: an expired staging copy (a run-manifest.json, no bundle_dir) is kept" "RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "the mock's teardown never reaches the handler (F5)" "tools/onboarding-factory/scripts/run-cell.sh" \
  '  run_bundle_add_teardown stop_recipe_mock || {' '  true || {' \
  "FAIL: the handler stopped the mock" "RUN_BUNDLE_E2E_ONLY=mock bash $E2E_TEST"

# ── 19: the teardown list ──
assert_red "a teardown is registered with no handler armed" "$LIB" \
  $'  if [[ "$armed" != "trap -- \'run_bundle_on_exit\' EXIT" ]]; then' '  if false; then' \
  "FAIL: it is refused" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"

# ── 20-23: the arm-time PIPE trap (review of PR #2242, finding 1) ──
PIPE_TRAP=$'  trap \'RUN_BUNDLE_STDOUT_GONE=1; exit 141\' PIPE'
assert_red_under 5 "a dead stdout kills the runner past its EXIT trap (e2e: daemon, config, bundle)" "$LIB" \
  "$PIPE_TRAP" '  :' \
  "FAIL: the daemon was stopped" "RUN_BUNDLE_E2E_ONLY=deadpipe bash $E2E_TEST"
assert_red_under 5 "a dead stdout leaves no bundle manifest" "$LIB" \
  "$PIPE_TRAP" '  :' \
  "FAIL: DEFAULT: the bundle manifest parses, with the fallback verdict" "RUN_BUNDLE_TEST_ONLY=pipe bash $LIB_TEST"
assert_red "a dead stdout's exit_code is not the 141 the run had" "$LIB" \
  "$PIPE_TRAP" '  :' \
  "FAIL: DEFAULT: exit_code is 141, the run's real status" "RUN_BUNDLE_TEST_ONLY=pipe bash $LIB_TEST"
assert_red "the PIPE trap is an ignore, which every child inherits" "$LIB" \
  "$PIPE_TRAP" $'  trap \'\' PIPE' \
  "FAIL: a child of the runner sees SIGPIPE at DEFAULT" "RUN_BUNDLE_TEST_ONLY=pipe bash $LIB_TEST"

# ── 24-29: failed_at names a line only when it can check it (finding 2) ──
LOCATE="RUN_BUNDLE_TEST_ONLY=locate bash $LIB_TEST"
assert_red "a call-stack line is trusted without naming the function" "$LIB" \
  '    if _run_bundle_line_has "$file" "$call_line" "$call_fn"; then' '    if [[ "$call_line" =~ ^[1-9][0-9]*$ ]]; then' \
  "FAIL: inside a function: a call line that does not name the function -> unknown" "$LOCATE"
assert_red "bash_lineno trusts a line that does not hold the command" "$LIB" \
  '    if _run_bundle_line_has "$file" "$trap_line" "$cmd"; then' \
  '    if [[ "$trap_line" =~ ^[1-9][0-9]*$ ]]; then' \
  "FAIL: lineno, top-level exit, a line that does not hold it (5.3's 1) -> unknown" "$LOCATE"
assert_red "arm without its trace attribute never sees a runner's DEBUG trap" "$LIB" \
  'declare -ft run_bundle_arm' ':' \
  "FAIL: …arm says failed_at will name no line" "RUN_BUNDLE_TEST_ONLY=probe bash $LIB_TEST"
assert_red "debug_trap trusts a record of another command" "$LIB" \
  '    if [[ "$ring_cmd" == "$cmd" ]] && _run_bundle_line_has' '    if true && _run_bundle_line_has' \
  "FAIL: debug, the record holds another command -> unknown" "$LOCATE"
assert_red "debug_trap trusts a record line that does not hold the command" "$LIB" \
  '&& _run_bundle_line_has "$file" "$ring_line" "$cmd"; then' '&& [[ "$ring_line" =~ ^[1-9][0-9]*$ ]]; then' \
  "FAIL: debug, the record's line does not hold the command -> unknown" "$LOCATE"
assert_red "a dead stdout still gets a line" "$LIB" \
  '  if [[ "$gone" == 1 ]]; then' '  if false; then' \
  "FAIL: a dead stdout -> unknown, whatever else says" "$LOCATE"
assert_red "the probe takes a DEBUG record whose trap resets PIPESTATUS" "$LIB" \
  '    if [[ "$out" == "ps=0 1 0 at=5 " ]]; then echo debug; else echo none; fi' \
  '    if [[ "$out" == *"at=5 " ]]; then echo debug; else echo none; fi' \
  "FAIL: …but a DEBUG trap that resets PIPESTATUS (3.2) -> none" "RUN_BUNDLE_TEST_ONLY=probe bash $LIB_TEST"

# ── 30-31: each bash's own source (finding 2) ──
assert_red_under 5 "the probe never picks the DEBUG record (bash 5 cites no line)" "$LIB" \
  '    if [[ "$out" == "ps=0 1 0 at=5 " ]]; then echo debug; else echo none; fi' '    echo none' \
  "FAIL: failed_at is the line that exited" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"
assert_red_under 3 "the probe never picks BASH_LINENO (bash 3.2 cites no line)" "$LIB" \
  '  if [[ "$out" == "at=5" ]]; then' '  if false; then' \
  "FAIL: failed_at is the line that exited" "RUN_BUNDLE_TEST_ONLY=handler bash $LIB_TEST"

# ── 32-36: prune (findings 4-6) ──
PRUNE="RUN_BUNDLE_TEST_ONLY=prune bash $LIB_TEST"
assert_red "prune takes a bundle_dir that only ends in the dir's <x>/<run> (4)" "$LIB" \
  $'\'.bundle_dir == $d\'' $'\'(.bundle_dir // "") | endswith("/" + ($d | split("/") | .[-2:] | join("/")))\'' \
  "FAIL: a current-shape staging copy is kept" "$PRUNE"
assert_red "prune splits find's names on newlines (5)" "$LIB" \
  '-print0 >"$listf"' $'-print | tr \'\\n\' \'\\0\' >"$listf"' \
  "FAIL: the fresh sibling 'fresh' is kept" "$PRUNE"
assert_red "prune removes a candidate outside the root (5)" "$LIB" \
  '    [[ "$d" == "$root/"* ]] || continue' '    :' \
  "FAIL: a candidate outside the root is kept" "$PRUNE"
assert_red "prune does not descend a symlinked root (6)" "$LIB" \
  'find -H "$root"' 'find "$root"' \
  "FAIL: the expired bundle under a symlinked root is GONE" "$PRUNE"
assert_red "prune keeps the root's trailing slash" "$LIB" \
  $'  while [[ "$root" == */ && "$root" != / ]]; do root="${root%/}"; done\n  [[ -d "$root" ]] || return 0' \
  '  [[ -d "$root" ]] || return 0' \
  "FAIL: a root given as root/ still prunes its expired bundle" "$PRUNE"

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
if [[ $skipped -gt 0 ]]; then
  if [[ -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "run-bundle-mutations: $skipped row(s) SKIPPED for want of a bash version — failing (MUTATION_FIXTURES_STRICT)"
    exit 1
  fi
  echo "run-bundle-mutations: ALL PASS, $skipped row(s) SKIPPED for want of a bash version (see the SKIP lines)"
  exit 0
fi
echo "run-bundle-mutations: ALL PASS"
