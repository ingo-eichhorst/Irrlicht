#!/usr/bin/env bash
# nightly-mutation-suites.sh — run every tools/lib/*-mutations_test.sh, the
# suites that prove this repository's checks can fail (#2237).
# tools/nightly-mutation-run.sh runs it once a night on the build host, and
# .github/workflows/mutation-suites.yml when started by hand; nothing else in CI
# runs a mutation suite. tools/preflight.sh --chunk k/n runs the same suites in
# slices.
#
# Every suite runs even when an earlier one fails. A red run ends with the rows
# that failed, then one line for each problem. Exit 1 when a suite FAILED, when
# one skipped itself (this run is where every suite is graded, so a skip here is
# graded nowhere), when one mutated nothing through tools/mutate.sh (it proved
# nothing, whatever it exited with; EXEMPT_SUITE below is the one exception), or
# when one mutated a file its row in tools/lib/mutation-subjects.tsv does not
# list (a diff to that file would not select the suite locally). Exit 2 when the
# run could not be judged: no suite found, or the runner or a temp file failed.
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
# The one suite that leaves no line in $MUTATE_LOG: it injects its bounces into
# copies of a recording with its own python, never through tools/mutate.sh.
EXEMPT_SUITE=opencode-v2-spec-bounce-mutations_test.sh
SHELL_LIB_SUITE_SKIP_LOG="$TMP/self-skips"
export MUTATE_LOG="$TMP/mutated" MUTATION_FIXTURES_STRICT=1
: >"$SHELL_LIB_SUITE_SKIP_LOG" && : >"$MUTATE_LOG" || exit 2

# shellcheck disable=SC2034  # read by shell_lib_suite_run in the sourced shell-lib-suite.sh
SHELL_LIB_SUITE_GLOB=$MUTATION_SCOPE_PATTERN
rc=0
# The output is kept as well, for failed_rows. Nothing here waits for tee to end:
# a process that a suite leaves behind can hold the pipe open. The end mark shows
# that tee has written everything before it.
END_MARK="nightly-mutation-suites: end of the suites' output"
exec 3> >(tee "$TMP/out")
shell_lib_suite_run tools/lib >&3 2>&1 || rc=$?
echo "$END_MARK" >&3
exec 3>&-
captured=0
for ((i = 0; i < 100; i++)); do
  if grep -qxF -- "$END_MARK" "$TMP/out" 2>/dev/null; then captured=1; break; fi
  sleep 0.1
done

# failed_rows <suite> — from that suite's part of the output, every FAIL line
# with the indented lines under it, or the suite's last 20 lines when it printed
# no FAIL line. At most 40 lines.
failed_rows() {
  awk -v head="== tools/lib/$1 ==" -v end="$END_MARK" '
    $0 == head { on = 1; next }
    $0 == end || /^== tools\/lib\/[^ ]*_test\.sh ==/ { on = 0 }
    !on { next }
    { all[++n] = $0 }
    /^FAIL/ { under = 1; row[++r] = $0; next }
    under && /^[ \t]/ { row[++r] = $0; next }
    { under = 0 }
    END {
      if (!r) { for (i = (n > 20 ? n - 19 : 1); i <= n; i++) print all[i]; exit }
      for (i = 1; i <= r && i <= 40; i++) print row[i]
      if (r > 40) print "      (" r - 40 " more lines above, in the full output)"
    }' "$TMP/out"
}

problems=""
if [[ "$rc" -ne 0 ]]; then
  problems="the runner ended with status $rc; its last lines name each FAILED suite, or say why it could not judge the run"$'\n'
fi
while IFS=$'\t' read -r suite why; do
  problems="$problems$suite skipped itself, so nothing graded it: $why"$'\n'
done <"$SHELL_LIB_SUITE_SKIP_LOG"

# Every suite in tools/lib must have mutated something. The list comes from the
# directory, not from the runner, so a suite that never ran is named too. A
# suite that skipped itself is already named above.
logged=$(cut -f1 "$MUTATE_LOG")
skipped=$(cut -f1 "$SHELL_LIB_SUITE_SKIP_LOG")
for f in tools/lib/$MUTATION_SCOPE_PATTERN; do
  [[ -e "$f" ]] || continue
  base=${f##*/}
  if grep -qxF -- "$base" <<<"$logged"; then
    [[ "$base" = "$EXEMPT_SUITE" ]] || continue
    problems="$problems$EXEMPT_SUITE is exempt from mutating through tools/mutate.sh, but it did: drop the exemption in tools/nightly-mutation-suites.sh"$'\n'
    continue
  fi
  [[ "$base" != "$EXEMPT_SUITE" ]] || continue
  if grep -qxF -- "$base" <<<"$skipped"; then continue; fi
  problems="$problems$base mutated nothing through tools/mutate.sh, so it proved nothing"$'\n'
done
if [[ ! -e "tools/lib/$EXEMPT_SUITE" ]]; then
  problems="$problems$EXEMPT_SUITE is exempt from mutating through tools/mutate.sh, but it is gone: drop the exemption in tools/nightly-mutation-suites.sh"$'\n'
fi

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
  [[ "$rc" -ne 0 ]] || rc=2
elif [[ -n "$undeclared" ]]; then
  problems="$problems$undeclared"$'\n'
fi

echo
if [[ -z "$problems" ]]; then
  echo "nightly-mutation-suites: every suite passed."
  exit 0
fi
# Before the problems, because whoever starts this may keep only the end of a
# long output: Factory kept the last 1,100 lines or so of the first red night,
# and the row that failed was not among them.
failed=$(sed -n 's/^shell-lib-suite: FAILED://p' "$TMP/out" 2>/dev/null | tail -1)
if [[ -n "$failed" ]]; then
  echo "nightly-mutation-suites: what each failed suite said"
  for f in $failed; do
    echo "-- $f"
    failed_rows "$f"
  done
fi
[[ "$captured" = 1 ]] || echo "nightly-mutation-suites: the output was not kept in full, so failed rows may be missing here"
echo "nightly-mutation-suites: RED"
printf '%s' "$problems" | sed 's/^/  - /'
[[ "$rc" -ne 0 ]] || rc=1
exit "$rc"
