#!/usr/bin/env bash
# shell-lib-suite-limit_test.sh — the time limit of tools/lib/shell-lib-suite.sh
# (a resumable, time-bounded tools/lib run) and how tools/preflight.sh reports
# it under --budget.
#
# Before the limit, `tools/preflight.sh --only tools --budget 560` on the
# Factory host was killed mid-file every time and read TIMEOUT: the suite is
# far longer than one 600 s foreground call, and a single mutation suite takes
# minutes. With a limit the runner starts a file only while the per-file bound
# still fits, defers the rest, and returns 3 (INCOMPLETE). The next call
# resumes, because the files it passed are in the pass ledger. What this file
# pins:
#
#   1. with no time left, nothing starts: every file is DEFERRED, the census
#      adds up, the status is 3, and the run says the same call would stop at
#      the same file again;
#   2. a file that fits runs; once one file is deferred, every later one is
#      too; a FAILURE outranks INCOMPLETE (1, not 3), and a skip by name after
#      the deferral is still counted as a skip;
#   3. unbounded (no limit, or an empty one) is unchanged, census byte for
#      byte;
#   4. a malformed limit or bound is refused (2) before any file runs;
#   5. the files the runner executes do not inherit the limit;
#   6. with the pass ledger on and a strict run, the next call resumes: what
#      passed comes back CACHED and the deferred file runs;
#   7. preflight, on a scratch copy of its scripts: a bounded tools gate with
#      no time left reads INCOMPLETE and exits 3, with no TIMEOUT; two strict
#      calls of the same command finish the suite; another gate's own exit 3
#      is still a FAIL, and INCOMPLETE beside it exits 1.
#
# A check this change ADDS, so its red is proven by committed mutations:
# tools/lib/shell-lib-suite-limit-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: shell-lib-suite-limit_test — cannot cd to $REPO_ROOT" >&2; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: shell-lib-suite-limit_test — $1 not found" >&2; exit 1; }; }
need git
need grep
need mktemp
need awk

# Whoever ran this file owns these; nothing below may inherit them.
unset SHELL_LIB_SUITE_SKIP_LOG SHELL_LIB_SUITE_SKIP_NOTE SHELL_LIB_SUITE_LIMIT SHELL_LIB_SUITE_FILE_BOUND \
  SHELL_LIB_SUITE_CACHE CI MUTATION_FIXTURES_STRICT PREFLIGHT_LEDGER

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1"; rc=1; }
indent() { sed 's/^/      | /'; }
has() { [[ "$2" == *"$1"* ]]; }

TMP=$(mktemp -d -t shell-lib-suite-limit) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT

# Every file announces itself, so "did it run" is read from the output.
pass_file() { printf '#!/usr/bin/env bash\necho "RAN %s"\nexit 0\n' "${1##*/}" >"$1"; }
fail_file() { printf '#!/usr/bin/env bash\necho "RAN %s"\nexit 1\n' "${1##*/}" >"$1"; }
slow_file() { printf '#!/usr/bin/env bash\necho "RAN %s"\nsleep %s\nexit 0\n' "${1##*/}" "$2" >"$1"; }

# run_suite <dir> [NAME=VALUE...] [-- skip...] — the runner, sourced and called
# as a BARE statement under `bash -e`, so an arm that aborted the caller instead
# of returning shows up as a status. Sets OUT and ST.
run_suite() {
  local dir="$1" e=()
  shift
  while [[ $# -gt 0 && "$1" != -- ]]; do e+=("$1"); shift; done
  [[ "${1-}" == -- ]] && shift
  printf '%s\n' '. tools/lib/shell-lib-suite.sh' 'shell_lib_suite_run "$SLS_DIR" ${SLS_SKIP-}' >"$TMP/run.sh"
  OUT=$(env ${e[@]+"${e[@]}"} SLS_DIR="$dir" SLS_SKIP="$*" bash -e "$TMP/run.sh" 2>&1)
  ST=$?
}

echo "== 1. no time left: nothing starts =="
c="$TMP/none"; mkdir -p "$c"; pass_file "$c/a_test.sh"; pass_file "$c/b_test.sh"
run_suite "$c" SHELL_LIB_SUITE_LIMIT=0
[[ "$ST" == 3 ]] && pass "status 3 (INCOMPLETE)" || { fail "a limit of 0 exited $ST, not 3"; echo "$OUT" | indent; }
has "RAN a_test.sh" "$OUT" || has "RAN b_test.sh" "$OUT" && fail "a file ran with no time left" || pass "no file ran"
has "== $c/a_test.sh == DEFERRED: 0s left of the 0s limit, under the 300s a file is allowed" "$OUT" \
  && pass "the first file is DEFERRED, naming the time left, the limit and the default bound" \
  || { fail "no DEFERRED line naming the limit for a_test.sh"; echo "$OUT" | indent; }
has "== $c/b_test.sh == DEFERRED" "$OUT" && pass "...and so is the next" || fail "b_test.sh was not DEFERRED"
has "shell-lib-suite: $c — found 2, skipped 0 (none), ran 0, failed 0, deferred 2 (from a_test.sh)" "$OUT" \
  && pass "the census counts the deferred files and names the first" \
  || { fail "the census has no deferred column"; echo "$OUT" | indent; }
has "INCOMPLETE — 2 file(s) not started, from a_test.sh on" "$OUT" && has "started no file at all" "$OUT" \
  && pass "it says INCOMPLETE, and that the same call would stop at the same file" \
  || { fail "no INCOMPLETE line, or no warning that the call made no progress"; echo "$OUT" | indent; }

echo "== 2. a file that fits runs; after the first deferral nothing starts; a failure outranks INCOMPLETE =="
# a fails at once, b takes 3 s, c and d would fit by themselves but come after
# the deferral, e is skipped by name. Limit 4, bound 2: a and b start with at
# least 2 s left; after b at most 1 s is left.
c="$TMP/some"; mkdir -p "$c"
fail_file "$c/a_test.sh"; slow_file "$c/b_test.sh" 3; pass_file "$c/c_test.sh"; pass_file "$c/d_test.sh"
pass_file "$c/e_test.sh"
run_suite "$c" SHELL_LIB_SUITE_LIMIT=4 SHELL_LIB_SUITE_FILE_BOUND=2 -- e_test.sh
[[ "$ST" == 1 ]] && pass "status 1: a failure outranks INCOMPLETE" || { fail "a failure plus a deferral exited $ST, not 1"; echo "$OUT" | indent; }
has "RAN a_test.sh" "$OUT" && has "RAN b_test.sh" "$OUT" && pass "a and b ran" || { fail "a file that fit did not run"; echo "$OUT" | indent; }
! has "RAN c_test.sh" "$OUT" && ! has "RAN d_test.sh" "$OUT" \
  && pass "c and d did not start" || { fail "a file started after the deferral"; echo "$OUT" | indent; }
has "found 5, skipped 1 (e_test.sh), ran 2, failed 1, deferred 2 (from c_test.sh)" "$OUT" \
  && pass "the census adds up: 2 ran, 1 skipped by name, 2 deferred" \
  || { fail "the census does not read 2 ran, 1 skipped, 2 deferred"; echo "$OUT" | indent; }
has "nothing this call passed was recorded" "$OUT" \
  && pass "with no ledger it does not promise a resume" || { fail "no warning that a run with no ledger starts over"; echo "$OUT" | indent; }

echo "== 3. unbounded is unchanged =="
c="$TMP/unbounded"; mkdir -p "$c"; pass_file "$c/a_test.sh"; pass_file "$c/b_test.sh"
for setting in unset empty; do
  if [[ "$setting" == unset ]]; then run_suite "$c"; else run_suite "$c" SHELL_LIB_SUITE_LIMIT=; fi
  [[ "$ST" == 0 ]] && has "RAN a_test.sh" "$OUT" && has "RAN b_test.sh" "$OUT" \
    && pass "$setting limit: every file runs, status 0" || { fail "$setting limit: exit $ST"; echo "$OUT" | indent; }
  grep -qx "shell-lib-suite: $c — found 2, skipped 0 (none), ran 2, failed 0" <<<"$OUT" \
    && pass "$setting limit: the census is byte for byte the old one" || { fail "$setting limit: the census changed"; echo "$OUT" | indent; }
done

echo "== 4. a malformed limit or bound is refused before anything runs =="
c="$TMP/refuse"; mkdir -p "$c"; pass_file "$c/a_test.sh"
for setting in SHELL_LIB_SUITE_LIMIT=x SHELL_LIB_SUITE_LIMIT=-1 SHELL_LIB_SUITE_LIMIT=08 \
               SHELL_LIB_SUITE_FILE_BOUND=0 SHELL_LIB_SUITE_FILE_BOUND=x SHELL_LIB_SUITE_FILE_BOUND=07; do
  run_suite "$c" SHELL_LIB_SUITE_LIMIT=100 "$setting"
  if [[ "$ST" == 2 ]] && ! has "RAN a_test.sh" "$OUT" && has "refusing — ${setting%%=*} must be" "$OUT"; then
    pass "$setting: refused (2), nothing ran"
  else
    fail "$setting: exit $ST"; echo "$OUT" | indent
  fi
done

echo "== 5. the files the runner executes do not inherit the limit =="
c="$TMP/inherit"; mkdir -p "$c"
printf '#!/usr/bin/env bash\necho "CHILD LIMIT=[${SHELL_LIB_SUITE_LIMIT-unset}] BOUND=[${SHELL_LIB_SUITE_FILE_BOUND-unset}]"\n' >"$c/a_test.sh"
run_suite "$c" SHELL_LIB_SUITE_LIMIT=100 SHELL_LIB_SUITE_FILE_BOUND=5
[[ "$ST" == 0 ]] && has "CHILD LIMIT=[] BOUND=[]" "$OUT" \
  && pass "a child sees both emptied" || { fail "a child inherited the limit (exit $ST)"; echo "$OUT" | indent; }

echo "== 6. with the pass ledger on and a strict run, the next call resumes =="
# A scratch repository holding the runner, the ledger and two files: a takes
# 4 s, b passes at once. Limit 5, bound 2: the first call runs a and defers b;
# the second finds a CACHED and runs b.
R="$TMP/ledger"; mkdir -p "$R/tools/lib"
cp tools/lib/shell-lib-suite.sh tools/lib/gate-ledger.sh tools/lib/gate-ledger-scan.awk \
   tools/lib/gate-ledger-tokens.awk "$R/tools/lib/" || { echo "FAIL: could not build the ledger repo" >&2; exit 1; }
slow_file "$R/tools/lib/a_test.sh" 4; pass_file "$R/tools/lib/b_test.sh"
printf '.build/\n' >"$R/.gitignore"
(cd "$R" && git init -q . && git config user.email t@example.invalid && git config user.name t &&
   git config commit.gpgsign false && git add -A && git commit -qm base) >/dev/null 2>&1 \
  || { echo "FAIL: could not commit the ledger repo" >&2; exit 1; }
printf '%s\n' 'cd "$R" || exit 9' '. tools/lib/gate-ledger.sh' '. tools/lib/shell-lib-suite.sh' \
  'gate_ledger_open "$R" ""' 'SHELL_LIB_SUITE_CACHE=on' 'shell_lib_suite_run tools/lib' >"$TMP/resume.sh"
resume() {
  OUT=$(env R="$R" MUTATION_FIXTURES_STRICT=1 SHELL_LIB_SUITE_LIMIT=5 SHELL_LIB_SUITE_FILE_BOUND=2 \
          bash -e "$TMP/resume.sh" 2>&1)
  ST=$?
}
resume
[[ "$ST" == 3 ]] && has "RAN a_test.sh" "$OUT" && ! has "RAN b_test.sh" "$OUT" \
  && pass "first call: a ran, b deferred, status 3" || { fail "first call: exit $ST"; echo "$OUT" | indent; }
has "run the same command again: what this call passed comes back CACHED, and the next call starts at b_test.sh." "$OUT" \
  && pass "...and it says the same command resumes at b" || { fail "no resume advice naming b"; echo "$OUT" | indent; }
resume
[[ "$ST" == 0 ]] && ! has "RAN a_test.sh" "$OUT" && has "RAN b_test.sh" "$OUT" \
  && pass "second call: a CACHED, b ran, status 0" || { fail "second call: exit $ST"; echo "$OUT" | indent; }
has "found 2, skipped 0 (none), ran 1, failed 0, cached 1" "$OUT" \
  && pass "...and the census reads 1 ran, 1 cached" || { fail "second call census"; echo "$OUT" | indent; }

echo "== 7. preflight's tools gate, on a scratch copy of its scripts =="
SB="$TMP/sandbox"; CALLS="$TMP/calls.log"
mkdir -p "$SB/tools/lib"
cp tools/preflight.sh "$SB/tools/" &&
  cp tools/lib/gate-budget.sh tools/lib/shell-lib-suite.sh tools/lib/gate-ledger.sh tools/lib/gate-inputs.sh \
     tools/lib/gate-ledger-scan.awk tools/lib/gate-ledger-tokens.awk tools/lib/changed-files.sh \
     tools/lib/swift-suite.sh "$SB/tools/lib/" \
  || { echo "FAIL: could not build the preflight sandbox" >&2; exit 1; }
# The tools group's other unscoped gate, stubbed: it logs its run and exits
# STUB_RC.
printf '#!/usr/bin/env bash\necho svl >>"$STUB_CALLS"\nexit "${STUB_RC:-0}"\n' >"$SB/tools/state-vocabulary-lint.sh"
chmod +x "$SB/tools/preflight.sh" "$SB/tools/state-vocabulary-lint.sh"
slow_file "$SB/tools/lib/a_test.sh" 5; pass_file "$SB/tools/lib/b_test.sh"
printf '.build/\n' >"$SB/.gitignore"
(cd "$SB" && git init -q . && git config user.email t@example.invalid && git config user.name t &&
   git config commit.gpgsign false && git add -A && git commit -qm base &&
   git update-ref refs/remotes/origin/main HEAD) >/dev/null 2>&1 \
  || { echo "FAIL: could not commit the preflight sandbox" >&2; exit 1; }
# pf [NAME=VALUE...] <preflight args> — sets OUT, ST and RAN (the stub log).
pf() {
  local e=()
  while [[ "${1-}" =~ ^[A-Z_][A-Z0-9_]*= ]]; do e+=("$1"); shift; done
  : >"$CALLS"
  OUT=$(cd "$SB" && env STUB_CALLS="$CALLS" HERDR_SESSION=qa-none BUDGET_TERM_GRACE_SECONDS=1 \
          ${e[@]+"${e[@]}"} bash tools/preflight.sh "$@" 2>&1)
  ST=$?
  RAN=$(cat "$CALLS")
}
row() { # <gate name> — the result column of that gate's summary row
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

# --budget 30 leaves the suite nothing once the tools group's 60 s reserve is
# taken: every file is deferred, and the lint after it still runs.
pf --only tools --budget 30
[[ "$ST" == 3 ]] && pass "--budget 30: exit 3" || { fail "--budget 30: exit $ST, not 3"; echo "$OUT" | tail -30 | indent; }
[[ "$(row "tools/lib shell-lib tests")" == INCOMPLETE ]] \
  && pass "--budget 30: the suite row reads INCOMPLETE" || { fail "--budget 30: suite row '$(row "tools/lib shell-lib tests")'"; echo "$OUT" | tail -30 | indent; }
! grep -qE ' — TIMEOUT\.$|  TIMEOUT$' <<<"$OUT" && ! has "RAN a_test.sh" "$OUT" && ! has "RAN b_test.sh" "$OUT" \
  && pass "--budget 30: no TIMEOUT, no file ran" || { fail "--budget 30: a TIMEOUT or a run"; echo "$OUT" | tail -30 | indent; }
[[ "$(row "state-vocabulary lint (incomplete state enumerations)")" == PASS ]] && has svl "$RAN" \
  && pass "--budget 30: the lint after the suite still ran" || { fail "--budget 30: the lint did not run"; echo "$OUT" | tail -30 | indent; }
has "tools/lib shell-lib tests is INCOMPLETE: it left files unstarted" "$OUT" \
  && pass "--budget 30: the closing block says INCOMPLETE and what to do" || { fail "--budget 30: no closing INCOMPLETE block"; echo "$OUT" | tail -30 | indent; }

# The same command twice, strict: a takes 5 s and the suite's limit is about
# 6 s (66 - 60), so the first call runs a and defers b, and the second finds a
# CACHED and runs b.
pf MUTATION_FIXTURES_STRICT=1 SHELL_LIB_SUITE_FILE_BOUND=2 --only tools --budget 66
[[ "$ST" == 3 && "$(row "tools/lib shell-lib tests")" == INCOMPLETE ]] && has "RAN a_test.sh" "$OUT" && ! has "RAN b_test.sh" "$OUT" \
  && pass "strict, first call: a ran, b deferred, INCOMPLETE, exit 3" || { fail "strict, first call: exit $ST"; echo "$OUT" | tail -30 | indent; }
pf MUTATION_FIXTURES_STRICT=1 SHELL_LIB_SUITE_FILE_BOUND=2 --only tools --budget 66
[[ "$ST" == 0 && "$(row "tools/lib shell-lib tests")" == PASS ]] && ! has "RAN a_test.sh" "$OUT" && has "RAN b_test.sh" "$OUT" \
  && pass "strict, second call: a CACHED, b ran, PASS, exit 0" || { fail "strict, second call: exit $ST"; echo "$OUT" | tail -30 | indent; }

# Another gate's own exit 3 is a FAIL, as it always was: INCOMPLETE belongs to
# the suite alone. The same call has the suite INCOMPLETE beside that FAIL,
# which exits 1, not 3. The ledger is off so the lint runs rather than
# answering CACHED from the calls above.
pf PREFLIGHT_LEDGER=off STUB_RC=3 --only tools --budget 30
[[ "$(row "state-vocabulary lint (incomplete state enumerations)")" == FAIL ]] \
  && pass "another gate exiting 3 reads FAIL" \
  || { fail "another gate's exit 3 read '$(row "state-vocabulary lint (incomplete state enumerations)")'"; echo "$OUT" | tail -20 | indent; }
[[ "$ST" == 1 && "$(row "tools/lib shell-lib tests")" == INCOMPLETE ]] \
  && pass "INCOMPLETE beside a FAIL exits 1" || { fail "INCOMPLETE beside a FAIL exited $ST"; echo "$OUT" | tail -20 | indent; }

echo
if [[ "$rc" -eq 0 ]]; then
  echo "shell-lib-suite-limit_test: ALL PASS"
else
  echo "shell-lib-suite-limit_test: FAILURES"
fi
exit "$rc"
