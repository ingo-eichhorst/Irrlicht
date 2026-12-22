#!/usr/bin/env bash
# mutation-scope-mutations_test.sh — the committed mutation fixtures for
# tools/lib/mutation-scope_test.sh (#2237).
#
# Everything that test pins was ADDED by #2237: who skips the mutation suites
# in CI, the runner's skip table and exclusion, the diff-to-suite selection,
# and preflight's mutation-suite gate with --chunk and its budget rule. None of
# it has a "before the fix" to run red, so each rule is broken here in turn and
# the lock test must fail for that rule's reason. A row names the lock test's
# section it needs (MUTATION_SCOPE_TEST_ONLY), so a row costs that section's
# run, not the whole file's.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/mutation-scope_test.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: mutation-scope-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git
need jq

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: mutation-scope-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "mutation-scope-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/mutation-scope-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# red <section> <label> <file> <anchor> <replacement> <want_match>
red() {
  export MUTATION_SCOPE_TEST_ONLY="$1"
  shift
  assert_mutation_is_red "$@"
}

MS=tools/lib/mutation-scope.sh
SLS=tools/lib/shell-lib-suite.sh
PF=tools/preflight.sh

# ── who skips: mutation_scope_ci_decide ─────────────────────────────────────
red ci "1. a run outside GitHub Actions deciding skip is caught" "$MS" \
  '  if [ "${GITHUB_ACTIONS:-}" != true ]; then' '  if false; then' \
  "not GitHub Actions: wanted run"
red ci "2. a push deciding skip is caught" "$MS" \
  '  if [ "$event" != pull_request ]; then' '  if false; then' \
  "a push: wanted run"
red ci "3. a verdict that starts as skip is caught" "$MS" \
  $'  MUTATION_SCOPE_CI_VERDICT=run\n' $'  MUTATION_SCOPE_CI_VERDICT=skip\n' \
  "no payload path: wanted run"
red ci "4. a fork deciding skip is caught" "$MS" \
  '  if [ "$head" != "$base" ]; then' '  if false; then' \
  "a fork: wanted run"
red ci "5. another repository's payload deciding skip is caught" "$MS" \
  '  if [ "$base" != "${GITHUB_REPOSITORY:-}" ]; then' '  if false; then' \
  "another repository's payload: wanted run"
red ci "6. a [bot] login deciding skip is caught" "$MS" \
  "    *'[bot]')" "    *'[no-bot]')" \
  "a [bot] login typed User: wanted run"
red ci "7. a non-User author deciding skip is caught" "$MS" \
  '  if [ "$type" != User ]; then' '  if false; then' \
  "a Bot-typed author: wanted run"
red ci "8. a deleted fork read as a fork is caught" "$MS" \
  '  if [ -z "$head" ] || [ -z "$base" ]; then' '  if false; then' \
  "a deleted fork: wanted run"
red ci "9. a missing jq read as a bad payload is caught" "$MS" \
  '  if ! command -v jq >/dev/null 2>&1; then' '  if false; then' \
  "no jq: wanted run"
red ci "10. a PR with no author deciding skip is caught" "$MS" \
  '  if [ -z "$login" ]; then' '  if false; then' \
  "no author login: wanted run"

# ── the skip table: mutation_scope_ci and the runner ───────────────────────
red runner "11. an XCTest suite skipped on a PR is caught" "$MS" \
  '    if mutation_scope_needs_xctest "$f"; then' '    if false; then' \
  "same-repo PR: wrong files ran"
red runner "12. a skip table that is never handed to the runner is caught" "$MS" \
  '  SHELL_LIB_SUITE_SKIP_TABLE=$table' '  SHELL_LIB_SUITE_SKIP_TABLE=""' \
  "same-repo PR: wrong files ran"
red runner "13. a skipped file that runs anyway is caught" "$SLS" \
  $'"$f" "$tbl_reason"\n        continue ;;' $'"$f" "$tbl_reason"\n        ;;' \
  "same-repo PR: wrong files ran"
red runner "14. a table naming no file in the corpus, accepted, is caught" "$SLS" \
  '      if [ "$matched" -eq 0 ]; then' '      if false; then' \
  "a table naming a file not in the corpus: exit"
red runner "15. a table line with no reason, accepted, is caught" "$SLS" \
  '      if [ "$tbl_name" = "$tbl_line" ] || [ -z "$tbl_name" ] || [ -z "$tbl_reason" ]; then' '      if false; then' \
  "a table line with no reason: exit"
red runner "16. an exclusion that excludes nothing is caught" "$SLS" \
  $'        $SHELL_LIB_SUITE_EXCLUDE)\n' $'        ./never-matches)\n' \
  "SHELL_LIB_SUITE_EXCLUDE (exit"

# ── the selection: mutation_scope_select and the gone paths ────────────────
red select "17. a harness change that selects nothing extra is caught" "$MS" \
  '    if grep -qxF -- "$h" <<<"$changed"; then' '    if false; then' \
  "a harness change runs every suite"
red select "18. a deletion that selects nothing extra is caught" "$MS" \
  '    if [ -n "$first" ]; then' '    if false; then' \
  "a deletion runs every suite"
red select "19. an unbounded suite treated as an empty set is caught" "$MS" \
  '    if [ "$rc" -ne 0 ] || [ -z "$inputs" ]; then' '    if false; then' \
  "...and an unbounded suite runs whatever changed"
red select "20. an input that changed, not selecting its suite, is caught" "$MS" \
  '          if (c[i] == $0) {' '          if (0) {' \
  "a changed input: its suite runs"
red select "21. a directory entry matching a sibling by prefix is caught" "$MS" \
  '          if (index(c[i], $0 "/") == 1) {' '          if (index(c[i], $0) == 1) {' \
  "a sibling sharing a prefix does not"
red select "22. a missing input-set function read as a failed derivation is caught" "$MS" \
  '  if [ -z "$all" ] && ! command -v gate_ledger_suite_inputs >/dev/null 2>&1; then' '  if false; then' \
  "no input-set function: every suite runs"
red select "23. a missing harness list read as no harness change is caught" "$MS" \
  '  if [ -z "${GATE_LEDGER_SUITE_HARNESS:-}" ]; then' '  if false; then' \
  "no harness list: every suite runs"
red gone "24. a rename's old side lost to rename detection is caught" "$MS" \
  'git diff --no-renames --diff-filter=D' 'git diff --diff-filter=D' \
  "gone paths (exit"

# ── the two CI callers ─────────────────────────────────────────────────────
red workflow "25. test.yml's step no longer deciding is caught" .github/workflows/test.yml \
  '          mutation_scope_ci tools/lib || rc=$?' '          : mutation_scope_ci tools/lib || rc=$?' \
  "same-repo PR: the step"
red smoke "26. smoke-test.sh no longer deciding is caught" tools/onboarding-factory/scripts/smoke-test.sh \
  'mutation_scope_ci "$SCRIPT_DIR/lib" || rc=1' ': mutation_scope_ci "$SCRIPT_DIR/lib" || rc=1' \
  "same-repo PR: smoke-test.sh"

# ── preflight's mutation-suite gate ────────────────────────────────────────
red preflight "27. the cheap tools gate running the mutation suites too is caught" "$PF" \
  '  local SHELL_LIB_SUITE_EXCLUDE="$MUTATION_SCOPE_PATTERN"' '  local SHELL_LIB_SUITE_EXCLUDE=""' \
  "full run: rows"
red preflight "28. --changed running every suite is caught" "$PF" \
  $'  if [[ "$CHANGED" != 1 ]]; then\n    for s in "${suites[@]}"; do' $'  if true; then\n    for s in "${suites[@]}"; do' \
  "--changed selection"
red preflight "29. a --budget run starting an uncached suite is caught" "$PF" \
  $'  if budget_is_bounded; then\n    for i in "${kept[@]}"; do' $'  if false; then\n    for i in "${kept[@]}"; do' \
  "budget with an uncached suite"
red preflight "30. --changed suites run lax is caught" "$PF" \
  '    local -x MUTATION_FIXTURES_STRICT=1' '    local MUTATION_FIXTURES_STRICT=1' \
  "--changed did not make the suites strict"
red preflight "31. chunks that overlap is caught" "$PF" \
  '      if [[ "$j" -eq "$CHUNK_K" ]]; then' '      if true; then' \
  "chunks 1/2 + 2/2 ran"
red preflight "32. a fixture_gate trigger that selects nothing is caught" "$PF" \
  '        if [[ "$grc" -eq 0 ]]; then' '        if false; then' \
  "the fixture_gate edge"
red preflight "33. a strict run failing the XCTest suite on a host with none is caught" "$PF" \
  $'        if [[ "$MUTATION_STRICT" == 1 ]]; then\n          # A strict run' $'        if false; then\n          # A strict run' \
  "the XCTest suite under strict"

# ── --chunk refusals ───────────────────────────────────────────────────────
red refuse "34. --chunk with no value looping forever is caught" "$PF" \
  '--chunk) CHUNK_GIVEN=1; CHUNK="${2:-}"; shift; [[ $# -gt 0 ]] && shift ;;' '--chunk) CHUNK_GIVEN=1; CHUNK="${2:-}"; shift 2 ;;' \
  "tools/preflight.sh --chunk answered 124"
red refuse "35. --chunk k/n with k > n accepted is caught" "$PF" \
  '  if [[ "$CHUNK_K" -gt "$CHUNK_N" ]]; then' '  if false; then' \
  "tools/preflight.sh --chunk 3/2 answered"
red refuse "36. --chunk under --budget accepted is caught" "$PF" \
  'if [[ "$CHUNK_GIVEN" == 1 ]] && budget_is_bounded; then' 'if false; then' \
  "tools/preflight.sh --chunk 1/2 --budget 30 answered"
red refuse "37. --chunk with another --only group accepted is caught" "$PF" \
  $'  if [[ -n "$ONLY" && "$ONLY" != tools ]]; then\n    echo "--chunk' $'  if false; then\n    echo "--chunk' \
  "tools/preflight.sh --chunk 1/2 --only go answered"
red refuse "38. --chunk with --attest accepted is caught" "$PF" \
  $'it cannot be combined with --attest" >&2\n    exit 2' $'it cannot be combined with --attest" >&2\n    :' \
  "tools/preflight.sh --chunk 1/2 --attest answered"
red preflight "39. a strict environment not making the plan strict is caught" "$PF" \
  '|| -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then' ' ]]; then' \
  "strict from the environment"
red budget "40. the plan run outside the budget is caught" "$PF" \
  '  budget_run "$allowed" mutation_suites_plan_into "$state"' '  mutation_suites_plan_into "$state"' \
  "a slow plan under --budget 15"
red budget "41. a spent budget handed to budget_run as 0 (no bound) is caught" "$PF" \
  '  if [[ "$allowed" -le 0 ]]; then' '  if false; then' \
  "a spent budget"
red budget "42. the plan's rows not handed back to preflight is caught" "$PF" \
  $'      printf \'NAMES+=(%q); RESULTS+=(%q)\\n\' "${NAMES[$i]}" "${RESULTS[$i]}"' '      :' \
  "no record under --budget 60"
red budget "43. the mutation gate listed for a larger budget is caught" "$PF" \
  '      if [[ "${NAMES[$i]}" == "tools/lib mutation suites" ]]; then' '      if false; then' \
  "the 'larger budget' list names the mutation-suite gate"
red budget "44. no closing note for a plan the budget cut short is caught" "$PF" \
  'elif [[ -n "$mutation_unfinished" ]]; then' 'elif false; then' \
  "no note for the timed-out plan"

if [[ $fails -gt 0 ]]; then
  echo "mutation-scope-mutations: $fails FAILED"
  exit 1
fi
echo "mutation-scope-mutations: ALL PASS"
