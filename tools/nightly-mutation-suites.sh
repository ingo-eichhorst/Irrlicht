#!/usr/bin/env bash
# nightly-mutation-suites.sh — run every tools/lib/*-mutations_test.sh, the
# suites that prove this repository's checks can fail (#2237).
# .github/workflows/mutation-suites.yml runs it once a night; nothing else in
# CI runs a mutation suite. Locally, tools/preflight.sh --chunk k/n runs the
# same suites in slices.
#
# Every suite runs even when an earlier one fails, and the last lines name each
# problem. Exit 1 when a suite FAILED, when one skipped itself (this run is
# where every suite is graded, so a skip here is graded nowhere), or when one
# mutated a file its row in tools/lib/mutation-subjects.tsv does not list (a
# diff to that file would not select the suite locally). Exit 2 when the run
# could not be judged: no suite found, or the runner or a temp file failed.
#
# It needs a clean work tree (tools/mutate.sh) and, for the Swift suites, a
# host with XCTest: MUTATION_FIXTURES_STRICT=1 makes either lack a failure.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd -P)"
cd "$ROOT" || exit 2
# shellcheck source=lib/shell-lib-suite.sh
. tools/lib/shell-lib-suite.sh || exit 2
# shellcheck source=lib/mutation-scope.sh
. tools/lib/mutation-scope.sh || exit 2

TMP=$(mktemp -d "${TMPDIR:-/tmp}/nightly-mutation-suites.XXXXXX") || exit 2
trap 'rm -rf "$TMP"' EXIT
TABLE=tools/lib/mutation-subjects.tsv
SHELL_LIB_SUITE_SKIP_LOG="$TMP/self-skips"
export MUTATE_LOG="$TMP/mutated" MUTATION_FIXTURES_STRICT=1
: >"$SHELL_LIB_SUITE_SKIP_LOG" && : >"$MUTATE_LOG" || exit 2

# shellcheck disable=SC2034  # read by shell_lib_suite_run in the sourced shell-lib-suite.sh
SHELL_LIB_SUITE_GLOB=$MUTATION_SCOPE_PATTERN
rc=0
shell_lib_suite_run tools/lib || rc=$?

problems=""
if [ "$rc" -ne 0 ]; then
  problems="the runner ended with status $rc; its last lines name each FAILED suite, or say why it could not judge the run"$'\n'
fi
while IFS=$'\t' read -r suite why; do
  problems="$problems$suite skipped itself, so nothing graded it: $why"$'\n'
done <"$SHELL_LIB_SUITE_SKIP_LOG"

# What each suite mutated, against its row. tools/mutate.sh takes a relative or
# an absolute path.
if ! undeclared=$(awk -F'\t' -v root="$ROOT/" -v table="$TABLE" '
    FILENAME == table { if ($1 !~ /^#/) subjects[$1] = $2; next }
    {
      file = $2
      if (index(file, root) == 1) file = substr(file, length(root) + 1)
      if (seen[$1, file]++) next
      n = split(subjects[$1], p, / +/); ok = 0
      for (i = 1; i <= n; i++)
        if (p[i] == file || (p[i] ~ /\/$/ && index(file, p[i]) == 1)) ok = 1
      if (!ok) print $1 " mutated " file ", which its row in tools/lib/mutation-subjects.tsv does not list"
    }' "$TABLE" "$MUTATE_LOG"); then
  problems="${problems}the mutated files could not be compared with $TABLE"$'\n'
  [ "$rc" -ne 0 ] || rc=2
elif [ -n "$undeclared" ]; then
  problems="$problems$undeclared"$'\n'
fi

echo
if [ -z "$problems" ]; then
  echo "nightly-mutation-suites: every suite passed."
  exit 0
fi
echo "nightly-mutation-suites: RED"
printf '%s' "$problems" | sed 's/^/  - /'
[ "$rc" -ne 0 ] || rc=1
exit "$rc"
