#!/usr/bin/env bash
# push-attested_test.sh — hold tools/push-attested.sh to its order and its
# refusals: the real script in a sandbox repository with a local bare remote
# and a real pre-push hook, and a stubbed tools/preflight.sh that logs every
# call together with what the remote held at that moment. preflight's own
# attest mode is graded in preflight-attest_test.sh.
#
# The script is something this change ADDS, so its red is proven by committed
# mutations: tools/lib/push-attested-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }
TMP=$(mktemp -d -t push-attested) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT
export CALLS="$TMP/calls.log" REMOTE="$TMP/remote.git"
rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1" >&2; sed 's/^/      | /' "$CALLS" "$TMP/out" >&2; rc=1; }

# setup — a fresh sandbox: one commit on main (pushed), one on feat/x (not).
setup() {
  rm -rf "$TMP/sb" "$REMOTE"
  : >"$CALLS"; : >"$TMP/out"
  mkdir -p "$TMP/sb/tools" &&
    cp tools/push-attested.sh "$TMP/sb/tools/" &&
    cat >"$TMP/sb/tools/preflight.sh" <<'STUB' &&
#!/usr/bin/env bash
at=$(git --git-dir="$REMOTE" rev-parse -q --verify refs/heads/feat/x || echo none)
[[ "$at" == "$(git rev-parse HEAD)" ]] && at=HEAD
echo "preflight $* | remote=$at" >>"$CALLS"
sleep "${STUB_SLEEP:-0}"
case "$*" in
  *--post*) exit "${STUB_POST_RC:-0}" ;;
  *--changed*) exit "${STUB_CHANGED_RC:-0}" ;;
  *) exit "${STUB_ATTEST_RC:-0}" ;;
esac
STUB
    chmod +x "$TMP/sb/tools/preflight.sh" &&
    git -c init.defaultBranch=main init -q --bare "$REMOTE" &&
    git -c init.defaultBranch=main init -q "$TMP/sb" &&
    cat >"$TMP/sb/.git/hooks/pre-push" <<'STUB' &&
#!/usr/bin/env bash
echo "hook budget=$PREPUSH_BUDGET" >>"$CALLS"
exit "${STUB_HOOK_RC:-0}"
STUB
    chmod +x "$TMP/sb/.git/hooks/pre-push" &&
    git -C "$TMP/sb" config core.hooksPath .git/hooks &&
    git -C "$TMP/sb" config user.email t@example.invalid &&
    git -C "$TMP/sb" config user.name t &&
    git -C "$TMP/sb" remote add origin "$REMOTE" &&
    git -C "$TMP/sb" add -A && git -C "$TMP/sb" commit -q -m one &&
    git -C "$TMP/sb" push -q --no-verify origin main &&
    git -C "$TMP/sb" checkout -q -b feat/x --track origin/main &&
    git -C "$TMP/sb" commit -q --allow-empty -m two ||
    { echo "FAIL: could not build the sandbox" >&2; exit 1; }
}
run() { got=0; (cd "$TMP/sb" && tools/push-attested.sh "$@") >"$TMP/out" 2>&1 || got=$?; }
on_remote() { [[ "$(git --git-dir="$REMOTE" rev-parse -q --verify refs/heads/feat/x)" == "$(git -C "$TMP/sb" rev-parse HEAD)" ]]; }
posts() { grep -c -- '--post' "$CALLS"; }
# want <name> <rc> <pushed yes|no> <posts> [<text in the output>]
want() {
  local pushed=no
  on_remote && pushed=yes
  if [[ "$got" == "$2" && "$pushed" == "$3" && "$(posts)" == "$4" ]] && grep -qF -- "${5:-}" "$TMP/out"; then
    pass "$1"
  else
    fail "$1: rc=$got pushed=$pushed posts=$(posts), want rc=$2 pushed=$3 posts=$4 and '${5:-}'"
  fi
}

# 1. the order: attest before the push, the hook on, the post after it
setup; run
want "a green run pushes and posts" 0 yes 1 "is pushed and attested"
if [[ "$(sed -E 's/[0-9]+/N/g' "$CALLS")" == $'preflight --attest --budget N | remote=none\nhook budget=N\npreflight --attest --post --budget N | remote=HEAD' ]]; then
  pass "attest, then the hook, then the post on the pushed commit"
else
  fail "the steps ran in another order"
fi
if grep -qE '^hook budget=(5[0-4][0-9]|[34][0-9]{2})$' "$CALLS"; then
  pass "the hook gets what is left of the budget"
else
  fail "the hook did not get what is left of the budget"
fi
if [[ "$(git -C "$TMP/sb" rev-parse --abbrev-ref 'feat/x@{upstream}')" == origin/feat/x ]]; then
  pass "the branch tracks its own remote branch, not main"
else
  fail "the upstream is not origin/feat/x"
fi

# 2. nothing leaves this machine unless every step before it passed
setup; STUB_ATTEST_RC=1 run
want "a failed gate stops before the push" 1 no 0 "run this command again"
setup; STUB_ATTEST_RC=2 run
want "a host that cannot attest is told to push plainly" 2 no 0 "plain git push"
setup; STUB_HOOK_RC=1 run
want "a refusing hook stops the push and the post" 1 no 0 "TIMEOUT or NOT RUN: run this command again"

if grep -qF -- '--chunk' "$TMP/out"; then fail "a refused push asks for mutation suites"; else pass "...and asks for no mutation suite"; fi

# 3. pushed without a status is its own exit code
setup; STUB_POST_RC=1 run
want "a failed post is reported as pushed without a status" 3 yes 1 "WITHOUT a status"

# 4. no hook installed: its checks run directly, and still decide
setup; rm "$TMP/sb/.git/hooks/pre-push"; run
want "without a hook the push still lands" 0 yes 1
if grep -q '^preflight --changed --budget [0-9]* | remote=none$' "$CALLS"; then
  pass "without a hook, preflight --changed ran before the push"
else
  fail "without a hook, nothing ran its checks"
fi
setup; rm "$TMP/sb/.git/hooks/pre-push"; STUB_CHANGED_RC=1 run
want "without a hook, a failed check stops the push" 1 no 0 "did not pass"

# 5. the budget: a spent one never reaches the hook, least of all as 0
setup; STUB_SLEEP=2 run --budget 1
want "a spent budget stops before the push" 1 no 0 "Run this command again"
setup; run --budget 0
want "an unbounded run passes" 0 yes 1
if grep -qx 'hook budget=0' "$CALLS"; then pass "--budget 0 reaches the hook as 0"; else fail "--budget 0 did not reach the hook"; fi

# 6. a commit that is already on the remote
setup; git -C "$TMP/sb" push -q --no-verify origin feat/x; run
want "an already pushed commit is posted, with the re-run advice" 0 yes 1 "re-run all jobs"

# 7. a rewritten branch needs the flag
setup; git -C "$TMP/sb" push -q --no-verify -u origin feat/x
git -C "$TMP/sb" commit -q --amend --allow-empty -m rewritten; run
want "a rewritten branch is refused without the flag" 1 no 0 "git push failed"
run --force-with-lease
want "--force-with-lease pushes it" 0 yes 1

# 8. refusals before any gate runs
refuse() {
  if [[ "$got" == 2 && ! -s "$CALLS" ]] && grep -qF -- "$2" "$TMP/out"; then pass "$1"; else fail "$1: rc=$got"; fi
}
setup; git -C "$TMP/sb" checkout -q main; run; refuse "main is refused" "this is main"
setup; git -C "$TMP/sb" checkout -q --detach; run; refuse "a detached HEAD is refused" "detached"
setup; run --force; refuse "an unknown flag is refused" "unknown arg"
setup; run --budget; refuse "a budget without a value is refused" "whole seconds"
setup; git -C "$TMP/sb" config branch.feat/x.remote .; run; refuse "a local upstream is refused" "not a configured remote"

if [[ $rc -eq 0 ]]; then echo "push-attested: ALL PASS"; fi
exit $rc
