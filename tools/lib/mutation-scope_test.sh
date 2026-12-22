#!/usr/bin/env bash
# mutation-scope_test.sh — which mutation suites run where (#2237).
#
# Pins, section by section (MUTATION_SCOPE_TEST_ONLY="<section> ..." runs a
# subset; the mutation fixture uses it to keep each row short):
#
#   ci        mutation_scope_ci_decide: a same-repo PR by a person skips, and
#             every other event, author, fork, payload and missing tool runs.
#   runner    mutation_scope_ci feeding shell_lib_suite_run: the skip table
#             names each skipped suite with its reason, keeps the ones that
#             skip themselves without XCTest, and the runner refuses a table
#             it cannot honour; SHELL_LIB_SUITE_EXCLUDE.
#   select    mutation_scope_select, against a stub input-set function and
#             once against the real tools/lib/gate-ledger.sh.
#   gone      mutation_scope_gone_paths: deletions, the old side of a rename,
#             and an uncommitted deletion.
#   workflow  test.yml's "Test the shared shell libs" step, extracted and run
#             against a scratch checkout, under each event.
#   smoke     tools/onboarding-factory/scripts/smoke-test.sh, run in a scratch
#             layout with every out-of-tree test stubbed.
#   preflight tools/preflight.sh in a scratch repository: the two tools gates
#             split the corpus, --changed selects, --budget starts nothing
#             uncached and names the --chunk calls, --chunk slices are
#             disjoint and complete.
#   budget    the same sandbox, slowed by stubs: under --budget the plan runs
#             inside the bound (a slow one is TIMEOUT, not an overrun); a
#             budget spent before the gate is a NOT RUN with the --chunk
#             route; and the closing notes never advise a larger budget for
#             this gate.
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
need git; need jq; need awk

SECTIONS="ci runner select gone workflow smoke preflight budget refuse"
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

# payload <file> <head-repo> <base-repo> <login> <type> — a pull_request event
# payload; an empty field is written as null.
payload() {
  jq -n --arg h "$2" --arg b "$3" --arg l "$4" --arg t "$5" '
    def n: if . == "" then null else . end;
    {pull_request: {head: {repo: (if $h == "" then null else {full_name: $h} end)},
                    base: {repo: (if $b == "" then null else {full_name: $b} end)},
                    user: {login: ($l | n), type: ($t | n)}}}' >"$1"
}
payload "$TMP/same.json" o/r o/r dev User
payload "$TMP/fork.json" someone/r o/r dev User
payload "$TMP/deleted-fork.json" "" o/r dev User
payload "$TMP/dependabot.json" o/r o/r 'dependabot[bot]' Bot
payload "$TMP/bot-login.json" o/r o/r 'some-app[bot]' User
payload "$TMP/bot-type.json" o/r o/r renovate Bot
payload "$TMP/org.json" o/r o/r acme Organization
payload "$TMP/no-login.json" o/r o/r "" User
payload "$TMP/no-type.json" o/r o/r dev ""
printf 'not json at all {\n' >"$TMP/garbage.json"
printf '[1, 2]\n' >"$TMP/array.json"
mkdir -p "$TMP/empty-path"

# The runner's own GITHUB_* must never reach a case: `env -i`, then only what
# the case names.
PR_ENV=(GITHUB_ACTIONS=true GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=o/r)

# =============================================================================
if section ci "who skips the mutation suites"; then
  # decide <want-verdict> <label> <reason-needle> [NAME=VALUE...]
  decide() {
    local want="$1" label="$2" needle="$3" out verdict reason
    shift 3
    out=$(env -i PATH="${MS_PATH:-$PATH}" "$@" "$BASH" -c \
      '. "$0"; mutation_scope_ci_decide; printf "%s\t%s\n" "$MUTATION_SCOPE_CI_VERDICT" "$MUTATION_SCOPE_CI_REASON"' \
      "$LIB/mutation-scope.sh" 2>&1)
    verdict=${out%%$'\t'*}
    reason=${out#*$'\t'}
    if [[ "$verdict" == "$want" ]] && has "$needle" "$reason"; then
      pass "$label: $want"
    else
      fail "$label: wanted $want with '$needle', got: $out"
    fi
  }
  decide skip "a same-repo PR by a person" "a same-repo PR by dev" \
    "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json"
  decide run "not GitHub Actions" "not a GitHub Actions run" \
    GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=o/r GITHUB_EVENT_PATH="$TMP/same.json"
  decide run "a push" "not a pull_request" \
    GITHUB_ACTIONS=true GITHUB_EVENT_NAME=push GITHUB_REPOSITORY=o/r GITHUB_EVENT_PATH="$TMP/same.json"
  decide run "a pull_request_target" "not a pull_request" \
    GITHUB_ACTIONS=true GITHUB_EVENT_NAME=pull_request_target GITHUB_REPOSITORY=o/r GITHUB_EVENT_PATH="$TMP/same.json"
  decide run "dependabot" "a bot's PR (dependabot[bot])" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/dependabot.json"
  decide run "a [bot] login typed User" "a bot's PR (some-app[bot])" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/bot-login.json"
  decide run "a Bot-typed author" "of type 'Bot', not a User" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/bot-type.json"
  decide run "an Organization author" "of type 'Organization'" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/org.json"
  decide run "a fork" "a fork's PR (someone/r into o/r)" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/fork.json"
  decide run "a deleted fork" "no head or no base" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/deleted-fork.json"
  decide run "another repository's payload" "is not this run's repository 'x/y'" \
    GITHUB_ACTIONS=true GITHUB_EVENT_NAME=pull_request GITHUB_REPOSITORY=x/y GITHUB_EVENT_PATH="$TMP/same.json"
  decide run "no GITHUB_REPOSITORY" "is not this run's repository 'unset'" \
    GITHUB_ACTIONS=true GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH="$TMP/same.json"
  decide run "no payload path" "'unset' cannot be read" "${PR_ENV[@]}"
  decide run "a payload that is not there" "cannot be read" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/no-such.json"
  decide run "a payload that is not JSON" "jq cannot parse" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/garbage.json"
  decide run "a payload that is not an object" "jq cannot parse" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/array.json"
  decide run "no author login" "names no PR author" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/no-login.json"
  decide run "no author type" "of type 'unset'" "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/no-type.json"
  MS_PATH="$TMP/empty-path" decide run "no jq" "jq is not installed" \
    "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json"
fi

# =============================================================================
if section runner "the skip table, as the runner reads it"; then
  C="$TMP/corpus"
  mkdir -p "$C"
  for n in a_test x-mutations_test y-mutations_test; do
    printf 'echo "ran %s" >>"$MS_LOG"; exit 0\n' "$n" >"$C/$n.sh"
  done
  # A suite that skips itself without XCTest: the call, at statement level,
  # behind a branch that never takes it, so here it simply passes.
  printf 'if false; then\n  swift_mutation_skip_without_xctest s\nfi\necho "ran s-mutations_test" >>"$MS_LOG"; exit 0\n' \
    >"$C/s-mutations_test.sh"
  # run_corpus <label> <NAME=VALUE...> — mutation_scope_ci, then the runner.
  run_corpus() {
    : >"$TMP/runner.log"
    OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/runner.log" "$@" "$BASH" -c \
      '. "$0/shell-lib-suite.sh"; . "$0/mutation-scope.sh"; r=0; mutation_scope_ci "$1" || r=$?; shell_lib_suite_run "$1" || r=$?; exit "$r"' \
      "$LIB" "$C" 2>&1)
    ST=$?
    RAN=$(cat "$TMP/runner.log")
  }
  run_corpus "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json"
  if [[ "$ST" == 0 ]] && ! has "ran x-mutations_test" "$RAN" && ! has "ran y-mutations_test" "$RAN" &&
     has "ran a_test" "$RAN" && has "ran s-mutations_test" "$RAN"; then
    pass "same-repo PR: the mutation suites do not run; the plain file and the XCTest suite do"
  else
    fail "same-repo PR: wrong files ran (exit $ST): $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | indent
  fi
  has "== $C/x-mutations_test.sh == SKIPPED: a same-repo PR by dev" "$OUT" \
    && pass "...each skipped suite is named, with the reason" || { fail "no SKIPPED line naming x-mutations_test.sh"; echo "$OUT" | indent; }
  has "skipped with a reason 2" "$OUT" && pass "...and the census counts them" \
    || { fail "the census does not count the suites skipped with a reason"; echo "$OUT" | indent; }
  has "these still run on this PR, because each skips itself on a host without XCTest" "$OUT" && has " s-mutations_test.sh" "$OUT" \
    && pass "...and the XCTest suite is named as kept, with why" || { fail "the kept XCTest suite is not named"; echo "$OUT" | indent; }
  has "::notice title=Mutation suites skipped::2 under" "$OUT" \
    && pass "...with a notice annotation on GitHub Actions" || { fail "no ::notice annotation"; echo "$OUT" | indent; }

  run_corpus GITHUB_ACTIONS=true GITHUB_EVENT_NAME=push GITHUB_REPOSITORY=o/r GITHUB_EVENT_PATH="$TMP/same.json"
  if [[ "$ST" == 0 ]] && has "ran x-mutations_test" "$RAN" && has "ran y-mutations_test" "$RAN" &&
     ! has "skipped with a reason" "$OUT" && has "every mutation suite under $C runs: the event is 'push'" "$OUT"; then
    pass "push: every suite runs, and the run says why"
  else
    fail "push: not every suite ran (exit $ST)"; echo "$OUT" | indent
  fi

  # Only XCTest suites under the directory: nothing to skip, said so.
  C2="$TMP/corpus-swift"
  mkdir -p "$C2"
  cp "$C/s-mutations_test.sh" "$C/a_test.sh" "$C2/"
  C_SAVE=$C; C=$C2
  run_corpus "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json"
  C=$C_SAVE
  [[ "$ST" == 0 ]] && has "can be skipped, so every file there runs" "$OUT" && has "ran s-mutations_test" "$RAN" \
    && pass "a directory whose only mutation suite needs XCTest: nothing skipped, and it says so" \
    || { fail "a directory of XCTest suites only (exit $ST)"; echo "$OUT" | indent; }

  # The runner refuses a table it cannot honour (exit 2, nothing run).
  refuse() { # <label> <table> <needle>
    : >"$TMP/runner.log"
    OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/runner.log" SKT="$2" "$BASH" -c \
      '. "$0/shell-lib-suite.sh"; SHELL_LIB_SUITE_SKIP_TABLE=$SKT; shell_lib_suite_run "$1"' "$LIB" "$C" 2>&1)
    ST=$?
    if [[ "$ST" == 2 ]] && has "$3" "$OUT" && [[ ! -s "$TMP/runner.log" ]]; then
      pass "$1: refused (exit 2), nothing ran"
    else
      fail "$1: exit $ST, ran: $(tr '\n' ' ' <"$TMP/runner.log")"; echo "$OUT" | indent
    fi
  }
  refuse "a table naming a file not in the corpus" $'gone-mutations_test.sh\twhy\n' "gone-mutations_test.sh"
  refuse "a table line with no reason" $'x-mutations_test.sh\n' "x-mutations_test.sh"
  refuse "a table naming a path" $'sub/x-mutations_test.sh\twhy\n' "sub/x-mutations_test.sh"

  # SHELL_LIB_SUITE_EXCLUDE: the phase-1 tools gate's half of the corpus.
  : >"$TMP/runner.log"
  OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/runner.log" "$BASH" -c \
    '. "$0/shell-lib-suite.sh"; SHELL_LIB_SUITE_EXCLUDE="*-mutations_test.sh"; shell_lib_suite_run "$1"' "$LIB" "$C" 2>&1)
  ST=$?
  RAN=$(cat "$TMP/runner.log")
  [[ "$ST" == 0 && "$RAN" == "ran a_test" ]] && has "found 1, skipped 0 (none), ran 1, failed 0, excluded 3 (*-mutations_test.sh)" "$OUT" \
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
if section select "which suites a diff can break"; then
  # sel <changed> <gone> — mutation_scope_select over three suites, with a
  # stub input-set function: a and b have sets, u is unbounded (exit 3).
  sel() {
    OUT=$(MS_CHANGED="$1" MS_GONE="$2" "$BASH" -c '
      . "$0"
      GATE_LEDGER_SUITE_HARNESS="tools/mutate.sh tools/lib/shell-lib-suite.sh"
      gate_ledger_suite_inputs() {
        case "$1" in
          *a-mutations_test.sh) printf "tools/lib/a-mutations_test.sh\nsrc/a.txt\npkg\n" ;;
          *b-mutations_test.sh) printf "tools/lib/b-mutations_test.sh\nsrc/b.txt\n" ;;
          *e-mutations_test.sh) return 0 ;;
          *) echo "gate-ledger: tools/lib/u.sh searches the whole repository; keyed on the whole tree" >&2; return 3 ;;
        esac
      }
      mutation_scope_select "$MS_CHANGED" "$MS_GONE" tools/lib/a-mutations_test.sh tools/lib/b-mutations_test.sh tools/lib/u-mutations_test.sh' \
      "$LIB/mutation-scope.sh" 2>&1)
    ST=$?
  }
  line() { grep "^[a-z]*"$'\t'"tools/lib/$1-mutations_test.sh"$'\t' <<<"$OUT"; }
  want_line() { # <label> <suite> <verdict> <reason-needle>
    local l
    l=$(line "$2")
    if [[ "$ST" == 0 && "${l%%$'\t'*}" == "$3" ]] && has "$4" "$l"; then
      pass "$1"
    else
      fail "$1 — wanted $3 with '$4', got: $l (exit $ST)"; echo "$OUT" | indent
    fi
  }
  sel "src/a.txt" ""
  want_line "a changed input: its suite runs" a run "src/a.txt is in its input set"
  want_line "...a suite whose set misses it is skipped, with the set's size" b skip "no changed file is in its 2-path input set"
  want_line "...and an unbounded suite runs whatever changed" u run "its input set is unbounded (tools/lib/u.sh searches the whole repository; keyed on the whole tree)"
  [[ "$(grep -c . <<<"$OUT")" == 3 ]] && pass "one line per suite, in the order given" || { fail "not one line per suite"; echo "$OUT" | indent; }
  sel "pkg/sub/x.go" ""
  want_line "a file under a directory entry selects its suite" a run "pkg/sub/x.go is under pkg, in its input set"
  sel "pkgx/y.go" ""
  want_line "a sibling sharing a prefix does not" a skip "no changed file is in its 3-path input set"
  sel "" ""
  want_line "no change: a bounded suite is skipped" b skip "input set"
  want_line "...and an unbounded one still runs" u run "unbounded"
  sel $'docs/x.md\ntools/lib/shell-lib-suite.sh' ""
  want_line "a harness change runs every suite" b run "the mutation harness changed (tools/lib/shell-lib-suite.sh)"
  sel "docs/x.md" $'old/gone.txt\nold/other.txt'
  want_line "a deletion runs every suite" b run "the diff deletes old/gone.txt and 1 more path(s)"
  # No harness list, no input-set function, an empty set.
  OUT=$("$BASH" -c '. "$0"; unset GATE_LEDGER_SUITE_HARNESS; gate_ledger_suite_inputs() { printf "x\n"; }
        mutation_scope_select "docs/x.md" "" tools/lib/b-mutations_test.sh' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  want_line "no harness list: every suite runs" b run "GATE_LEDGER_SUITE_HARNESS is not set"
  OUT=$("$BASH" -c '. "$0"; GATE_LEDGER_SUITE_HARNESS=tools/mutate.sh
        mutation_scope_select "docs/x.md" "" tools/lib/b-mutations_test.sh' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  want_line "no input-set function: every suite runs" b run "tools/lib/gate-ledger.sh is not loaded"
  OUT=$("$BASH" -c '. "$0"; GATE_LEDGER_SUITE_HARNESS=tools/mutate.sh; gate_ledger_suite_inputs() { return 0; }
        mutation_scope_select "docs/x.md" "" tools/lib/e-mutations_test.sh' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  want_line "an empty input set: the suite runs" e run "its inputs cannot be derived (exit 0, no reason given)"
  OUT=$("$BASH" -c '. "$0"; mutation_scope_select "x" ""' "$LIB/mutation-scope.sh" 2>&1); ST=$?
  [[ "$ST" == 2 ]] && ! grep -q $'^run\t\|^skip\t' <<<"$OUT" && pass "no suites: a usage error (exit 2), no verdict printed" \
    || { fail "select with no suites answered $ST"; echo "$OUT" | indent; }

  # Once against the real input-set derivation, for one bounded suite.
  real=tools/lib/vibe3-column-mutations_test.sh
  set_paths=$("$BASH" -c '. "$0/gate-ledger.sh"; gate_ledger_open "$1" off; gate_ledger_suite_inputs "$2"' \
    "$LIB" "$REPO_ROOT" "$real" 2>/dev/null)
  input=$(grep -v -x -F -e "$real" -e tools/mutate.sh -e tools/lib/mutation-assert.sh -e tools/lib/swift-mutation-assert.sh \
    -e tools/lib/shell-lib-suite.sh <<<"$set_paths" | grep -v '/$' | head -1)
  if [[ -z "$input" ]]; then
    fail "could not read an input of $real off the real derivation — the integration case cannot run"
  else
    for c in "$input:run" "docs/mutation-scope-test-not-an-input.md:skip"; do
      OUT=$("$BASH" -c '. "$0/gate-ledger.sh"; . "$0/mutation-scope.sh"; gate_ledger_open "$1" off
            mutation_scope_select "$2" "" "$3"' "$LIB" "$REPO_ROOT" "${c%:*}" "$real" 2>&1); ST=$?
      [[ "$ST" == 0 && "${OUT%%$'\t'*}" == "${c##*:}" ]] \
        && pass "real derivation: ${c%:*} → ${c##*:} $real" \
        || { fail "real derivation: ${c%:*} should ${c##*:} $real"; echo "$OUT" | indent; }
    done
  fi
fi

# new_repo <dir> — an empty git repository with an identity.
new_repo() {
  mkdir -p "$1" && (cd "$1" && git init -q . && git config user.email t@example.invalid &&
    git config user.name t && git config commit.gpgsign false) ||
    { echo "FAIL: could not create a scratch repository at $1" >&2; exit 1; }
}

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
  printf 'if false; then\n  swift_mutation_skip_without_xctest s\nfi\necho "ran s-mutations_test" >>"$MS_LOG"; exit 0\n' \
    >"$CO/tools/lib/s-mutations_test.sh"
  run_step() {
    : >"$TMP/step.log"
    OUT=$(cd "$CO" && env -i PATH="$PATH" MS_LOG="$TMP/step.log" "$@" "${STEP_ARGV[@]}" "$TMP/step.sh" 2>&1)
    ST=$?
    RAN=$(cat "$TMP/step.log")
  }
  run_step "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json"
  if [[ "$ST" == 0 ]] && ! has "ran x-mutations_test" "$RAN" && has "ran a_test" "$RAN" && has "ran s-mutations_test" "$RAN" &&
     ! has "ran posix-lint_test" "$RAN" && has "SKIPPED: a same-repo PR by dev" "$OUT"; then
    pass "same-repo PR: the step skips the mutation suite by name and runs the rest"
  else
    fail "same-repo PR: the step (exit $ST) ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | indent
  fi
  for ev in "push:same" "pull_request:fork" "pull_request:dependabot"; do
    run_step GITHUB_ACTIONS=true GITHUB_EVENT_NAME="${ev%%:*}" GITHUB_REPOSITORY=o/r GITHUB_EVENT_PATH="$TMP/${ev##*:}.json"
    [[ "$ST" == 0 ]] && has "ran x-mutations_test" "$RAN" \
      && pass "${ev%%:*} (${ev##*:}): the step runs the mutation suite" \
      || { fail "${ev%%:*} (${ev##*:}): the mutation suite did not run (exit $ST)"; echo "$OUT" | indent; }
  done
  run_step "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json" MS_RC=1
  [[ "$ST" != 0 ]] && pass "a failing file still fails the step on a same-repo PR" \
    || { fail "a failing file left the step green"; echo "$OUT" | indent; }
fi

# =============================================================================
if section smoke "the recording-rig smoke test's own corpus"; then
  ST_ROOT="$TMP/smoke"
  SD="$ST_ROOT/tools/onboarding-factory/scripts"
  mkdir -p "$SD/lib" "$ST_ROOT/tools/lib"
  cp tools/onboarding-factory/scripts/smoke-test.sh "$SD/"
  cp "$LIB/shell-lib-suite.sh" "$LIB/mutation-scope.sh" "$ST_ROOT/tools/lib/"
  printf 'echo "ran a_test" >>"$MS_LOG"; exit 0\n' >"$SD/lib/a_test.sh"
  printf 'echo "ran p-mutations_test" >>"$MS_LOG"; exit 0\n' >"$SD/lib/p-mutations_test.sh"
  # Every out-of-tree file it hand-runs, stubbed where it expects it.
  n_stub=0
  while IFS= read -r rel; do
    [[ -n "$rel" ]] || continue
    mkdir -p "$(dirname "$SD/$rel")"
    printf 'exit 0\n' >"$SD/$rel"
    n_stub=$((n_stub + 1))
  done < <(sed -n 's|^shell_lib_suite_exec "\$SCRIPT_DIR/\([^"]*\)".*|\1|p' "$SD/smoke-test.sh")
  [[ "$n_stub" -ge 3 ]] || fail "smoke: found only $n_stub hand-run files in smoke-test.sh — the stub layout cannot be built"
  run_smoke() {
    : >"$TMP/smoke.log"
    OUT=$(env -i PATH="$PATH" MS_LOG="$TMP/smoke.log" "$@" "$BASH" "$SD/smoke-test.sh" 2>&1)
    ST=$?
    RAN=$(cat "$TMP/smoke.log")
  }
  run_smoke "${PR_ENV[@]}" GITHUB_EVENT_PATH="$TMP/same.json"
  [[ "$ST" == 0 ]] && ! has "ran p-mutations_test" "$RAN" && has "ran a_test" "$RAN" && has "SKIPPED: a same-repo PR by dev" "$OUT" \
    && pass "same-repo PR: smoke-test.sh skips its mutation suite by name" \
    || { fail "same-repo PR: smoke-test.sh (exit $ST) ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -20 | indent; }
  run_smoke
  [[ "$ST" == 0 ]] && has "ran p-mutations_test" "$RAN" \
    && pass "a local run: smoke-test.sh runs its mutation suite" \
    || { fail "a local run: smoke-test.sh did not run its mutation suite (exit $ST)"; echo "$OUT" | tail -20 | indent; }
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
  chmod +x "$SB/tools/preflight.sh" "$SB/tools/state-vocabulary-lint.sh"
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
  echo "-- full run: the two gates split the corpus, nothing runs twice --"
  pf --only tools
  if [[ "$(row "tools/lib shell-lib tests")" == PASS && "$(row "tools/lib mutation suites")" == PASS && "$ST" == 0 &&
        "$(ran a)" == 1 && "$(ran b)" == 1 && "$(ran c)" == 1 ]]; then
    pass "both gates PASS, and a, b and c each ran exactly once"
  else
    fail "full run: rows '$(row "tools/lib shell-lib tests")'/'$(row "tools/lib mutation suites")', exit $ST, ran: $(tr '\n' ' ' <<<"$RAN")"
    echo "$OUT" | tail -40 | indent
  fi
  has "found 1, skipped 0 (none), ran 1, failed 0, excluded 3 (*-mutations_test.sh)" "$OUT" \
    && pass "...the first gate's census names the three suites it leaves out" \
    || { fail "no 'excluded 3' in the first gate's census"; echo "$OUT" | grep 'shell-lib-suite:' | indent; }
  has "file b strict="$'\n' "$RAN"$'\n' && pass "...and without --changed the suites are not strict" || fail "a full run made the suites strict"
  [[ "$(row "tools/lib fixtures that skipped themselves")" == SKIP ]] && has "- s-mutations_test.sh: no XCTest on this host" "$OUT" \
    && pass "...and the XCTest suite skipped itself, named with its reason" || { fail "no self-skip row for s"; echo "$OUT" | tail -20 | indent; }

  echo "-- strict from the environment alone: the XCTest suite is skipped, not failed --"
  # The ledger off: a strict pass would record c, which the --budget cases
  # below need unrecorded.
  pf PREFLIGHT_LEDGER=off MUTATION_FIXTURES_STRICT=1 --only tools
  if [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == PASS ]] &&
     has "== tools/lib/s-mutations_test.sh == SKIPPED: no XCTest on this host" "$OUT"; then
    pass "MUTATION_FIXTURES_STRICT=1 with no flag: the XCTest suite is skipped by name, and the gate passes"
  else
    fail "strict from the environment (exit $ST, mutation suites '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -30 | indent
  fi

  echo "-- --changed: only what the diff can break --"
  printf 'b2\n' >"$SB/src/b.txt"; commit "edit b's input"
  pf --changed --only tools
  if [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == PASS && "$(ran b)" == 1 && "$(ran c)" == 0 ]] &&
     has "b-mutations_test.sh — src/b.txt is in its input set" "$OUT" &&
     has "== tools/lib/c-mutations_test.sh == SKIPPED: no changed file is in its" "$OUT"; then
    pass "src/b.txt changed: b runs, c is skipped by name with its reason"
  else
    fail "--changed selection (exit $ST), ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -40 | indent
  fi
  has "file b strict=1" "$RAN" && pass "...and under --changed the suites run strict" || fail "--changed did not make the suites strict"
  [[ "$(row "tools/lib shell-lib tests")" == SKIP ]] && pass "...while the first gate's trigger did not fire" \
    || fail "the first gate ran for a change outside its trigger"
  has "== tools/lib/s-mutations_test.sh == SKIPPED: no changed file" "$OUT" \
    && pass "...and the unselected XCTest suite is skipped as unselected" || { fail "s was not skipped as unselected"; echo "$OUT" | tail -30 | indent; }

  printf 'prose\n' >>"$SB/docs/readme.md"; commit "prose"
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  printf 'more prose\n' >>"$SB/docs/readme.md"; commit "more prose"
  pf --changed --only tools
  [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == SKIP && -z "$(grep '^file [bcs]' <<<"$RAN")" ]] &&
    has "== tools/lib/b-mutations_test.sh == SKIPPED: no changed file" "$OUT" \
    && pass "a diff no suite reads: the gate is SKIP, each suite named with its reason" \
    || { fail "a docs-only diff (exit $ST, row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -30 | indent; }

  echo "-- --budget: no uncached suite starts; the chunk calls are named --"
  printf 'c2\n' >"$SB/src/c.txt"; commit "edit c's input"
  pf --changed --only tools --budget 60
  if [[ "$ST" != 0 && "$(row "tools/lib mutation suites")" == "NOT RUN" && "$(ran c)" == 0 ]] &&
     has "    c-mutations_test.sh" "$OUT" && has "    tools/preflight.sh --changed --chunk 1/1" "$OUT" &&
     has "no budget changes that" "$OUT"; then
    pass "c has no record: NOT RUN, the run fails, and the chunk command is printed"
  else
    fail "budget with an uncached suite (exit $ST, row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -30 | indent
  fi
  pf --changed --chunk 1/1
  [[ "$ST" == 0 && "$(ran c)" == 1 ]] && has "file c strict=1" "$RAN" \
    && pass "the printed chunk call runs it, strict" || { fail "--changed --chunk 1/1 (exit $ST)"; echo "$OUT" | tail -30 | indent; }
  pf --changed --only tools --budget 60
  [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == PASS && "$(ran c)" == 0 ]] &&
    grep -qE '^== tools/lib/c-mutations_test.sh == CACHED [0-9a-f]{12}' <<<"$OUT" \
    && pass "...after which the budgeted run passes from the ledger without running it" \
    || { fail "after the chunk call the budgeted run (exit $ST, row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -30 | indent; }

  echo "-- --chunk: disjoint slices that together run every selected suite --"
  printf '# touched\n' >>"$SB/tools/lib/shell-lib-suite.sh"; commit "touch the harness"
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
  has "== tools/lib/s-mutations_test.sh == SKIPPED: no XCTest on this host (swift_xctest_probe=absent): it would skip itself, which MUTATION_FIXTURES_STRICT makes a failure" "$OUT" &&
    [[ "$(row "tools/lib fixtures that skipped themselves")" == SKIP ]] && ! has "file s" "$RAN" \
    && pass "a strict run on a host with no XCTest skips the XCTest suite by name rather than failing it" \
    || { fail "the XCTest suite under strict"; echo "$OUT" | tail -30 | indent; }
  pf --changed --chunk 3/3
  [[ "$ST" == 0 && "$(row "tools/lib mutation suites")" == SKIP ]] && has "--chunk 3/3 holds none of the 2 selected suites" "$OUT" \
    && pass "a chunk with nothing in it is a SKIP that says so" || { fail "an empty chunk (exit $ST)"; echo "$OUT" | tail -20 | indent; }

  echo "-- a deletion selects every suite; the ledger still answers the unchanged ones --"
  # Record b and c under the harness edit above (the chunk runs had the
  # ledger off), so the case below can show the ledger answering c.
  pf --changed --chunk 1/1
  [[ "$ST" == 0 ]] || { fail "recording b and c (exit $ST)"; echo "$OUT" | tail -20 | indent; }
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  # b's one input: once gone, b's derived set no longer names it, so only the
  # deletion rule can select b. c's inputs are unchanged since its last pass.
  (cd "$SB" && git rm -q src/b.txt) >/dev/null; commit "delete b's input"
  pf --changed --chunk 1/1
  if [[ "$ST" == 0 && "$(ran b)" == 1 ]] && has "b-mutations_test.sh — the diff deletes src/b.txt" "$OUT" &&
     has "c-mutations_test.sh — the diff deletes src/b.txt" "$OUT" &&
     grep -qE '^== tools/lib/c-mutations_test.sh == CACHED ' <<<"$OUT"; then
    pass "deleting b's input runs b; c is selected too and answered from the ledger"
  else
    fail "a deletion (exit $ST), ran: $(tr '\n' ' ' <<<"$RAN")"; echo "$OUT" | tail -30 | indent
  fi

  echo "-- a fixture_gate trigger selects its suite --"
  printf 'cat src/b.txt >/dev/null\necho "file probe" >>"$MS_CALLS"; exit 0\n' >"$SB/tools/lib/probe-mutations_test.sh"
  commit "a probe suite"
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  mkdir -p "$SB/tools/onboarding-factory/internal/probe"
  printf 'package probe\n' >"$SB/tools/onboarding-factory/internal/probe/p.go"; commit "probe code"
  pf --changed --chunk 1/1
  [[ "$ST" == 0 ]] && has "file probe" "$RAN" && has "matches its fixture_gate trigger (\"of probe mutation fixture\")" "$OUT" \
    && pass "a file outside probe's input set, matching its fixture_gate regex, selects it" \
    || { fail "the fixture_gate edge (exit $ST)"; echo "$OUT" | tail -30 | indent; }

fi

if section budget "--budget bounds the plan too, and what a NOT RUN advises"; then
  build_sandbox
  # d's input derivation runs `go list` (its body runs `go test`), which the go
  # stub makes slow when STUB_GO_LIST_SLEEP is set: a stand-in for the 27-42 s
  # the real selection takes. a_test.sh sleeps when STUB_A_SLEEP is set, so
  # phase 1 can spend a budget deterministically.
  mkdir -p "$SB/pkg"
  printf 'package pkg\n' >"$SB/pkg/x.go"
  printf 'go test ./pkg\necho "file d" >>"$MS_CALLS"; exit 0\n' >"$SB/tools/lib/d-mutations_test.sh"
  printf '#!/usr/bin/env bash\nif [ "$1" = list ] && [ -n "${STUB_GO_LIST_SLEEP:-}" ]; then sleep "$STUB_GO_LIST_SLEEP"; exit 1; fi\necho "go version stub"\n' >"$BIN/go"
  commit "d"
  (cd "$SB" && git update-ref refs/remotes/origin/main HEAD)
  # The diff: a_test.sh (so phase 1's shell-lib gate is in scope and can spend
  # the budget) and pkg/x.go (in d's input set, so d is selected, b and c not).
  printf 'if [ -n "${STUB_A_SLEEP:-}" ]; then sleep "$STUB_A_SLEEP"; fi\necho "file a" >>"$MS_CALLS"; exit 0\n' >"$SB/tools/lib/a_test.sh"
  printf '// changed\n' >>"$SB/pkg/x.go"
  commit "a slowable a, and a change d reads"

  # unfinished_names <out> — the "did not finish inside the budget" list.
  unfinished_names() { sed -n '/did not finish inside the/,/NOT passes/p' <<<"$1"; }

  echo "-- a slow plan is killed at the budget and named TIMEOUT --"
  t0=$SECONDS
  pf STUB_GO_LIST_SLEEP=30 PREFLIGHT_LEDGER=off --changed --only tools --budget 15
  took=$((SECONDS - t0))
  if [[ "$(row "tools/lib mutation suites")" == TIMEOUT && "$took" -lt 23 && "$ST" != 0 ]]; then
    pass "a plan slower than the budget is TIMEOUT after ${took}s of a 15 s budget"
  elif has "ran out before this gate was planned" "$OUT"; then
    fail "the sandbox's phase 1 spent the whole 15 s budget (${took}s), so the plan was never reached: raise the budget here"
  else
    fail "a slow plan under --budget 15: row '$(row "tools/lib mutation suites")', ${took}s, exit $ST"; echo "$OUT" | tail -25 | indent
  fi
  unfinished_names "$OUT" | grep -qF "tools/lib mutation suites" \
    && fail "...and the 'larger budget' list names the mutation-suite gate" \
    || pass "...and the 'larger budget' list leaves it out"
  has "the budget ran out before it" "$OUT" && pass "...and its own note gives the --chunk route" || fail "no note for the timed-out plan"

  echo "-- a budget spent before the gate: NOT RUN, with the --chunk route --"
  pf STUB_A_SLEEP=5 PREFLIGHT_LEDGER=off --changed --only tools --budget 2
  if [[ "$(row "tools/lib mutation suites")" == "NOT RUN" ]] && has "ran out before this gate was planned" "$OUT" &&
     has "the budget ran out before it" "$OUT" &&
     ! grep -A3 -F "tools/lib mutation suites  — NOT RUN" <<<"$OUT" | grep -qF "Run it:"; then
    pass "a spent budget: NOT RUN, and the note gives the --chunk route, not run_gate's unbounded --only tools"
  else
    fail "a spent budget (exit $ST, row '$(row "tools/lib mutation suites")')"; echo "$OUT" | tail -25 | indent
  fi
  unfinished_names "$OUT" | grep -qF "tools/lib mutation suites" \
    && fail "...and the 'larger budget' list names the mutation-suite gate" \
    || pass "...and the 'larger budget' list names only the gates a budget can finish"

  echo "-- no record: NOT RUN, and no 'larger budget' advice for it --"
  pf --changed --only tools --budget 60
  if [[ "$(row "tools/lib mutation suites")" == "NOT RUN" ]] && has "no budget changes that" "$OUT" &&
     ! has "did not finish inside the" "$OUT" && ! has "PREPUSH_BUDGET=1800" "$OUT"; then
    pass "d has no record: NOT RUN with its chunk calls, and nothing advises a larger budget"
  else
    fail "no record under --budget 60 (exit $ST)"; echo "$OUT" | tail -25 | indent
  fi
  has "mutation suites: 1 of 4 selected for this run:" "$OUT" && pass "...and its list says selected, not run" \
    || { fail "no 'selected for this run' list"; echo "$OUT" | grep 'mutation suites:' | indent; }
fi

if section refuse "--chunk values and combinations preflight refuses"; then
  build_sandbox
  # Each of these is refused while parsing its arguments, well inside the
  # deadline; one that loops (a `shift 2` on a missing value) is killed at
  # it and reads 124. The refusal must be the LAST line: a message printed
  # without its exit falls through, and the sandbox then exits 2 for some
  # later reason (with --attest --post: it has no local-preflight.sh to load).
  for args in "--chunk 0/2" "--chunk 3/2" "--chunk a/b" "--chunk 1/0" "--chunk" "--chunk 1/2 --only go" \
              "--chunk 1/2 --linux" "--chunk 1/2 --budget 30" "--chunk 1/2 --attest --post"; do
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
