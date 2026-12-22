#!/usr/bin/env bash
# mutation-scope.sh — which mutation suites a run executes (#2237). Sourced,
# never executed.
#
#   . tools/lib/shell-lib-suite.sh
#   . tools/lib/mutation-scope.sh
#   mutation_scope_ci tools/lib || rc=$?   # CI: fills SHELL_LIB_SUITE_SKIP_TABLE, or leaves it empty
#   shell_lib_suite_run tools/lib ...
#
#   . tools/lib/gate-ledger.sh             # local: the selection reads its input sets
#   gone=$(mutation_scope_gone_paths)
#   mutation_scope_select "$CHANGED_FILES" "$gone" tools/lib/*-mutations_test.sh
#
# A mutation suite is a file named `*-mutations_test.sh`, the convention
# tools/lib/gate-ledger.sh's gate_ledger_suite_inputs keys on too. A file
# outside it (tools/onboarding-factory/scripts/lib/recipe-runtime-mutation_test.sh,
# singular, or go-vet-copylocks_test.sh, which calls tools/mutate.sh) is an
# ordinary test file to both, and always runs.
#
# Shell options, both directions: this file requires nothing of the caller's
# options and changes none of them. Every function returns a status and none
# exits; tools/lib/shell-lib-errexit_test.sh drives each one under `-e`.
#
# ---------------------------------------------------------------------------
# CI: which pull requests skip the mutation suites
#
# A `pull_request` from a branch of this repository, opened by a person, skips
# the mutation suites: its author runs them locally before the PR
# (tools/preflight.sh --changed, scoped by mutation_scope_select below), and
# go-test on every push to main runs all of them; main skips go-test only for a
# tree whose attested local run ran them all (#2264,
# tools/lib/local-preflight-verify.sh). Dependabot, any other bot and a fork get
# no local run, so they run every suite, and so does every event that is not a
# pull_request (maintainer decision of 2026-12-17, in #2237).
#
# One kind of suite runs on such a PR all the same: one that skips itself on a
# host without XCTest (it calls swift_mutation_skip_without_xctest, from
# tools/lib/swift-mutation-assert.sh). The Factory build host has no XCTest, so
# for a PR made there CI is the only place that suite runs before the merge,
# and "could not run" must not turn into "passed" by being skipped twice. It is
# found by its call (mutation_scope_needs_xctest), not listed by name, so a new
# one joins without an edit here.
#
# The decision reads only what the runner itself provides: GITHUB_ACTIONS,
# GITHUB_EVENT_NAME, GITHUB_REPOSITORY and the event payload at
# GITHUB_EVENT_PATH, through jq. Nothing comes from a workflow `env:`, so no
# step passes anything in, and a step cannot widen the skip by forgetting to.
# Anything it cannot read or does not recognise runs every suite and says why:
# "cannot decide" is never "skip".

# The pattern that names a mutation suite.
MUTATION_SCOPE_PATTERN='*-mutations_test.sh'

# Set by mutation_scope_ci_decide: `skip` or `run`, and the sentence saying why.
MUTATION_SCOPE_CI_VERDICT=""
MUTATION_SCOPE_CI_REASON=""

# mutation_scope_ci_decide — set MUTATION_SCOPE_CI_VERDICT/REASON for this
# run. Always returns 0. Every check below that fails leaves the verdict `run`.
mutation_scope_ci_decide() {
  local event fields head base login type us=$'\037'
  MUTATION_SCOPE_CI_VERDICT=run
  MUTATION_SCOPE_CI_REASON=""
  if [ "${GITHUB_ACTIONS:-}" != true ]; then
    MUTATION_SCOPE_CI_REASON="this is not a GitHub Actions run"
    return 0
  fi
  event=${GITHUB_EVENT_NAME:-}
  if [ "$event" != pull_request ]; then
    MUTATION_SCOPE_CI_REASON="the event is '${event:-unset}', not a pull_request; only a same-repo PR skips the mutation suites"
    return 0
  fi
  if [ -z "${GITHUB_EVENT_PATH:-}" ] || [ ! -r "$GITHUB_EVENT_PATH" ]; then
    MUTATION_SCOPE_CI_REASON="the event payload '${GITHUB_EVENT_PATH:-unset}' cannot be read, so the PR's author and head repository are unknown"
    return 0
  fi
  if ! command -v jq >/dev/null 2>&1; then
    MUTATION_SCOPE_CI_REASON="jq is not installed, so the event payload cannot be read"
    return 0
  fi
  # One jq call, four fields joined by the unit separator and split with
  # parameter expansion: a tab-split `read` would collapse an empty field and
  # shift the rest. A field that is missing, null or not a string comes out
  # empty.
  if ! fields=$(jq -r '[.pull_request.head.repo.full_name, .pull_request.base.repo.full_name,
        .pull_request.user.login, .pull_request.user.type]
      | map(if type == "string" then gsub("\u001f"; "") else "" end) | join("\u001f")' \
      "$GITHUB_EVENT_PATH" 2>/dev/null); then
    MUTATION_SCOPE_CI_REASON="jq cannot parse the event payload $GITHUB_EVENT_PATH"
    return 0
  fi
  head=${fields%%"$us"*}; fields=${fields#*"$us"}
  base=${fields%%"$us"*}; fields=${fields#*"$us"}
  login=${fields%%"$us"*}; type=${fields#*"$us"}
  if [ -z "$head" ] || [ -z "$base" ]; then
    MUTATION_SCOPE_CI_REASON="the payload names no head or no base repository (a deleted fork has no head repository)"
    return 0
  fi
  if [ "$head" != "$base" ]; then
    MUTATION_SCOPE_CI_REASON="a fork's PR ($head into $base); a fork gets no local run"
    return 0
  fi
  if [ "$base" != "${GITHUB_REPOSITORY:-}" ]; then
    MUTATION_SCOPE_CI_REASON="the payload's base repository $base is not this run's repository '${GITHUB_REPOSITORY:-unset}'"
    return 0
  fi
  if [ -z "$login" ]; then
    MUTATION_SCOPE_CI_REASON="the payload names no PR author"
    return 0
  fi
  case "$login" in
    *'[bot]')
      MUTATION_SCOPE_CI_REASON="a bot's PR ($login); a bot gets no local run"
      return 0 ;;
  esac
  if [ "$type" != User ]; then
    MUTATION_SCOPE_CI_REASON="the PR author $login is of type '${type:-unset}', not a User"
    return 0
  fi
  MUTATION_SCOPE_CI_VERDICT=skip
  MUTATION_SCOPE_CI_REASON="a same-repo PR by $login: mutation suites run locally before the PR (tools/preflight.sh --changed), and in go-test on main unless an attested run already ran them on the same tree (#2237, #2264)"
  return 0
}

# mutation_scope_needs_xctest <file> — 0 when <file> calls
# swift_mutation_skip_without_xctest as a statement, and when it cannot be
# read (a file this cannot judge keeps running); 1 otherwise.
mutation_scope_needs_xctest() {
  local rc=0
  grep -qE '^[[:space:]]*swift_mutation_skip_without_xctest([[:space:]]|$)' "${1:-}" 2>/dev/null || rc=$?
  [ "$rc" -ne 1 ]
}

# mutation_scope_ci <dir> — decide, print the decision, and set
# SHELL_LIB_SUITE_SKIP_TABLE for shell_lib_suite_run: on a PR that skips them,
# every mutation suite under <dir> except the XCTest ones (above), with the
# reason; otherwise empty. Always returns 0. The runner names each file it
# skips, with the reason, in its census.
mutation_scope_ci() {
  local dir="${1:-}" f table="" n=0 kept=""
  # shellcheck disable=SC2034  # read by shell_lib_suite_run in the sourced shell-lib-suite.sh
  SHELL_LIB_SUITE_SKIP_TABLE=""
  mutation_scope_ci_decide
  if [ "$MUTATION_SCOPE_CI_VERDICT" != skip ]; then
    printf 'mutation-scope: every mutation suite under %s runs: %s.\n' "${dir:-?}" "$MUTATION_SCOPE_CI_REASON"
    return 0
  fi
  for f in "$dir"/$MUTATION_SCOPE_PATTERN; do
    [ -e "$f" ] || continue
    if mutation_scope_needs_xctest "$f"; then
      kept="$kept ${f##*/}"
      continue
    fi
    table="$table${f##*/}"$'\t'"$MUTATION_SCOPE_CI_REASON"$'\n'
    n=$((n + 1))
  done
  if [ -n "$kept" ]; then
    printf 'mutation-scope: these still run on this PR, because each skips itself on a host without XCTest (the Factory host has none) and CI is then the only place it runs before the merge:%s\n' "$kept"
  fi
  if [ "$n" -eq 0 ]; then
    printf 'mutation-scope: no %s under %s can be skipped, so every file there runs.\n' "$MUTATION_SCOPE_PATTERN" "${dir:-?}"
    return 0
  fi
  # shellcheck disable=SC2034  # as above
  SHELL_LIB_SUITE_SKIP_TABLE=$table
  printf 'mutation-scope: %d mutation suite(s) under %s are SKIPPED: %s.\n' "$n" "$dir" "$MUTATION_SCOPE_CI_REASON"
  if [ "${GITHUB_ACTIONS:-}" = true ]; then
    printf '::notice title=Mutation suites skipped::%d under %s: %s.\n' "$n" "$dir" "$MUTATION_SCOPE_CI_REASON"
  fi
  return 0
}

# ---------------------------------------------------------------------------
# Local: which mutation suites a diff can break
#
# mutation_scope_select <changed> <gone> <suite...> — print one line per suite,
# in the order given: `run<TAB><suite><TAB><reason>` or
# `skip<TAB><suite><TAB><reason>`. <changed> is tools/lib/changed-files.sh's
# set (newline separated, repo-relative); <gone> is mutation_scope_gone_paths'.
# A suite runs when any of these holds, checked in this order:
#
#   1. the diff touches the mutation harness, GATE_LEDGER_SUITE_HARNESS
#      (tools/mutate.sh, tools/lib/mutation-assert.sh,
#      tools/lib/swift-mutation-assert.sh, tools/lib/shell-lib-suite.sh) —
#      every suite runs, and so it does when that list is not loaded;
#   2. the diff deletes a path, or renames one away — every suite runs:
#      gate_ledger_suite_inputs lists only paths that exist, so an input that
#      is gone is invisible to it;
#   3. its input set is unbounded (gate_ledger_suite_inputs exits 3: the
#      suite reaches a whole-repository scan, so any change can break it) or
#      cannot be derived (the function is not loaded, exits otherwise, or
#      prints nothing): a suite whose dependencies are unknown runs;
#   4. a changed path equals an entry of its input set or lies under one (a
#      directory entry is a Go package of its `go list -test -deps` closure, a
#      whole web or Swift package, or a directory the suite names).
#
# Otherwise it is skipped, and the reason says how many paths its set holds.
# Returns 0 after printing every suite; 2 on a usage error, printing nothing.
mutation_scope_select() {
  if [ $# -lt 3 ]; then
    printf 'mutation-scope: select needs <changed> <gone> <suite...>\n' >&2
    return 2
  fi
  local changed="$1" gone="$2" s h all="" inputs rc err why hit n first more
  shift 2
  if [ -z "${GATE_LEDGER_SUITE_HARNESS:-}" ]; then
    all="GATE_LEDGER_SUITE_HARNESS is not set (tools/lib/gate-ledger.sh is not loaded), so a harness change cannot be ruled out and every suite runs"
  fi
  for h in ${GATE_LEDGER_SUITE_HARNESS:-}; do
    # A here-string, not `printf | grep -q`: grep -q exits at the first match,
    # and under a caller's pipefail the writer's SIGPIPE would turn a match
    # into a failed pipeline.
    if grep -qxF -- "$h" <<<"$changed"; then
      all="the mutation harness changed ($h), so every suite runs"
      break
    fi
  done
  if [ -z "$all" ]; then
    first=$(awk 'NF { print; exit }' <<<"$gone")
    if [ -n "$first" ]; then
      more=$(awk 'NF { n++ } END { print n - 1 }' <<<"$gone")
      all="the diff deletes $first"
      if [ "$more" -gt 0 ]; then all="$all and $more more path(s)"; fi
      all="$all; an input that is gone is invisible to the input-set derivation, so every suite runs"
    fi
  fi
  if [ -z "$all" ] && ! command -v gate_ledger_suite_inputs >/dev/null 2>&1; then
    all="tools/lib/gate-ledger.sh is not loaded, so no input set can be derived and every suite runs"
  fi
  err=$(mktemp "${TMPDIR:-/tmp}/mutation-scope-err.XXXXXX") || err=/dev/null
  for s in "$@"; do
    if [ -n "$all" ]; then
      printf 'run\t%s\t%s\n' "$s" "$all"
      continue
    fi
    rc=0
    inputs=$(gate_ledger_suite_inputs "$s" 2>"$err") || rc=$?
    if [ "$rc" -ne 0 ] || [ -z "$inputs" ]; then
      why=""
      if [ -s "$err" ]; then why=$(awk 'NF { last = $0 } END { print last }' "$err"); fi
      why=${why#gate-ledger: }
      if [ "$rc" -eq 3 ]; then
        printf 'run\t%s\t%s\n' "$s" "its input set is unbounded (${why:-no reason given}), so any change can break it"
      else
        printf 'run\t%s\t%s\n' "$s" "its inputs cannot be derived (exit $rc, ${why:-no reason given}), so it runs"
      fi
      continue
    fi
    # The first changed path that is an entry, or lies under one.
    hit=$(MS_CHANGED="$changed" awk '
      BEGIN { n = split(ENVIRON["MS_CHANGED"], c, "\n") }
      NF {
        for (i = 1; i <= n; i++) {
          if (c[i] == "") continue
          if (c[i] == $0) { print c[i] " is in its input set"; exit }
          if (index(c[i], $0 "/") == 1) { print c[i] " is under " $0 ", in its input set"; exit }
        }
      }' <<<"$inputs")
    if [ -n "$hit" ]; then
      printf 'run\t%s\t%s\n' "$s" "$hit"
    else
      n=$(awk 'NF { n++ } END { print n + 0 }' <<<"$inputs")
      printf 'skip\t%s\t%s\n' "$s" "no changed file is in its $n-path input set"
    fi
  done
  if [ "$err" != /dev/null ]; then rm -f "$err"; fi
  return 0
}

# mutation_scope_gone_paths — the paths origin/main's merge base has that the
# work tree does not: deletions, and the old side of every rename, which git's
# rename detection would otherwise fold into the new name. 2 when no merge
# base can be found or the diff fails; the caller then treats the set as
# unknown and runs every suite.
mutation_scope_gone_paths() {
  local base out
  base=$(git merge-base origin/main HEAD 2>/dev/null) || return 2
  out=$(git diff --no-renames --diff-filter=D --name-only "$base" -- 2>/dev/null) || return 2
  if [ -n "$out" ]; then printf '%s\n' "$out" | LC_ALL=C sort -u; fi
  return 0
}
