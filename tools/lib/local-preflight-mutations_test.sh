#!/usr/bin/env bash
# local-preflight-mutations_test.sh — the committed mutation fixtures for the
# `local-preflight` attestation (#2239): tools/lib/local-preflight_test.sh
# (the poster's preconditions) and tools/lib/preflight-attest_test.sh
# (preflight.sh's attest-mode wiring).
#
# Every check below is one this change ADDS, so per AGENTS.md it earns its
# place only by being seen to fail when what it protects is broken. Each row
# breaks one check and requires its lock test to go red with the named
# message: a status gets posted, a gate runs, or a refusal names the wrong
# thing, when it must not. There is a row for every list-parser rule, and for
# every poster refusal and attest-wiring check that a precondition can trip.
# The arms that answer a failing tool (git status or git rev-parse, shasum,
# mktemp) have no row: driving them needs fault injection this file does not
# do. Neither does the poster's "no valid description" arm, which only a host
# id of about 100 characters reaches; the description check itself has a row.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
POSTER="tools/lib/local-preflight.sh"
PREFLIGHT="tools/preflight.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: local-preflight-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: local-preflight-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "local-preflight-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/local-preflight-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# ---- the poster's preconditions (lock: local-preflight_test.sh) -------------
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh
LOCK_TEST="tools/lib/local-preflight_test.sh"

assert_mutation_is_red \
  "catches the clean-tree check removed" \
  "$POSTER" \
  '  if [ -n "$porcelain" ]; then' \
  '  if false; then' \
  "an untracked file: expected a refusal naming 'clean tree'"

assert_mutation_is_red \
  "catches the pushed-HEAD check removed" \
  "$POSTER" \
  '  if [ "$remote_sha" != "$head" ]; then' \
  '  if false; then' \
  "a commit the remote does not have: expected a refusal"

assert_mutation_is_red \
  "catches the HEAD-moved check removed" \
  "$POSTER" \
  '  if [ -z "$start" ] || [ "$head" != "$start" ]; then' \
  '  if false; then' \
  "HEAD moved since the gates ran: expected a refusal"

assert_mutation_is_red \
  "catches the strict check removed" \
  "$POSTER" \
  '  if [ "${MUTATION_FIXTURES_STRICT:-}" != 1 ]; then' \
  '  if false; then' \
  "MUTATION_FIXTURES_STRICT unset: expected a refusal"

assert_mutation_is_red \
  "catches the host map ignoring the login (any login attests as the first host)" \
  "$POSTER" \
  "h=\$(awk -F '\\t' -v l=\"\${2:-}\" '\$1 == \"host\" && \$3 == l { print \$2; exit }' \"\$1\")" \
  "h=\$(awk -F '\\t' -v l=\"\${2:-}\" '\$1 == \"host\" { print \$2; exit }' \"\$1\")" \
  "a login the list does not map: expected a refusal"

assert_mutation_is_red \
  "catches the all-passed check removed" \
  "$POSTER" \
  '  if [ -n "$bad" ]; then' \
  '  if false; then' \
  "a covered gate reporting FAIL: expected a refusal"

assert_mutation_is_red \
  "catches a SKIP accepted as a pass" \
  "$POSTER" \
  '      PASS | CACHED) ;;' \
  '      PASS | CACHED | SKIP) ;;' \
  "a covered gate reporting SKIP: expected a refusal"

assert_mutation_is_red \
  "catches a self-skip accepted as a pass" \
  "$POSTER" \
  '  if [ -s "$skips" ]; then' \
  '  if false; then' \
  "a file that skipped itself inside a covered gate: expected a refusal"

assert_mutation_is_red \
  "catches a scoped (changed:<digest>) run accepted" \
  "$POSTER" \
  '  if [ "$scope" != full ]; then' \
  '  if false; then' \
  "a --changed (scoped) run: expected a refusal"

assert_mutation_is_red \
  "catches a host claiming a row its list excludes" \
  "$POSTER" \
  "awk -F '\\t' -v h=\"\${2:-}\" '\$1 == \"gate\" && \$2 == h && \$6 == \"covered\" { print \$4 \"\\t\" \$5 }' \"\$1\"" \
  "awk -F '\\t' -v h=\"\${2:-}\" '\$1 == \"gate\" && \$2 == h { print \$4 \"\\t\" \$5 }' \"\$1\"" \
  "green: hosta, both covered gates PASS or CACHED, its excluded gate FAIL: expected exactly one post"

assert_mutation_is_red \
  "catches the list check dropped from the poster" \
  "$POSTER" \
  '  if ! local_preflight_list_check "$list"; then' \
  '  if false; then' \
  "a malformed list: expected a refusal"

assert_mutation_is_red \
  "catches the detached-HEAD check removed" \
  "$POSTER" \
  '  if ! branch=$(git -C "$root" symbolic-ref -q --short HEAD); then' \
  '  if false; then' \
  "a detached HEAD: expected a refusal"

assert_mutation_is_red \
  "catches a local upstream (remote '.') accepted as pushed" \
  "$POSTER" \
  '  if [ "$remote" = . ] || ! git -C "$root" remote get-url "$remote" >/dev/null 2>&1; then' \
  '  if false; then' \
  "a branch tracking a local branch (remote '.'): expected a refusal"

assert_mutation_is_red \
  "catches a missing remote branch no longer named" \
  "$POSTER" \
  '  if [ "$rc" -eq 2 ]; then' \
  '  if false; then' \
  "a branch the remote does not have: expected a refusal"

assert_mutation_is_red \
  "catches a remote that cannot be asked no longer named" \
  "$POSTER" \
  $'  fi\n  if [ "$rc" -ne 0 ]; then\n    _local_preflight_refuse "pushed HEAD' \
  $'  fi\n  if false; then\n    _local_preflight_refuse "pushed HEAD' \
  "a remote that cannot be asked: expected a refusal"

assert_mutation_is_red \
  "catches a gh api user failure no longer named" \
  "$POSTER" \
  '  if ! login=$(cd "$root" && gh api user --jq .login 2>/dev/null) || [ -z "$login" ]; then' \
  '  login=$(cd "$root" && gh api user --jq .login 2>/dev/null); if false; then' \
  "gh api user failing: expected a refusal"

assert_mutation_is_red \
  "catches a host that covers nothing no longer named" \
  "$POSTER" \
  '  if [ -z "$covered" ]; then' \
  '  if false; then' \
  "a host that covers nothing: expected a refusal"

assert_mutation_is_red \
  "catches an unreadable results table no longer named" \
  "$POSTER" \
  '  if [ -z "$results" ] || [ ! -r "$results" ]; then' \
  '  if false; then' \
  "an unreadable results table: expected a refusal"

assert_mutation_is_red \
  "catches a missing self-skip log accepted" \
  "$POSTER" \
  '  if [ -z "$skips" ] || [ ! -e "$skips" ]; then' \
  '  if false; then' \
  "a missing self-skip log: expected a refusal"

assert_mutation_is_red \
  "catches the description grammar no longer checked" \
  "$POSTER" \
  "  if ! printf '%s\\n' \"\$d\" | grep -Eq \"\$LOCAL_PREFLIGHT_DESC_RE\" || [ \"\${#d}\" -gt \"\$LOCAL_PREFLIGHT_DESC_MAX\" ]; then" \
  '  if false; then' \
  "a description over 140 characters was accepted"

assert_mutation_is_red \
  "catches a failed POST reported as posted" \
  "$POSTER" \
  $'nothing is known to be posted."\n    return 1' \
  $'nothing is known to be posted." >/dev/null 2>&1\n    return 0' \
  "a failing POST: exit 0"

# ---- the list parser (lock: local-preflight_test.sh's part 2) ---------------
# parser_row <rule label> <the rule's condition, as written> <check_bad label>
# — replace one rule's condition with a false one, which must let that
# check_bad case through.
parser_row() {
  assert_mutation_is_red "catches the parser rule removed: $1" "$POSTER" "$2" "if (0) bad(" "accepts $3"
}
parser_row "format first" 'if ($1 != "format" || NF != 2 || $2 != "v1") bad(' "a list with no format record"
parser_row "one format record" 'if ($1 == "format") bad(' "a second format record"
parser_row "host field count" 'if (NF != 3) bad(' "a host record with 4 fields"
parser_row "host id shape" 'if ($2 !~ /^[a-z0-9][a-z0-9-]*$/) bad(' "an upper-case host id"
parser_row "login shape" 'if ($3 !~ /^[A-Za-z0-9][A-Za-z0-9-]*$/) bad(' "a login that is not a GitHub login"
parser_row "unique host" 'if ($2 in host) bad(' "a host declared twice"
parser_row "unique login" 'if ($3 in login) bad(' "a login mapped twice"
parser_row "gate field count" 'if (NF != 7) bad(' "a gate row with 6 fields"
parser_row "host declared first" 'if (!($2 in host)) bad(' "a gate row before its host"
parser_row "non-empty fields, [a-z] group" 'if ($3 == "" || $4 !~ /^[a-z]+$/ || $5 == "") bad(' "an empty gate"
parser_row "status vocabulary" 'if ($6 != "covered" && $6 != "excluded") bad(' "a status that is neither"
parser_row "reason" 'if ($7 == "") bad(' "an empty reason"
parser_row "one row per check" 'if (k in row) bad(' "a ci-check listed twice for one host"

assert_mutation_is_red \
  "catches the parser rule removed: known record kinds" \
  "$POSTER" \
  '      bad("unknown record kind' \
  '      next; bad("unknown record kind' \
  "accepts an unknown record kind"

assert_mutation_is_red \
  "catches the parser rule removed: a format record at all" \
  "$POSTER" \
  'if (!seen_format) { print' \
  'if (0) { print' \
  "accepts an empty file"

# ---- preflight.sh's attest mode (lock: preflight-attest_test.sh) ------------
# shellcheck disable=SC2034  # as above
LOCK_TEST="tools/lib/preflight-attest_test.sh"

assert_mutation_is_red \
  "catches --attest accepting --changed" \
  "$PREFLIGHT" \
  $'"--attest refuses --changed: an attested gate must have run, or be CACHED, over the whole tree" >&2\n    exit 2' \
  $'"--attest refuses --changed: an attested gate must have run, or be CACHED, over the whole tree" >&2\n    :' \
  "--attest --changed: expected exit 2"

assert_mutation_is_red \
  "catches attest mode no longer making the run strict" \
  "$PREFLIGHT" \
  '  export MUTATION_FIXTURES_STRICT=1' \
  '  :' \
  "the covered gate did not run strict"

assert_mutation_is_red \
  "catches --post accepted without --attest" \
  "$PREFLIGHT" \
  'if [[ "$POST" == 1 && "$ATTEST" != 1 ]]; then' \
  'if false; then' \
  "--post without --attest: expected exit 2"

assert_mutation_is_red \
  "catches attest mode skipping the list check" \
  "$PREFLIGHT" \
  '  local_preflight_list_check "$ROOT_DIR/$LOCAL_PREFLIGHT_LIST" || exit 2' \
  '  :' \
  "a malformed list: expected exit 2"

assert_mutation_is_red \
  "catches attest mode no longer naming a gh api user failure" \
  "$PREFLIGHT" \
  '  if ! attest_login=$(gh api user --jq .login 2>/dev/null) || [[ -z "$attest_login" ]]; then' \
  '  attest_login=$(gh api user --jq .login 2>/dev/null); if false; then' \
  "gh api user failing: expected exit 2"

assert_mutation_is_red \
  "catches attest mode no longer naming an unmapped login" \
  "$PREFLIGHT" \
  '  if ! ATTEST_HOST=$(local_preflight_host_for_login "$ROOT_DIR/$LOCAL_PREFLIGHT_LIST" "$attest_login"); then' \
  '  ATTEST_HOST=$(local_preflight_host_for_login "$ROOT_DIR/$LOCAL_PREFLIGHT_LIST" "$attest_login"); if false; then' \
  "an unmapped gh login: expected exit 2"

assert_mutation_is_red \
  "catches attest mode accepting a host that covers nothing" \
  "$PREFLIGHT" \
  '  if [[ -z "$attest_covered" ]]; then' \
  '  if false; then' \
  "a host that covers nothing: expected exit 2"

assert_mutation_is_red \
  "catches attest mode accepting an --only group the host does not cover" \
  "$PREFLIGHT" \
  $'  if [[ -n "$ONLY" && "$ATTEST_GROUPS" != *$\'\\n\'"$ONLY"$\'\\n\'* ]]; then' \
  '  if false; then' \
  "a group the host covers nothing in: expected exit 2"

assert_mutation_is_red \
  "catches attest mode running a gate the host does not cover" \
  "$PREFLIGHT" \
  '  [[ "$ATTEST" == 1 ]] && ! attest_covers "$ATTEST_GATES" "$1" || return 1' \
  '  return 1' \
  "the excluded gate 'static-site lint tests' ran in attest mode"

assert_mutation_is_red \
  "catches attest mode entering a group the host does not cover" \
  "$PREFLIGHT" \
  '  [[ "$ATTEST" != 1 ]] || attest_covers "$ATTEST_GROUPS" "$group"' \
  '  true' \
  "a group the host covers nothing in was entered"

assert_mutation_is_red \
  "catches attest mode starting on a dirty tree" \
  "$PREFLIGHT" \
  '  if [[ -n "$attest_dirty" ]]; then' \
  '  if false; then' \
  "a dirty tree: expected exit 2"

assert_mutation_is_red \
  "catches attest mode ignoring a tree a gate dirtied" \
  "$PREFLIGHT" \
  '  if ! attest_dirty=$(git status --porcelain) || [[ -n "$attest_dirty" ]]; then' \
  '  if false; then' \
  "a gate that dirtied the tree"

assert_mutation_is_red \
  "catches attest mode no longer collecting self-skips" \
  "$PREFLIGHT" \
  '  export SHELL_LIB_SUITE_SKIP_LOG="$ATTEST_SELF_SKIPS"' \
  '  :' \
  "a self-skip: exit"

assert_mutation_is_red \
  "catches attest mode ignoring the self-skip log at the end" \
  "$PREFLIGHT" \
  '  if [[ -s "$ATTEST_SELF_SKIPS" ]]; then' \
  '  if false; then' \
  "a self-skip: exit"

assert_mutation_is_red \
  "catches a gate a file skipped itself inside recorded as a pass" \
  "$PREFLIGHT" \
  '  elif [[ "$rc" -eq 0 && "$ATTEST" == 1 &&' \
  '  elif [[ "$rc" -eq 0 && "$ATTEST" == never &&' \
  "a self-skip was recorded as a pass"

# #2237 folded the four fixture gates into the mutation-suite gate, so no gate
# reads another's row by index any more; what can go wrong in its place is the
# uncovered mutation-suite gate planning, and appending a row, before
# run_gate's own attest check.
assert_mutation_is_red \
  "catches the uncovered mutation-suite gate planned and given a row" \
  "$PREFLIGHT" \
  '  if ! attest_skips "tools/lib mutation suites"; then' \
  '  if true; then' \
  "toolhost --attest --only tools --budget: exit"

assert_mutation_is_red \
  "catches attest mode ignoring a gate that moved HEAD" \
  "$PREFLIGHT" \
  "  if [[ \"\$(git rev-parse --verify -q 'HEAD^{commit}')\" != \"\$ATTEST_HEAD\" ]]; then" \
  '  if false; then' \
  "a gate that moved HEAD"

assert_mutation_is_red \
  "catches --post no longer calling the poster" \
  "$PREFLIGHT" \
  '      if local_preflight_post "$ROOT_DIR" "$ATTEST_RESULTS" "$attest_scope" "$ATTEST_SELF_SKIPS" "$ATTEST_HEAD"; then' \
  '      if true; then' \
  "--attest --post: exit"

assert_mutation_is_red \
  "catches --post handing the poster an empty results table" \
  "$PREFLIGHT" \
  "        printf '%s\\t%s\\n' \"\${NAMES[\$i]}\" \"\${RESULTS[\$i]}\"" \
  '        :' \
  "--attest --post: exit"

assert_mutation_is_red \
  "catches the tools group dropping the attest self-skip log" \
  "$PREFLIGHT" \
  $'  if [[ "$ATTEST" != 1 ]]; then\n    SHELL_LIB_SUITE_SKIP_LOG=$(mktemp' \
  $'  if true; then\n    SHELL_LIB_SUITE_SKIP_LOG=$(mktemp' \
  "toolhost, a self-skipping gate after the shell-lib suite"

assert_mutation_is_red \
  "catches the attest temp file left behind by an early exit" \
  "$PREFLIGHT" \
  "  trap 'gate_ledger_close; attest_cleanup' EXIT" \
  "  trap 'gate_ledger_close' EXIT" \
  "attest self-skip logs left in TMPDIR"

assert_mutation_is_red \
  "catches the no-XCTest SKIP row given to an uncovered gate" \
  "$PREFLIGHT" \
  '      if ! attest_skips "macOS Swift test"; then' \
  '      if true; then' \
  "no XCTest: exit"

assert_mutation_is_red \
  "catches the not-macOS SKIP row given to an uncovered gate" \
  "$PREFLIGHT" \
  '  elif ! attest_skips "macOS Swift build + test"; then' \
  '  else' \
  "not macOS: exit"

# ---- the real covered-gate list (lock: local-preflight_test.sh's part 3) -----
# shellcheck disable=SC2034  # as above
LOCK_TEST="tools/lib/local-preflight_test.sh"

assert_mutation_is_red \
  "catches a host losing its mutation-suites row (#2237)" \
  "tools/lib/local-preflight-covered.tsv" \
  $'gate\tfactory\ttest.yml/go-test/Test the shared shell libs/mutation suites\t' \
  $'#gate\tfactory\ttest.yml/go-test/Test the shared shell libs/mutation suites\t' \
  "host factory's rows do not match the CI checks"

if [[ $fails -gt 0 ]]; then
  echo "local-preflight-mutations: $fails FAILED"
  exit 1
fi
echo "local-preflight-mutations: ALL PASS"
