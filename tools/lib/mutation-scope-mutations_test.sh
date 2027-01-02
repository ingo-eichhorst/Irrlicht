#!/usr/bin/env bash
# mutation-scope-mutations_test.sh — the committed mutation fixtures for
# tools/lib/mutation-scope_test.sh (#2237).
#
# What that test pins was ADDED, by #2237 and by the two scripts behind the
# weekly run: the runner's skip table and exclusion, the diff-to-suite
# selection, the subjects table's tripwire, tools/mutation-suites.sh,
# tools/mutation-run.sh with the release step that reads it, and preflight's
# mutation-suite gate with --chunk. None of it has a "before the fix" to run
# red, so each rule is broken here in turn and the lock
# test must fail for that rule's reason. A row names the lock test's section it
# needs (MUTATION_SCOPE_TEST_ONLY), so a row costs that section's run, not the
# whole file's.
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
JS=tools/mutation-suites.sh
RS=tools/mutation-run.sh
REL=.claude/skills/ir:release/SKILL.md
NWF=.github/workflows/mutation-suites.yml

# ── the runner: skip table and exclusion ──────────────────────────────────────
red runner "1. a skipped file that runs anyway is caught" "$SLS" \
  $'"$f" "$tbl_reason"\n        continue ;;' \
  $'"$f" "$tbl_reason"\n        ;;' \
  "the skip table: wrong files ran"
red runner "2. a table naming no file in the corpus, accepted, is caught" "$SLS" \
  '      if [[ "$matched" -eq 0 ]]; then' \
  '      if false; then' \
  "a table naming a file not in the corpus: exit"
red runner "3. a table line with no reason, accepted, is caught" "$SLS" \
  '      if [[ "$tbl_name" = "$tbl_line" ]] || [[ -z "$tbl_name" ]] || [[ -z "$tbl_reason" ]]; then' \
  '      if false; then' \
  "a table line with no reason: exit"
red runner "4. an exclusion that excludes nothing is caught" "$SLS" \
  $'        $SHELL_LIB_SUITE_EXCLUDE)\n' \
  $'        ./never-matches)\n' \
  "SHELL_LIB_SUITE_EXCLUDE (exit"

# ── the selection: mutation_scope_select and the gone paths ───────────────────
red select "5. a changed subject that does not select its suite is caught" "$MS" \
  '        if (p[i] in changed) { hit = p[i]; continue }' \
  '        if (0) { hit = p[i]; continue }' \
  "a changed subject: its suite runs"
red select "6. a changed suite that does not select itself is caught" "$MS" \
  '      if (suite in changed) {' \
  '      if (0) {' \
  "the suite's own file selects it"
red select "7. a directory subject that matches nothing under it is caught" "$MS" \
  '            if (index(order[j], p[i]) == 1) {' \
  '            if (0) {' \
  "a file under a directory subject selects its suite"
red select "8. a directory subject matching a sibling by prefix is caught" "$MS" \
  '        if (p[i] ~ /\/$/)' \
  '        if (sub(/\/$/, "", p[i]))' \
  "a path that only shares a prefix does not"
red select "9. a suite with no row skipped in silence is caught" "$MS" \
  '      if (count == 0)' \
  '      if (0)' \
  "...a suite with no row runs, loudly"
red select "10. a missing table that selects nothing is caught" "$MS" \
  '  if ! rows=$(cat -- "$table" 2>/dev/null) || [[ -z "$rows" ]]; then' \
  '  if rows=$(cat -- "$table" 2>/dev/null) && false; then' \
  "no table: every suite runs"
red gone "11. a rename's old side lost to rename detection is caught" "$MS" \
  ' diff --no-renames --diff-filter=D' \
  ' diff --diff-filter=D' \
  "gone paths (exit"

# ── the tripwire: mutation_scope_table_check ──────────────────────────────────
red subjects "12. a new suite with no row, accepted, is caught" "$MS" \
  '    if [[ "$n" -ne 1 ]]; then' \
  '    if [[ "$n" -gt 1 ]]; then' \
  "a suite with no row is reported"
red subjects "13. a second row for one suite, accepted, is caught" "$MS" \
  '    if [[ "$n" -ne 1 ]]; then' \
  '    if [[ "$n" -lt 1 ]]; then' \
  "a suite with two rows is reported"
red subjects "14. a row with no path, accepted, is caught" "$MS" \
  '    if [[ "$paths" = "$row" ]] || [[ -z "${paths// /}" ]]; then' \
  '    if false; then' \
  "a row naming no path is reported"
red subjects "15. a row for a suite that is gone, accepted, is caught" "$MS" \
  '    if [[ ! -e "tools/lib/$base" ]]; then' \
  '    if false; then' \
  "a row for a suite that is gone is reported"
red subjects "16. a stale subject path, accepted, is caught" "$MS" \
  '        *) [[ -f "$p" ]] && continue ;;' \
  '        *) continue ;;' \
  "a subject that does not exist is reported"
red subjects "17. a suite outside tools/lib, accepted, is caught" "$MS" \
  '    if [[ "$f" != "tools/lib/$base" ]]; then' \
  '    if false; then' \
  "a suite outside tools/lib is reported"
red subjects "18. a tree that lists no suite, passed, is caught" "$MS" \
  '2>/dev/null) || [[ -z "$suites" ]]; then' \
  '2>/dev/null) && false; then' \
  "a tree with no suites answered"
red subjects "19. a pattern that no longer finds the real suites is caught" "$MS" \
  "MUTATION_SCOPE_PATTERN='*-mutations_test.sh'" \
  "MUTATION_SCOPE_PATTERN='*-mutation_test.sh'" \
  "tools/lib/mutation-subjects.tsv and the suites disagree"

# ── what CI runs ──────────────────────────────────────────────────────────────
red workflow "20. test.yml running the mutation suites again is caught" .github/workflows/test.yml \
  '          SHELL_LIB_SUITE_EXCLUDE=$MUTATION_SCOPE_PATTERN' \
  '          SHELL_LIB_SUITE_EXCLUDE=""' \
  "event 'push': test.yml's step"
red workflow "21. the by-hand workflow getting a schedule back is caught" "$NWF" \
  $'  workflow_dispatch:\n' \
  $'  workflow_dispatch:\n  schedule:\n    - cron: \'23 2 * * *\'\n' \
  "has a schedule: the weekly run is"
red workflow "22. the by-hand workflow gaining a push trigger is caught" "$NWF" \
  $'  workflow_dispatch:\n' \
  $'  workflow_dispatch:\n  push:\n' \
  "has a trigger besides workflow_dispatch"
red workflow "23. the by-hand workflow gaining a write permission is caught" "$NWF" \
  $'  contents: read\n' \
  $'  contents: write\n' \
  "permissions are not exactly"
red workflow "24. the by-hand workflow not running the suites is caught" "$NWF" \
  '        run: /bin/bash tools/mutation-suites.sh' \
  '        run: true' \
  "it no longer calls tools/mutation-suites.sh"

# ── the judge, tools/mutation-suites.sh ───────────────────────────────────────
red judge "25. a failing suite left green is caught" "$JS" \
  'shell_lib_suite_run tools/lib >&3 2>&1 || rc=$?' \
  'shell_lib_suite_run tools/lib >&3 2>&1 || :' \
  "a failing suite (exit 0)"
red judge "26. a suite that skipped itself, left green, is caught" "$JS" \
  '  problems="$problems$suite skipped itself' \
  '  : "$problems$suite skipped itself' \
  "a self-skip (exit 0)"
red judge "27. an undeclared subject left green is caught" "$JS" \
  '      if (!ok) print' \
  '      if (0) print' \
  "an undeclared subject (exit 0)"
red judge "28. suites run lax by the judge is caught" "$JS" \
  $' MUTATION_FIXTURES_STRICT=1\n' \
  $'\n' \
  "a green run (exit"
red judge "29. the ordinary tests run by the judge too is caught" "$JS" \
  'SHELL_LIB_SUITE_GLOB=$MUTATION_SCOPE_PATTERN' \
  'SHELL_LIB_SUITE_GLOB="*_test.sh"' \
  "a green run (exit"
red judge "30. an empty subjects table read as nothing undeclared is caught" "$JS" \
  '    FILENAME == table {' \
  '    NR == FNR {' \
  "an empty subjects table (exit 0)"
red judge "31. a runner that does not name the running suite is caught" "$SLS" \
  ' SHELL_LIB_SUITE_FILE="$base" bash "$file"' \
  ' bash "$file"' \
  "a green run (exit"
red judge "48. a suite that mutated nothing, left green, is caught" "$JS" \
  '  problems="$problems$base mutated nothing' \
  '  : "$problems$base mutated nothing' \
  "a suite that mutated nothing (exit 0)"
red judge "49. an exempt suite that mutates, left green, is caught" "$JS" \
  '    problems="$problems$EXEMPT_SUITE is exempt from mutating through tools/mutate.sh, but it did' \
  '    : "$problems$EXEMPT_SUITE is exempt from mutating through tools/mutate.sh, but it did' \
  "an exempt suite that mutates (exit 0)"
red judge "50. an exemption for a suite that is gone, left green, is caught" "$JS" \
  'if [[ ! -e "tools/lib/$EXEMPT_SUITE" ]]; then' \
  'if false; then' \
  "an exemption for a missing suite (exit 0)"
red judge "58. a red run that does not repeat the failed rows is caught" "$JS" \
  '    failed_rows "$f"' \
  '    : "$f"' \
  "the repeated rows (exit 1)"
red judge "59. a red run that repeats what passed too is caught" "$JS" \
  '    { under = 0 }' \
  '    { row[++r] = $0 }' \
  "the repeated rows (exit 1)"
red judge "60. a failure without a FAIL row shown as nothing is caught" "$JS" \
  '      if (!r) {' \
  '      if (0) {' \
  "a failure without a FAIL row (exit 1)"

# ── tools/mutation-run.sh, on the build host ──────────────────────────────────
red host "51. a run on the checkout's commit instead of origin/main's is caught" "$RS" \
  '  ref=origin/main' \
  '  ref=HEAD' \
  "the run did not take origin/main's newest commit"
red host "52. a failed fetch read as nothing new is caught" "$RS" \
  '  git -C "$root" fetch -q origin main || refuse' \
  '  git -C "$root" fetch -q origin main || : refuse' \
  "a failed fetch (exit 1) ran: red in"
red host "53. a red run answered green is caught" "$RS" \
  'exit "$rc"' \
  'exit 0' \
  "a red run (exit 0"
red host "54. a worktree left behind is caught" "$RS" \
  'trap cleanup EXIT' \
  ': trap cleanup EXIT' \
  "a worktree is left behind"
red host "55. the caller's variables reaching the run is caught" "$RS" \
  '&& env -i HOME=' \
  '&& env HOME=' \
  "the caller's variables reached the run"
red host "56. the caller's PATH deciding which bash runs is caught" "$RS" \
  'PATH=/bin:/opt/homebrew/bin:/usr/bin:/usr/sbin:/sbin' \
  'PATH="$PATH"' \
  "the run did not take origin/main's newest commit"
red host "57. a run in the checkout itself is caught" "$RS" \
  '(cd "$tree" && ' \
  '(cd "$root" && ' \
  "the checkout was used or changed"

# ── the release skill's step that reads the answer ───────────────────────────
red host "61. a release that goes on after a red run is caught" "$REL" \
  '  "mutation-run: exit 0 after "*" at $BASE_SHA")' \
  '  "mutation-run: exit "*" at $BASE_SHA")' \
  "a release goes on with a red run"
red host "62. a release that takes the answer for another commit is caught" "$REL" \
  '  "mutation-run: exit 0 after "*" at $BASE_SHA")' \
  '  "mutation-run: exit 0 after "*)' \
  "a release goes on with a green run on another commit"
red host "63. a release that goes on without an answer is caught" "$REL" \
  $'start Step 1.6 again." >&2; exit 1 ;;' \
  $'start Step 1.6 again." >&2 ;;' \
  "a release goes on with no run at all"

# ── preflight's mutation-suite gate ───────────────────────────────────────────
red preflight "32. the cheap tools gate running the mutation suites too is caught" "$PF" \
  '  local SHELL_LIB_SUITE_EXCLUDE="$MUTATION_SCOPE_PATTERN"' \
  '  local SHELL_LIB_SUITE_EXCLUDE=""' \
  "an unscoped run: row 'SKIP', exit 0, ran: file a strict= file b"
red preflight "33. an ordinary run starting every suite is caught" "$PF" \
  '  if [[ "$CHUNK_GIVEN" != 1 ]]; then' \
  '  if false; then' \
  "an unscoped run: row"
red preflight "64. a push starting the suites its diff touches is caught" "$PF" \
  '  if [[ "$CHUNK_GIVEN" != 1 ]]; then' \
  '  if [[ "$CHUNK_GIVEN" != 1 && "$CHANGED" != 1 ]]; then' \
  "FAIL: --changed: row"
red preflight "65. the SKIP of an ordinary run failing it is caught" "$PF" \
  '    mutation_gate_skip "all ${#suites[@]} run weekly' \
  '    overall=1; mutation_gate_skip "all ${#suites[@]} run weekly' \
  "an unscoped run: row 'SKIP', exit 1"
red preflight "66. a red suite in a chunk left green is caught" "$PF" \
  $'  local -x MUTATION_FIXTURES_STRICT=1\n  shell_lib_suite_run tools/lib\n  return $?' \
  $'  local -x MUTATION_FIXTURES_STRICT=1\n  shell_lib_suite_run tools/lib\n  return 0' \
  "a red suite in a chunk (exit 0"
red preflight "34. --changed --chunk running every suite is caught" "$PF" \
  $'  if [[ "$CHANGED" != 1 ]]; then\n    all_why=' \
  $'  if true; then\n    all_why=' \
  "--changed --chunk selection"
red preflight "35. deleted paths not handed to the selection is caught" "$PF" \
  $'"$CHANGED_FILES"$\'\\n\'"$gone" tools/lib' \
  '"$CHANGED_FILES" tools/lib' \
  "a deletion (exit"
red preflight "36. unlistable deletions read as none is caught" "$PF" \
  '  elif ! gone=$(mutation_scope_gone_paths); then' \
  '  elif gone=$(mutation_scope_gone_paths) && false; then' \
  "unlistable deletions (exit"
red preflight "38. suites run lax is caught" "$PF" \
  '  local -x MUTATION_FIXTURES_STRICT=1' \
  '  local MUTATION_FIXTURES_STRICT=1' \
  "--chunk 1/1 (exit"
red preflight "39. chunks that overlap is caught" "$PF" \
  '    if [[ "$j" -eq "$CHUNK_K" ]]; then' \
  '      if true; then' \
  "chunks 1/2 + 2/2 ran"
red preflight "40. a strict run failing the XCTest suite on a host with none is caught" "$PF" \
  $'      if [[ "$probe" == absent ]]; then\n        # This run' \
  $'      if false; then\n        # This run' \
  "the XCTest suite under strict"

# ── --chunk refusals ──────────────────────────────────────────────────────────
red refuse "41. --chunk with no value looping forever is caught" "$PF" \
  '--chunk) CHUNK_GIVEN=1; CHUNK="${2:-}"; shift; [[ $# -gt 0 ]] && shift ;;' '--chunk) CHUNK_GIVEN=1; CHUNK="${2:-}"; shift 2 ;;' \
  "tools/preflight.sh --chunk answered 124"
red refuse "42. --chunk k/n with k > n accepted is caught" "$PF" \
  '  if [[ "$CHUNK_K" -gt "$CHUNK_N" ]]; then' '  if false; then' \
  "tools/preflight.sh --chunk 3/2 answered"
red refuse "43. --chunk under --budget accepted is caught" "$PF" \
  'if [[ "$CHUNK_GIVEN" == 1 ]] && budget_is_bounded; then' 'if false; then' \
  "tools/preflight.sh --chunk 1/2 --budget 30 answered"
red refuse "44. --chunk with another --only group accepted is caught" "$PF" \
  $'  if [[ -n "$ONLY" && "$ONLY" != tools ]]; then\n    echo "--chunk' $'  if false; then\n    echo "--chunk' \
  "tools/preflight.sh --chunk 1/2 --only go answered"
red refuse "45. --chunk with --attest accepted is caught" "$PF" \
  $'it cannot be combined with --attest" >&2\n    exit 2' $'it cannot be combined with --attest" >&2\n    :' \
  "tools/preflight.sh --chunk 1/2 --attest answered"

if [[ $fails -gt 0 ]]; then
  echo "mutation-scope-mutations: $fails FAILED"
  exit 1
fi
echo "mutation-scope-mutations: ALL PASS"
