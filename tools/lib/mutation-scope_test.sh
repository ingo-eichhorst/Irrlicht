#!/usr/bin/env bash
# mutation-scope_test.sh — which mutation suites run where (#2237).
#
# Pins, section by section (MUTATION_SCOPE_TEST_ONLY="<section> ..." runs a
# subset; the mutation fixture uses it to keep each row short):
#
#   runner    shell_lib_suite_run's skip table (a named file does not run, and
#             a table it cannot honour is refused) and SHELL_LIB_SUITE_EXCLUDE.
#   select    mutation_scope_select: a changed subject, the suite's own file,
#             a directory subject, no row, no table; and against the real
#             table, that a diff to one shared file selects its suites alone.
#   subjects  the tripwire: the real tools/lib/mutation-subjects.tsv agrees
#             with the suites in the tree, and each way it can disagree is
#             reported. A new suite with no row fails here.
#   gone      mutation_scope_gone_paths: deletions, the old side of a rename,
#             and an uncommitted deletion.
#   workflow  test.yml's "Test the shared shell libs" step, extracted and run
#             against a scratch checkout, runs no mutation suite under any
#             event; mutation-suites.yml has no schedule, is dispatchable,
#             read-only and calls tools/mutation-suites.sh.
#   judge     tools/mutation-suites.sh in a scratch repository: every suite
#             runs, and a failure, a self-skip, an undeclared subject, a suite
#             that mutated nothing, a stale exemption from that rule and an
#             empty corpus are each red, by name.
#   host      tools/mutation-run.sh in a scratch checkout: it runs origin/main
#             as fetched and not the checkout, passes the answer on, removes its
#             worktree, hands on no caller variable, finds bash 3.2 as plain
#             bash, and refuses when it cannot fetch. And the release skill's
#             step that reads the answer: only exit 0 on the release's own
#             commit passes it.
#   preflight tools/preflight.sh in a scratch repository: the two tools gates
#             split the corpus; without --chunk no suite starts, whatever the
#             diff, the budget or the ledger, and the gate is a SKIP that fails
#             nothing; --changed --chunk selects; --chunk slices are disjoint
#             and complete, and a red suite in one fails the run.
#   refuse    the same sandbox: bad --chunk values, and the flags --chunk
#             cannot be combined with (--only <other>, --linux, --budget,
#             --attest), are refused without running anything.
#
# Everything here is ADDED by #2237, so its red is proven by committed
# mutations: tools/lib/mutation-scope-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel) || { echo "FAIL: mutation-scope_test — not in a git checkout" >&2; exit 1; }
cd "$REPO_ROOT" || exit 1

rc=0 checks=0
pass() { echo "  ok   — $1"; checks=$((checks + 1)); }
fail() { echo "FAIL: $1" >&2; rc=1; checks=$((checks + 1)); }
indent() { sed 's/^/      | /'; }
has() { [[ "$2" == *"$1"* ]]; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: mutation-scope_test needs $1" >&2; exit 1; }; }
need git; need awk

SECTIONS="runner select subjects gone workflow judge host preflight refuse"
ONLY_SECTIONS=${MUTATION_SCOPE_TEST_ONLY:-$SECTIONS}
for s in $ONLY_SECTIONS; do
  case " $SECTIONS " in
    *" $s "*) ;;
    *) echo "FAIL: MUTATION_SCOPE_TEST_ONLY names '$s', which is not a section ($SECTIONS)" >&2; exit 1 ;;
  esac
done
section() {
  case " $ONLY_SECTIONS " in *" $1 "*) echo "== $1: $2 =="; return 0 ;; esac
  return 1
}

TMP=$(mktemp -d -t mutation-scope-test) || { echo "FAIL: mutation-scope_test — mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT
LIB="$REPO_ROOT/tools/lib"

mkdir -p "$TMP/empty-path"

# =============================================================================
if section runner "the skip table, as the runner reads it"; then
  C="$TMP/corpus"
  mkdir -p "$C"
  for n in a_test x-mutations_test y-mutations_test; do
    printf 'echo "ran %s" >>"$MS_LOG"; exit 0\n' "$n" >"$C/$n.sh"
  done
  # run_table <table> — the runner over the corpus with that skip table.
  run_table() {
    : >"$TMP/runner.log"
    OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/runner.log" SKT="$1" "$BASH" -c \
      '. "$0/shell-lib-suite.sh"; SHELL_LIB_SUITE_SKIP_TABLE=$SKT; shell_lib_suite_run "$1"' "$LIB" "$C" 2>&1)
    ST=$?
    RAN=$(cat "$TMP/runner.log")
  }
  run_table $'x-mutations_test.sh\tbecause x\n'
  if [[ "$ST" == 0 ]] && ! has "ran x-mutations_test" "$RAN" && has "ran a_test" "$RAN" && has "ran y-mutations_test" "$RAN"; then
    pass "a file in the skip table does not run; the rest do"
  else
    fail "the skip table: wrong files ran (exit $ST): $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | indent
  fi
  has "== $C/x-mutations_test.sh == SKIPPED: because x" "$OUT" && has "skipped with a reason 1" "$OUT" \
    && pass "...it is named with its reason, and the census counts it" \
    || { fail "no SKIPPED line or census count for x-mutations_test.sh"; echo "$OUT" | indent; }

  # The runner refuses a table it cannot honour (exit 2, nothing run).
  refuse() { # <label> <table> <needle>
    run_table "$2"
    if [[ "$ST" == 2 ]] && has "$3" "$OUT" && [[ ! -s "$TMP/runner.log" ]]; then
      pass "$1: refused (exit 2), nothing ran"
    else
      fail "$1: exit $ST, ran: $(tr '\n' ' ' <"$TMP/runner.log")"; echo "$OUT" | indent
    fi
  }
  refuse "a table naming a file not in the corpus" $'gone-mutations_test.sh\twhy\n' "gone-mutations_test.sh"
  refuse "a table line with no reason" $'x-mutations_test.sh\n' "x-mutations_test.sh"
  refuse "a table naming a path" $'sub/x-mutations_test.sh\twhy\n' "sub/x-mutations_test.sh"

  # SHELL_LIB_SUITE_EXCLUDE: what test.yml and preflight's phase-1 tools gate set.
  : >"$TMP/runner.log"
  OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/runner.log" "$BASH" -c \
    '. "$0/shell-lib-suite.sh"; SHELL_LIB_SUITE_EXCLUDE="*-mutations_test.sh"; shell_lib_suite_run "$1"' "$LIB" "$C" 2>&1)
  ST=$?
  RAN=$(cat "$TMP/runner.log")
  [[ "$ST" == 0 && "$RAN" == "ran a_test" ]] && has "found 1, skipped 0 (none), ran 1, failed 0, excluded 2 (*-mutations_test.sh)" "$OUT" \
    && pass "an exclusion runs the rest and the census says how many it left out" \
    || { fail "SHELL_LIB_SUITE_EXCLUDE (exit $ST, ran: $(tr '\n' ' ' <<<"$RAN"))"; echo "$OUT" | indent; }
  OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/runner.log" "$BASH" -c \
    '. "$0/shell-lib-suite.sh"; SHELL_LIB_SUITE_EXCLUDE="*-nothing_test.sh"; shell_lib_suite_run "$1"' "$LIB" "$C" 2>&1)
  ST=$?
  [[ "$ST" == 0 ]] && ! has "excluded" "$OUT" \
    && pass "an exclusion that matches nothing is not a refusal, and adds no census column" \
    || { fail "an exclusion matching nothing (exit $ST)"; echo "$OUT" | indent; }
fi

# =============================================================================
if section select "which suites a diff selects"; then
  printf '# a comment row\ta\na-mutations_test.sh\tsrc/a.txt pkg/ tools/preflight.sh\nb-mutations_test.sh\tsrc/b.txt\nblank-mutations_test.sh\t\n' >"$TMP/subjects.tsv"
  # sel <changed> [table] — mutation_scope_select over four suites.
  sel() {
    OUT=$("$BASH" -c '. "$0"; mutation_scope_select "$1" "$2" tools/lib/a-mutations_test.sh \
      tools/lib/b-mutations_test.sh tools/lib/blank-mutations_test.sh tools/lib/u-mutations_test.sh' \
      "$LIB/mutation-scope.sh" "$1" "${2-$TMP/subjects.tsv}" 2>&1)
    ST=$?
  }
  want_line() { # <label> <suite> <verdict> <reason-needle>
    local l
    l=$(grep "^[a-z]*"$'\t'"tools/lib/$2-mutations_test.sh"$'\t' <<<"$OUT")
    if [[ "$ST" == 0 && "${l%%$'\t'*}" == "$3" ]] && has "$4" "$l"; then
      pass "$1"
    else
      fail "$1 — wanted $3 with '$4', got: $l (exit $ST)"; echo "$OUT" | indent
    fi
  }
  sel $'docs/x.md\nsrc/a.txt'
  want_line "a changed subject: its suite runs" a run "src/a.txt is one of its subjects"
  want_line "...a suite with other subjects is skipped, with their count" b skip "the diff touches none of its 1 subject(s)"
  want_line "...a suite with no row runs, loudly" u run "NO SUBJECTS DECLARED"
  want_line "...and so does one whose row names no path" blank run "NO SUBJECTS DECLARED"
  [[ "$(cut -f2 <<<"$OUT" | tr '\n' ' ')" == "tools/lib/a-mutations_test.sh tools/lib/b-mutations_test.sh tools/lib/blank-mutations_test.sh tools/lib/u-mutations_test.sh " ]] \
    && pass "one line per suite, in the order given" || { fail "not one line per suite"; echo "$OUT" | indent; }
  sel "tools/lib/b-mutations_test.sh"
  want_line "the suite's own file selects it" b run "the diff changes the suite itself"
  want_line "...and no other suite" a skip "none of its 3 subject(s)"
  sel "pkg/sub/x.go"
  want_line "a file under a directory subject selects its suite" a run "pkg/sub/x.go is one of its subjects"
  sel $'pkgx/y.go\nsrc/a.txt.bak\npkg'
  want_line "a path that only shares a prefix does not" a skip "none of its 3 subject(s)"
  sel $'tools/mutate.sh\ntools/lib/shell-lib-suite.sh\ntools/preflight.sh'
  want_line "a shared file selects the suite that tests it" a run "tools/preflight.sh is one of its subjects"
  want_line "...and not a suite that does not" b skip "none of its 1 subject(s)"
  sel ""
  want_line "no change: a suite with subjects is skipped" b skip "none of its 1 subject(s)"
  sel "docs/x.md" "$TMP/no-such-table.tsv"
  want_line "no table: every suite runs" b run "is missing, unreadable or empty, so every suite runs"
  : >"$TMP/empty.tsv"; sel "docs/x.md" "$TMP/empty.tsv"
  want_line "an empty table: every suite runs" b run "is missing, unreadable or empty, so every suite runs"
  OUT=$("$BASH" -c '. "$0"; mutation_scope_select "x" "$1"' "$LIB/mutation-scope.sh" "$TMP/subjects.tsv" 2>&1); ST=$?
  [[ "$ST" == 2 ]] && ! grep -q $'^run\t\|^skip\t' <<<"$OUT" && pass "no suites: a usage error (exit 2), no verdict printed" \
    || { fail "select with no suites answered $ST"; echo "$OUT" | indent; }

  # Against the real table: docs select nothing, and tools/preflight.sh selects
  # exactly the suites whose rows name it, which are not most of them.
  real_run() {
    "$BASH" -c '. "$0"; mutation_scope_select "$1" tools/lib/mutation-subjects.tsv tools/lib/*-mutations_test.sh' \
      "$LIB/mutation-scope.sh" "$1" | awk -F'\t' '$1 == "run" { sub(/^.*\//, "", $2); print $2 }' | LC_ALL=C sort
  }
  OUT=$(real_run docs/ci-gates.md)
  [[ -z "$OUT" ]] && pass "real table: a docs/ci-gates.md diff selects no suite" \
    || { fail "real table: a docs diff selected suites"; echo "$OUT" | indent; }
  OUT=$(real_run tools/preflight.sh)
  want=$(awk -F'\t' '!/^#/ && (" " $2 " ") ~ / tools\/preflight\.sh / { print $1 }' tools/lib/mutation-subjects.tsv | LC_ALL=C sort)
  n=$(grep -c . <<<"$want"); total=$(grep -vc '^#' tools/lib/mutation-subjects.tsv)
  [[ -n "$want" && "$OUT" == "$want" && $((n * 4)) -lt "$total" ]] \
    && pass "real table: a tools/preflight.sh diff selects the $n of $total suites that test it" \
    || { fail "real table: a tools/preflight.sh diff selected the wrong suites (want $n of $total)"; echo "$OUT" | indent; }
fi

# new_repo <dir> — an empty git repository with an identity.
new_repo() {
  mkdir -p "$1" && (cd "$1" && git init -q . && git config user.email t@example.invalid &&
    git config user.name t && git config commit.gpgsign false) ||
    { echo "FAIL: could not create a scratch repository at $1" >&2; exit 1; }
}

# =============================================================================
if section subjects "every suite states what it tests"; then
  check_table() { # <repo> <table>
    OUT=$(cd "$1" && "$BASH" -c '. "$0"; mutation_scope_table_check "$1"' "$LIB/mutation-scope.sh" "$2" 2>&1)
    ST=$?
  }
  check_table "$REPO_ROOT" tools/lib/mutation-subjects.tsv
  if [[ "$ST" == 0 && -z "$OUT" ]]; then
    pass "every mutation suite in the tree has one row in tools/lib/mutation-subjects.tsv, and every path in it exists"
  else
    fail "tools/lib/mutation-subjects.tsv and the suites disagree (its header says what a row holds):"; echo "$OUT" | indent
  fi

  T="$TMP/subjects-repo"
  new_repo "$T"
  mkdir -p "$T/tools/lib" "$T/src" "$T/pkg"
  : >"$T/tools/lib/a-mutations_test.sh"; : >"$T/tools/lib/b-mutations_test.sh"; : >"$T/src/a.txt"; : >"$T/pkg/x.go"
  good=$'# header\na-mutations_test.sh\tsrc/a.txt pkg/\nb-mutations_test.sh\tsrc/a.txt\n'
  table_case() { # <label> <table-text> <want-status> <needle>
    printf '%s' "$2" >"$T/table.tsv"
    check_table "$T" table.tsv
    if [[ "$ST" == "$3" ]] && has "$4" "$OUT"; then pass "$1"; else
      fail "$1 — wanted exit $3 with '$4', got $ST"; echo "$OUT" | indent
    fi
  }
  table_case "a table that agrees passes" "$good" 0 ""
  table_case "a suite with no row is reported" $'a-mutations_test.sh\tsrc/a.txt\n' 1 "FAIL: b-mutations_test.sh has 0 rows"
  table_case "a suite with two rows is reported" "$good"$'a-mutations_test.sh\tsrc/a.txt\n' 1 "FAIL: a-mutations_test.sh has 2 rows"
  table_case "a row naming no path is reported" $'a-mutations_test.sh\tsrc/a.txt\nb-mutations_test.sh\t \n' 1 "FAIL: the row for b-mutations_test.sh names no path"
  table_case "a row for a suite that is gone is reported" "$good"$'z-mutations_test.sh\tsrc/a.txt\n' 1 "FAIL: the row for z-mutations_test.sh names no suite"
  table_case "a subject that does not exist is reported" "${good/src\/a.txt pkg/src/old.txt pkg}" 1 "FAIL: a-mutations_test.sh: its subject src/old.txt does not exist"
  table_case "a directory without its slash is reported" "${good/pkg\//pkg}" 1 "its subject pkg does not exist"
  mkdir -p "$T/elsewhere"; : >"$T/elsewhere/c-mutations_test.sh"
  table_case "a suite outside tools/lib is reported" "$good" 1 "FAIL: elsewhere/c-mutations_test.sh is a mutation suite outside tools/lib"
  check_table "$T" no-such.tsv
  [[ "$ST" == 1 ]] && has "cannot be read" "$OUT" && pass "a missing table is reported" || { fail "a missing table answered $ST"; echo "$OUT" | indent; }
  check_table "$TMP/empty-path" "$T/table.tsv"
  [[ "$ST" == 1 ]] && has "nothing could be checked" "$OUT" && pass "a tree with no suites is reported, not passed" \
    || { fail "a tree with no suites answered $ST"; echo "$OUT" | indent; }
fi

# =============================================================================
if section gone "the paths a branch deletes"; then
  G="$TMP/gone"
  new_repo "$G"
  (cd "$G" && printf 'a\n' >a.txt && printf 'b\n' >b.txt && printf 'c\n' >c.txt && printf 'k\n' >k.txt &&
    git add -A && git commit -qm base && git update-ref refs/remotes/origin/main HEAD) >/dev/null || fail "gone: could not build the repository"
  OUT=$(cd "$G" && "$BASH" -c '. "$0"; mutation_scope_gone_paths' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  [[ "$ST" == 0 && -z "$OUT" ]] && pass "nothing deleted: nothing printed, exit 0" || { fail "nothing deleted (exit $ST)"; echo "$OUT" | indent; }
  (cd "$G" && git rm -q a.txt && git mv b.txt renamed.txt && git commit -qm change && rm c.txt) >/dev/null
  OUT=$(cd "$G" && "$BASH" -c '. "$0"; mutation_scope_gone_paths' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  [[ "$ST" == 0 && "$OUT" == $'a.txt\nb.txt\nc.txt' ]] \
    && pass "a deletion, a rename's old side and an uncommitted deletion, sorted" \
    || { fail "gone paths (exit $ST)"; echo "$OUT" | indent; }
  G2="$TMP/gone-accent"
  new_repo "$G2"
  (cd "$G2" && mkdir -p pkg/sub && printf 'a\n' >pkg/sub/é.go && git add -A && git commit -qm base &&
    git update-ref refs/remotes/origin/main HEAD && git rm -q pkg/sub/é.go) >/dev/null || fail "gone: could not build the accent repository"
  OUT=$(cd "$G2" && "$BASH" -c '. "$0"; mutation_scope_gone_paths' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  [[ "$ST" == 0 && "$OUT" == pkg/sub/é.go ]] \
    && pass "a deleted path with a non-ASCII name is printed as it is, not quoted" \
    || { fail "a deleted non-ASCII path (exit $ST)"; echo "$OUT" | indent; }
  OUT=$(cd "$TMP/empty-path" && "$BASH" -c '. "$0"; mutation_scope_gone_paths' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  [[ "$ST" == 2 ]] && pass "outside a repository: exit 2" || fail "outside a repository answered $ST"
fi

# =============================================================================
if section workflow "test.yml's shell-lib step, extracted and run"; then
  . "$LIB/workflow-step.sh"
  WF=.github/workflows/test.yml
  STEP='Test the shared shell libs'
  STEP_SHELL=$(workflow_step_shell "$WF" "$STEP") || { echo "FAIL: cannot derive the step's shell" >&2; exit 1; }
  read -r -a STEP_ARGV <<<"$STEP_SHELL"
  # The bash under test, not whichever is first on PATH: this file runs
  # under both 3.2 and 5.
  [[ "${STEP_ARGV[0]}" == bash ]] && STEP_ARGV[0]=$BASH
  workflow_step_body "$WF" "$STEP" >"$TMP/step.sh" || { echo "FAIL: cannot extract the step's body" >&2; exit 1; }
  CO="$TMP/checkout"
  mkdir -p "$CO/tools/lib"
  cp "$LIB/shell-lib-suite.sh" "$LIB/mutation-scope.sh" "$CO/tools/lib/"
  for n in a_test x-mutations_test posix-lint_test bash-lint_test; do
    printf 'echo "ran %s" >>"$MS_LOG"; exit "${MS_RC:-0}"\n' "$n" >"$CO/tools/lib/$n.sh"
  done
  # The suite calls the XCTest helper, which used to keep it in a PR's run.
  printf 'if false; then\n  swift_mutation_skip_without_xctest s\nfi\necho "ran s-mutations_test" >>"$MS_LOG"; exit 0\n' \
    >"$CO/tools/lib/s-mutations_test.sh"
  run_step() {
    : >"$TMP/step.log"
    OUT=$(cd "$CO" && env -i PATH="$PATH" MS_LOG="$TMP/step.log" "$@" "${STEP_ARGV[@]}" "$TMP/step.sh" 2>&1)
    ST=$?
    RAN=$(cat "$TMP/step.log")
  }
  for ev in push pull_request pull_request_target ""; do
    run_step GITHUB_ACTIONS=true GITHUB_EVENT_NAME="$ev" GITHUB_REPOSITORY=o/r
    [[ "$ST" == 0 && "$RAN" == "ran a_test" ]] && has "excluded 2 (*-mutations_test.sh)" "$OUT" \
      && pass "event '${ev:-unset}': test.yml's step runs no mutation suite, and its census says so" \
      || { fail "event '${ev:-unset}': test.yml's step (exit $ST) ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | indent; }
  done
  run_step MS_RC=1
  [[ "$ST" != 0 ]] && pass "a failing file still fails the step" \
    || { fail "a failing file left the step green"; echo "$OUT" | indent; }

  # The by-hand workflow, with its comments removed.
  NWF=.github/workflows/mutation-suites.yml
  nwf=$(sed -e '/^[[:space:]]*#/d' "$NWF")
  n_has() { # <label> <extended-regex>
    grep -qE -- "$2" <<<"$nwf" && pass "$NWF $1" || fail "$NWF does not match: it no longer $1 (/$2/)"
  }
  if grep -qE '^  schedule:|cron:' <<<"$nwf"; then
    fail "$NWF has a schedule: the weekly run is tools/mutation-run.sh on the build host"
  else pass "$NWF has no schedule"; fi
  n_has "can be dispatched on a branch" '^  workflow_dispatch:'
  n_has "calls tools/mutation-suites.sh under /bin/bash" '^        run: /bin/bash tools/mutation-suites\.sh$'
  n_has "runs on macOS" '^    runs-on: macos-latest$'
  n_has "bounds the job" '^    timeout-minutes: [0-9]+$'
  n_has "has a concurrency group" '^  group: '
  [[ "$(sed -n '/^on:/,/^[a-z]*:$/p' <<<"$nwf" | grep -E '^  [a-z_]+:')" == "  workflow_dispatch:" ]] \
    && pass "$NWF has no other trigger: no push, no pull_request" || fail "$NWF has a trigger besides workflow_dispatch"
  [[ "$(sed -n '/^permissions:/,/^$/p' <<<"$nwf")" == $'permissions:\n  contents: read' && "$(grep -c 'permissions:' <<<"$nwf")" == 1 ]] \
    && pass "$NWF may only read the contents" || fail "$NWF's permissions are not exactly 'contents: read'"
  others=$(grep -lE 'tools/mutation-suites\.sh|mutations_test\.sh' .github/workflows/*.yml | while IFS= read -r f; do
    grep -qE 'tools/mutation-suites\.sh|mutations_test\.sh' <<<"$(grep -vE '^[[:space:]]*#' "$f")" && echo "$f"; done)
  [[ "$others" == "$NWF" ]] && pass "no other workflow runs a mutation suite" || { fail "workflows that run mutation suites"; echo "$others" | indent; }
fi

# =============================================================================
if section judge "tools/mutation-suites.sh, in a scratch repository"; then
  N="$TMP/judge"
  build_judge() {
    rm -rf "${N:?}"
    new_repo "$N"
    mkdir -p "$N/tools/lib" "$N/src"
    cp tools/mutation-suites.sh tools/mutate.sh "$N/tools/" &&
      cp "$LIB/shell-lib-suite.sh" "$LIB/mutation-scope.sh" "$N/tools/lib/" ||
      { echo "FAIL: could not build the judge sandbox" >&2; exit 1; }
    printf 'one\n' >"$N/src/a.txt"; printf 'one\n' >"$N/src/b.txt"
    # a names its file relative to the root, b by its absolute path.
    printf 'echo "ran a strict=${MUTATION_FIXTURES_STRICT:-}" >>"$MS_LOG"\ntools/mutate.sh src/a.txt one two true\n' >"$N/tools/lib/a-mutations_test.sh"
    printf 'echo "ran b" >>"$MS_LOG"\ntools/mutate.sh "$PWD/src/b.txt" one two true\n' >"$N/tools/lib/b-mutations_test.sh"
    printf 'echo "ran plain" >>"$MS_LOG"\n' >"$N/tools/lib/plain_test.sh"
    # The one suite the script exempts from mutating through tools/mutate.sh.
    EXEMPT=opencode-v2-spec-bounce-mutations_test.sh
    printf 'echo "ran exempt" >>"$MS_LOG"\n' >"$N/tools/lib/$EXEMPT"
    printf 'a-mutations_test.sh\tsrc/a.txt\nb-mutations_test.sh\tsrc/\n%s\tsrc/\n' "$EXEMPT" >"$N/tools/lib/mutation-subjects.tsv"
  }
  run_judge() {
    (cd "$N" && git add -A && git commit -qm x) >/dev/null
    : >"$TMP/judge.log"
    OUT=$(cd "$TMP" && env -i PATH="$PATH" HOME="$TMP" MS_LOG="$TMP/judge.log" "$BASH" "$N/tools/mutation-suites.sh" 2>&1)
    ST=$?
    RAN=$(cat "$TMP/judge.log")
  }
  build_judge; run_judge
  [[ "$ST" == 0 && "$RAN" == $'ran a strict=1\nran b\nran exempt' ]] && has "every suite passed" "$OUT" \
    && pass "all green: every suite ran, strict, no other test file did, exit 0" \
    || { fail "a green run (exit $ST) ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | indent; }

  printf 'tools/mutate.sh src/a.txt one two true; exit 1\n' >"$N/tools/lib/a-mutations_test.sh"; run_judge
  [[ "$ST" == 1 ]] && has "ran b" "$RAN" && has "FAILED: a-mutations_test.sh" "$OUT" && has "RED" "$OUT" \
    && pass "a failing suite is red and named, and the suites after it still ran" \
    || { fail "a failing suite (exit $ST) ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | indent; }

  # A long log is kept only in part (Factory: about the last 1,100 lines), so
  # the rows that failed have to stand at its end.
  said() { sed -n '/: what each failed suite said$/,/: RED$/p' <<<"$OUT" | sed '1d;$d'; }
  printf '%s\n' 'tools/mutate.sh src/a.txt one two true' 'echo "ok  row 1"' 'echo "FAIL: row 2 broke"' 'echo "      | its reason"' 'echo "ok  row 3"' 'exit 1' >"$N/tools/lib/a-mutations_test.sh"; run_judge
  [[ "$ST" == 1 && "$(said)" == $'-- a-mutations_test.sh\nFAIL: row 2 broke\n      | its reason' ]] \
    && pass "a red run repeats the failed rows and their reasons at the end, and nothing that passed" \
    || { fail "the repeated rows (exit $ST)"; echo "$OUT" | indent; }
  printf '%s\n' 'tools/mutate.sh src/a.txt one two true' 'echo "it broke early"' 'exit 1' >"$N/tools/lib/a-mutations_test.sh"; run_judge
  [[ "$ST" == 1 ]] && has $'-- a-mutations_test.sh\n' "$(said)" && has "it broke early" "$(said)" \
    && pass "...and the last lines of a suite that failed without a FAIL row" \
    || { fail "a failure without a FAIL row (exit $ST)"; echo "$OUT" | indent; }

  build_judge
  printf 'echo "no tool here" >"$SHELL_LIB_SUITE_SKIP_NOTE"; exit 77\n' >"$N/tools/lib/a-mutations_test.sh"; run_judge
  [[ "$ST" == 1 ]] && has "a-mutations_test.sh skipped itself, so nothing graded it: no tool here" "$OUT" \
    && pass "a suite that skips itself is red and named" || { fail "a self-skip (exit $ST)"; echo "$OUT" | indent; }

  build_judge
  printf 'a-mutations_test.sh\tsrc/b.txt\nb-mutations_test.sh\tsrc/\n' >"$N/tools/lib/mutation-subjects.tsv"; run_judge
  [[ "$ST" == 1 ]] && has "a-mutations_test.sh mutated src/a.txt, which its row in tools/lib/mutation-subjects.tsv does not list" "$OUT" &&
    ! has "b-mutations_test.sh mutated" "$OUT" \
    && pass "a suite that mutates a file its row does not list is red and named" || { fail "an undeclared subject (exit $ST)"; echo "$OUT" | indent; }

  build_judge; printf 'exit 0\n' >"$N/tools/lib/a-mutations_test.sh"; run_judge
  [[ "$ST" == 1 ]] && has "a-mutations_test.sh mutated nothing" "$OUT" && ! has "b-mutations_test.sh mutated" "$OUT" && ! has "$EXEMPT" "$(sed -n '/: RED/,$p' <<<"$OUT")" \
    && pass "a suite that exits 0 without a mutation is red and named; the exempt one is not" \
    || { fail "a suite that mutated nothing (exit $ST)"; echo "$OUT" | indent; }

  build_judge; printf 'tools/mutate.sh src/b.txt one two true\n' >"$N/tools/lib/$EXEMPT"; run_judge
  [[ "$ST" == 1 ]] && has "$EXEMPT is exempt from mutating through tools/mutate.sh, but it did" "$OUT" \
    && pass "an exempt suite that mutates after all is red: the exemption is stale" \
    || { fail "an exempt suite that mutates (exit $ST)"; echo "$OUT" | indent; }
  build_judge; rm "$N/tools/lib/$EXEMPT"; run_judge
  [[ "$ST" == 1 ]] && has "$EXEMPT is exempt from mutating through tools/mutate.sh, but it is gone" "$OUT" \
    && pass "an exemption for a suite that is gone is red" \
    || { fail "an exemption for a missing suite (exit $ST)"; echo "$OUT" | indent; }

  build_judge; rm "$N/tools/lib/mutation-subjects.tsv"; run_judge
  [[ "$ST" != 0 ]] && has "could not be compared" "$OUT" && pass "a missing subjects table is red" \
    || { fail "a missing subjects table (exit $ST)"; echo "$OUT" | indent; }
  build_judge; : >"$N/tools/lib/mutation-subjects.tsv"; run_judge
  [[ "$ST" == 1 ]] && has "a-mutations_test.sh mutated src/a.txt" "$OUT" && pass "an empty subjects table is red" \
    || { fail "an empty subjects table (exit $ST)"; echo "$OUT" | indent; }

  build_judge; rm "$N"/tools/lib/*-mutations_test.sh; run_judge
  [[ "$ST" == 2 ]] && has "no *-mutations_test.sh files" "$OUT" && pass "no suite found is red, not a clean run" \
    || { fail "an empty corpus (exit $ST)"; echo "$OUT" | indent; }
fi

# =============================================================================
if section host "tools/mutation-run.sh, in a scratch checkout, and the release step that reads it"; then
  H="$TMP/host"; UP="$H/upstream"; HC="$H/checkout"; HLOG="$H/ran.log"
  mkdir -p "$H/bin"
  printf '#!/bin/sh\necho "the caller'"'"'s bash" >>"%s"\nexit 99\n' "$HLOG" >"$H/bin/bash"
  chmod +x "$H/bin/bash"
  # commit_run <label> <status> — a commit upstream whose judge logs where and
  # how it ran, dirties a tracked file as a killed mutation would, and answers
  # <status>. The log's path is written in: no variable reaches the run.
  commit_run() {
    mkdir -p "$UP/tools"
    { printf 'log="%s"; label=%s; status=%s\n' "$HLOG" "$1" "$2"
      cat <<'JUDGE'
echo "$label in $PWD bash=$(command -v bash) token=${FACTORY_TOKEN:-none} home=${HOME:+set}" >>"$log"
echo dirty >>tools/mutation-suites.sh
exit "$status"
JUDGE
    } >"$UP/tools/mutation-suites.sh"
    (cd "$UP" && git add -A && git commit -qm "$1") >/dev/null || { echo "FAIL: could not commit the run $1" >&2; exit 1; }
  }
  run_host() { # [<ref>]
    : >"$HLOG"
    OUT=$(cd "$TMP" && FACTORY_TOKEN=secret PATH="$H/bin:$PATH" "$BASH" "$REPO_ROOT/tools/mutation-run.sh" "$HC" "$@" 2>&1)
    ST=$?
    RAN=$(cat "$HLOG")
    LEFT=$(git -C "$HC" worktree list | wc -l | tr -d ' ')/$(find "$HC/.claude/worktrees" -mindepth 1 -maxdepth 1 2>/dev/null | wc -l | tr -d ' ')
  }
  new_repo "$UP"; (cd "$UP" && git checkout -qb main) || exit 1
  commit_run old 0
  git clone -q "$UP" "$HC" 2>/dev/null || { echo "FAIL: could not clone the scratch upstream" >&2; exit 1; }
  echo "local edit" >>"$HC/tools/mutation-suites.sh"
  commit_run new 0
  before=$(git -C "$HC" rev-parse HEAD; git -C "$HC" status --porcelain)

  run_host
  [[ "$ST" == 0 && "$RAN" == "new in "* ]] && has "origin/main at $(git -C "$UP" rev-parse main)" "$OUT" \
    && pass "it runs the commit origin/main has now, and says which" \
    || { fail "the run did not take origin/main's newest commit (exit $ST): $RAN"; echo "$OUT" | indent; }
  GREEN_OUT=$OUT GREEN_SHA=$(git -C "$UP" rev-parse main)
  has " in $(cd "$HC" && pwd -P)/.claude/worktrees/mutation-run." "$RAN" && [[ "$(git -C "$HC" rev-parse HEAD; git -C "$HC" status --porcelain)" == "$before" ]] \
    && pass "...in a worktree of its own: the checkout keeps its commit and its local edit" \
    || { fail "the checkout was used or changed: $RAN"; git -C "$HC" status --porcelain | indent; }
  has "token=none home=set" "$RAN" && pass "...without the caller's variables, but with HOME" \
    || fail "the caller's variables reached the run: $RAN"
  has "bash=/bin/bash " "$RAN" && pass "...where plain bash is /bin/bash, whatever the caller's PATH finds first" \
    || fail "plain bash is not /bin/bash in the run: $RAN"
  [[ "$LEFT" == 1/0 ]] && pass "...and the worktree is gone afterwards, though a tracked file was dirty" \
    || fail "a worktree is left behind ($LEFT)"

  commit_run red 1; run_host
  [[ "$ST" == 1 && "$RAN" == "red in "* && "$LEFT" == 1/0 ]] && has "exit 1 after" "$OUT" \
    && pass "a red run is exit 1, and its worktree is gone too" || { fail "a red run (exit $ST, left $LEFT)"; echo "$OUT" | indent; }
  RED_OUT=$OUT RED_SHA=$(git -C "$UP" rev-parse main)
  run_host HEAD
  [[ "$ST" == 0 && "$RAN" == "old in "* ]] && pass "a given ref is run as it is, with nothing fetched" \
    || { fail "a given ref (exit $ST): $RAN"; echo "$OUT" | indent; }

  git -C "$HC" remote set-url origin "$H/gone"; run_host
  [[ "$ST" == 2 && -z "$RAN" ]] && has "CANNOT RUN" "$OUT" && pass "no fetch, no run: exit 2, not a pass on a stale main" \
    || { fail "a failed fetch (exit $ST) ran: $RAN"; echo "$OUT" | indent; }
  NO_RUN_OUT=$OUT
  run_host no-such-ref
  [[ "$ST" == 2 && -z "$RAN" ]] && has "names no commit" "$OUT" && pass "an unknown ref is refused" \
    || { fail "an unknown ref (exit $ST) ran: $RAN"; echo "$OUT" | indent; }

  # The release skill's step that reads the answer, extracted and run on what
  # the script printed above. Its /tmp files are moved into this run's own
  # directory, and it does not wait.
  SKILL=".claude/skills/ir:release/SKILL.md"
  R="$H/release"; mkdir -p "$R"
  sed -n '/^### 7b-mutations\./,/^### 7b-guard\./p' "$SKILL" | sed -n '/^```bash$/,/^```$/p' | sed '/^```/d' >"$R/step.src"
  sed "s|/tmp/|$R/|g" "$R/step.src" >"$R/step.sh"
  grep -qF "$R/irrlicht-release-base.sha" "$R/step.sh" || fail "no step 7b-mutations that reads the release's commit in $SKILL"
  # release_step <commit> [<log>] — the step's answer for a release cut from
  # <commit>; without <log> nothing was ever started.
  release_step() {
    rm -f "$R"/irrlicht-release-*
    printf '%s\n' "$1" >"$R/irrlicht-release-base.sha"
    [[ $# -lt 2 ]] || printf '%s\n' "$2" >"$R/irrlicht-release-mutations-$1.log"
    OUT=$("$BASH" -c 'sleep() { :; }; . "$0"' "$R/step.sh" 2>&1); ST=$?
  }
  release_stops() { # <label>
    [[ "$ST" != 0 ]] && ! has "OK every mutation suite" "$OUT" && pass "a release stops on $1" \
      || { fail "a release goes on with $1 (exit $ST)"; echo "$OUT" | indent; }
  }
  release_step "$GREEN_SHA" "$GREEN_OUT"
  [[ "$ST" == 0 ]] && has "OK every mutation suite" "$OUT" && pass "a release goes on after a green run on its own commit" \
    || { fail "a release stopped on a green run (exit $ST)"; echo "$OUT" | indent; }
  release_step "$RED_SHA" "$RED_OUT"; release_stops "a red run"
  release_step "$RED_SHA" "$GREEN_OUT"; release_stops "a green run on another commit"
  release_step "$GREEN_SHA" "$NO_RUN_OUT"; release_stops "a run that could not judge"
  release_step "$GREEN_SHA" "$(sed '$d' <<<"$GREEN_OUT")"; release_stops "a run that was killed"
  release_step "$GREEN_SHA"; release_stops "no run at all"
  grep -qF '> "/tmp/irrlicht-release-mutations-$BASE_SHA.log"' "$SKILL" && grep -qF 'tools/mutation-run.sh' "$SKILL" \
    && pass "the skill starts the run into the log that step reads" || fail "$SKILL does not start tools/mutation-run.sh into that log"
fi

# =============================================================================
# build_sandbox — a scratch repository holding preflight and the libraries
# it sources, with a four-file tools/lib corpus; and the helpers that run it.
SB="$TMP/sb"; BIN="$TMP/bin"; CALLS="$TMP/calls.log"
build_sandbox() {
  # From empty, each time ($SB is under this run's mktemp -d): a section must
  # not inherit another's suites or pass ledger.
  rm -rf "${SB:?}"
  new_repo "$SB"
  mkdir -p "$SB/tools/lib" "$SB/src" "$SB/docs" "$BIN" "$TMP/clt"
  cp tools/preflight.sh tools/mutate.sh "$SB/tools/" &&
    cp "$LIB"/gate-budget.sh "$LIB"/shell-lib-suite.sh "$LIB"/mutation-scope.sh "$LIB"/gate-ledger.sh \
       "$LIB"/gate-inputs.sh "$LIB"/gate-ledger-scan.awk "$LIB"/gate-ledger-tokens.awk "$LIB"/changed-files.sh \
       "$LIB"/swift-suite.sh "$LIB"/swift-mutation-assert.sh "$LIB"/mutation-assert.sh "$SB/tools/lib/" ||
    { echo "FAIL: could not build the preflight sandbox" >&2; exit 1; }
  printf '#!/usr/bin/env bash\nexit 0\n' >"$SB/tools/state-vocabulary-lint.sh"
  cp "$SB/tools/state-vocabulary-lint.sh" "$SB/tools/third-party-notices.sh"
  chmod +x "$SB/tools/preflight.sh" "$SB/tools/state-vocabulary-lint.sh" "$SB/tools/third-party-notices.sh"
  # A host with no XCTest (swift_xctest_probe answers absent), and a go that
  # only reports a version, so the ledger's toolchain key is computable.
  printf '#!/usr/bin/env bash\necho "%s"\n' "$TMP/clt" >"$BIN/xcode-select"
  printf '#!/usr/bin/env bash\nexit 1\n' >"$BIN/xcrun"
  printf '#!/usr/bin/env bash\necho "go version stub"\n' >"$BIN/go"
  chmod +x "$BIN/xcode-select" "$BIN/xcrun" "$BIN/go"
  # The corpus: one plain file, two suites with one input each, and one that
  # skips itself without XCTest. Each logs whether it saw strict mode.
  printf 'echo "file a strict=${MUTATION_FIXTURES_STRICT:-}" >>"$MS_CALLS"; exit 0\n' >"$SB/tools/lib/a_test.sh"
  for n in b c; do
    printf 'b\n' >"$SB/src/$n.txt"
    printf '# reads src/%s.txt\ncat src/%s.txt >/dev/null\necho "file %s strict=${MUTATION_FIXTURES_STRICT:-}" >>"$MS_CALLS"; exit 0\n' \
      "$n" "$n" "$n" >"$SB/tools/lib/$n-mutations_test.sh"
  done
  # printf, not a heredoc: a line of this file starting with the call would
  # read as one to swift-fixture-xctest-skip_test.sh's scan of tools/lib.
  skip_fn=swift_mutation_skip_without_xctest
  printf '. "$(dirname "$0")/swift-suite.sh"\n. "$(dirname "$0")/swift-mutation-assert.sh"\n%s s-mutations\necho "file s" >>"$MS_CALLS"; exit 0\n' \
    "$skip_fn" >"$SB/tools/lib/s-mutations_test.sh"
  printf 'b-mutations_test.sh\tsrc/b.txt\nc-mutations_test.sh\tsrc/c.txt\ns-mutations_test.sh\tsrc/s.txt\n' >"$SB/tools/lib/mutation-subjects.tsv"
  printf 'x\n' >"$SB/docs/readme.md"
  printf '.build/\n' >"$SB/.gitignore"
  (cd "$SB" && git add -A && git commit -qm base && git update-ref refs/remotes/origin/main HEAD) >/dev/null ||
    { echo "FAIL: could not commit the sandbox" >&2; exit 1; }

  # pf [NAME=VALUE...] <args> — run the sandboxed preflight in the background
  # with a deadline, so a parser that loops is a FAIL here, not a hang.
  pf() {
    local e=() pid waited=0
    while [[ "${1-}" =~ ^[A-Z_][A-Z0-9_]*= ]]; do e+=("$1"); shift; done
    : >"$CALLS"
    (cd "$SB" && exec env -u CI -u MUTATION_FIXTURES_STRICT -u PREFLIGHT_LEDGER -u GITHUB_ACTIONS \
      PATH="$BIN:$PATH" MS_CALLS="$CALLS" HERDR_SESSION=qa-none BUDGET_TERM_GRACE_SECONDS=1 \
      ${e[@]+"${e[@]}"} "$BASH" tools/preflight.sh "$@" >"$TMP/pf.out" 2>&1) &
    pid=$!
    while kill -0 "$pid" 2>/dev/null; do
      if [[ "$waited" -ge "${PF_DEADLINE_TENTHS:-1200}" ]]; then
        kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null
        OUT="(killed after $(( ${PF_DEADLINE_TENTHS:-1200} / 10 ))s)"$'\n'$(cat "$TMP/pf.out"); ST=124; RAN=$(cat "$CALLS")
        return 0
      fi
      sleep 0.1; waited=$((waited + 1))
    done
    wait "$pid"; ST=$?
    OUT=$(cat "$TMP/pf.out")
    RAN=$(cat "$CALLS")
  }
  row() {
    awk -v name="$1" '
      /^  summary$/ { insum = 1; next }
      insum {
        line = $0; sub(/^  /, "", line)
        if (index(line, name) == 1) {
          rest = substr(line, length(name) + 1)
          if (rest ~ /^ +[A-Z][A-Z ]*$/) { gsub(/^ +| +$/, "", rest); print rest }
        }
      }' <<<"$OUT"
  }
  ran() { grep -c "^file $1 " <<<"$RAN"; }
  commit() { (cd "$SB" && git add -A && git commit -qm "$1") >/dev/null || fail "could not commit: $1"; }
}

if section preflight "tools/preflight.sh's two tools gates, in a scratch repository"; then
  build_sandbox
  # ordinary <label> <preflight args> — a run without --chunk: no suite starts,
  # and the gate is one SKIP row that says where the suites run and how to
  # start them, which fails nothing and is never a PASS or a NOT RUN.
  ordinary() {
    local label="$1"; shift
    pf "$@"
    if [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == SKIP && -z "$(grep '^file [bcs]' <<<"$RAN")" ]]; then
      pass "$label: no suite starts, the gate is a SKIP, exit 0"
    else
      fail "$label: row '$(row "tools/lib mutation suites")', exit $ST, ran: $(tr '\n' ' ' <<<"$RAN")"
      echo "$OUT" | tail -40 | indent
    fi
    has "all 3 run weekly on the build host and before a release (tools/mutation-run.sh)" "$OUT" &&
      has "tools/preflight.sh --changed --chunk 1/1" "$OUT" && has "bash tools/lib/<x>-mutations_test.sh" "$OUT" \
      && pass "...and the SKIP says where they run, and how to run them by hand" \
      || { fail "$label: the SKIP gives no route"; echo "$OUT" | tail -30 | indent; }
  }

  echo "-- an ordinary run: the plain files run, no mutation suite does --"
  ordinary "an unscoped run" --only tools
  [[ "$(row "tools/lib shell-lib tests")" == PASS && "$(ran a)" == 1 ]] && pass "...while the first gate PASSes and ran a" \
    || { fail "unscoped run: the first gate is '$(row "tools/lib shell-lib tests")'"; echo "$OUT" | tail -40 | indent; }
  has "found 1, skipped 0 (none), ran 1, failed 0, excluded 3 (*-mutations_test.sh)" "$OUT" \
    && pass "...the first gate's census names the three suites it leaves out" \
    || { fail "no 'excluded 3' in the first gate's census"; echo "$OUT" | grep 'shell-lib-suite:' | indent; }

  echo "-- --chunk 1/1 without --changed: every suite --"
  # The ledger off: a strict pass would record b and c, and the --changed cases
  # below are about suites with no record.
  pf PREFLIGHT_LEDGER=off --chunk 1/1
  if [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == PASS && "$(ran a)" == 0 && "$(ran b)" == 1 && "$(ran c)" == 1 ]] &&
     has "file b strict=1" "$RAN"; then
    pass "--chunk 1/1 runs every suite, strict, and nothing else"
  else
    fail "--chunk 1/1 (exit $ST), ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -40 | indent
  fi

  echo "-- a diff that touches a suite's subject, as a push runs it --"
  # a_test.sh sleeps when STUB_A_SLEEP is set, so the first gate can spend a
  # budget before the mutation-suite gate is reached.
  printf 'if [ -n "${STUB_A_SLEEP:-}" ]; then sleep "$STUB_A_SLEEP"; fi\necho "file a" >>"$MS_CALLS"; exit 0\n' >"$SB/tools/lib/a_test.sh"
  printf 'b2\n' >"$SB/src/b.txt"; commit "edit b's subject"
  ordinary "--changed" --changed --only tools
  ordinary "--changed --budget" --changed --only tools --budget 300
  ordinary "--changed --budget, no ledger" PREFLIGHT_LEDGER=off --changed --only tools --budget 300
  pf STUB_A_SLEEP=5 PREFLIGHT_LEDGER=off --changed --only tools --budget 2
  [[ "$(row "tools/lib shell-lib tests")" == TIMEOUT ]] || { fail "precondition: the first gate should TIMEOUT"; echo "$OUT" | tail -20 | indent; }
  [[ "$(row "tools/lib mutation suites")" == SKIP && -z "$(grep '^file [bcs]' <<<"$RAN")" ]] &&
    ! grep -qF "tools/lib mutation suites" <<<"$(sed -n '/did not finish inside the/,/NOT passes/p' <<<"$OUT")" \
    && pass "a budget spent before it: still a SKIP, and not among the gates that did not finish" \
    || { fail "a spent budget (row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -25 | indent; }

  echo "-- --changed --chunk: only the suites the diff touches --"
  pf PREFLIGHT_LEDGER=off --changed --chunk 1/1
  if [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == PASS && "$(ran b)" == 1 && "$(ran c)" == 0 ]] &&
     has "b-mutations_test.sh — src/b.txt is one of its subjects" "$OUT" &&
     has "== tools/lib/c-mutations_test.sh == SKIPPED: the diff touches none of its 1 subject(s)" "$OUT"; then
    pass "src/b.txt changed: b runs, c is skipped by name with its reason"
  else
    fail "--changed --chunk selection (exit $ST), ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -40 | indent
  fi
  has "file b strict=1" "$RAN" && pass "...strict" || fail "--changed --chunk did not make the suites strict"
  has "== tools/lib/s-mutations_test.sh == SKIPPED: the diff touches none" "$OUT" \
    && pass "...and the unselected XCTest suite is skipped as unselected" || { fail "s was not skipped as unselected"; echo "$OUT" | tail -30 | indent; }

  cp "$SB/tools/lib/b-mutations_test.sh" "$TMP/b.saved"
  printf 'echo "FAIL: row 1"; exit 1\n' >"$SB/tools/lib/b-mutations_test.sh"; commit "a red suite"
  pf --changed --chunk 1/1
  [[ "$ST" != 0 && "$(row "tools/lib mutation suites")" == FAIL ]] && has "FAILED: b-mutations_test.sh" "$OUT" \
    && pass "a red suite in a chunk: the gate is FAIL and names it, and the run fails" \
    || { fail "a red suite in a chunk (exit $ST, row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -30 | indent; }
  cp "$TMP/b.saved" "$SB/tools/lib/b-mutations_test.sh"; commit "b again"

  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  printf 'prose\n' >>"$SB/docs/readme.md"; commit "prose"
  pf --changed --chunk 1/1
  [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == SKIP && -z "$(grep '^file [bcs]' <<<"$RAN")" ]] &&
    has "== tools/lib/b-mutations_test.sh == SKIPPED: the diff touches none" "$OUT" \
    && pass "a diff to no subject: the gate is SKIP, each suite named with its reason" \
    || { fail "a docs-only diff (exit $ST, row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -30 | indent; }

  echo "-- --chunk: disjoint slices that together run every selected suite --"
  printf 'b3\n' >"$SB/src/b.txt"; printf 'c2\n' >"$SB/src/c.txt"; printf 's\n' >"$SB/src/s.txt"
  printf '# touched\n' >>"$SB/tools/lib/shell-lib-suite.sh"; commit "edit every subject"
  all=""
  # With the ledger off: chunk 2 must not find chunk 1's suites CACHED, or
  # an overlap would hide behind the record chunk 1 just wrote.
  for k in 1 2; do
    pf PREFLIGHT_LEDGER=off --changed --chunk "$k/2"
    [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == PASS ]] || { fail "--chunk $k/2 (exit $ST)"; echo "$OUT" | tail -30 | indent; }
    [[ -z "$(row "tools/lib shell-lib tests")" ]] || fail "--chunk $k/2 also ran the first tools gate"
    all="$all$(grep -o '^file [bc]' <<<"$RAN")"$'\n'
  done
  [[ "$(grep -c '^file b' <<<"$all")" == 1 && "$(grep -c '^file c' <<<"$all")" == 1 ]] \
    && pass "chunks 1/2 and 2/2: b and c each ran exactly once between them" \
    || { fail "chunks 1/2 + 2/2 ran: $(tr '\n' ' ' <<<"$all")"; }
  has "it runs in --chunk 1/2" "$OUT" && pass "...and each names the chunk that runs the other" || fail "no 'it runs in --chunk 1/2' reason"
  has "== tools/lib/s-mutations_test.sh == SKIPPED: no XCTest on this host (swift_xctest_probe=absent), so it cannot run here" "$OUT" && has "gh workflow run mutation-suites.yml --ref" "$OUT" &&
    [[ "$(row "tools/lib fixtures that skipped themselves")" == SKIP ]] && ! has "file s" "$RAN" \
    && pass "a strict run on a host with no XCTest skips the XCTest suite by name rather than failing it" \
    || { fail "the XCTest suite under strict"; echo "$OUT" | tail -30 | indent; }
  pf --changed --chunk 3/3
  [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == SKIP ]] && has "--chunk 3/3 holds none of the 2 selected suites" "$OUT" \
    && pass "a chunk with nothing in it is a SKIP that says so" || { fail "an empty chunk (exit $ST)"; echo "$OUT" | tail -20 | indent; }

  echo "-- a deleted or renamed-away subject selects its suite, and no other --"
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  (cd "$SB" && git rm -q src/b.txt && git mv src/c.txt src/c2.txt) >/dev/null
  commit "delete b's subject, rename c's"
  pf PREFLIGHT_LEDGER=off --changed --chunk 1/1
  if has "b-mutations_test.sh — src/b.txt is one of its subjects" "$OUT" && has "c-mutations_test.sh — src/c.txt is one of its subjects" "$OUT" &&
     [[ "$(ran b)" == 1 && "$(ran c)" == 1 ]] && has "s-mutations_test.sh == SKIPPED: the diff touches none" "$OUT"; then
    pass "deleting b's subject and renaming c's selects b and c, and not s"
  else
    fail "a deletion (exit $ST), ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -30 | indent
  fi

  echo "-- what cannot be decided runs more, never less --"
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  printf 'even more\n' >>"$SB/docs/readme.md"
  printf 'echo "file u" >>"$MS_CALLS"; exit 0\n' >"$SB/tools/lib/u-mutations_test.sh"; commit "a suite with no row"
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  printf 'and more\n' >>"$SB/docs/readme.md"; commit "docs again"
  pf PREFLIGHT_LEDGER=off --changed --chunk 1/1
  [[ "$ST" == 0 ]] && has "file u" "$RAN" && has "u-mutations_test.sh — NO SUBJECTS DECLARED" "$OUT" && ! has "file b" "$RAN" \
    && pass "a suite with no row runs on a docs diff, and the list says why" \
    || { fail "a suite with no row (exit $ST), ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -30 | indent; }
  # The gone paths fail to list while the changed list is readable: a git that
  # refuses that one diff.
  printf '#!/usr/bin/env bash\ncase " $* " in *" --diff-filter=D "*) exit 128 ;; esac\nexec "%s" "$@"\n' "$(command -v git)" >"$BIN/git"
  chmod +x "$BIN/git"
  pf PREFLIGHT_LEDGER=off --changed --chunk 1/1
  rm -f "$BIN/git"
  has "could not list the paths this branch deletes, so every suite runs" "$OUT" && [[ "$(ran b)" == 1 && "$(ran c)" == 1 ]] \
    && pass "deletions git cannot list: every suite runs" || { fail "unlistable deletions (exit $ST)"; echo "$OUT" | tail -30 | indent; }
  (cd "$SB" && git update-ref -d refs/remotes/origin/main)
  pf PREFLIGHT_LEDGER=off --changed --chunk 1/1
  [[ "$ST" != 0 ]] && pass "no origin/main to diff against: the run fails rather than skipping every suite" \
    || { fail "an unreadable changed list left the run green"; echo "$OUT" | tail -30 | indent; }
fi

if section refuse "--chunk values and combinations preflight refuses"; then
  build_sandbox
  # Each of these is refused while parsing its arguments, well inside the
  # deadline; one that loops (a `shift 2` on a missing value) is killed at
  # it and reads 124. The refusal must be the LAST line: a message printed
  # without its exit falls through, and the sandbox then exits 2 for some
  # later reason (with --attest: it has no local-preflight.sh to load).
  for args in "--chunk 0/2" "--chunk 3/2" "--chunk a/b" "--chunk 1/0" "--chunk" "--chunk 1/2 --only go" \
              "--chunk 1/2 --linux" "--chunk 1/2 --budget 30" "--chunk 1/2 --attest"; do
    # shellcheck disable=SC2086  # the args are the words above
    PF_DEADLINE_TENTHS=300 pf $args
    [[ "$ST" == 2 && "$(tail -n 1 <<<"$OUT")" == --chunk* ]] && [[ -z "$RAN" ]] \
      && pass "refused: tools/preflight.sh $args (exit 2, nothing ran)" \
      || { fail "tools/preflight.sh $args answered $ST"; echo "$OUT" | tail -8 | indent; }
  done
fi

echo
if [[ "$checks" -eq 0 ]]; then
  echo "FAIL: mutation-scope_test ran no check at all (sections: $ONLY_SECTIONS)" >&2
  exit 1
fi
if [[ "$rc" -eq 0 ]]; then
  echo "mutation-scope_test: ALL PASS ($checks checks)"
else
  echo "mutation-scope_test: FAILURES" >&2
fi
exit "$rc"
