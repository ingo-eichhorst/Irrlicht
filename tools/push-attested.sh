#!/usr/bin/env bash
# push-attested.sh — push the current branch with its `local-preflight` status,
# in one command, so CI skips the macOS jobs this host already ran (#2264).
#
#   tools/push-attested.sh                      # attest, push, post
#   tools/push-attested.sh --force-with-lease   # the same after a rebase
#   tools/push-attested.sh --budget 1800        # default 540; 0 = unbounded
#
# WHY. CI's `decide` job waits at most 300 s for the status, and only ir:exec
# told anyone to post one. On 2026-12-22 and -23, #2297, #2296 and #2300 were
# pushed without a status, and #2291's came 13 minutes after `decide` started:
# all four ran on GitHub's macOS runners.
#
# It adds no check and skips none. Each step is a command that exists:
#   1. tools/preflight.sh --attest --budget <left>        every covered gate
#   2. git push, with the pre-push hook on (PREPUSH_BUDGET=<left>); where no
#      hook is installed, tools/preflight.sh --changed first. Either answers a
#      keyed gate step 1 passed as CACHED and runs the rest. PUSH_ATTESTED
#      names the commit step 1 passed on: on a host that attests, the hook
#      refuses a branch push without it
#   3. tools/preflight.sh --attest --post                 answers from step 1
#
# RUN IT AGAIN when the budget runs out. The pass ledger keeps every gate that
# passed on this commit, so the next call goes on with the rest. The budget
# spans steps 1 and 2; step 3 has its own POST_BUDGET.
#
# Exit codes:
#   0  pushed, and the status is posted
#   1  nothing was pushed: a gate failed or did not finish, or git refused
#   2  nothing was pushed: wrong usage, or this host cannot attest
#   3  the commit is on the remote WITHOUT a status: CI runs the macOS jobs
#
# docs/ci-gates.md, "The local-preflight attestation", is the spec.
set -uo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR" || exit 2

# Step 3 only reads records back. A bound well under decide's 300 s makes a
# ledger that lost them fail here by name instead of re-running every gate.
POST_BUDGET=200
# Less than this left is not worth starting the hook with.
MIN_PUSH_BUDGET=20

say() { printf 'push-attested: %s\n' "$*"; }
die() { local rc="$1"; shift; printf 'push-attested: %s\n' "$*" >&2; exit "$rc"; }

BUDGET=540
LEASE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --budget) BUDGET="${2:-}"; shift; [[ $# -gt 0 ]] && shift ;;
    --force-with-lease) LEASE="$1"; shift ;;
    -h|--help) awk 'NR>1 && /^#/ {print; next} NR>1 {exit}' "$0"; exit 0 ;;
    *) die 2 "unknown arg: $1 (see --help)" ;;
  esac
done
budget_re='^(0|[1-9][0-9]*)$'
[[ "$BUDGET" =~ $budget_re ]] || die 2 "--budget wants whole seconds, 0 for unbounded; got '$BUDGET'"

branch=$(git symbolic-ref -q --short HEAD) || die 2 "HEAD is detached; check out the PR's branch first"
[[ "$branch" != main ]] || die 2 "this is main; a PR needs its own branch"
head=$(git rev-parse --verify -q 'HEAD^{commit}') || die 2 "HEAD names no commit"
remote=$(git config --get "branch.$branch.remote") || remote=origin
git remote get-url "$remote" >/dev/null 2>&1 || die 2 "$branch tracks '$remote', which is not a configured remote"

SECONDS=0
# left — the seconds of the budget that remain, never 0 for a bounded run:
# both preflight and the hook read 0 as unbounded.
left() {
  if [[ "$BUDGET" == 0 ]]; then echo 0; return; fi
  local n=$((BUDGET - SECONDS))
  [[ $n -ge 1 ]] || n=1
  echo "$n"
}

# 1. every gate this host covers
say "1/3 attest $branch at $head"
rc=0
tools/preflight.sh --attest --budget "$(left)" || rc=$?
if [[ $rc -eq 2 ]]; then
  die 2 "preflight refused to attest (above); nothing was pushed. If this host or login covers no gate, use a plain git push: CI then runs the macOS jobs."
elif [[ $rc -ne 0 ]]; then
  die 1 "not every gate passed (above); nothing was pushed. FAIL: fix it. TIMEOUT or NOT RUN: run this command again, it keeps the gates that passed."
fi

# 2. push
if ! remote_line=$(git ls-remote --heads "$remote" "refs/heads/$branch"); then
  die 1 "could not ask $remote for $branch; nothing was pushed"
fi
late=0
if [[ "${remote_line%%$'\t'*}" == "$head" ]]; then
  late=1
  say "2/3 $remote already has this commit; nothing to push"
else
  budget=$(left)
  if [[ "$BUDGET" != 0 && "$budget" -lt "$MIN_PUSH_BUDGET" ]]; then
    die 1 "every covered gate passed, but only ${budget}s are left for the pre-push checks; nothing was pushed. Run this command again."
  fi
  if [[ ! -x "$(git rev-parse --git-path hooks/pre-push)" ]]; then
    say "2/3 no pre-push hook here (tools/install-git-hooks.sh installs it); running its checks directly"
    tools/preflight.sh --changed --budget "$budget" ||
      die 1 "the pre-push checks did not pass (above); nothing was pushed"
  fi
  say "2/3 push to $remote/$branch"
  PUSH_ATTESTED="$head" PREPUSH_BUDGET="$budget" git push ${LEASE:+"$LEASE"} -u "$remote" "$branch" ||
    die 1 "git push failed (above). If it names tools/preflight.sh --changed --chunk commands, run those first: no budget starts a mutation suite. Then, as for any TIMEOUT or NOT RUN, run this command again."
fi

# 3. post, straight away
say "3/3 post the status"
if ! tools/preflight.sh --attest --post --budget "$POST_BUDGET"; then
  die 3 "$head is on $remote WITHOUT a status, so CI will run the macOS jobs. Retry within 300 s of the push: tools/preflight.sh --attest --post"
fi
if [[ $late == 1 ]]; then
  say "posted, but this commit was pushed earlier. CI may have decided without the status: re-run all jobs of its Tests and macOS (Swift) runs to have it read."
else
  say "done: $branch is pushed and attested"
fi
