#!/usr/bin/env bash
# nightly-agents-run.sh — run the scheduled night of agent re-verification
# (#2231) on this Mac, from a fresh copy of origin/main.
#
#   tools/nightly-agents-run.sh <repo> --agents a,b [--dry-run]
#
# Everything after <repo> goes to tools/onboarding-factory/scripts/
# nightly-scheduled.sh, which does the work and has the exit codes. A schedule
# starts this one (docs/onboarding-nightly.md has the command); it does not
# schedule itself. It has the contract of tools/nightly-mutation-run.sh:
#
#   - its own worktree of origin/main, fetched first, because the night's ref must
#     not move while it runs. It is removed afterwards, whatever the outcome. A
#     killed run leaves it under .claude/worktrees/;
#   - an environment that does not depend on who started it: HOME, USER, LOGNAME,
#     TMPDIR and the four variables named below are passed on, so no token and no
#     agent's session variables reach a cell. An agent that reads its key from the
#     environment is therefore NOT RUN here;
#   - bash 3.2 as plain `bash`, from /bin first on PATH.
#
# The code is not shared with that script: a schedule runs both by content
# (`bash -c "$(git show origin/main:…)"`), where a script has no folder to find a
# library in.
#
# Exit: what nightly-scheduled.sh answered, or 2 with a CANNOT RUN line when no
# copy could be made. That case tells nobody but the scheduler; the dead-man check
# (nightly-scheduled.sh --check) finds the missing night.
set -uo pipefail

refuse() { echo "nightly-agents-run: CANNOT RUN — $1" >&2; exit 2; }

[[ $# -ge 2 ]] || refuse "usage: tools/nightly-agents-run.sh <repo> --agents a,b [--dry-run]"
root=$(git -C "$1" rev-parse --show-toplevel 2>/dev/null) || refuse "$1 is not a git checkout"
shift
git -C "$root" fetch -q origin main || refuse "git fetch origin main failed, so tonight's main is unknown"
sha=$(git -C "$root" rev-parse --verify -q "origin/main^{commit}") || refuse "origin/main names no commit"

pass=()
for name in IRRLICHT_NIGHTLY_NOTIFY IRRLICHT_NIGHTLY_ANNOTATE IRRLICHT_ONBOARD_NIGHTS_DIR IRRLICHT_AGENT_PREFIX_ROOT; do
  [[ -z "${!name:-}" ]] || pass+=("$name=${!name}")
done

mkdir -p "$root/.claude/worktrees" && tree=$(mktemp -d "$root/.claude/worktrees/nightly-agents.XXXXXX") ||
  refuse "no directory for the worktree under $root/.claude/worktrees"
cleanup() {
  git -C "$root" worktree remove --force "$tree" 2>/dev/null || rm -rf "${tree:?}"
  [[ ! -e "$tree" ]] || echo "nightly-agents-run: could not remove $tree" >&2
}
trap cleanup EXIT
git -C "$root" worktree add -q --detach "$tree" "$sha" || refuse "git worktree add failed for $sha"

echo "nightly-agents-run: origin/main at $sha, on $(uname -n), $(date '+%Y-%m-%d %H:%M:%S %Z')"
start=$(date +%s)
rc=0
(cd "$tree" && env -i HOME="$HOME" USER="$(id -un)" LOGNAME="$(id -un)" TMPDIR="${TMPDIR:-/tmp}" TERM=xterm-256color \
  LANG=en_US.UTF-8 LC_ALL=en_US.UTF-8 PATH=/bin:/opt/homebrew/bin:/usr/bin:/usr/sbin:/sbin \
  ${pass[@]+"${pass[@]}"} bash tools/onboarding-factory/scripts/nightly-scheduled.sh "$@" </dev/null) || rc=$?
echo "nightly-agents-run: exit $rc after $((($(date +%s) - start) / 60)) min, origin/main at $sha"
exit "$rc"
