#!/usr/bin/env bash
# shell-lib-self-skip_test.sh — the self-skip status of tools/lib/shell-lib-suite.sh,
# and how tools/preflight.sh's tools gate reports it (follow-up to #2202).
#
# A test file that cannot run on this host at all (today: a Swift mutation
# fixture on a Mac with no XCTest) exits SHELL_LIB_SUITE_SKIP_STATUS after
# writing why into $SHELL_LIB_SUITE_SKIP_NOTE. "Absence of a finding" and
# "could not look" must never print the same thing, so what this file pins:
#
#   1. the runner names a self-skip in its own census column, with its reason,
#      leaves the status at 0 for it, and appends it to $SHELL_LIB_SUITE_SKIP_LOG;
#   2. the skip status WITHOUT a reason is a FAILURE — a number a file can exit
#      by accident is not a skip;
#   3. a ledger the runner cannot write to fails the file rather than dropping
#      the skip;
#   4. a runner driven by a test file over its own scratch corpus does not
#      write into its caller's ledger;
#   5. the census is byte-identical to before when nothing skipped itself, and
#      a runner that cannot create a skip note refuses (2) rather than guess;
#   6. preflight's tools gate, on a scratch copy of the repo's own scripts:
#      the suite row reads PASS for what it graded, a separate row reads SKIP
#      for what skipped itself, and the closing note names each file with its
#      reason — through a REAL Swift fixture copy on a stubbed no-XCTest host,
#      and under --budget too, where the gate runs in a background subshell;
#      and a ledger preflight cannot create is fatal (2), not a blind gate.
#
# A check this change ADDS, so its red is proven by committed mutations:
# tools/lib/swift-fixture-xctest-skip-mutations_test.sh.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: shell-lib-self-skip_test — cannot cd to $REPO_ROOT" >&2; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: shell-lib-self-skip_test — $1 not found" >&2; exit 1; }; }
need git
need grep
need mktemp
need awk

# Whoever ran this file owns these; nothing below may write into them.
unset SHELL_LIB_SUITE_SKIP_LOG SHELL_LIB_SUITE_SKIP_NOTE

rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "FAIL: $1"; rc=1; }
indent() { sed 's/^/      | /'; }
has() { [[ "$2" == *"$1"* ]]; }

TMP=$(mktemp -d -t shell-lib-self-skip) || { echo "FAIL: mktemp" >&2; exit 1; }
trap 'rm -rf "$TMP"' EXIT

# A file that skips itself properly, one that exits the status with no reason,
# and plain passes. Every file announces itself, so "did it run" is read from
# the output rather than inferred.
pass_file() { printf '#!/usr/bin/env bash\necho "RAN %s"\nexit 0\n' "${1##*/}" >"$1"; }
skip_file() {
  printf '#!/usr/bin/env bash\necho "RAN %s"\nprintf "%%s\\n" "%s" >"$SHELL_LIB_SUITE_SKIP_NOTE"\nexit 77\n' \
    "${1##*/}" "$2" >"$1"
}
bare77_file() { printf '#!/usr/bin/env bash\necho "RAN %s"\nexit 77\n' "${1##*/}" >"$1"; }

# run_suite <dir> [log] — the runner, sourced and called as a BARE statement
# under `bash -e` (the shell test.yml's step gets), so an arm that aborted the
# caller instead of returning shows up as a status. Sets OUT and ST.
run_suite() {
  local dir="$1" log="${2:-}"
  printf '%s\n' '. tools/lib/shell-lib-suite.sh' 'shell_lib_suite_run "$SLS_DIR"' >"$TMP/run.sh"
  if [[ -n "$log" ]]; then
    OUT=$(SLS_DIR="$dir" SHELL_LIB_SUITE_SKIP_LOG="$log" bash -e "$TMP/run.sh" 2>&1); ST=$?
  else
    OUT=$(SLS_DIR="$dir" bash -e "$TMP/run.sh" 2>&1); ST=$?
  fi
}

echo "== 1. a file that skips itself, with a reason =="
c="$TMP/selfskip"; mkdir -p "$c"
pass_file "$c/a_test.sh"; skip_file "$c/b_test.sh" "no widget on this host"; pass_file "$c/c_test.sh"
log="$TMP/selfskip.log"; : > "$log"
run_suite "$c" "$log"
[[ "$ST" == 0 ]] && pass "the run's status stays 0" || { fail "a corpus whose only non-pass skipped itself exited $ST, not 0"; echo "$OUT" | indent; }
has "found 3, skipped 0 (none), ran 2, failed 0, self-skipped 1 (b_test.sh)" "$OUT" \
  && pass "the census counts it as self-skipped, not as ran" \
  || { fail "the census does not name the self-skip in its own column"; echo "$OUT" | indent; }
has "== $c/b_test.sh == SKIPPED ITSELF: no widget on this host" "$OUT" \
  && pass "...and prints its reason against its name" || fail "the self-skip's reason was not printed against its name"
has "1 file(s) SKIPPED THEMSELVES and were not graded on this host: b_test.sh" "$OUT" \
  && pass "...and says it was not graded" || fail "the run does not say the self-skipped file was not graded"
has "RAN c_test.sh" "$OUT" && pass "...and the file after it still ran" || fail "the file after a self-skip never ran"
if [[ "$(cat "$log")" == "b_test.sh"$'\t'"no widget on this host" ]]; then
  pass "the ledger holds exactly '<name><TAB><reason>'"
else
  fail "the ledger does not hold the self-skip: [$(cat "$log")]"
fi

echo "== 2. the skip status with no reason is a FAILURE =="
c="$TMP/bare77"; mkdir -p "$c"
pass_file "$c/a_test.sh"; bare77_file "$c/b_test.sh"
log="$TMP/bare77.log"; : > "$log"
run_suite "$c" "$log"
if [[ "$ST" == 1 ]] && has "FAILED: b_test.sh" "$OUT" && has "wrote no reason" "$OUT"; then
  pass "exit 1, b_test.sh FAILED, and the message says it wrote no reason"
else
  fail "a file that exited 77 without a reason was not counted as a failure (exit $ST)"
  echo "$OUT" | indent
fi
[[ ! -s "$log" ]] && pass "...and nothing reached the ledger" || fail "a reasonless 77 was recorded as a skip: [$(cat "$log")]"

echo "== 3. a ledger the runner cannot write fails the file =="
c="$TMP/badlog"; mkdir -p "$c"
pass_file "$c/a_test.sh"; skip_file "$c/b_test.sh" "no widget on this host"
run_suite "$c" "$TMP/no-such-dir/ledger"
if [[ "$ST" == 1 ]] && has "FAILED: b_test.sh" "$OUT" && has "could not be recorded" "$OUT"; then
  pass "exit 1, b_test.sh FAILED: a skip the caller would never see is not dropped silently"
else
  fail "an unwritable ledger did not fail the self-skipping file (exit $ST)"
  echo "$OUT" | indent
fi

echo "== 4. a test file driving the runner over its own corpus does not write the caller's ledger =="
inner="$TMP/inner"; mkdir -p "$inner"; skip_file "$inner/x_test.sh" "inner-only reason"
c="$TMP/nested"; mkdir -p "$c"
cat >"$c/driver_test.sh" <<DRIVER
#!/usr/bin/env bash
cd "$REPO_ROOT" || exit 1
. tools/lib/shell-lib-suite.sh
shell_lib_suite_run "$inner"
DRIVER
log="$TMP/nested.log"; : > "$log"
run_suite "$c" "$log"
if [[ "$ST" == 0 ]] && has "self-skipped 1 (x_test.sh)" "$OUT"; then
  pass "the inner run saw its own self-skip"
else
  fail "the nested rig did not run as designed (exit $ST) — the next assertion would prove nothing"
  echo "$OUT" | indent
fi
if [[ ! -s "$log" ]]; then
  pass "...and the caller's ledger stayed empty"
else
  fail "a nested runner's self-skip leaked into the caller's ledger: [$(cat "$log")]"
fi

echo "== 5. with nothing skipped, the census is byte-identical to before =="
c="$TMP/clean"; mkdir -p "$c"; pass_file "$c/a_test.sh"; pass_file "$c/b_test.sh"
run_suite "$c"
if [[ "$ST" == 0 ]] && grep -qxF "shell-lib-suite: $c — found 2, skipped 0 (none), ran 2, failed 0" <<<"$OUT"; then
  pass "the census line carries no self-skip column"
else
  fail "a run with no self-skip changed its census line (exit $ST)"
  echo "$OUT" | indent
fi
has "SKIPPED THEMSELVES" "$OUT" && fail "a run with no self-skip claimed one" || pass "...and claims no self-skip"

echo "== 5b. a runner that cannot create a skip note refuses, rather than guessing =="
c="$TMP/notmp"; mkdir -p "$c"; pass_file "$c/a_test.sh"
OUT=$(SLS_DIR="$c" TMPDIR="$TMP/no-such-tmp" bash -e "$TMP/run.sh" 2>&1); ST=$?
if [[ "$ST" == 2 ]] && has "could not create the skip-note file" "$OUT"; then
  pass "exit 2 (could not be judged), naming the note it could not create"
else
  fail "a runner with no skip-note file did not refuse (exit $ST)"
  echo "$OUT" | indent
fi

echo "== 6. preflight's tools gate, on a scratch copy of the repo's scripts =="
# The Swift fixture is copied under an ordinary test name, so the "tools/lib
# shell-lib tests" gate runs it: an unscoped run starts no mutation suite.
SB="$TMP/sandbox"; BIN="$TMP/bin"
mkdir -p "$SB/tools/lib" "$BIN" "$TMP/clt/Library/Developer/Frameworks/Testing.framework"
cp tools/preflight.sh "$SB/tools/" &&
  cp tools/lib/gate-budget.sh tools/lib/shell-lib-suite.sh tools/lib/mutation-scope.sh tools/lib/swift-suite.sh \
     tools/lib/swift-mutation-assert.sh "$SB/tools/lib/" &&
  cp tools/lib/quotachiplayout-mutations_test.sh "$SB/tools/lib/swift-fixture-copy_test.sh" \
  || { echo "FAIL: could not build the preflight sandbox" >&2; exit 1; }
# The tools group's other gates, stubbed: they read the whole repo, which is
# not what is under test here.
printf '#!/usr/bin/env bash\necho "stub state-vocabulary lint"\nexit 0\n' >"$SB/tools/state-vocabulary-lint.sh"
printf '#!/usr/bin/env bash\necho "stub third-party notices"\nexit 0\n' >"$SB/tools/third-party-notices.sh"
chmod +x "$SB/tools/preflight.sh" "$SB/tools/state-vocabulary-lint.sh" "$SB/tools/third-party-notices.sh"
pass_file "$SB/tools/lib/a_test.sh"
# A no-XCTest host: a real developer dir with no XCTest, and xcrun unable to
# resolve a platform — swift_xctest_probe's `absent`.
printf '#!/usr/bin/env bash\necho "%s"\n' "$TMP/clt" >"$BIN/xcode-select"
printf '#!/usr/bin/env bash\necho "xcrun: error: unable to lookup item" >&2\nexit 1\n' >"$BIN/xcrun"
chmod +x "$BIN/xcode-select" "$BIN/xcrun"

# summary_row <out> <gate name> — the result column of that row, or nothing.
summary_row() {
  awk -v name="$2" '
    /^  summary$/ { insum = 1; next }
    insum {
      line = $0; sub(/^  /, "", line)
      if (index(line, name) == 1) {
        rest = substr(line, length(name) + 1)
        if (rest ~ /^ +[A-Z][A-Z ]*$/) { gsub(/^ +| +$/, "", rest); print rest }
      }
    }' <<<"$1"
}

for budget in 0 120; do
  label="--budget $budget"
  [[ "$budget" == 0 ]] && label="unbounded"
  OUT=$(env -u CI -u MUTATION_FIXTURES_STRICT PATH="$BIN:$PATH" HERDR_SESSION=qa-none \
          bash "$SB/tools/preflight.sh" --only tools --budget "$budget" 2>&1); ST=$?
  if [[ "$ST" == 0 ]]; then
    pass "$label: exit 0 — a self-skip does not refuse the run"
  else
    fail "$label: preflight --only tools exited $ST over a corpus whose only non-pass skipped itself"
    echo "$OUT" | tail -40 | indent
  fi
  [[ "$(summary_row "$OUT" "tools/lib shell-lib tests")" == PASS ]] \
    && pass "$label: 'tools/lib shell-lib tests' PASS for what it graded" \
    || fail "$label: no 'tools/lib shell-lib tests  PASS' row"
  [[ "$(summary_row "$OUT" "tools/lib fixtures that skipped themselves")" == SKIP ]] \
    && pass "$label: 'tools/lib fixtures that skipped themselves' SKIP" \
    || { fail "$label: no 'tools/lib fixtures that skipped themselves  SKIP' row in the summary"; echo "$OUT" | tail -25 | indent; }
  has "SKIPPED THEMSELVES, not because this diff cannot" "$OUT" \
    && pass "$label: the closing note says it was not a scope SKIP" \
    || fail "$label: the closing note does not say the skip was not a scope SKIP"
  has "- swift-fixture-copy_test.sh: no XCTest on this host (swift_xctest_probe=absent)" "$OUT" \
    && pass "$label: ...and names the Swift fixture with its reason: no XCTest" \
    || fail "$label: the closing note does not name the Swift fixture skipped for want of XCTest"
done

# The vacuity half: the same sandbox with nothing that skips itself.
rm -f "$SB/tools/lib/swift-fixture-copy_test.sh"
OUT=$(env -u CI -u MUTATION_FIXTURES_STRICT PATH="$BIN:$PATH" HERDR_SESSION=qa-none \
        bash "$SB/tools/preflight.sh" --only tools 2>&1); ST=$?
if [[ "$ST" == 0 && -z "$(summary_row "$OUT" "tools/lib fixtures that skipped themselves")" ]] &&
   ! has "SKIPPED THEMSELVES" "$OUT"; then
  pass "with nothing skipping itself: no such row and no note"
else
  fail "a corpus with no self-skip produced a self-skip row or note (exit $ST)"
  echo "$OUT" | tail -20 | indent
fi

# A ledger preflight cannot create is fatal: without it, every self-skip
# would read as part of the suite's PASS.
OUT=$(env -u CI -u MUTATION_FIXTURES_STRICT PATH="$BIN:$PATH" HERDR_SESSION=qa-none TMPDIR="$TMP/no-such-tmp" \
        bash "$SB/tools/preflight.sh" --only tools 2>&1); ST=$?
if [[ "$ST" == 2 ]] && has "cannot create the shell-lib self-skip ledger" "$OUT"; then
  pass "no ledger: preflight refuses with exit 2 instead of running the gate blind"
else
  fail "preflight ran the tools gate without a self-skip ledger (exit $ST)"
  echo "$OUT" | tail -15 | indent
fi

echo
if [[ "$rc" -eq 0 ]]; then
  echo "shell-lib-self-skip_test: ALL PASS"
else
  echo "shell-lib-self-skip_test: FAILURES"
fi
exit "$rc"
