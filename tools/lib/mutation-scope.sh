#!/usr/bin/env bash
# mutation-scope.sh — which mutation suites a run executes (#2237). Sourced,
# never executed.
#
#   . tools/lib/mutation-scope.sh
#   gone=$(mutation_scope_gone_paths)
#   mutation_scope_select "$CHANGED_FILES"$'\n'"$gone" tools/lib/mutation-subjects.tsv tools/lib/*-mutations_test.sh
#   mutation_scope_table_check tools/lib/mutation-subjects.tsv
#
# A mutation suite is a file named `*-mutations_test.sh`, the convention
# tools/lib/gate-ledger.sh's gate_ledger_suite_inputs keys on too. A file
# outside it (tools/onboarding-factory/scripts/lib/recipe-runtime-mutation_test.sh,
# singular, or go-vet-copylocks_test.sh, which calls tools/mutate.sh) is an
# ordinary test file to both, and always runs.
#
# Mutation suites test this repository's checks, not the product, and all of
# them take over two hours. So (owner decision 2027-01-02):
#
#   - tools/mutation-run.sh runs every one on the build host, once a week and
#     before a release. .github/workflows/mutation-suites.yml does so when
#     started by hand. No other workflow runs any: test.yml excludes
#     MUTATION_SCOPE_PATTERN for every event and every author.
#   - no push and no ordinary tools/preflight.sh run starts one. By hand,
#     --chunk k/n runs a slice of them, and --changed --chunk k/n a slice of
#     those whose subject the diff touches (mutation_scope_select).
#
# A suite's subjects are its row in tools/lib/mutation-subjects.tsv, whose
# header gives the format. They are declared, not derived: a set derived from
# what a suite reads (gate_ledger_suite_inputs, which keys the pass ledger)
# holds tools/preflight.sh and the harness for many suites, so one edit there
# used to select them all.
#
# Shell options, both directions: this file requires nothing of the caller's
# options and changes none of them. Every function returns a status and none
# exits; tools/lib/shell-lib-errexit_test.sh drives each one under `-e`.

# The pattern that names a mutation suite.
MUTATION_SCOPE_PATTERN='*-mutations_test.sh'

# mutation_scope_needs_xctest <file> — 0 when <file> calls
# swift_mutation_skip_without_xctest as a statement, and when it cannot be
# read; 1 otherwise.
mutation_scope_needs_xctest() {
  local rc=0
  grep -qE '^[[:space:]]*swift_mutation_skip_without_xctest([[:space:]]|$)' "${1:-}" 2>/dev/null || rc=$?
  [[ "$rc" -ne 1 ]]
}

# mutation_scope_select <changed> <table> <suite...> — print one line per
# suite, in the order given: `run<TAB><suite><TAB><reason>` or
# `skip<TAB><suite><TAB><reason>`. <changed> is the diff's paths, one per line,
# repo-relative, with the deleted ones and the old name of every rename
# (mutation_scope_gone_paths). <table> is tools/lib/mutation-subjects.tsv.
# A suite runs when:
#
#   1. the table cannot be read (every suite then runs);
#   2. the diff touches the suite's own file;
#   3. the table has no path for it: what it tests is unknown;
#   4. a changed path is one of its subjects, or lies under a subject that
#      ends in `/`.
#
# Returns 0 after printing every suite; 2 on a usage error, printing nothing.
mutation_scope_select() {
  if [[ $# -lt 3 ]]; then
    printf 'mutation-scope: select needs <changed> <table> <suite...>\n' >&2
    return 2
  fi
  local changed="$1" table="$2" s rows
  shift 2
  if ! rows=$(cat -- "$table" 2>/dev/null) || [[ -z "$rows" ]]; then
    for s in "$@"; do
      printf 'run\t%s\tthe subjects table %s is missing, unreadable or empty, so every suite runs\n' "$s" "$table"
    done
    return 0
  fi
  # Three inputs, told apart by a tag in column 1. On stdin rather than in the
  # environment, which a long diff could overflow.
  {
    printf '%s\n' "$changed" | sed 's/^/c	/'
    printf '%s\n' "$rows" | sed 's/^/t	/'
    printf 's\t%s\n' "$@"
  } | awk -F'\t' '
    $1 == "c" { if ($2 != "") { changed[$2] = 1; order[++n] = $2 } next }
    $1 == "t" { if ($2 !~ /^#/ && $2 != "") subjects[$2] = subjects[$2] " " $3; next }
    {
      suite = $2; base = suite; sub(/^.*\//, "", base)
      if (suite in changed) { print "run\t" suite "\tthe diff changes the suite itself"; next }
      k = split(subjects[base], p, /[ ]+/)
      count = 0; hit = ""
      for (i = 1; i <= k; i++) {
        if (p[i] == "") continue
        count++
        if (hit != "") continue
        if (p[i] in changed) { hit = p[i]; continue }
        if (p[i] ~ /\/$/)
          for (j = 1; j <= n; j++)
            if (index(order[j], p[i]) == 1) { hit = order[j]; break }
      }
      if (count == 0)
        print "run\t" suite "\tNO SUBJECTS DECLARED for it, so it runs on every diff: add its row to the subjects table"
      else if (hit != "") print "run\t" suite "\t" hit " is one of its subjects"
      else print "skip\t" suite "\tthe diff touches none of its " count " subject(s)"
    }'
}

# mutation_scope_gone_paths — the paths origin/main's merge base has that the
# work tree does not: deletions, and the old side of every rename, which git's
# rename detection would otherwise fold into the new name. A non-ASCII path is
# printed as it is, as changed_files_vs_origin_main does. 2 when no merge
# base can be found or the diff fails; the caller then treats the set as
# unknown and runs every suite.
mutation_scope_gone_paths() {
  local base out
  base=$(git merge-base origin/main HEAD 2>/dev/null) || return 2
  out=$(git -c core.quotePath=false diff --no-renames --diff-filter=D --name-only "$base" -- 2>/dev/null) || return 2
  if [[ -n "$out" ]]; then printf '%s\n' "$out" | LC_ALL=C sort -u; fi
  return 0
}

# mutation_scope_table_check <table> — run from the repository root: 0 when
# <table> and the suites in the work tree agree, else 1 with one `FAIL:` line
# per problem. Every suite lives in tools/lib, the only directory
# tools/mutation-suites.sh and preflight read; every suite has exactly one row with at least one
# path; every row names a suite; every path exists.
mutation_scope_table_check() {
  local table="${1:-}" suites f base row paths p n bad=0 tab=$'\t'
  if [[ ! -r "$table" ]]; then
    printf 'FAIL: the subjects table %s cannot be read\n' "${table:-(none named)}"
    return 1
  fi
  if ! suites=$(git ls-files -co --exclude-standard -- "$MUTATION_SCOPE_PATTERN" 2>/dev/null) || [[ -z "$suites" ]]; then
    printf 'FAIL: git lists no %s file here, so nothing could be checked\n' "$MUTATION_SCOPE_PATTERN"
    return 1
  fi
  while IFS= read -r f; do
    [[ -e "$f" ]] || continue
    base=${f##*/}
    if [[ "$f" != "tools/lib/$base" ]]; then
      printf 'FAIL: %s is a mutation suite outside tools/lib, where neither tools/mutation-suites.sh nor preflight finds it\n' "$f"
      bad=1
      continue
    fi
    n=$(awk -F'\t' -v s="$base" '$1 == s { n++ } END { print n + 0 }' "$table")
    if [[ "$n" -ne 1 ]]; then
      printf 'FAIL: %s has %s rows in %s, want 1: `%s<TAB><the files it mutates and the tests that judge it>`\n' "$base" "$n" "$table" "$base"
      bad=1
    fi
  done <<<"$suites"
  while IFS= read -r row; do
    case "$row" in '' | '#'*) continue ;; *) ;; esac  # a row
    base=${row%%"$tab"*}
    paths=${row#*"$tab"}
    if [[ "$paths" = "$row" ]] || [[ -z "${paths// /}" ]]; then
      printf 'FAIL: the row for %s names no path\n' "$base"
      bad=1
      continue
    fi
    if [[ ! -e "tools/lib/$base" ]]; then
      printf 'FAIL: the row for %s names no suite in tools/lib\n' "$base"
      bad=1
    fi
    while IFS= read -r p; do
      [[ -n "$p" ]] || continue
      case "$p" in
        */) [[ -d "$p" ]] && continue ;;
        *) [[ -f "$p" ]] && continue ;;
      esac
      printf 'FAIL: %s: its subject %s does not exist (a directory ends in `/`)\n' "$base" "$p"
      bad=1
    done <<<"${paths// /$'\n'}"
  done <"$table"
  return "$bad"
}
