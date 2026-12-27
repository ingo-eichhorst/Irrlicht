#!/usr/bin/env bash
# swift-suite_test.sh — tests for tools/lib/swift-suite.sh (#1523).
#
# The corpus under testdata/swift-suite/ is committed rather than improvised so
# the shapes outlive this PR. Each fixture is a real observed outcome reduced to
# its decisive lines:
#
#   clean.log          a complete run  — bundle reports, 311 tests
#   aborted.log        XCTest's stall detector fired: signal 6, bundle silent
#   hung.log           the process never returned: bundle silent, no signal
#   zero-tests.log     bundle reports, but executed nothing
#   control-bytes.log  a complete run carrying the control bytes a real run emits
#   bundle-failed.log  a complete run whose bundle reports FAILED
#
# aborted.log and hung.log both still contain per-suite `Executed N tests`
# lines, which is the point: that string is present in a truncated run, so a
# completeness check keyed on it passes over exactly the failure it exists to
# catch. Measured on the real logs behind these fixtures, a truncated run
# carried 29-33 of them.
set -uo pipefail

REPO_ROOT=$(git rev-parse --show-toplevel)
cd "$REPO_ROOT" || { echo "FAIL: cannot cd to repo root $REPO_ROOT" >&2; exit 1; }

# A missing tool is a hard failure, not a skip: exiting 0 here would read as a
# PASS to preflight's shell_lib_tests (`bash "$t" || rc=1`), so the gate would
# go green having asserted nothing.
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: swift-suite_test — $1 not found" >&2; exit 1; }; }
need grep
need git
# The domain half of the witness (#1688) reads through defaults(1). Required
# rather than skipped-around: swift-suite.sh is macOS-only by construction (the
# `script -q "$log"` pty spelling, `swift test`), so a host without `defaults`
# cannot grade that half at all — and a gate that reports PASS having asserted
# nothing is the failure mode this whole file exists to remove.
need defaults

. tools/lib/swift-suite.sh
# The reap poll below is the shared one (#1627); tools/lib/await-gone_test.sh
# grades it, and its header carries the rules this file used to state inline.
. tools/lib/await-gone.sh

DATA=tools/lib/testdata/swift-suite
rc=0
pass() { echo "  ok   — $1"; }
fail() { echo "  FAIL — $1" >&2; rc=1; }

# The corpus must actually contain what it claims. A fixture tree that quietly
# stopped carrying its own cases reads as a pass.
for f in clean aborted hung zero-tests control-bytes bundle-failed; do
  [[ -s "$DATA/$f.log" ]] || fail "fixture $DATA/$f.log missing or empty"
  # Tracked, not merely present. The repo-root .gitignore carries a blanket
  # `*.log`, so these fixtures exist on the author's disk and reach nobody
  # else's — a corpus that silently stops containing its own cases. Caught
  # exactly that way; testdata/swift-suite/.gitignore is the fix.
  git ls-files --error-unmatch "$DATA/$f.log" >/dev/null 2>&1 \
    || fail "fixture $DATA/$f.log is not tracked by git — see $DATA/.gitignore"
done
grep -aq 'unexpected signal code 6' "$DATA/aborted.log" || fail "aborted.log no longer carries the signal-6 line"
grep -aqE 'Executed [1-9][0-9]* test' "$DATA/aborted.log" || \
  fail "aborted.log must still carry per-suite aggregates — that is what makes it a trap"
grep -aqE 'Executed [1-9][0-9]* test' "$DATA/hung.log" && \
  fail "hung.log unexpectedly carries an aggregate"
LC_ALL=C grep -q $'\000' "$DATA/control-bytes.log" || \
  fail "control-bytes.log no longer contains a NUL byte — the -a case is vacuous without one"

echo "== swift_suite_completed =="
for f in clean control-bytes zero-tests; do
  swift_suite_completed "$DATA/$f.log" && pass "$f: bundle reported" || fail "$f: should read as completed"
done
for f in aborted hung; do
  swift_suite_completed "$DATA/$f.log" && fail "$f: must NOT read as completed" || pass "$f: truncation detected"
done

echo "== swift_suite_ran_tests =="
swift_suite_ran_tests "$DATA/clean.log" && pass "clean: ran tests" || fail "clean: should have run tests"
swift_suite_ran_tests "$DATA/zero-tests.log" && fail "zero-tests: must not count as having run" || pass "zero-tests: vacuous run detected"

echo "== swift_suite_verdict =="
verdict() { swift_suite_verdict "$1" "$DATA/$2.log" >/dev/null 2>&1; echo $?; }

[[ "$(verdict 0 clean)" == 0 ]] && pass "exit 0 + complete log → pass (vacuity guard)" \
  || fail "a healthy run must pass, else every other case here is meaningless"
[[ "$(verdict 1 aborted)" == 1 ]] && pass "exit 1 + aborted log → fail" || fail "aborted run must fail"
[[ "$(verdict 124 hung)" == 1 ]] && pass "exit 124 + hung log → fail" || fail "hung run must fail"
# The decisive one: the exit code says success and the run was still truncated.
# This is the case #1523 is about, and the only check that catches it is the
# completeness one — an exit-code gate passes it.
[[ "$(verdict 0 hung)" == 1 ]] && pass "exit 0 + TRUNCATED log → fail (exit code alone would pass)" \
  || fail "a truncated run with exit 0 must fail — this is the whole point"
[[ "$(verdict 0 zero-tests)" == 1 ]] && pass "exit 0 + 0 tests → fail" || fail "a run that executed nothing must fail"
# The ugrep case: on this repo's developer machines `grep` is ugrep, which
# classifies a NUL-bearing stream as binary and matches NOTHING without -a. A
# verdict built on a bare grep reports this complete run as truncated.
[[ "$(verdict 0 control-bytes)" == 0 ]] && pass "control bytes: complete run still reads as complete" \
  || fail "control-byte log misread — swift_suite_* lost its -a"
# The bundle's own verdict is read independently of the exit code, so a
# script(1) that stopped propagating the child's status cannot turn a failing
# suite into a pass.
[[ "$(verdict 0 bundle-failed)" == 1 ]] && pass "exit 0 + bundle reported FAILED → fail" \
  || fail "a bundle that reported FAILED must fail even at exit 0"
# A non-numeric exit code must be refused, not silently compared as 0.
swift_suite_verdict abc "$DATA/clean.log" >/dev/null 2>&1 \
  && fail "a non-numeric exit code must be refused" || pass "non-numeric exit code → fail"
swift_suite_verdict 0 "$DATA/nope.log" >/dev/null 2>&1 && fail "a missing log must fail" || pass "missing log → fail"
swift_suite_verdict "" "" >/dev/null 2>&1 && fail "missing args must fail" || pass "missing args → fail"
# An empty log is "never started", not "truncated" — generated rather than
# committed because the corpus guard above requires every fixture to be
# non-empty, which is the property this one case has to violate.
empty_log=$(mktemp -t swift-suite-empty) && : > "$empty_log"
swift_suite_verdict 0 "$empty_log" >/dev/null 2>&1 && fail "an empty log must fail" || pass "empty log → fail"
# Captured rather than piped: `set -o pipefail` is on, and swift_suite_verdict
# returns 1 here by design, so a pipeline would report the grep as failed no
# matter what it matched.
empty_msg=$(swift_suite_verdict 0 "$empty_log" 2>&1 || true)
case "$empty_msg" in
  *"never started"*) pass "empty log is diagnosed as never-started, not as truncated" ;;
  *) fail "empty log should be diagnosed distinctly from truncation; got: $empty_msg" ;;
esac
# ...and an empty log at exit 124 is a HANG that printed nothing, not a run
# that never started. Getting this backwards points the reader at the pty and
# the toolchain when the process was alive the whole time.
hang_msg=$(swift_suite_verdict 124 "$empty_log" 2>&1 || true)
case "$hang_msg" in
  *HUNG*)          pass "empty log at exit 124 is diagnosed as a hang" ;;
  *)               fail "empty log at 124 should read as a hang; got: $hang_msg" ;;
esac
case "$hang_msg" in
  *"never started"*) fail "a hang must not be reported as never-started" ;;
  *)                 pass "a hang is not mislabelled never-started" ;;
esac
rm -f "$empty_log"

echo "== SWIFT_SUITE_TIMEOUT default is reachable =="
# #1530. Every diagnosis in this file is unreachable if the bound outlives the
# caller waiting for it: at the old default of 600s an automated caller's Bash
# tool call — also 600s — was killed at the same instant the gate would have
# started speaking, so the HUNG branch could never print for the caller that
# most needs it. The gate runs `swift build` first, so what has to fit inside
# the pre-push budget is the bound PLUS a cold build.
#
# Read from a subshell with the variable unset, so this measures the DEFAULT
# and not whatever the surrounding run exported.
default_timeout=$(unset SWIFT_SUITE_TIMEOUT; . tools/lib/swift-suite.sh; echo "$SWIFT_SUITE_TIMEOUT")
[[ "$default_timeout" =~ ^[0-9]+$ ]] \
  && pass "default timeout is numeric ($default_timeout s)" \
  || fail "default timeout is not a number: '$default_timeout'"
if (( default_timeout + SWIFT_SUITE_COLD_BUILD_SECONDS < SWIFT_SUITE_MIN_HEADROOM )); then
  pass "default ${default_timeout}s + ${SWIFT_SUITE_COLD_BUILD_SECONDS}s cold build fits in ${SWIFT_SUITE_MIN_HEADROOM}s"
else
  fail "default ${default_timeout}s + ${SWIFT_SUITE_COLD_BUILD_SECONDS}s cold build does NOT fit in ${SWIFT_SUITE_MIN_HEADROOM}s — the HUNG diagnosis cannot print for a bounded caller"
fi

echo "== swift_suite_last_test =="
grep -aq 'testRoleOrchestratorRow' <<<"$(swift_suite_last_test "$DATA/hung.log")" \
  && pass "names the test a hung run stopped in" || fail "should name the last started test"

echo "== swift_suite_run =="
if [[ "$(uname -s)" != "Darwin" ]]; then
  # Announced, never silent: swift_suite_run wraps BSD script(1), whose
  # argument order differs on Linux, and the only caller is a Darwin-guarded
  # gate. Saying so is the difference between "out of scope here" and "untested".
  echo "  SKIP — swift_suite_run needs BSD script(1); this host is $(uname -s). Covered on macOS."
else
  need script
  # Precondition, checked rather than assumed: every assertion below runs a
  # command through a pty, so a host that cannot allocate one fails all of them
  # and reads as a defect in the lib rather than as an environment problem.
  # Note the `< /dev/null`: script(1) tcgetattr's its own stdin and fails when
  # that is a socket or pipe, which is what a CI step and an agent session both
  # hand it. That is the same redirect swift_suite_run makes, so this really is
  # checking the configuration the lib uses. Retried once, then a loud failure —
  # never a silent skip.
  pty_ok=0
  for _ in 1 2; do
    if script -q /dev/null true < /dev/null >/dev/null 2>&1; then pty_ok=1; break; fi
    sleep 1
  done
  [[ "$pty_ok" -eq 1 ]] || fail "cannot allocate a pty on this host (script -q /dev/null true fails) — swift_suite_run is untested"

  log=$(mktemp -t swift-suite-test) || fail "mktemp failed"

  swift_suite_run "$log" bash -c 'exit 0' >/dev/null 2>&1
  [[ $? -eq 0 ]] && pass "returns 0 for a passing command" || fail "should have returned 0"

  swift_suite_run "$log" bash -c 'exit 3' >/dev/null 2>&1
  [[ $? -eq 3 ]] && pass "propagates a non-zero exit status" || fail "should have returned 3"

  swift_suite_run "$log" bash -c 'echo marker-line' >/dev/null 2>&1
  grep -aq 'marker-line' "$log" && pass "captures output to the log" || fail "log should carry the output"

  # A hang must be killed within the timeout AND take its grandchildren with
  # it: `swift test` forks the process that actually hangs, so a kill that
  # reaches only the wrapper is a timeout that does not stop anything.
  #
  # The fixture has to occupy `xctest`'s ACTUAL position, and two details of
  # that are load-bearing — an earlier version of this test had neither and
  # passed against a wrapper-only kill, i.e. against no mechanism at all:
  #
  #   `set -m`  puts the grandchild in its OWN process group, as SwiftPM's
  #             xctest is. Sharing the inner shell's group instead means the
  #             pty hangup reaps it and the assertion measures SIGHUP.
  #   silence   a hung process writes nothing. A chatty one dies of SIGPIPE
  #             when the pty master closes, which again is not the kill.
  #
  # script(1) calls login_tty, so everything below it is in a different SESSION
  # from this shell — which is exactly why a negative-PID kill on the wrapper's
  # process group cannot reach it.
  export SWIFT_SUITE_GRANDCHILD_PIDFILE
  SWIFT_SUITE_GRANDCHILD_PIDFILE=$(mktemp -t swift-suite-gc)
  # The grandchild's own lifetime and the deadline its reap is polled to below
  # are declared as a pair, and the relation between them is checked rather
  # than assumed (#1619). That check used to be an inline `(( ))` here and is
  # now await_gone_bound, because the sibling fixture in gate-budget_test.sh
  # had no such wall at all and inheriting one from a comment in this file was
  # what #1627 found had not happened. The reasoning moved with it, into
  # tools/lib/await-gone.sh's header; what stays here is the pair itself.
  gc_sleep=300
  reap_deadline=15
  await_gone_bound "$reap_deadline" "$gc_sleep" "the grandchild's own lifetime" \
    || fail "the reap deadline (${reap_deadline}s) is not an order of magnitude under the grandchild's own lifetime (${gc_sleep}s) — at that ratio a natural exit starts reading as a reap"
  start=$(date +%s)
  SWIFT_SUITE_TIMEOUT=2 swift_suite_run "$log" \
    bash -c 'set -m; sleep '"$gc_sleep"' & echo $! > "$SWIFT_SUITE_GRANDCHILD_PIDFILE"; wait' >/dev/null 2>&1
  hang_rc=$?
  elapsed=$(( $(date +%s) - start ))
  [[ "$hang_rc" -eq 124 ]] && pass "a hanging command returns 124" || fail "hang should return 124, got $hang_rc"
  (( elapsed < 30 )) && pass "killed within the timeout (${elapsed}s)" || fail "took ${elapsed}s to give up"

  gc=$(cat "$SWIFT_SUITE_GRANDCHILD_PIDFILE" 2>/dev/null)
  if [[ -n "$gc" ]]; then
    # Polled, not slept (#1619) — through the shared poll, which is where both
    # of that decision's rules now live rather than in this comment: the first
    # look happens with nothing in front of it, and a predicate reports whether
    # it was ABLE to look separately from what it saw.
    #
    # What this predicate contributes is the ORDER. `kill -0` is a shell
    # BUILTIN and cannot fail to run, so it alone decides; `ps` runs only after
    # it has already said "still there", and only to say WHAT state that is. A
    # missing or broken `ps` therefore costs a description, never a verdict —
    # invert those two and nothing would distinguish a reaped process from a
    # host with no `ps` on it.
    #
    # The residual failure mode #1619 names — the pid lingering as an unreaped
    # ZOMBIE, which `kill -0` cannot tell from a live process — is not
    # representable here, and a longer deadline would not have fixed it if it
    # were. Measured: the grandchild's parent is the inner `bash -c`, which is
    # itself in the victim list, and an orphaned zombie is reparented to launchd
    # and reaped before the first look (0 polls). A zombie needs a LIVE parent
    # that never waits, and this fixture has none. If one ever appeared anyway,
    # the failure line below carries `Z <defunct>` and says so itself.
    # shellcheck disable=SC2034  # AWAIT_GONE_LOOKED / AWAIT_GONE_ALIVE are this
    # predicate's whole OUTPUT, read by await-gone.sh after every call (its
    # `case` at 260-269 and its comparison at 271) — reporting through variables
    # rather than stdout is that library's documented seam, so an "unused"
    # verdict here is shellcheck not following the source.
    grandchild_gone() {
      AWAIT_GONE_LOOKED=1
      AWAIT_GONE_ALIVE=""
      kill -0 "$gc" 2>/dev/null || return 0
      local psrow gc_stat gc_cmd
      psrow=$(ps -o stat=,command= -p "$gc" 2>/dev/null)
      if [[ -n "$psrow" ]]; then
        read -r gc_stat gc_cmd <<< "$psrow"
        AWAIT_GONE_ALIVE="state $gc_stat, command ${gc_cmd:0:60}"
      else
        AWAIT_GONE_ALIVE="visible to kill -0, but ps prints no row for it"
      fi
      return 0
    }
    await_gone "$reap_deadline" "$gc_sleep" grandchild_gone "the grandchild's own lifetime"
    case $? in
      0)
        # Printed rather than described in a comment: measured over 50 runs (25
        # idle, 25 at load average ~55 on 10 cores) this was always look 1 at 0s,
        # and a reap that started taking seconds would show up here instead of in
        # a doc comment nothing re-derives (#1572).
        pass "the whole process tree was reaped, not just the wrapper (gone on look $AWAIT_GONE_LOOKS, after ${AWAIT_GONE_ELAPSED}s)" ;;
      1)
        kill -9 "$gc" 2>/dev/null   # don't leak it out of the test either way
        fail "grandchild $gc survived the timeout kill — the process tree was not reaped (still there after ${AWAIT_GONE_ELAPSED}s / $AWAIT_GONE_LOOKS looks; last seen: $AWAIT_GONE_LAST)" ;;
      *)
        kill -9 "$gc" 2>/dev/null
        fail "the reap had to be observable at all: $AWAIT_GONE_REASON" ;;
    esac
  else
    fail "grandchild never recorded its pid; the kill assertion did not run"
  fi
  rm -f "$log" "$SWIFT_SUITE_GRANDCHILD_PIDFILE"

  # -------------------------------------------------------------------------
  # ...and all of that has to hold under the CALLER's `-e` (#1633).
  #
  # swift_suite_run is SOURCED, so it runs with whatever shell options its
  # caller happens to have, and its post-timeout sequence issues commands that
  # are EXPECTED to fail: after SIGTERM plus the 2s grace the victims are
  # already gone, so `kill -KILL` exits non-zero and `wait` reports the signal.
  # Under `-e` the shell dies on the first of those — before `return 124` — and
  # 124 is the single value swift_suite_verdict's entire hang diagnosis keys on.
  #
  # Two assertions in two DIFFERENT calling shapes, because bash's
  # errexit-context rule makes each one blind to the other's defect:
  #
  #   the 124   is read in a BARE statement position, the shape this file's
  #             header documents. Called from a `||` or an `if`, bash ignores
  #             -e for the whole function body, so the hazard cannot fire there
  #             and the assertion would pass against the unfixed lib.
  #   the leak  is read where a line after the call still runs, which under -e
  #             a bare 124 does not — the caller aborts on it (#1629, fixed on
  #             the caller side). A `||` position still EXECUTES any `set` the
  #             body performs, so that is exactly where a library which turned
  #             -e off and forgot to restore it becomes visible.
  echo "== swift_suite_run under the caller's \`-e\` (#1633) =="

  # `bash --noprofile --norc -e -o pipefail` is GitHub's own `shell: bash`
  # invocation, the same one calling_shape uses below. Everything the inner
  # shell needs arrives through the environment, so the heredocs are QUOTED and
  # carry no escaping to get wrong.
  e_log=$(mktemp -t swift-suite-e-log)
  e_pidfile=$(mktemp -t swift-suite-e-gc)
  e_opts_before=$(mktemp -t swift-suite-e-opts-before)
  e_opts_after=$(mktemp -t swift-suite-e-opts-after)
  export SWIFT_SUITE_E_LOG="$e_log" SWIFT_SUITE_E_PIDFILE="$e_pidfile" \
         SWIFT_SUITE_E_SLEEP="$gc_sleep" \
         SWIFT_SUITE_E_OPTS_BEFORE="$e_opts_before" SWIFT_SUITE_E_OPTS_AFTER="$e_opts_after"

  # The hang, driven exactly as the header documents it. Its return value is
  # read as the inner shell's EXIT STATUS, and that is the only place it can be
  # read: a correct 124 aborts the caller right there, so there is no line
  # after the call to print it from. errexit exits with the status of the
  # command that tripped it, so the inner shell's status IS what the function
  # returned — 124 once the timeout path runs to its end, and otherwise
  # whatever aborted it first (measured: 1 at `kill -KILL`, 143 at `wait`).
  errexit_hang_probe() {
    bash --noprofile --norc -e -o pipefail /dev/stdin 2>&1 <<'PROBE'
set -uo pipefail
. tools/lib/swift-suite.sh
SWIFT_SUITE_TIMEOUT=2 swift_suite_run "$SWIFT_SUITE_E_LOG" \
  bash -c 'set -m; sleep "$SWIFT_SUITE_E_SLEEP" & echo $! > "$SWIFT_SUITE_E_PIDFILE"; wait'
PROBE
  }
  e_hang_out=$(errexit_hang_probe); e_hang_rc=$?

  # A verification that could not run must not read as one that found nothing:
  # an inner shell that died before reaching the timeout path (a bad cwd, a
  # source that failed) exits 1, which is indistinguishable from the defect.
  # The fixture recording its pid is the proof that the path was reached.
  [[ -s "$e_pidfile" ]] \
    && pass "the -e probe reached the timeout path (its fixture recorded a pid)" \
    || fail "the -e probe never launched its fixture, so the assertion below measured something else; it printed: $e_hang_out"

  [[ "$e_hang_rc" -eq 124 ]] \
    && pass "a hanging command returns 124 under the caller's -e too" \
    || fail "under \`bash --noprofile --norc -e -o pipefail\` a hang came back $e_hang_rc, not 124 — the post-timeout kill sequence aborted the shell before \`return 124\`; it printed: $e_hang_out"

  e_gc=$(cat "$e_pidfile" 2>/dev/null)
  [[ -n "$e_gc" ]] && kill -9 "$e_gc" 2>/dev/null   # don't leak it out of a red run
  : > "$e_pidfile"

  # The other direction. Whatever swift_suite_run does about -e, it must not
  # pay for it by leaving the caller's options changed: a library that turns
  # errexit off and forgets to restore it is invisible for exactly the same
  # reason as the defect above, and does more damage.
  #
  # `set +o` REDIRECTED TO A FILE is the probe, and the spelling is
  # load-bearing rather than a style choice. `$(set +o)` runs in a command
  # substitution, and bash 3.2 — which is what /bin/bash is on macOS — reports
  # errexit and nounset as OFF inside one no matter what the parent has
  # (measured), so a probe built that way is byte-identical before and after
  # and can never see an errexit leak. `set` is a builtin, so redirecting it
  # does not fork. (`$-` is fork-free too, but has no flag character for
  # pipefail; the dump covers every `set -o` option there is.)
  leak_out=$(bash --noprofile --norc -e -o pipefail /dev/stdin 2>&1 <<'PROBE'
set -uo pipefail
. tools/lib/swift-suite.sh
set +o > "$SWIFT_SUITE_E_OPTS_BEFORE"
leak_rc=0
SWIFT_SUITE_TIMEOUT=2 swift_suite_run "$SWIFT_SUITE_E_LOG" \
  bash -c 'set -m; sleep "$SWIFT_SUITE_E_SLEEP" & echo $! > "$SWIFT_SUITE_E_PIDFILE"; wait' || leak_rc=$?
set +o > "$SWIFT_SUITE_E_OPTS_AFTER"
echo "leak probe: swift_suite_run returned $leak_rc"
PROBE
)
  if [[ ! -s "$e_opts_before" || ! -s "$e_opts_after" ]]; then
    fail "the option-leak probe recorded no before/after option dump — it could not run; it printed: $leak_out"
  elif diff "$e_opts_before" "$e_opts_after" >/dev/null 2>&1; then
    pass "the caller's shell options are unchanged across the call"
  else
    fail "swift_suite_run LEAKED a shell option change back to its caller:
$(diff "$e_opts_before" "$e_opts_after" | sed 's/^/    /')"
  fi

  e_gc=$(cat "$e_pidfile" 2>/dev/null)
  [[ -n "$e_gc" ]] && kill -9 "$e_gc" 2>/dev/null
  rm -f "$e_log" "$e_pidfile" "$e_opts_before" "$e_opts_after"
fi

# ---------------------------------------------------------------------------
# The CALLING shape, under the shell GitHub actually runs steps with (#1629).
#
# Everything above tests swift_suite_verdict's JUDGEMENT. The two cases below
# test whether it gets to speak at all — a property of the caller, and one that
# was false in CI for the whole of macos-swift.yml's life. GitHub invokes
# `shell: bash` as `bash --noprofile --norc -e -o pipefail {0}`, so `-e` is
# ALREADY on, the step's own `set -uo pipefail` does not clear it, and the
# failing subshell aborted the step before `rc=$?` could run. A hang and an
# ordinary assertion failure therefore printed the same thing —
# `Process completed with exit code 1` — which is the exact ambiguity this
# whole file exists to remove.
#
# Deliberately NOT a general workflow linter, and the scope is the honest part.
# Measured against this repo's three occurrences of the hazard, a check keyed
# on `$?` would have caught two: the third (a `for` loop over every installed
# Xcode that died on its second iteration) captures no `$?` anywhere, and
# neither does a cleanup line after a command allowed to fail. The majority of
# the hazard has no mechanical signature, so a linter's green would claim
# coverage it does not have. This is a lock on the ONE call site that exists.
echo "== the calling shape under GitHub's \`shell: bash\` (#1629) =="

# macos-swift.yml's step reduced to its decisive lines, pointed at a committed
# fixture so the real verdict function is what does or does not speak.
calling_shape() {
  local guard=""
  [[ "$1" == guarded ]] && guard="set +e"
  bash --noprofile --norc -e -o pipefail /dev/stdin 2>&1 <<EOF
$guard
set -uo pipefail
. tools/lib/swift-suite.sh
( exit 124 )
rc=\$?
swift_suite_verdict "\$rc" "$DATA/hung.log"
EOF
}

# Captured into a variable rather than piped into grep, and that is not style.
# This file runs under `set -o pipefail`, and `calling_shape` legitimately exits
# non-zero (the verdict returns 1 for a hang) — so `calling_shape … | grep -q`
# reports NOMATCH even when grep matched, because pipefail hands back the
# left-hand status. Caught exactly that way while writing this, which is the
# same shell-option-you-cannot-see family as the defect under test.
bare_out=$(calling_shape bare)
guarded_out=$(calling_shape guarded)

# The vacuity guard, and it is the load-bearing half of the pair: if bash (or a
# future runner spelling) ever stopped aborting here, the `set +e` pinned below
# would be protecting nothing and the guarded case would pass for the wrong
# reason. Absence of the hazard and absence of the check must not look alike.
if grep -aq 'HUNG' <<<"$bare_out"; then
  fail "bare shape: the verdict spoke under -e — the hazard this pins is gone, so re-derive the fix rather than trusting it"
else
  pass "bare shape: -e swallows the verdict before rc=\$? runs (the defect, still real)"
fi

if grep -aq 'HUNG: no exit within' <<<"$guarded_out"; then
  pass "guarded shape: \`set +e\` lets swift_suite_verdict diagnose the hang"
else
  fail "guarded shape: \`set +e\` did not restore the verdict; it printed:
$guarded_out"
fi

# ...and the workflow actually carries that line, in EVERY step that reads `$?`.
#
# `|| rc=$?` is accepted alongside `set +e` because it is the other spelling
# that keeps the code; `|| true` is deliberately NOT accepted, because it lets
# the capture run but leaves `$?` holding `true`'s status, silently reporting
# every failing run as 0. Measured all three ways.
WF=.github/workflows/macos-swift.yml
if [[ ! -f "$WF" ]]; then
  fail "$WF not found — the call-site check could not run"
else
  shape=$(awk '
    function flush() {
      if (inblock && cap) {
        seen++
        if (!guard) { printf "  offending run: block at %s:%d\n", FILENAME, blockline; bad++ }
      }
      inblock=0; cap=0; guard=0
    }
    {
      match($0, /^ */); ind = RLENGTH
      if (inblock && $0 !~ /^[[:space:]]*$/ && ind <= runind) flush()
      if (!inblock && $0 ~ /^[[:space:]]*run:[[:space:]]*\|/) {
        inblock=1; runind=ind; blockline=NR; next
      }
      if (inblock) {
        stripped = $0; sub(/^[[:space:]]*/, "", stripped)
        if (stripped ~ /^#/) next
        if (stripped ~ /^set \+e([[:space:]]|$)/) guard=1
        # An assignment from $? that is NOT the right-hand side of a `||`.
        if (stripped ~ /[A-Za-z_][A-Za-z0-9_]*=\$\?/ &&
            stripped !~ /\|\|[[:space:]]*[A-Za-z_][A-Za-z0-9_]*=\$\?/) cap=1
      }
    }
    END { flush(); printf "SEEN %d\nBAD %d\n", seen+0, bad+0 }
  ' "$WF")
  seen_caps=$(sed -n 's/^SEEN //p' <<<"$shape")
  bad_caps=$(sed -n 's/^BAD //p' <<<"$shape")

  # Vacuity guard: a parse that stopped finding the blocks reads exactly like a
  # workflow with no hazard in it. Two is what the file carries today
  # (swift-test and swift-snapshot-evidence); a THIRD is fine, zero or one is
  # the check having gone blind.
  if [[ "${seen_caps:-0}" -lt 2 ]]; then
    fail "found only ${seen_caps:-0} run: block(s) capturing \$? in $WF — expected at least 2; the scan has gone blind, not the workflow clean"
  else
    pass "scan reads $WF: $seen_caps run: block(s) capture \$?"
    if [[ "${bad_caps:-1}" -eq 0 ]]; then
      pass "every one of them disarms -e first (\`set +e\`) — swift_suite_verdict can run"
    else
      fail "$bad_caps run: block(s) read \$? under GitHub's -e, so the capture is unreachable:
$(grep -a 'offending run: block' <<<"$shape")"
    fi
  fi
fi

echo "== real-home witness (#1669, #1670) =="
# Every case here runs against a FIXTURE home under $TMPDIR, never the real
# one. That is not politeness: planting a file in the developer's home to prove
# a guard against planting files in the developer's home would reproduce the
# incident this guard exists for. `SWIFT_SUITE_WITNESS_HOME` exists for exactly
# this caller and for no other.
#
# The `want 0` rows carry as much of the value as the rest: a witness that
# reported unconditionally would satisfy every mutation below and read as
# excellent coverage.

# _witness_home — a fixture home shaped like a real one: Preferences present
# and non-empty (so the vacuity guard is satisfied), Sounds absent (so the
# "the run created it" case is reachable).
_witness_home() {
  local home
  home=$(mktemp -d -t swift-suite-witness-home) || return 1
  mkdir -p "$home/Library/Preferences" || return 1
  printf 'x' > "$home/Library/Preferences/com.example.settled.plist" || return 1
  printf '%s\n' "$home"
}

# _witness_scrub <dir> — remove a directory THIS FILE created, and refuse
# anything else. The refusal is the point: it is a one-line reproduction of the
# rule that a delete path must never be able to address a directory it did not
# create.
_witness_scrub() {
  case "$1" in
    "${TMPDIR:-/tmp}"swift-suite-witness-*|/tmp/swift-suite-witness-*|/var/folders/*/swift-suite-witness-*)
      rm -rf "$1" ;;
    *) echo "  refusing to remove '$1' — not a fixture this test created" >&2; return 1 ;;
  esac
}

DOMAIN_STUB_CMD="$REPO_ROOT/tools/lib/testdata/swift-suite/defaults-stub.sh"
DOMAIN_SEED="$REPO_ROOT/tools/lib/testdata/swift-suite/seed-domains.sh"
[[ -x "$DOMAIN_STUB_CMD" ]] || fail "the committed defaults stub is missing or not executable: $DOMAIN_STUB_CMD"
[[ -x "$DOMAIN_SEED" ]] || fail "the committed domain seeder is missing or not executable: $DOMAIN_SEED"

# Every body below comes from the ONE committed generator, baseline and
# mutations alike — a second copy of the export shape would make a formatting
# difference read as "every key changed", i.e. it would report the fixture
# rather than the defect.
_domain_stub() { "$DOMAIN_SEED" "$1"; }

# _witness_case <name> <want-rc> <mutation-fn> [expected-substring]
#
# The domain half is pointed at the committed stub with a baseline that does not
# move, so these rows grade the DIRECTORY half alone. Left on the real reader
# they would ride on whatever the developer's live `io.irrlicht.app` did during
# the window, and a row asserting rc 0 would be a coin flip.
_witness_case() {
  local name="$1" want="$2" mutate="$3" needle="${4:-}" home state stub out got
  home=$(_witness_home) || { fail "$name: could not build the fixture home"; return; }
  state=$(mktemp -d -t swift-suite-witness-state) || { fail "$name: no state dir"; return; }
  stub=$(mktemp -d -t swift-suite-witness-stub) || { fail "$name: no stub dir"; return; }
  _domain_stub "$stub"
  export SWIFT_SUITE_STUB_DIR="$stub"
  SWIFT_SUITE_WITNESS_DEFAULTS="$DOMAIN_STUB_CMD"

  SWIFT_SUITE_WITNESS_HOME="$home" swift_suite_witness_before "$state"
  "$mutate" "$home"
  out=$(SWIFT_SUITE_WITNESS_HOME="$home" swift_suite_witness_verdict "$state" 2>&1)
  got=$?
  unset SWIFT_SUITE_WITNESS_DEFAULTS SWIFT_SUITE_STUB_DIR
  _witness_scrub "$stub"

  if [[ "$got" == "$want" ]]; then
    pass "$name → rc $got"
  else
    fail "$name: expected rc $want, got $got; output: $out"
  fi
  if [[ -n "$needle" ]]; then
    case "$out" in
      *"$needle"*) pass "$name: names '$needle'" ;;
      *) fail "$name: output does not name '$needle'; got: $out" ;;
    esac
  fi
  chmod -R u+rwX "$home" 2>/dev/null
  _witness_scrub "$home"
  _witness_scrub "$state"
}

_witness_noop() { :; }
_witness_plant() { printf 'leak' > "$1/Library/Preferences/com.irrlicht.leaked-by-a-test.plist"; }
_witness_remove_entry() { rm -f "$1/Library/Preferences/com.example.settled.plist"; }
_witness_create_sounds() { mkdir -p "$1/Library/Sounds"; }
_witness_install_sound() { mkdir -p "$1/Library/Sounds"; printf 'a' > "$1/Library/Sounds/IrrlichtCustom-ready.aiff"; }
_witness_remove_dir() { rm -rf "$1/Library/Preferences"; }
_witness_unreadable() { chmod 000 "$1/Library/Preferences"; }
_witness_empty_home() { rm -rf "$1/Library"; }

# The vacuity guard. Without it, every row below is satisfied by a witness that
# always fails.
_witness_case "a run that changed nothing passes" 0 _witness_noop "no new entries"
# #1661's shape: a file appears in ~/Library/Preferences.
_witness_case "a planted preference file is caught" 1 _witness_plant "com.irrlicht.leaked-by-a-test.plist"
# #1670's shape, both halves.
_witness_case "creating ~/Library/Sounds is caught" 1 _witness_create_sounds "CREATED"
_witness_case "an installed sound is caught" 1 _witness_install_sound "IrrlichtCustom-ready.aiff"
# The direction nothing in this repo is allowed to move in at all.
_witness_case "a removed entry is caught" 1 _witness_remove_entry "REMOVED"
_witness_case "a removed watched directory is caught" 1 _witness_remove_dir "gone now"
# "Could not look" and "found nothing" must not print the same thing. Both of
# these would be a clean report from a witness that simply returned early.
_witness_case "an unreadable watched directory fails loudly" 1 _witness_unreadable "unwitnessed"
_witness_case "a home with nothing to watch fails loudly" 1 _witness_empty_home "not one watched directory"

# A verdict with no `before` snapshot is the same class: the run was not
# witnessed, and saying nothing would mean "nothing was measured".
_no_before=$(mktemp -d -t swift-suite-witness-state)
_out=$(swift_suite_witness_verdict "$_no_before" 2>&1) && \
  fail "a verdict with no before-snapshot must fail" || pass "no before-snapshot → fail"
case "$_out" in
  *"NOT witnessed"*) pass "an unwitnessed run says so" ;;
  *) fail "an unwitnessed run must say so; got: $_out" ;;
esac
_witness_scrub "$_no_before"
swift_suite_witness_verdict "" >/dev/null 2>&1 && fail "missing statedir must fail" || pass "missing statedir → fail"

# The witness reads the PASSWORD DATABASE, not $HOME. A witness that followed
# $HOME would watch an empty temp directory and report clean forever — and
# moving $HOME is one of the things a future fix in this area might do.
_real_home=$(swift_suite_witness_home)
_moved_home=$(HOME=/tmp/definitely-not-the-home swift_suite_witness_home)
[[ -n "$_real_home" && "$_real_home" == "$_moved_home" ]] \
  && pass "swift_suite_witness_home ignores \$HOME ($_real_home)" \
  || fail "swift_suite_witness_home followed \$HOME: '$_real_home' vs '$_moved_home'"
[[ -d "$_real_home" ]] && pass "the home it reads is a directory" \
  || fail "swift_suite_witness_home returned '$_real_home', which is not a directory"

# The watched set is asserted rather than left implicit: it is the whole scope
# of the guard, and silently shrinking it to nothing is indistinguishable from
# a guard that finds nothing.
[[ "${#SWIFT_SUITE_WITNESSED_DIRS[@]}" -ge 2 ]] \
  && pass "watching ${#SWIFT_SUITE_WITNESSED_DIRS[@]} directories: ${SWIFT_SUITE_WITNESSED_DIRS[*]}" \
  || fail "the watched set has shrunk to ${#SWIFT_SUITE_WITNESSED_DIRS[@]} — the guard covers almost nothing"
[[ "${#SWIFT_SUITE_WITNESSED_DOMAINS[@]}" -ge 2 ]] \
  && pass "watching ${#SWIFT_SUITE_WITNESSED_DOMAINS[@]} domains: ${SWIFT_SUITE_WITNESSED_DOMAINS[*]}" \
  || fail "the watched domain set has shrunk to ${#SWIFT_SUITE_WITNESSED_DOMAINS[@]} — the guard covers almost nothing"

echo "== domain witness (#1688) =="
# Every case here answers through the COMMITTED stub reader, never through the
# real defaults(1), and the reason is the same one that keeps the directory
# arms on a fixture home: the only way to drive an added key, a removed key or a
# changed value against a real domain is to `defaults write` the developer's
# machine, which is #1661's incident rather than a test of it. Nothing below has
# a write path over any real domain.
#
# What the stub cannot pin — that a real `defaults export` answers a plist for a
# live domain and an empty dict for one that does not exist — is pinned at the
# end of this section, read-only, against the real binary.

# _domain_case <name> <want-rc> <mutation-fn> [expected-substring] [baseline-fn]
#
# <mutation-fn> runs BETWEEN the two snapshots — it is what the run did.
# <baseline-fn> runs BEFORE the first one and is how a case states the machine
# it is on: a domain that already holds the key, or one that holds nothing at
# all. Both are needed, because "the run emptied a domain" and "the domain was
# empty on both sides" are the same after-state and opposite verdicts.
#
# The fixture home is held constant, so a failure here can only come from the
# domain half. That is the counterpart to _witness_case holding the domains
# constant, and it is what makes the two halves' evidence separable.
_domain_case() {
  local name="$1" want="$2" mutate="$3" needle="${4:-}" baseline="${5:-}" home state stub out got
  home=$(_witness_home) || { fail "$name: could not build the fixture home"; return; }
  state=$(mktemp -d -t swift-suite-witness-state) || { fail "$name: no state dir"; return; }
  stub=$(mktemp -d -t swift-suite-witness-stub) || { fail "$name: no stub dir"; return; }
  _domain_stub "$stub"
  [[ -z "$baseline" ]] || "$baseline" "$stub"
  export SWIFT_SUITE_STUB_DIR="$stub"
  SWIFT_SUITE_WITNESS_DEFAULTS="$DOMAIN_STUB_CMD"

  SWIFT_SUITE_WITNESS_HOME="$home" swift_suite_witness_before "$state"
  "$mutate" "$stub"
  out=$(SWIFT_SUITE_WITNESS_HOME="$home" swift_suite_witness_verdict "$state" 2>&1)
  got=$?
  unset SWIFT_SUITE_WITNESS_DEFAULTS SWIFT_SUITE_STUB_DIR

  if [[ "$got" == "$want" ]]; then
    pass "$name → rc $got"
  else
    fail "$name: expected rc $want, got $got; output: $out"
  fi
  if [[ -n "$needle" ]]; then
    case "$out" in
      *"$needle"*) pass "$name: names '$needle'" ;;
      *) fail "$name: output does not name '$needle'; got: $out" ;;
    esac
  fi
  # Every row must leave the DIRECTORY half's clean line intact. Without this a
  # domain mutation that somehow reddened the directory half would satisfy the
  # rc assertion above for the wrong reason.
  case "$out" in
    *"no new entries"*) : ;;
    *) fail "$name: the directory half should have been clean; got: $out" ;;
  esac
  _witness_scrub "$stub"
  _witness_scrub "$home"
  _witness_scrub "$state"
}

_domain_noop() { :; }
# #1672's shape, and the whole reason this half exists: a value written at a key
# that was already there. No file appears, no directory entry moves, no key set
# grows — so the directory witness and a growth-only key-set witness are both
# green on it.
_domain_change_value() { "$DOMAIN_SEED" --one "$1/com.apple.dt.xctest.tool" soundOnReady=glass soundOnContextPressure=sosumi; }
_domain_add_key()      { "$DOMAIN_SEED" --one "$1/com.apple.dt.xctest.tool" soundOnReady=funk soundOnContextPressure=sosumi soundOnWaiting=ping; }
_domain_remove_key()   { "$DOMAIN_SEED" --one "$1/com.apple.dt.xctest.tool" soundOnReady=funk; }
_domain_create()       { "$DOMAIN_SEED" --one "$1/io.irrlicht.app" notifyOnReady=1; }
_domain_empty()        { "$DOMAIN_SEED" --empty "$1/io.irrlicht.app"; }
_domain_reader_fails() { printf '1\n' > "$1/com.apple.dt.xctest.tool.rc"; }
_domain_reader_silent(){ : > "$1/com.apple.dt.xctest.tool"; }
_domain_control_dead() { : > "$1/$SWIFT_SUITE_WITNESS_CONTROL_DOMAIN"; }
# Baselines. A machine on which neither watched domain holds anything is a fresh
# CI runner or a new developer machine — legitimate, and it must NOT read as a
# failure. The control probe is what keeps that honest; a guard keyed on the
# watched domains' contents would refuse there forever.
_domain_baseline_fresh() {
  "$DOMAIN_SEED" --empty "$1/com.apple.dt.xctest.tool"
  "$DOMAIN_SEED" --empty "$1/io.irrlicht.app"
}
_domain_baseline_no_app() { "$DOMAIN_SEED" --empty "$1/io.irrlicht.app"; }

# The vacuity guard. Without it every row below is satisfied by a witness that
# always fails — and this one carries a second obligation, since a saturated
# domain and a clean one read identically and the output has to say so.
_domain_case "a run that touched no domain passes" 0 _domain_noop "key sets and values unchanged"
_domain_case "and says what that does NOT prove" 0 _domain_noop "NOT proof the run wrote nothing"
_domain_case "a fresh machine's empty domains pass" 0 _domain_noop "no keys" _domain_baseline_fresh

# The three deltas.
_domain_case "a value changed at an existing key is caught (#1672's shape)" 1 _domain_change_value "CHANGED 1 existing key"
_domain_case "  and it names the key and both values" 1 _domain_change_value "before: <string>funk</string>"
_domain_case "an added key is caught" 1 _domain_add_key "ADDED 1 key(s) to com.apple.dt.xctest.tool"
_domain_case "a removed key is caught" 1 _domain_remove_key "REMOVED 1 key(s)"

# The domain as a whole appearing or emptying.
_domain_case "a domain the run created is caught" 1 _domain_create "CREATED io.irrlicht.app" _domain_baseline_no_app
_domain_case "a domain the run emptied is caught" 1 _domain_empty "holds none now"

# "Could not look" must never print what "found nothing" prints. All three of
# these are a clean domain report from a witness that returned early.
_domain_case "a reader that fails fails loudly" 1 _domain_reader_fails "could not be read"
_domain_case "a reader that answers nothing is not a clean domain" 1 _domain_reader_silent "could not be read"
# The row above is not enough on its own, and the difference is the #1479
# lesson: with the domain PRESENT beforehand, a silent reader still returns 1 —
# as "the domain was emptied", which is the right status for the wrong reason.
# Over a domain that was already empty there is no second reason left, so this
# is the one row where treating an empty answer as a clean empty domain is a
# silent PASS rather than a mislabelled failure.
_domain_case "a silent reader over an already-empty domain is not clean either" 1 _domain_reader_silent "could not be read" _domain_baseline_fresh
_domain_case "a dead control probe fails loudly" 1 _domain_control_dead "control read of"

# A flattener that cannot RUN answers exactly like a domain holding no keys —
# empty output, status discarded by the pipeline it sits in — so "the parser is
# broken" and "the domain is empty" would otherwise be the same report on every
# domain at once. This is the second thing the control probe buys, and it is
# asserted rather than argued: the control is flattened by the same code, so a
# broken flattener drives it to ABSENT and the refusal fires. `awk` is shadowed
# by a shell function, which the verdict's command substitution inherits; it is
# unset immediately after so nothing else in this file runs under it.
awk() { return 1; }
_domain_case "a flattener that cannot run is a refusal, not an empty domain" 1 _domain_noop "control read of"
unset -f awk
command -v awk >/dev/null && pass "awk is the real one again after the shadow" \
  || fail "the awk shadow outlived its case — every assertion after it is suspect"

# A verdict with no before-snapshot must not report the domains as clean either.
_dom_no_before=$(mktemp -d -t swift-suite-witness-state)
_dom_stub=$(mktemp -d -t swift-suite-witness-stub)
_domain_stub "$_dom_stub"
export SWIFT_SUITE_STUB_DIR="$_dom_stub"
_out=$(SWIFT_SUITE_WITNESS_DEFAULTS="$DOMAIN_STUB_CMD" swift_suite_witness_verdict "$_dom_no_before" 2>&1)
case "$_out" in
  *"key sets and values unchanged"*) fail "an unwitnessed run reported the domains clean: $_out" ;;
  *) pass "an unwitnessed run does not report the domains clean" ;;
esac
unset SWIFT_SUITE_STUB_DIR
_witness_scrub "$_dom_no_before"
_witness_scrub "$_dom_stub"

# THE DISCRIMINATING ARM. The point of this whole half is that the predecessor
# was structurally blind to #1672's shape, so it is asserted directly rather
# than argued: the same run, the same fixture home, one preference value moved —
# the directory half prints its clean line and the domain half is what fails.
_disc_home=$(_witness_home)
_disc_state=$(mktemp -d -t swift-suite-witness-state)
_disc_stub=$(mktemp -d -t swift-suite-witness-stub)
_domain_stub "$_disc_stub"
export SWIFT_SUITE_STUB_DIR="$_disc_stub"
# shellcheck disable=SC2034  # read by the sourced library, not by this file:
# tools/lib/swift-suite.sh's _swift_suite_domain_state resolves it as the reader
# command (see the `${SWIFT_SUITE_WITNESS_DEFAULTS:-defaults}` there, whose
# fallback is also what makes the `unset` below safe under `set -u`).
SWIFT_SUITE_WITNESS_DEFAULTS="$DOMAIN_STUB_CMD"
SWIFT_SUITE_WITNESS_HOME="$_disc_home" swift_suite_witness_before "$_disc_state"
_domain_change_value "$_disc_stub"
_disc_out=$(SWIFT_SUITE_WITNESS_HOME="$_disc_home" swift_suite_witness_verdict "$_disc_state" 2>&1)
_disc_rc=$?
unset SWIFT_SUITE_WITNESS_DEFAULTS SWIFT_SUITE_STUB_DIR
case "$_disc_out" in
  *"no new entries"*"CHANGED 1 existing key"*)
    [[ "$_disc_rc" -eq 1 ]] \
      && pass "the old witness is green on #1672's shape while the new half fails it" \
      || fail "the discriminating case returned rc $_disc_rc, not 1: $_disc_out" ;;
  *) fail "expected a clean directory line AND a domain CHANGED line; got: $_disc_out" ;;
esac
_witness_scrub "$_disc_home"
_witness_scrub "$_disc_state"
_witness_scrub "$_disc_stub"

# The flattener's declared property: TOP-LEVEL keys only. A nested dictionary's
# keys belong to their parent's value, and a rule that reported them would name
# a key nobody can address and would miss the parent changing.
_flat_dir=$(mktemp -d -t swift-suite-witness-stub)
"$DOMAIN_SEED" --one "$_flat_dir/body" a=1
"$DOMAIN_SEED" --empty "$_flat_dir/empty"
_flat=$(_swift_suite_domain_flatten < "$_flat_dir/body")
# The KEY column, not the line: `notTopLevel` legitimately appears inside the
# `nested` key's flattened VALUE, and a substring test over the whole line would
# report that as a failure — a false alarm that would then be "fixed" by
# weakening the assertion.
_flat_keys=$(printf '%s\n' "$_flat" | cut -f1)
case "$_flat_keys" in
  *notTopLevel*) fail "the flattener reported a nested key as top-level: $_flat_keys" ;;
  *) pass "the flattener reports top-level keys only (keys: $(printf '%s' "$_flat_keys" | tr '\n' ' '))" ;;
esac
case "$_flat" in
  *"notTopLevel"*) pass "a nested key's content rides in its parent's value, so a change inside it is a change of that key" ;;
  *) fail "the nested dictionary's content was dropped from its parent's value: $_flat" ;;
esac
[[ "$(printf '%s\n' "$_flat" | wc -l | tr -d ' ')" == "2" ]] \
  && pass "the flattener reports one line per top-level key (a, nested)" \
  || fail "the flattener produced $(printf '%s\n' "$_flat" | wc -l | tr -d ' ') lines, expected 2: $_flat"
[[ -z "$(_swift_suite_domain_flatten < "$_flat_dir/empty")" ]] \
  && pass "an empty dict flattens to nothing" \
  || fail "an empty dict must flatten to nothing"
_witness_scrub "$_flat_dir"

# The two facts about the REAL defaults(1) that the stub above cannot establish.
# Read-only, and deliberately against the control domain rather than
# com.apple.dt.xctest.tool, which is legitimately absent on a machine that has
# never run this suite.
_real_snapshot=$(_swift_suite_domain_state "$SWIFT_SUITE_WITNESS_CONTROL_DOMAIN")
_real_present=$(printf '%s\n' "$_real_snapshot" | head -1)
[[ "$_real_present" == "PRESENT" ]] \
  && pass "the real defaults(1) answers a plist for a live domain ($SWIFT_SUITE_WITNESS_CONTROL_DOMAIN → PRESENT)" \
  || fail "the real defaults(1) answered '$_real_present' for $SWIFT_SUITE_WITNESS_CONTROL_DOMAIN — the domain half is reading nothing"
# The real header, on real bytes. This is where the `<!DOCTYPE …>` line the
# committed fixtures deliberately do NOT carry is covered: the seeder would only
# ever hold a hand-copy of it, which drifts silently, while these two lines
# assert that the real tool emits one AND that the production reader parses keys
# out of an answer containing it.
_real_raw=$(defaults export "$SWIFT_SUITE_WITNESS_CONTROL_DOMAIN" - 2>/dev/null)
case "$_real_raw" in
  *"<!DOCTYPE plist"*) pass "the real defaults(1) output carries a DOCTYPE line — the shape the fixtures omit" ;;
  *) fail "the real defaults(1) output carries no DOCTYPE; the assumption the fixtures are pruned against no longer holds" ;;
esac
[[ "$(printf '%s\n' "$_real_snapshot" | tail -n +2 | grep -c .)" -gt 0 ]] \
  && pass "...and the reader still flattens keys out of it" \
  || fail "the reader produced no keys from the real DOCTYPE-carrying output"
_real_absent=$(_swift_suite_domain_state io.irrlicht.no.such.domain.1688 | head -1)
[[ "$_real_absent" == "ABSENT" ]] \
  && pass "the real defaults(1) answers an empty dict for a domain that does not exist (→ ABSENT)" \
  || fail "a nonexistent domain read as '$_real_absent', not ABSENT"

# ---- swift_xctest_probe -----------------------------------------------------
# Stubbed xcode-select/xcrun first, so every branch is graded on every host.
# The expensive direction is a false `absent`: it would skip the gate on the
# reference host, so each case that is NOT the CLT-only shape must not say it.
_probe_root=$(mktemp -d -t swift-suite-xctest-probe) || fail "mktemp failed for the probe rig"
mkdir -p "$_probe_root/bin" \
         "$_probe_root/clt" \
         "$_probe_root/clt-with/Library/Developer/Frameworks/XCTest.framework" \
         "$_probe_root/xcode/Platforms/MacOSX.platform/Developer/Library/Frameworks/XCTest.framework" \
         "$_probe_root/xcode-odd/Platforms/MacOSX.platform/Developer/Library/Frameworks"
# The CLT shape as measured on the Factory host: Testing.framework, no XCTest.
mkdir -p "$_probe_root/clt/Library/Developer/Frameworks/Testing.framework"
cat > "$_probe_root/bin/xcode-select" <<'STUB'
#!/usr/bin/env bash
[[ "${PROBE_DEV_RC:-0}" == 0 ]] || exit "$PROBE_DEV_RC"
echo "$PROBE_DEV"
STUB
cat > "$_probe_root/bin/xcrun" <<'STUB'
#!/usr/bin/env bash
if [[ -n "${PROBE_PLAT:-}" ]]; then echo "$PROBE_PLAT"; exit 0; fi
echo "xcrun: error: unable to lookup item 'PlatformPath' from command line tools installation" >&2
exit 1
STUB
chmod +x "$_probe_root/bin/xcode-select" "$_probe_root/bin/xcrun"

# _probe_case <want> <label> [VAR=value ...] — runs the probe in a subshell with
# the stubs first on PATH and the given variables exported.
_probe_case() {
  local want="$1" label="$2"; shift 2
  local got
  got=$(export PATH="$_probe_root/bin:$PATH" PROBE_DEV="" PROBE_DEV_RC=0 PROBE_PLAT=""
        for kv in "$@"; do export "${kv?}"; done
        swift_xctest_probe)
  [[ "$got" == "$want" ]] \
    && pass "xctest probe: $label → $want" \
    || fail "xctest probe: $label answered '$got', expected '$want'"
}
_probe_case absent    "Command Line Tools only, xcrun has no platform path (the Factory host)" \
  "PROBE_DEV=$_probe_root/clt"
_probe_case available "Command Line Tools that carry XCTest.framework themselves" \
  "PROBE_DEV=$_probe_root/clt-with"
_probe_case available "Xcode: xcrun resolves a platform path with XCTest.framework under it" \
  "PROBE_DEV=$_probe_root/xcode" \
  "PROBE_PLAT=$_probe_root/xcode/Platforms/MacOSX.platform"
_probe_case unknown   "a platform path with no XCTest under it is an unknown layout, not an absence" \
  "PROBE_DEV=$_probe_root/xcode-odd" \
  "PROBE_PLAT=$_probe_root/xcode-odd/Platforms/MacOSX.platform"
_probe_case unknown   "xcode-select fails" "PROBE_DEV_RC=2"
_probe_case unknown   "xcode-select names a directory that does not exist" \
  "PROBE_DEV=$_probe_root/no-such-dir"
rm -rf "$_probe_root"

# The live half: the one claim the stubs cannot make for us is that the REAL
# Xcode layout is the one the probe looks for. Wherever the real xcrun resolves
# a platform path — any Mac with Xcode, a GitHub macOS runner included — the
# probe must answer `available`. On a CLT-only host it cannot be graded and
# says so rather than passing silently.
if _live_plat=$(xcrun --sdk macosx --show-sdk-platform-path 2>/dev/null) && [[ -n "$_live_plat" ]]; then
  _live=$(swift_xctest_probe)
  [[ "$_live" == available ]] \
    && pass "xctest probe, live: xcrun resolves $_live_plat and the probe answers available" \
    || fail "xctest probe, live: xcrun resolves $_live_plat but the probe answered '$_live' — the gate would skip on a host that has XCTest"
else
  echo "  note — xctest probe, live: this host's xcrun resolves no platform path (CLT only), so the Xcode half is graded only in CI; the probe here answers '$(swift_xctest_probe)'"
fi

if [[ "$rc" -eq 0 ]]; then echo "swift-suite_test: ALL PASS"; else echo "swift-suite_test: FAILURES" >&2; fi
exit "$rc"
