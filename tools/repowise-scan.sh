#!/usr/bin/env bash
# repowise-scan.sh — score the code health of origin/main with repowise, on this
# machine, and print the score and the weakest files (#2364). Nothing is
# published, and no GitHub check runs it.
#
# Usage:
#   tools/repowise-scan.sh            # the ten weakest files
#   tools/repowise-scan.sh --top N    # the N weakest files
#
# A run scans a fresh clone in a temporary directory, never the working tree:
# uncommitted and ignored files are not part of it. It took under two minutes on
# the build host on 2027-01-01. replaydata/ is left out, because it holds
# recordings. The scores go from 1 to 10 and count what repowise takes for
# production code: no tests, nothing under tools/ or examples/. So a weak script
# in tools/ is never in the list. On 2027-01-01 that was 824 of 2598 files with
# a score of 8.63; all files together scored 8.87.
#
# repowise and everything it needs come from tools/repowise-requirements.txt,
# which pins each package by version and hash and says how to update it. They
# are installed once per content of that file, to ~/.cache/irrlicht/repowise.
#
# By its own reference, a plain `repowise init` installs Git hooks, edits the
# settings of Claude Code and VS Code, writes CLAUDE.md and AGENTS.md and reports
# usage. So every option against that is set, the home directory and the
# environment are made up for the run, and sandbox-exec denies it the network and
# every write outside the run's own directory and /dev. That makes this macOS
# only. It is meant against a tool that does too much, not against hostile code:
# the sandbox allows everything else, such as reading files and talking to
# running services.
#
# Exit: 0 scored, 1 something failed on the way, 2 nothing was started: usage,
# another platform, a missing tool or lock file, or no origin/main.
#
# tools/lib/repowise-scan_test.sh drives every failure below against stubs.
set -euo pipefail

LOCK=tools/repowise-requirements.txt

say() { printf 'repowise-scan: %s\n' "$*"; }
fail() { printf 'repowise-scan: FAILED: %s\n' "$*" >&2; exit 1; }
refuse() { printf 'repowise-scan: refused, nothing was scanned: %s\n' "$*" >&2; exit 2; }
usage() { echo "usage: tools/repowise-scan.sh [--top N]" >&2; exit 2; }

TOP=10
case "$#:${1:-}" in
  0:) ;;
  2:--top) TOP=$2 ;;
  *) usage ;;
esac
[[ "$TOP" =~ ^[1-9][0-9]*$ ]] || usage

[[ "$(uname -s)" == Darwin ]] || refuse "the sandbox needs macOS, this is $(uname -s)"
for tool in git jq perl sandbox-exec shasum uv; do
  command -v "$tool" >/dev/null || refuse "'$tool' is not on PATH"
done
cd "$(dirname "${BASH_SOURCE[0]}")/.."
[[ -f "$LOCK" ]] || refuse "$PWD/$LOCK is missing"
GIT_DIR_SHARED=$(git rev-parse --path-format=absolute --git-common-dir) ||
  refuse "$PWD is not a git checkout"
git fetch --quiet origin main || refuse "could not fetch origin/main"
COMMIT=$(git rev-parse --verify 'refs/remotes/origin/main^{commit}') ||
  refuse "origin/main names no commit"
WHAT="origin/main (${COMMIT:0:9})"

# ── The run's own directory ──────────────────────────────────────────────
TMP=""
clean_up() {
  local status=$?
  trap - EXIT
  if [[ -n "$TMP" ]] && ! rm -rf "$TMP"; then
    printf 'repowise-scan: FAILED: could not remove %s\n' "$TMP" >&2
    [[ $status -ne 0 ]] || status=1
  fi
  exit "$status"
}
trap clean_up EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# For `repowise-scan.sh | head -1`: bash 5.3 runs no EXIT trap when SIGPIPE ends
# it. With stderr on the same pipe, its message about the first failed write
# raises a second SIGPIPE, and an exit inside an exit skips the EXIT trap too.
trap 'trap "" PIPE; exit 141' PIPE
CACHE="$HOME/.cache/irrlicht/repowise"
# sandbox-exec compares real paths, so a symlink on the way has to go.
{ mkdir -p "$CACHE" && CACHE=$(cd "$CACHE" && pwd -P); } || fail "could not make $CACHE"
TMP=$(mktemp -d "$CACHE/run.XXXXXX") || fail "could not make a temporary directory"
mkdir "$TMP/home" "$TMP/tmp"

# fail_with_output <message> <file>...: the last lines of each file come first.
fail_with_output() {
  local message=$1 file
  shift
  for file; do
    LC_ALL=C tail -n 30 "$file" | LC_ALL=C awk '{ print "    " substr($0, 1, 300) }'
  done >&2
  fail "$message (the last lines of its output are above)"
}

# ── repowise ─────────────────────────────────────────────────────────────
# The name carries the checksum of the lock file, and the directory gets that
# name only after its installation succeeded.
cp "$LOCK" "$TMP/requirements.txt"
LOCK_SUM=$(shasum -a 256 "$TMP/requirements.txt" | cut -d' ' -f1)
VENV="$CACHE/env-$LOCK_SUM"
if [[ ! -d "$VENV" ]]; then
  say "installing repowise, once for this lock file"
  {
    uv venv --no-config --no-python-downloads --python 3.13 --relocatable "$TMP/env" &&
      uv pip install --no-config --cache-dir "$TMP/uv-cache" --python "$TMP/env" \
        --require-hashes --only-binary :all: --compile-bytecode \
        --requirements "$TMP/requirements.txt"
  } >"$TMP/install.log" 2>&1 </dev/null ||
    fail_with_output "could not install repowise" "$TMP/install.log"
  [[ -x "$TMP/env/bin/repowise" ]] || fail "$LOCK installs no bin/repowise"
  # rename(2) refuses a target that is a filled directory, where mv would move
  # into it. So if another run was faster, this one uses that run's environment.
  # shellcheck disable=SC2016  # perl's variables, not the shell's
  perl -e 'rename($ARGV[0], $ARGV[1]) or die "rename: $!\n"' "$TMP/env" "$VENV" ||
    [[ -d "$VENV" ]] || fail "could not move the environment to $VENV"
fi
# An environment links to the Python it was made with, which an upgrade can remove.
[[ -x "$VENV/bin/python" ]] ||
  fail "$VENV has lost its Python: delete that directory to install it again"

# ── Scan ─────────────────────────────────────────────────────────────────
SOURCE="$TMP/source"
# Hard links would let a write in the clone reach the objects of this checkout.
git clone --quiet --no-hardlinks --no-checkout "$GIT_DIR_SHARED" "$SOURCE" ||
  fail "could not clone the repository"
git -C "$SOURCE" checkout --quiet --detach "$COMMIT" || fail "could not check out $WHAT in the clone"

PROFILE='(version 1)
(allow default)
(deny network*)
(deny file-write*)
(allow file-write* (subpath (param "RUN_DIR")) (subpath "/dev"))'

# contained <repowise argument>...: runs repowise on the clone.
contained() {
  (
    cd "$SOURCE"
    exec nice -n 10 sandbox-exec -p "$PROFILE" -D "RUN_DIR=$TMP" \
      /usr/bin/env -i PATH="$VENV/bin:/usr/bin:/bin" HOME="$TMP/home" TMPDIR="$TMP/tmp" \
      XDG_CONFIG_HOME="$TMP/home/.config" XDG_CACHE_HOME="$TMP/home/.cache" \
      XDG_DATA_HOME="$TMP/home/.local/share" XDG_STATE_HOME="$TMP/home/.local/state" \
      LANG=en_US.UTF-8 TERM=dumb NO_COLOR=1 COLUMNS=200 \
      DO_NOT_TRACK=1 REPOWISE_TELEMETRY_DISABLED=1 REPOWISE_OFFLINE=1 \
      REPOWISE_SKIP_EDITOR_SETUP=1 REPOWISE_NO_SAVE_KEY=1 \
      "$VENV/bin/repowise" "$@"
  ) </dev/null
}

say "scanning $WHAT"
init_args=(
  --yes --no-workspace --mode standard --exclude replaydata/
  --no-prose --no-onboarding --max-file-pages 1
  --no-editor-setup --no-hook --no-distill-hook --no-codex
  --no-claude-md --no-agents --no-save-key
)
status=0
contained init . "${init_args[@]}" >"$TMP/init.log" 2>&1 || status=$?
[[ $status -eq 0 ]] ||
  fail_with_output "repowise init ended with exit $status" "$TMP/init.log"

ANSWER="$TMP/health.json"
contained health --scope production --format json >"$ANSWER" 2>"$TMP/health.log" || status=$?
[[ $status -eq 0 ]] ||
  fail_with_output "repowise health ended with exit $status" "$ANSWER" "$TMP/health.log"

# ── Result ───────────────────────────────────────────────────────────────
# "complete" is the only good verdict: for an empty answer jq prints nothing and
# succeeds. A score above 0 also rules out NaN, which jq takes for a number.
verdict=$(jq -r '
  def score: type == "number" and . > 0 and . <= 10;
  if (.kpis.average_health | score | not) then "no score for production code"
  elif (.kpis.hotspot_health | score | not) then "no hotspot score"
  elif (.kpis.file_count | type != "number" or . < 1) or (.metrics | length) == 0
    then "no scored files"
  elif all(.metrics[]; (.score | score) and (.nloc | type == "number" and . >= 0)
      and (.file_path | type == "string" and . != "")) | not
    then "a file without path, score or lines"
  else "complete" end' "$ANSWER" 2>/dev/null) || verdict="no readable JSON"
[[ "$verdict" == complete ]] ||
  fail_with_output "unreadable answer: repowise health gave ${verdict:-nothing}" "$ANSWER" "$TMP/health.log"
scores=$(jq -r '"score \(.kpis.average_health) of 10 for production code (\(.kpis.file_count) files)",
  "hotspot score \(.kpis.hotspot_health) of 10, for the files that change most"' "$ANSWER")
weakest=$(jq -r --argjson top "$TOP" '.metrics | sort_by(.score, -.nloc)[:$top][]
  | [.score, .nloc, .file_path] | @tsv' "$ANSWER")

say "scanned $WHAT"
while IFS= read -r line; do say "$line"; done <<<"$scores"
say "weakest files (score, lines of code, path):"
while IFS=$'\t' read -r score lines path; do
  printf '  %5s  %6s  %s\n' "$score" "$lines" "$path"
done <<<"$weakest"
say "the score is a hint where to look first, not a target to reach"
