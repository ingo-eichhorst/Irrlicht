#!/usr/bin/env bash
# push-attested-mutations_test.sh — the committed mutation fixtures for
# tools/lib/push-attested_test.sh. tools/push-attested.sh is a script its
# change ADDED, so it has no "before the fix" to run red: each row breaks one
# of its rules through tools/mutate.sh and requires the test to name it.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/push-attested_test.sh"

# shellcheck source=tools/lib/mutation-assert.sh
. "$DIR/mutation-assert.sh"

# A missing tool is a hard failure, not a skip — exiting 0 here would read as
# a PASS to preflight's shell_lib_tests, so the gate would go green having
# asserted nothing.
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: push-attested-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: push-attested-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# mutate.sh refuses (exit 4) against an already-dirty tree, because its
# post-restore emptiness check could prove nothing then.
#
# A DIRTY TREE MUST NOT SILENTLY PASS. This suite's runner (shell-lib-suite.sh)
# judges a script by its EXIT STATUS and reads exit 0 as a pass, so an
# `exit 0` here would make "the guard was verified" and "the guard could not
# be checked at all" produce byte-identical results at the gate — exactly the
# shape AGENTS.md forbids, and the same shape as the tripwire blind spot this
# fixture exists to prevent regressing.
#
# So it is a HARD FAILURE wherever the answer is load-bearing (CI, and any
# caller that sets MUTATION_FIXTURES_STRICT=1), and a loud, non-silent skip on
# a developer's dirty worktree, where failing would only train people to
# delete the fixture.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "push-attested-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/push-attested-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

assert_mutation_is_red \
  $'a failed gate no longer stops the push' \
  tools/push-attested.sh \
  $'elif [[ $rc -ne 0 ]]; then' \
  $'elif [[ $rc -gt 9 ]]; then' \
  $'a failed gate stops before the push'

assert_mutation_is_red \
  $'a host that cannot attest is reported as a failed gate' \
  tools/push-attested.sh \
  $'if [[ $rc -eq 2 ]]; then' \
  $'if [[ $rc -eq 9 ]]; then' \
  $'a host that cannot attest is told to push plainly'

assert_mutation_is_red \
  $'the push skips the hook' \
  tools/push-attested.sh \
  $'git push ${LEASE:+"$LEASE"} -u' \
  $'git push --no-verify ${LEASE:+"$LEASE"} -u' \
  $'a refusing hook stops the push and the post'

assert_mutation_is_red \
  $'a failed post reads as success' \
  tools/push-attested.sh \
  $'  die 3 "$head is on' \
  $'  say "$head is on' \
  $'a failed post is reported as pushed without a status'

assert_mutation_is_red \
  $'a missing hook means no checks' \
  tools/push-attested.sh \
  $'if [[ ! -x "$(git rev-parse --git-path hooks/pre-push)" ]]; then' \
  $'if false; then' \
  $'without a hook, nothing ran its checks'

assert_mutation_is_red \
  $'a spent budget still pushes' \
  tools/push-attested.sh \
  $'"$budget" -lt "$MIN_PUSH_BUDGET"' \
  $'"$budget" -lt 0' \
  $'a spent budget stops before the push'

assert_mutation_is_red \
  $'the upstream is not set' \
  tools/push-attested.sh \
  $'-u "$remote" "$branch"' \
  $'"$remote" "$branch"' \
  $'the upstream is not origin/feat/x'

assert_mutation_is_red \
  $'an already pushed commit gets no advice' \
  tools/push-attested.sh \
  $'  late=1\n' \
  $'  late=0\n' \
  $'an already pushed commit is posted, with the re-run advice'

assert_mutation_is_red \
  $'main is not refused' \
  tools/push-attested.sh \
  $'[[ "$branch" != main ]]' \
  $'[[ "$branch" != trunk ]]' \
  $'main is refused'

assert_mutation_is_red \
  'the hook runs unbounded' \
  tools/push-attested.sh \
  'PREPUSH_BUDGET="$budget" git push' \
  'PREPUSH_BUDGET=0 git push' \
  'the hook did not get what is left of the budget'

if [[ $fails -gt 0 ]]; then
  echo "push-attested-mutations: $fails FAILED"
  exit 1
fi
echo "push-attested-mutations: ALL PASS"
