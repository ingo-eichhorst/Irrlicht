#!/usr/bin/env bash
# local-preflight-verify-mutations_test.sh — the committed mutation fixtures
# for #2264: CI skips a macOS job only on a valid `local-preflight` status.
#
# Every check below is one #2264 ADDS, so per AGENTS.md it earns its place
# only by being seen to fail when what it protects is broken. Each row breaks
# one check and requires its lock test to go red with the named message:
#
#   tools/lib/local-preflight-verify.sh  (lock: local-preflight-verify_test.sh)
#     every rule in its header (allowlist, fork, creator, state, grammar,
#     hash, excluded row, missing row, list check, newest status, landed tree), the failed-call read, the
#     poll's deadline, the wait only for a missing status, and the no-wait for
#     a job no host covers in full;
#   tools/preflight.sh attest mode  (lock: preflight-attest_test.sh)
#     the `attest:` ledger id, the whole-tree key, no per-file CACHED but
#     from an attest run's own pass on this exact tree, and a covered suite's
#     self-skips reaching the attestation. Then the other direction: when a
#     run without --attest may answer a gate from an attest pass.
#
# The decision jobs and the merge tooling have their own file,
# tools/lib/macos-skip-decision-mutations_test.sh: together the rows would
# not fit one 600 s call on the Factory host.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
VERIFY="tools/lib/local-preflight-verify.sh"
PREFLIGHT="tools/preflight.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: local-preflight-verify-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git
need jq

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: local-preflight-verify-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "local-preflight-verify-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/local-preflight-verify-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# ---- the verifier (lock: local-preflight-verify_test.sh) --------------------
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh
LOCK_TEST="tools/lib/local-preflight-verify_test.sh"

assert_mutation_is_red \
  "catches the author allowlist dropped" \
  "$VERIFY" \
  "  if ! awk -F '\\t' -v l=\"\$author\" '\$1 == \"host\" && \$3 == l { f = 1 } END { exit f ? 0 : 1 }' \"\$list\"; then" \
  '  if false; then' \
  "an untrusted author: go-test is"

assert_mutation_is_red \
  "catches the fork check dropped" \
  "$VERIFY" \
  '  if [[ -z "$head_repo" ]] || [[ "$head_repo" != "$base_repo" ]]; then' \
  '  if false; then' \
  "a fork: go-test is"

assert_mutation_is_red \
  "catches the creator-is-the-host's-login check dropped" \
  "$VERIFY" \
  '  if [[ -z "$host_login" ]] || [[ "$creator" != "$host_login" ]]; then' \
  '  if false; then' \
  "a creator that is not the named host's login: go-test is"

assert_mutation_is_red \
  "catches the state check dropped" \
  "$VERIFY" \
  '  if [[ "$state" != success ]]; then' \
  '  if false; then' \
  "a failure state: go-test is"

assert_mutation_is_red \
  "catches the hash check dropped" \
  "$VERIFY" \
  '  if ! want=$(local_preflight_hash "$list" 2>/dev/null) || [[ "$hash" != "$want" ]]; then' \
  '  if ! want=$(local_preflight_hash "$list" 2>/dev/null); then' \
  "a stale hash: go-test is"

assert_mutation_is_red \
  "catches the description grammar (format version) check dropped" \
  "$VERIFY" \
  "  if ! grep -Eq \"\$LOCAL_PREFLIGHT_DESC_RE\" <<<\"\$desc\"; then" \
  '  if false; then' \
  "a wrong format version: go-test is"

assert_mutation_is_red \
  "catches an excluded row no longer excluding its job" \
  "$VERIFY" \
  '    elif [[ -n "$excluded" ]]; then' \
  '    elif false; then' \
  "a valid status, an excluded row: swift-test is"

assert_mutation_is_red \
  "catches a job with no rows read as covered" \
  "$VERIFY" \
  '    if [[ "$nrows" -eq 0 ]]; then' \
  '    if false; then' \
  "a job the host has no row for: swift-build is"

assert_mutation_is_red \
  "catches the list check dropped" \
  "$VERIFY" \
  '  if ! local_preflight_list_check "$list" 2>/dev/null; then' \
  '  if false; then' \
  "a malformed list (no format record): go-test is"

assert_mutation_is_red \
  "catches the oldest status read instead of the newest" \
  "$VERIFY" \
  '      | sort_by(.created_at // "", .id // 0) | last' \
  '      | sort_by(.created_at // "", .id // 0) | first' \
  "an older success under a newer failure: go-test is"

assert_mutation_is_red \
  "catches the landed-tree check dropped (main)" \
  "$VERIFY" \
  '  if [[ "$push" = 1 ]] && { [[ -z "$landed" ]] || [[ "$landed" != "$attested" ]]; }; then' \
  '  if false; then' \
  "push: a landed tree that is not the attested tree: go-test is"

assert_mutation_is_red \
  "catches a failed GET's output read as an answer (an API error as covered)" \
  "$VERIFY" \
  $'  if ! gh api "$path" >"$out.raw" 2>"$out.err"; then\n    rm -f "$out.raw"\n    return 1\n  fi' \
  $'  if ! gh api "$path" >"$out.raw" 2>"$out.err"; then\n    :\n  fi' \
  "a failed GET: exit"

assert_mutation_is_red \
  "catches the poll's deadline dropped (an unbounded poll)" \
  "$VERIFY" \
  '    if [[ "$rc" -eq 3 ]] && [[ $((SECONDS - start)) -lt "$deadline" ]]; then' \
  '    if [[ "$rc" -eq 3 ]]; then' \
  "a status that never arrives: exit watchdog"

assert_mutation_is_red \
  "catches the poll waiting on a final verdict" \
  "$VERIFY" \
  '    if [[ "$rc" -eq 3 ]] && [[ $((SECONDS - start)) -lt "$deadline" ]]; then' \
  '    if [[ "$rc" -ne 99 ]] && [[ $((SECONDS - start)) -lt "$deadline" ]]; then' \
  "an untrusted author: output"

assert_mutation_is_red \
  "catches a poll for a job no host covers in full" \
  "$VERIFY" \
  '    if lpv_coverable "$list" "$j" 2>/dev/null; then waitable="$waitable $j"; fi' \
  '    waitable="$waitable $j"' \
  "an uncoverable job: exit"

# ---- attest mode's CACHED and self-skip rules (lock: preflight-attest_test.sh)
# shellcheck disable=SC2034  # as above
LOCK_TEST="tools/lib/preflight-attest_test.sh"

assert_mutation_is_red \
  "catches attest mode keying under the gate's plain id" \
  "$PREFLIGHT" \
  '  GK_ID="attest:$1" GK_SCOPE=full GK_STRICT=strict GK_SUITE=0' \
  '  GK_ID="$1" GK_SCOPE=full GK_STRICT=strict GK_SUITE=0' \
  "an attest run answered CACHED from a record it did not write"

assert_mutation_is_red \
  "catches attest mode keying on the declared paths, not the whole tree" \
  "$PREFLIGHT" \
  $'  if [[ "$ATTEST" == 1 ]]; then\n    h=$1   # the whole tree (attest_rekey)' \
  $'  if false; then\n    h=$1   # the whole tree (attest_rekey)' \
  "keyed on the declared paths, not the whole tree"

assert_mutation_is_red \
  "catches attest mode answering a file CACHED from a per-file record" \
  "$PREFLIGHT" \
  '      SHELL_LIB_SUITE_CACHE=attest' \
  '      SHELL_LIB_SUITE_CACHE=on' \
  "an attest run answered a file CACHED from a per-file record"

assert_mutation_is_red \
  "catches the covered suite's self-skips kept from the attestation" \
  "$PREFLIGHT" \
  $'  if [[ "$ATTEST" != 1 ]]; then\n    SHELL_LIB_SUITE_SKIP_LOG=$(mktemp' \
  $'  if true; then\n    SHELL_LIB_SUITE_SKIP_LOG=$(mktemp' \
  "a file skipped itself inside the covered suite"

assert_mutation_is_red \
  "catches an attested per-file record keyed on less than the whole tree" \
  "tools/lib/gate-ledger.sh" \
  '  _GATE_LEDGER_SA_TREE=$(gate_ledger_snapshot) || return 1' \
  '  _GATE_LEDGER_SA_TREE=$(git -C "$GATE_LEDGER_ROOT" rev-parse HEAD:tools) || return 1' \
  "a file attested on another tree answered for this one"

assert_mutation_is_red \
  "catches a file that changed the tree recorded for the attestation" \
  "tools/lib/gate-ledger.sh" \
  '  if [[ "$_GATE_LEDGER_SA_TREE" != "$before" ]]; then' \
  '  if false; then' \
  "a file that changed the tree was recorded for the attestation"

assert_mutation_is_red \
  "catches --attest --no-cache answering from an attested record" \
  "$PREFLIGHT" \
  'SHELL_LIB_SUITE_CACHE=attest-record' \
  ':' \
  "--attest --no-cache answered a file from a record"

assert_mutation_is_red \
  "catches attested passes never recorded, so the posting run repeats the suite" \
  "tools/lib/shell-lib-suite.sh" \
  'attest*) gate_ledger_suite_attest_record || : ;;' \
  'attest*) ;;' \
  "10: a second attest run did not answer from the first one's record"

# ---- a run without --attest answered from an attest pass (the same lock) -----
assert_mutation_is_red \
  "catches an attest pass no longer answering a run without --attest" \
  "$PREFLIGHT" \
  '  [[ "$rc" -eq 1 && "$ATTEST" != 1 ]] || return 1' \
  '  return 1' \
  "an attest pass did not answer a later --changed run on the same tree"

assert_mutation_is_red \
  "catches the attest record asked for by HEAD's tree, not the one on disk" \
  "$PREFLIGHT" \
  '  tree=$(gate_ledger_snapshot) && input=$(gate_cache_origin "$tree") || return 1' \
  "  tree=\$(git rev-parse 'HEAD^{tree}') && input=\$(gate_cache_origin \"\$tree\") || return 1" \
  "an attest pass on another tree answered a --changed run"

assert_mutation_is_red \
  "catches the attest record read whatever toolchain it names" \
  "$PREFLIGHT" \
  '  when=$(gate_ledger_lookup "attest:$1" full strict "$input" "$GK_TC") || return 1' \
  $'  when=$(gate_ledger_lookup "attest:$1" full strict "$input" "$(awk -F \'\\t\' -v i="attest:$1" \'$1 == i { print $5 }\' "$GATE_LEDGER_FILE")") || return 1' \
  "an attest pass made with another toolchain answered a --changed run"

assert_mutation_is_red \
  "catches the attest record asked for under the --changed scope" \
  "$PREFLIGHT" \
  '"attest:$1" full strict "$input"' \
  '"attest:$1" "$GK_SCOPE" strict "$input"' \
  "the attested core module tests did not answer the narrowed --changed run"

assert_mutation_is_red \
  "catches origin/main dropped from the ARS gate's key" \
  "$PREFLIGHT" \
  '  if [[ "$GATE_INPUT_ORIGIN" == 1 ]]; then' \
  '  if false; then' \
  "an ARS pass against another origin/main answered"

assert_mutation_is_red \
  "catches --no-cache answering a gate from an attest record" \
  "$PREFLIGHT" \
  '    if [[ "$NO_CACHE" != 1 ]] && hit=' \
  '    if hit=' \
  "--no-cache answered a gate from an attest record"

assert_mutation_is_red \
  "catches the CACHED line no longer naming the attest run" \
  "$PREFLIGHT" \
  '(attested $when)"' \
  '(passed $when)"' \
  "no 'CACHED <hash> (attested <timestamp>)' line"

if [[ $fails -gt 0 ]]; then
  echo "local-preflight-verify-mutations: $fails FAILED"
  exit 1
fi
echo "local-preflight-verify-mutations: ALL PASS"
