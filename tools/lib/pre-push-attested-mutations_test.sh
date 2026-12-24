#!/usr/bin/env bash
# pre-push-attested-mutations_test.sh — the committed mutation fixtures for
# tools/lib/pre-push-attested_test.sh. The refusal in tools/git-hooks/pre-push is
# something its change ADDED, so it has no "before the fix" to run red: each row
# breaks one of its rules through tools/mutate.sh and requires the test to name it.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/pre-push-attested_test.sh"

# shellcheck source=tools/lib/mutation-assert.sh
. "$DIR/mutation-assert.sh"

# A missing tool is a hard failure, not a skip — exiting 0 here would read as
# a PASS to preflight's shell_lib_tests, so the gate would go green having
# asserted nothing.
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: pre-push-attested-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: pre-push-attested-mutations — $MUTATE_SH is missing or not executable" >&2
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
  echo "pre-push-attested-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/pre-push-attested-mutations_test.sh" >&2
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
  $'the refusal no longer stops the push' \
  tools/git-hooks/pre-push \
  $'git push" >&2\n      exit 1' \
  $'git push" >&2\n      ;;\n    9) exit 1' \
  $'a plain push is refused before any gate runs'

assert_mutation_is_red \
  $'any attested commit counts' \
  tools/git-hooks/pre-push \
  $'[[ "$local_sha" == "$attested" ]]' \
  $'[[ -n "$attested" ]]' \
  $'a pass on another commit does not count'

assert_mutation_is_red \
  $'only the first ref is read' \
  tools/git-hooks/pre-push \
  $'|| unattested="$unattested ${remote_ref#refs/heads/}"\n' \
  $'|| unattested="$unattested ${remote_ref#refs/heads/}"\n  break\n' \
  $'one attested branch does not carry a second'

assert_mutation_is_red \
  $'a tag is asked about' \
  tools/git-hooks/pre-push \
  $'    *) continue ;;' \
  $'    *) ;;' \
  $'a tag is not asked about'

assert_mutation_is_red \
  $'main is asked about' \
  tools/git-hooks/pre-push \
  $'    refs/heads/main) continue ;;\n' \
  $'' \
  $'main is not asked about'

assert_mutation_is_red \
  $'a deletion is asked about' \
  tools/git-hooks/pre-push \
  $'  [[ "$local_sha" =~ ^0+$ ]] && continue\n' \
  $'' \
  $'a deletion was refused'

assert_mutation_is_red \
  $'a host that covers nothing is refused' \
  tools/git-hooks/pre-push \
  $'if [[ -z "$covered" ]]; then' \
  $'if false; then' \
  $'a host that covers no gate'

assert_mutation_is_red \
  $'a malformed list lets the push through' \
  tools/git-hooks/pre-push \
  $'local_preflight_list_check "$list" || return 2' \
  $'local_preflight_list_check "$list" || return 1' \
  $'a malformed list'

assert_mutation_is_red \
  $'the marker leaks into the gates' \
  tools/git-hooks/pre-push \
  $'unset PUSH_ATTESTED PREPUSH_UNATTESTED\n' \
  $'unset PREPUSH_UNATTESTED\n' \
  $'the marker leaked into the gates'

assert_mutation_is_red \
  $'the override is ignored' \
  tools/git-hooks/pre-push \
  $'"$allow_unattested" == 1' \
  $'"$allow_unattested" == 9' \
  $'PREPUSH_UNATTESTED=1 skips only this check'

assert_mutation_is_red \
  $'push-attested.sh no longer names the commit' \
  tools/push-attested.sh \
  $'PUSH_ATTESTED="$head" ' \
  $'' \
  $'push-attested.sh gets through'

if [[ $fails -gt 0 ]]; then
  echo "pre-push-attested-mutations: $fails FAILED"
  exit 1
fi
echo "pre-push-attested-mutations: ALL PASS"
