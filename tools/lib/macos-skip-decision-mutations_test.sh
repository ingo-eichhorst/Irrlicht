#!/usr/bin/env bash
# macos-skip-decision-mutations_test.sh — the committed mutation fixtures for
# #2264's decision jobs and merge-tooling rule. (The verifier's and attest
# mode's rows are in tools/lib/local-preflight-verify-mutations_test.sh; the
# two files are split so each fits one 600 s call on the Factory host.)
#
# Every check below is one #2264 ADDS, so per AGENTS.md it earns its place
# only by being seen to fail when what it protects is broken. Each row breaks
# one check and requires its lock test to go red with the named message:
#
#   the decision jobs and the macOS jobs' `if:`  (lock: macos-skip-decision_test.sh)
#     `needs: decide`, the result check, the `!cancelled()` form, the
#     `covered` comparison, decide running on push, the base-ref checkout,
#     and the no-verifier fallback;
#   tools/pr-merge-candidates.sh  (lock: pr-merge-candidates_test.sh)
#     a trusted PR's skipped macOS job verified before it counts, only a
#     `covered` verdict counting, and every other tier left alone.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: macos-skip-decision-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git
need jq

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: macos-skip-decision-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "macos-skip-decision-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/macos-skip-decision-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0
# ---- the workflows (lock: macos-skip-decision_test.sh) ----------------------
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh
LOCK_TEST="tools/lib/macos-skip-decision_test.sh"
TEST_YML=".github/workflows/test.yml"
SWIFT_YML=".github/workflows/macos-swift.yml"

assert_mutation_is_red \
  "catches go-test's if: without the result check" \
  "$TEST_YML" \
  "    if: \${{ !cancelled() && (needs.decide.result != 'success' || needs.decide.outputs.go_test != 'covered') }}" \
  "    if: \${{ !cancelled() && (needs.decide.outputs.go_test != 'covered') }}" \
  "go-test, decide failed after writing covered: got 'skip'"

assert_mutation_is_red \
  "catches swift-test's if: without !cancelled() (the implicit success())" \
  "$SWIFT_YML" \
  "    if: \${{ !cancelled() && (needs.decide.result != 'success' || needs.decide.outputs.swift_test != 'covered') }}" \
  "    if: \${{ (needs.decide.result != 'success' || needs.decide.outputs.swift_test != 'covered') }}" \
  "swift-test, decide failed: got 'skip'"

assert_mutation_is_red \
  "catches swift-build skipped on anything but 'covered'" \
  "$SWIFT_YML" \
  "needs.decide.outputs.swift_build != 'covered') }}" \
  "needs.decide.outputs.swift_build == 'not-covered') }}" \
  "swift-build, decide succeeded, no output: got 'skip'"

assert_mutation_is_red \
  "catches go-test no longer needing decide" \
  "$TEST_YML" \
  $'  go-test:\n    needs: decide' \
  $'  go-test:\n    needs: []' \
  "go-test: needs is"

assert_mutation_is_red \
  "catches decide reading the verifier from the PR head" \
  "$SWIFT_YML" \
  "          ref: \${{ github.event_name == 'pull_request' && github.event.pull_request.base.sha || github.event.before }}" \
  "          ref: \${{ github.event_name == 'pull_request' && github.event.pull_request.head.sha || github.event.before }}" \
  "decide checks out"

assert_mutation_is_red \
  "catches decide no longer running on a push to main" \
  "$SWIFT_YML" \
  "    if: github.event_name == 'pull_request' || github.event_name == 'push'" \
  "    if: github.event_name == 'pull_request'" \
  "decide's if: is"

assert_mutation_is_red \
  "catches a base ref with no verifier read as covered" \
  "$TEST_YML" \
  "              echo \"\$(printf '%s' \"\$j\" | tr - _)=not-covered\" >>\"\$GITHUB_OUTPUT\"" \
  "              echo \"\$(printf '%s' \"\$j\" | tr - _)=covered\" >>\"\$GITHUB_OUTPUT\"" \
  "a base ref with no verifier"

# ---- the merge tooling (lock: pr-merge-candidates_test.sh) ------------------
# shellcheck disable=SC2034  # as above
LOCK_TEST="tools/lib/pr-merge-candidates_test.sh"
PRM="tools/pr-merge-candidates.sh"

assert_mutation_is_red \
  "catches a trusted PR's skipped macOS job counted without a verified status" \
  "$PRM" \
  '  + [ $skipped[] | select(. as $j | $verified | any(. == $j) | not) | "ci-skipped-unverified:\(.)" ]' \
  '  + []' \
  "#161 go-test skipped, no status"

assert_mutation_is_red \
  "catches a not-covered verdict read as verified" \
  "$PRM" \
  "  printf '%s\\n' \"\$out\" | awk -F '\\t' '\$2 == \"covered\" { print \$1 }' | jq -R . | jq -cs ." \
  "  printf '%s\\n' \"\$out\" | awk -F '\\t' '\$2 != \"\" { print \$1 }' | jq -R . | jq -cs ." \
  "#161 go-test skipped, no status"

assert_mutation_is_red \
  "catches the skipped-job rule reaching an untrusted tier" \
  "$PRM" \
  'def trusted_skipped($collab): if login_tier($collab) == "trusted" then skipped_macos else [] end;' \
  'def trusted_skipped($collab): skipped_macos;' \
  "#165 external, go-test skipped"

if [[ $fails -gt 0 ]]; then
  echo "macos-skip-decision-mutations: $fails FAILED"
  exit 1
fi
echo "macos-skip-decision-mutations: ALL PASS"
