#!/usr/bin/env bash
# mutation-run.sh — run every mutation suite on this Mac, against a fresh copy
# of one commit. Owner decision 2027-01-02: once a week and before a release.
#
#   tools/mutation-run.sh <repo>          origin/main, fetched first
#   tools/mutation-run.sh <repo> <ref>    that commit, nothing fetched
#
# A Factory schedule on the host `factory` starts the first form once a week
# (docs/ci-gates.md, "Mutation suites", has the command); this script does not
# schedule itself. The second form is the release's (the ir:release skill,
# Step 1.6), and grades a branch here.
#
# tools/mutation-suites.sh does the judging. This script gives it what GitHub's
# runner did:
#
#   - its own worktree, because tools/mutate.sh needs a clean tree and breaks
#     tracked files while it runs. It is removed afterwards, whatever the
#     outcome. A killed run leaves it under .claude/worktrees/;
#   - an environment that does not depend on who started it: only HOME, USER,
#     LOGNAME and TMPDIR are passed on, so no token and no agent's session
#     variables reach a suite;
#   - bash 3.2 as plain `bash`. /bin comes first on PATH because Homebrew has a
#     bash 5, which the suites that want one look for by its full path.
#
# Exit: what tools/mutation-suites.sh answered (0 green, 1 red, 2 it could not
# judge), or 2 with a CANNOT RUN line when no copy could be made. After a
# judgement the last line names the exit code and the commit; the release step
# that reads it is held to that wording by tools/lib/mutation-scope_test.sh,
# section `host`.
set -uo pipefail

refuse() { echo "mutation-run: CANNOT RUN — $1" >&2; exit 2; }

[[ $# -ge 1 ]] && [[ $# -le 2 ]] || refuse "usage: tools/mutation-run.sh <repo> [<ref>]"
root=$(git -C "$1" rev-parse --show-toplevel 2>/dev/null) || refuse "$1 is not a git checkout"
if [[ $# -eq 2 ]]; then
  ref=$2
else
  ref=origin/main
  git -C "$root" fetch -q origin main || refuse "git fetch origin main failed, so what main is now is unknown"
fi
sha=$(git -C "$root" rev-parse --verify -q "$ref^{commit}") || refuse "$ref names no commit"

mkdir -p "$root/.claude/worktrees" && tree=$(mktemp -d "$root/.claude/worktrees/mutation-run.XXXXXX") ||
  refuse "no directory for the worktree under $root/.claude/worktrees"
cleanup() {
  git -C "$root" worktree remove --force "$tree" 2>/dev/null || rm -rf "${tree:?}"
  [[ ! -e "$tree" ]] || echo "mutation-run: could not remove $tree" >&2
}
trap cleanup EXIT
git -C "$root" worktree add -q --detach "$tree" "$sha" || refuse "git worktree add failed for $sha"

echo "mutation-run: $ref at $sha, on $(uname -n), $(date '+%Y-%m-%d %H:%M:%S %Z')"
start=$(date +%s)
rc=0
(cd "$tree" && env -i HOME="$HOME" USER="$(id -un)" LOGNAME="$(id -un)" TMPDIR="${TMPDIR:-/tmp}" \
  LANG=en_US.UTF-8 LC_ALL=en_US.UTF-8 PATH=/bin:/opt/homebrew/bin:/usr/bin:/usr/sbin:/sbin \
  bash tools/mutation-suites.sh </dev/null) || rc=$?
echo "mutation-run: exit $rc after $((($(date +%s) - start) / 60)) min, $ref at $sha"
exit "$rc"
