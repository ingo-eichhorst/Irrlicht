#!/usr/bin/env bash
# probe-mutations_test.sh — committed mutation fixture for #2226: `of probe`.
#
# The probe's tests in tools/onboarding-factory/cmd/of/probe_test.go were seen
# red before the probe existed, and the tests for the review's findings in
# internal/probe/run_test.go before their fixes (the PR body carries both
# runs). This fixture shows they keep reaching what they protect, and covers
# the guards that had no "before" to run red against. Each row removes one
# behaviour and requires the named test to go red with the named message:
#
#   1. the watcher ignores deletions → the exit action no longer lists the
#      deleted ~/b (TestProbeFakeAgent/writes);
#   2. the primitive runner reports works on a non-zero driver exit → the stub
#      driver's exit_clean, which exits 1 with driver.exit-reason ok, reads as
#      works (TestProbeSmokeClassifiesEachPrimitive);
#   3. the process tracker stops following descendants → the child the fake
#      agent forks is missing from the prompt action
#      (TestProbeFakeAgent/process_tree);
#   4. the action's keys are sent before polling starts, not alongside it →
#      the prompt action's polls stop for the 300ms text-to-submit pause
#      (TestProbeFakeAgent/latency). This is the defect the first manual run
#      showed: a -52..320ms bracket on the prompt's write;
#   5. a probe whose pane never reported a pid carries on → its error no
#      longer says the pane never started (TestProbeFailsLoudlyWhenThePaneNeverStarts).
#      It still exits 1: since row 29's change, teardown refuses a probe that
#      has no pid for its agent, so the old "exit=0; want 1" no longer shows;
#   6. tools/preflight.sh's scoped gate for this fixture dropping
#      internal/probe/ → preflight_trigger_check names it;
#   7. the tracker accepting a root at or below init → pid 0, which `ps -A`
#      lists on macOS, adopts launchd and everything under it, and teardown
#      kills what the tracker holds (TestTrackerAdoptsNothingFromARootAtOrBelowInit);
#   8. teardown's own pid floor removed → init, the probe and its parent read
#      as killable (TestKillableRefusesInitAndTheProbe);
#   9. teardown's SIGKILL replaced by a no-op → the daemon the fake agent
#      leaves is reported not killed and outlives the probe
#      (TestProbeFakeAgent/leftovers);
#  10. teardown's cap on how many processes it kills removed → it kills an
#      oversized set (TestReapRefusesAnOversizedSet);
#  11. the tracker reporting a member pid without checking it is still the
#      process that joined → a reused pid is listed and killed as the agent's
#      (TestReapKillsOnlyWhatIsStillTheAgents);
#  12. the tracker adopting through a parent without checking the parent is
#      still the process that joined → the child of a reused member pid is
#      adopted (TestTrackerRefusesARecycledParentsChildren);
#  13. the check that precheck.sh's CLI_BIN table still parses removed → a
#      table in another format reads as "this column has no arm"
#      (TestProbeArgvFromPrecheck);
#  14. scrubbedEnv letting a --pass-env name the probe sets itself through →
#      the caller's HOME reaches the agent beside the isolated one
#      (TestScrubbedEnvKeepsItsOwnHome);
#  15. teardown no longer reading an exit from tmux's dead pane → an agent
#      that exits after the last poll is not recorded as exited
#      (TestTeardownRecordsAnExitAfterTheLastPoll);
#  16. an action that ends on a failure dropping what it saw before it → the
#      write seen before a ps failure is lost
#      (TestObserveKeepsWhatItSawWhenTheTableFails);
#  17. of probe not handing the probe a log → no [probe] progress lines, and
#      teardown's "left pid running" never prints (TestProbeFakeAgent/log);
#  18. the group rule reverted to 5f489352d's member-only form (a process
#      joins the group only while a member holds it) → what the agent leaves
#      in its group as it exits is dropped (TestTrackerAdoptsTheGroupAfterTheRootDies);
#  19. the group rule's start-time bound removed → the children of a
#      recycled leader pid are adopted (TestTrackerRefusesARecycledLeadersChildren);
#  20. a start time that does not parse taken as in time → it is adopted
#      (TestTrackerRefusesARecycledLeadersChildren);
#  21. the bound loosened by a second (the allowance it had until the polish
#      pass, which lstart's truncation never needed) → a process that started
#      in the second after the sample's is adopted
#      (TestTrackerRefusesARecycledLeadersChildren);
#  22. the group rule left on for a pane process seen in a group it does not
#      lead → a group carrying its pid is adopted
#      (TestTrackerFollowsDescendantsAndALeadersGroup);
#  23. of probe's own refusal of a --pass-env name the probe sets removed →
#      the operator gets no usage error (TestProbeUsageErrors);
#  24. an interrupted action's last sample no longer waiting for the key in
#      flight → what that key started is not sampled
#      (TestObserveTakesItsLastSampleAfterAnInterruptedSend);
#  25. press sending after an interrupt → a key reaches the agent
#      (TestNothingIsSentOnceInterrupted);
#  26. typeAndSubmit typing after an interrupt → a line reaches the agent
#      (TestNothingIsSentOnceInterrupted);
#  27. SIGHUP caught although it is ignored → nohup no longer protects the
#      probe (TestProbeSignalsLeaveAnIgnoredHangupIgnored);
#  28. a dead pane with no exit status read as alive → a signal death after
#      the last poll goes unrecorded (TestTeardownRecordsASignalDeathAfterTheLastPoll);
#  29. a dead pane's pid no longer taken from new-session's output → the
#      agent has no pid, and teardown reports what it left as unknown
#      (TestRunListsADaemonLeftByAnAgentThatExitsAtOnce);
#  30. the group rule's member-holds-the-group arm removed → a process an
#      exit hook orphans into the group long after the agent exited is
#      dropped (TestTrackerAdoptsALateOrphanWhileAMemberHoldsTheGroup);
#  31. that arm counting a member pid without checking it is still the
#      process that joined → a recycled leader pid holds the group, and its
#      children are adopted (TestTrackerRefusesARecycledLeadersChildren);
#  32. that arm counting a member in a group other than the agent's → a
#      helper in a group of its own vouches for the agent's group after its id
#      was handed out again, and the new leader's child is adopted
#      (TestTrackerHoldsTheGroupOnlyThroughAMemberInIt);
#  33. the first sight of the root taken after a sample found it gone → a
#      process later handed a never-sampled root's pid becomes the root, and
#      it and its child are listed (TestTrackerTakesNoRootOnceItWasFoundGone);
#  34. probeStub's cleanup giving up on its first look instead of waiting for
#      the stub's pane monitor (its deadline set to its start) → that look,
#      taken before the cleanup lets record-churn's monitor go, finds
#      pane.status unwritten and reports it; no clock decides the red. The
#      monitor, never let go, goes on writing, and t.TempDir's RemoveAll fails
#      on state/ with "directory not empty", #2260's CI failure
#      (TestProbeFailsLoudlyWhenThePaneNeverStarts);
#  35. teardown no longer ending the tmux session → a probe that gave up
#      leaves the agent's pane running, which probeStub's cleanup would end
#      unseen; the test's own check of the last tmux call goes red
#      (TestProbeFailsLoudlyWhenThePaneNeverStarts).
#
# Rows 13-17 cover the /simplify pass's additions, which had no "before".
# Rows 18-29 cover the guards the review of 5f489352d added, rows 30-31 the
# one the review of 54a9d72a4 restored, rows 32-33 the two guards no test
# reached until the polish pass after it; the defects it
# found have red-first tests of their own (the PR body carries those runs).
# Rows 34-35 cover #2260's test cleanup and the check that keeps its kill
# from hiding a probe that leaks the pane.
#
# Rows 1 and 2 are the two mutations the #2226 triage asks for.
#
# preflight_trigger_check runs first, in every mode and on a dirty tree too
# (it mutates nothing): tools/preflight.sh --changed selects this fixture by a
# regex (its fixture_gate line, a selection edge of the mutation-suite gate
# since #2237), and a push editing only a file a row below mutates would
# otherwise skip it, leaving a stranded anchor to fail first in CI (the
# #1209 pattern). `--trigger-only` runs just that check; row 6 uses it.
#
# tools/mutate.sh owns the mechanics: the stale/ambiguous-anchor guards and the
# byte-for-byte restore that never touches git state.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="probe-mutations"

WATCH="tools/onboarding-factory/internal/probe/watch.go"
SMOKE="tools/onboarding-factory/internal/probe/smoke.go"
PROC="tools/onboarding-factory/internal/probe/proc.go"
PROBE="tools/onboarding-factory/internal/probe/probe.go"
TMUX_GO="tools/onboarding-factory/internal/probe/tmux.go"
PROBE_CMD="tools/onboarding-factory/cmd/of/probe.go"
PROBE_TEST="tools/onboarding-factory/cmd/of/probe_test.go"
REAP_TEST="tools/onboarding-factory/internal/probe/reap_test.go"
RUN_TEST="tools/onboarding-factory/internal/probe/run_test.go"
STUBS="tools/onboarding-factory/cmd/of/testdata/probe/tmux.sh"
# Every file a row below mutates (row 6's tools/preflight.sh aside: the suite
# gate's own trigger matches it), plus the test file and a stub the rows are
# judged through. A row with a new target adds it here.
PKG_TEST="tools/onboarding-factory/internal/probe/probe_test.go"
TRIGGER_PROBES=("$WATCH" "$SMOKE" "$PROC" "$PROBE" "$TMUX_GO" "$PROBE_CMD" "$PROBE_TEST" "$REAP_TEST" "$RUN_TEST" "$PKG_TEST" "$STUBS")

# preflight_trigger_check: the "of probe mutation fixture" fixture_gate line
# in tools/preflight.sh (a selection edge since #2237) fires on every
# TRIGGER_PROBES file and still scopes. Reads the regex off that line and
# refuses to judge when it cannot find exactly one.
preflight_trigger_check() {
  local pf="$REPO_ROOT/tools/preflight.sh" re probe bad=0
  re="$(grep -a -B1 -F '"of probe mutation fixture" bash tools/lib/probe-mutations_test.sh' "$pf" \
        | sed -nE "s/^[[:space:]]*fixture_gate '([^']*)'.*/\1/p")"
  if [[ -z "$re" || "$re" == *$'\n'* ]]; then
    echo "FAIL: preflight-trigger: COULD NOT LOOK — want exactly one fixture_gate line for the"
    echo "      of probe mutation fixture in $pf; the scan has gone blind, not the trigger wrong"
    return 1
  fi
  for probe in "${TRIGGER_PROBES[@]}"; do
    if ! grep -qE -- "$re" <<<"$probe"; then
      echo "FAIL: preflight-trigger: the of probe gate does NOT fire on $probe — a push editing"
      echo "      only that file skips this fixture. Regex: $re"
      bad=1
    fi
  done
  # Vacuity guard: a regex matching everything would satisfy every probe above.
  if grep -qE -- "$re" <<<"tools/onboarding-factory/cmd/of/main.go"; then
    echo "FAIL: preflight-trigger: the of probe gate fires on cmd/of/main.go too — it has stopped scoping. Regex: $re"
    bad=1
  fi
  [[ $bad -eq 0 ]] && echo "ok  preflight-trigger (the gate fires on all ${#TRIGGER_PROBES[@]} files and still scopes)"
  return $bad
}

preflight_trigger_check
trigger_rc=$?
[[ "${1:-}" == "--trigger-only" ]] && exit "$trigger_rc"

for tool in git go; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: $NAME — $tool not found" >&2; exit 1; }
done
[[ -x "$MUTATE_SH" ]] || { echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2; exit 1; }

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (rows skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit "$trigger_rc"
fi

CMD_OF="./tools/onboarding-factory/cmd/of/"
PKG="./tools/onboarding-factory/internal/probe/"
# The internal/probe tests rows 7, 8, 10-12, 14-16, 18-22, 24-26 and 28-33
# are judged through. A row judged through another internal/probe test adds it
# here, so the baseline runs it.
PKG_JUDGED='^(TestTrackerAdoptsNothingFromARootAtOrBelowInit|TestKillableRefusesInitAndTheProbe|TestReapRefusesAnOversizedSet|TestReapKillsOnlyWhatIsStillTheAgents|TestTrackerRefusesARecycledParentsChildren|TestScrubbedEnvKeepsItsOwnHome|TestTeardownRecordsAnExitAfterTheLastPoll|TestObserveKeepsWhatItSawWhenTheTableFails|TestTrackerAdoptsTheGroupAfterTheRootDies|TestTrackerRefusesARecycledLeadersChildren|TestTrackerFollowsDescendantsAndALeadersGroup|TestObserveTakesItsLastSampleAfterAnInterruptedSend|TestNothingIsSentOnceInterrupted|TestTeardownRecordsASignalDeathAfterTheLastPoll|TestRunListsADaemonLeftByAnAgentThatExitsAtOnce|TestTrackerAdoptsALateOrphanWhileAMemberHoldsTheGroup|TestTrackerHoldsTheGroupOnlyThroughAMemberInIt|TestTrackerTakesNoRootOnceItWasFoundGone)$'

# The unmutated tests must pass, or a red row proves nothing: the probe tests
# of both packages that the rows below are judged through. internal/probe's
# slower Run tests are not run here; no row judges through them, and the
# module's own `go test` covers them.
if ! baseline="$(cd "$REPO_ROOT" && go test "$CMD_OF" -run '^TestProbe' -count=1 2>&1 &&
  go test "$PKG" -run "$PKG_JUDGED" -count=1 2>&1)"; then
  echo "FAIL: $NAME — the unmutated probe tests failed; mutation results would prove nothing" >&2
  echo "$baseline" | sed 's/^/      | /' >&2
  exit 1
fi

fails=$trigger_rc

# judge <label> <mutate-rc> <output> <red-marker> <want>...: mutate.sh applied
# and restored; the inner test went red (its own marker says so); and it went
# red for every named reason, not because the mutation broke the build or the
# parse.
judge() {
  local label="$1" rc="$2" out="$3" red="$4" want
  shift 4
  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — not that the guard is fine."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if ! grep -qF -- "$red" <<<"$out"; then
    if grep -qE '(GO_TEST|SH_TEST)_RC=[1-9]' <<<"$out"; then
      echo "FAIL: $label — the test exited non-zero WITHOUT reporting a failure: it could not run"
      echo "      under the mutation, which is not evidence about the guard."
    else
      echo "FAIL: $label — the test stayed GREEN under the mutation, so it does not reach"
      echo "      what it claims to protect."
    fi
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  if grep -qE '^# |build failed|undefined:|syntax error' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD or the shell parse, not the behaviour."
    echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
  fi
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL: $label — the test failed, but not with the expected message."
      echo "      wanted to find: $want"
      echo "$out" | sed 's/^/      | /'; fails=$((fails + 1)); return 0
    fi
  done
  echo "ok  $label ($# reason(s))"
  return 0
}

assert_go_red() { # <label> <package> <file> <anchor> <replacement> <run> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$3" "$4" "$5" \
    bash -c "go test '$2' -run '$6' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "--- FAIL" "${@:7}"
}

assert_sh_red() { # <label> <file> <anchor> <replacement> <command> <want>...
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$2" "$3" "$4" \
    bash -c "$5 2>&1; echo SH_TEST_RC=\$?" 2>&1)"; rc=$?
  judge "$1" "$rc" "$out" "FAIL:" "${@:6}"
}

# ── 1. the watcher ignores deletions ──
assert_go_red "the watcher ignoring deletions" "$CMD_OF" "$WATCH" \
  'out = append(out, change{key: k, kind: KindDeleted, typ: e.typ, size: e.size})' \
  '_ = e' \
  '^TestProbeFakeAgent$/^writes$' \
  "--- FAIL: TestProbeFakeAgent/writes" \
  "action exit: writes = []"

# ── 2. the primitive runner reports works on a non-zero driver exit ──
assert_go_red "the primitive runner reporting works on a non-zero exit" "$CMD_OF" "$SMOKE" \
  'case run.ExitCode == 0 && run.ReasonFound && run.Reason == "ok":' \
  'case run.ReasonFound && run.Reason == "ok":' \
  '^TestProbeSmokeClassifiesEachPrimitive$' \
  "--- FAIL: TestProbeSmokeClassifiesEachPrimitive" \
  "exit_clean: result=works"

# ── 3. the tracker stops following descendants ──
assert_go_red "the process tracker not following descendants" "$CMD_OF" "$PROC" \
  'if _, ok := t.members[r.PPID]; ok && r.PPID != r.PID {' \
  'if _, ok := t.members[r.PPID]; ok && false {' \
  '^TestProbeFakeAgent$/^process_tree$' \
  "--- FAIL: TestProbeFakeAgent/process_tree" \
  "do not include the child the agent forked"

# ── 4. the keys sent before polling starts ──
assert_go_red "the action's keys sent before polling starts" "$CMD_OF" "$PROBE" \
  'go func() { sent <- send() }()' \
  'sent <- send()' \
  '^TestProbeFakeAgent$/^latency$' \
  "--- FAIL: TestProbeFakeAgent/latency" \
  "the polls stopped while the keys were sent"

# ── 5. a probe with no pane pid carries on ──
assert_go_red "a probe whose pane never started carrying on" "$CMD_OF" "$PROBE" \
  $'\tif pid == 0 && !dead {\n\t\treturn fail(' \
  $'\tif _ = dead; false {\n\t\treturn fail(' \
  '^TestProbeFailsLoudlyWhenThePaneNeverStarts$' \
  "--- FAIL: TestProbeFailsLoudlyWhenThePaneNeverStarts" \
  "stderr does not say the pane never started"

# ── 6. the preflight trigger losing internal/probe/ ──
assert_sh_red "the preflight trigger losing internal/probe/" tools/preflight.sh \
  "fixture_gate '^tools/onboarding-factory/internal/probe/|" \
  "fixture_gate '^tools/onboarding-factory/internal/probe-gone/|" \
  "bash tools/lib/$NAME""_test.sh --trigger-only" \
  "FAIL: preflight-trigger: the of probe gate does NOT fire on $WATCH"

# ── 7. the tracker accepting a root at or below init ──
assert_go_red "the tracker accepting a root at or below init" "$PKG" "$PROC" \
  $'\tif t.root <= 1 {\n\t\treturn nil\n\t}' \
  $'\tif false {\n\t\treturn nil\n\t}' \
  '^TestTrackerAdoptsNothingFromARootAtOrBelowInit$' \
  "--- FAIL: TestTrackerAdoptsNothingFromARootAtOrBelowInit" \
  "a root at or below init must track nothing"

# ── 8. teardown's pid floor removed ──
assert_go_red "teardown's pid floor removed" "$PKG" "$PROBE" \
  'return pid > 1 && pid != os.Getpid() && pid != os.Getppid()' \
  'return pid != os.Getpid() && pid != os.Getppid()' \
  '^TestKillableRefusesInitAndTheProbe$' \
  "--- FAIL: TestKillableRefusesInitAndTheProbe" \
  "killable(1) = true"

# ── 9. teardown's SIGKILL replaced by a no-op ──
assert_go_red "teardown's SIGKILL replaced by a no-op" "$CMD_OF" "$PROBE" \
  'kill:  func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) },' \
  'kill:  func(pid int) error { _ = syscall.SIGKILL; return nil },' \
  '^TestProbeFakeAgent$/^leftovers$' \
  "--- FAIL: TestProbeFakeAgent/leftovers" \
  "listed as killed"

# ── 10. teardown's kill cap removed ──
assert_go_red "teardown's kill cap removed" "$PKG" "$PROBE" \
  'if len(rows) > maxLeftoverKills {' \
  'if false && len(rows) > maxLeftoverKills {' \
  '^TestReapRefusesAnOversizedSet$' \
  "--- FAIL: TestReapRefusesAnOversizedSet" \
  "reap returned no error after refusing to kill an oversized set"

# ── 11. members reported without their identity checked ──
assert_go_red "a member pid reported without checking it is still the process that joined" "$PKG" "$PROC" \
  'if r, ok := table[pid]; ok && t.stillOurs(r) {' \
  'if r, ok := table[pid]; ok {' \
  '^TestReapKillsOnlyWhatIsStillTheAgents$' \
  "--- FAIL: TestReapKillsOnlyWhatIsStillTheAgents" \
  "want only the daemon, 101"

# ── 12. adoption through a parent without its identity checked ──
assert_go_red "adoption through a parent without checking it is still the process that joined" "$PKG" "$PROC" \
  'if parent, ok := table[r.PPID]; ok && t.stillOurs(parent) {' \
  'if _, ok := table[r.PPID]; ok {' \
  '^TestTrackerRefusesARecycledParentsChildren$' \
  "--- FAIL: TestTrackerRefusesARecycledParentsChildren" \
  "update adopted pid 12, the child of a recycled member pid"

# ── 13. a CLI_BIN table this probe cannot read taken for a missing arm ──
assert_go_red "a CLI_BIN table in another format read as a missing arm" "$CMD_OF" "$PROBE_CMD" \
  'if !cliBinArm.Match(src) {' \
  'if false && !cliBinArm.Match(src) {' \
  '^TestProbeArgvFromPrecheck$' \
  "--- FAIL: TestProbeArgvFromPrecheck" \
  "moved table: err=fakeagent has no CLI_BIN arm"

# ── 14. scrubbedEnv letting a reserved name through ──
assert_go_red "scrubbedEnv letting a --pass-env name the probe sets itself through" "$PKG" "$TMUX_GO" \
  'if slices.Contains(ReservedEnv, k) {' \
  'if slices.Contains(ReservedEnv, k) && false {' \
  '^TestScrubbedEnvKeepsItsOwnHome$' \
  "--- FAIL: TestScrubbedEnvKeepsItsOwnHome" \
  "want only the isolated one"

# ── 15. teardown not reading an exit from the dead pane ──
assert_go_red "teardown not reading an exit after the last poll from the dead pane" "$PKG" "$PROBE" \
  'if p.exited == nil && p.lastName != "" {' \
  'if false && p.exited == nil && p.lastName != "" {' \
  '^TestTeardownRecordsAnExitAfterTheLastPoll$' \
  "--- FAIL: TestTeardownRecordsAnExitAfterTheLastPoll" \
  "exit after the last poll not recorded"

# ── 16. a failed action dropping what it saw ──
assert_go_red "an action that ends on a failure dropping the writes it saw" "$PKG" "$PROBE" \
  'a.Writes = writes.writes()' \
  'a.Writes = []Write{}' \
  '^TestObserveKeepsWhatItSawWhenTheTableFails$' \
  "--- FAIL: TestObserveKeepsWhatItSawWhenTheTableFails" \
  "the write seen before the failure was dropped"

# ── 17. of probe not handing the probe a log ──
assert_go_red "of probe not handing the probe a log" "$CMD_OF" "$PROBE_CMD" \
  'req.cfg.Log = stderr' \
  '_ = stderr' \
  '^TestProbeFakeAgent$/^log$' \
  "--- FAIL: TestProbeFakeAgent/log" \
  "stderr carries no [probe] progress lines"

# ── 18. the group rule reverted to member-only ──
assert_go_red "the group rule reverted to 5f489352d's member-only form" "$PKG" "$PROC" \
  'return t.leads() && r.PGID == t.root && (held || t.startedInTime(r))' \
  'return t.leads() && r.PGID == t.root && held' \
  '^TestTrackerAdoptsTheGroupAfterTheRootDies$' \
  "--- FAIL: TestTrackerAdoptsTheGroupAfterTheRootDies" \
  "rows after the root died: []"

# ── 19. the group rule's start-time bound removed ──
assert_go_red "the group rule's start-time bound removed" "$PKG" "$PROC" \
  'return err == nil && !start.After(t.goneAt)' \
  'return err == nil && !start.IsZero()' \
  '^TestTrackerRefusesARecycledLeadersChildren$' \
  "--- FAIL: TestTrackerRefusesARecycledLeadersChildren" \
  "pid 22 started 40 minutes after the agent was gone"

# ── 20. an unparsable start time taken as in time ──
assert_go_red "a start time that does not parse taken as in time" "$PKG" "$PROC" \
  'return err == nil && !start.After(t.goneAt)' \
  'return err != nil || !start.After(t.goneAt)' \
  '^TestTrackerRefusesARecycledLeadersChildren$' \
  "--- FAIL: TestTrackerRefusesARecycledLeadersChildren" \
  "pid 23's start time does not parse"

# ── 21. the bound loosened by a second ──
assert_go_red "the start-time bound loosened by a second" "$PKG" "$PROC" \
  'return err == nil && !start.After(t.goneAt)' \
  'return err == nil && !start.After(t.goneAt.Add(time.Second))' \
  '^TestTrackerRefusesARecycledLeadersChildren$' \
  "--- FAIL: TestTrackerRefusesARecycledLeadersChildren" \
  "pid 24 started in the second after the sample's"

# ── 22. the group rule left on for a pane process that does not lead ──
assert_go_red "the group rule left on for a pane process seen not leading its group" "$PKG" "$PROC" \
  'func (t *tracker) leads() bool { return !t.seenRoot || t.rootPGID == t.root }' \
  'func (t *tracker) leads() bool { return t.rootPGID >= 0 }' \
  '^TestTrackerFollowsDescendantsAndALeadersGroup$' \
  "--- FAIL: TestTrackerFollowsDescendantsAndALeadersGroup" \
  "members = [10 11 14]; want [10 11]"

# ── 23. of probe's own reserved --pass-env refusal removed ──
assert_go_red "of probe's refusal of a --pass-env name the probe sets removed" "$CMD_OF" "$PROBE_CMD" \
  'if slices.Contains(probe.ReservedEnv, k) {' \
  'if false && slices.Contains(probe.ReservedEnv, k) {' \
  '^TestProbeUsageErrors$' \
  "--- FAIL: TestProbeUsageErrors" \
  "own env: exit=1; want 2"

# ── 24. an interrupted action's last sample not waiting for its send ──
assert_go_red "an interrupted action's last sample not waiting for the key in flight" "$PKG" "$PROBE" \
  'a.Errors, sendDone = <-sent, true' \
  '_ = sendDone' \
  '^TestObserveTakesItsLastSampleAfterAnInterruptedSend$' \
  "--- FAIL: TestObserveTakesItsLastSampleAfterAnInterruptedSend" \
  "the last sample was taken before the send"

# ── 25. press sending after an interrupt ──
assert_go_red "press sending a key after an interrupt" "$PKG" "$PROBE" \
  $'\tif ctx.Err() != nil {\n\t\treturn nil\n\t}\n\treturn errs(p.sess.sendKeys(keys))' \
  $'\tif false && ctx.Err() != nil {\n\t\treturn nil\n\t}\n\treturn errs(p.sess.sendKeys(keys))' \
  '^TestNothingIsSentOnceInterrupted$' \
  "--- FAIL: TestNothingIsSentOnceInterrupted" \
  "keys sent after the interrupt"

# ── 26. typeAndSubmit typing after an interrupt ──
assert_go_red "typeAndSubmit typing a line after an interrupt" "$PKG" "$PROBE" \
  $'\t\tif ctx.Err() != nil {\n\t\t\treturn nil\n\t\t}\n\t\tout = append(out, errs(p.sess.sendLiteral(text))...)' \
  $'\t\tif false && ctx.Err() != nil {\n\t\t\treturn nil\n\t\t}\n\t\tout = append(out, errs(p.sess.sendLiteral(text))...)' \
  '^TestNothingIsSentOnceInterrupted$' \
  "--- FAIL: TestNothingIsSentOnceInterrupted" \
  "keys sent after the interrupt"

# ── 27. SIGHUP caught although it is ignored ──
assert_go_red "SIGHUP caught although the probe started with it ignored" "$CMD_OF" "$PROBE_CMD" \
  'if !ignored(syscall.SIGHUP) {' \
  'if _ = ignored; true {' \
  '^TestProbeSignalsLeaveAnIgnoredHangupIgnored$' \
  "--- FAIL: TestProbeSignalsLeaveAnIgnoredHangupIgnored" \
  "catching it would undo nohup"

# ── 28. a dead pane with no exit status read as alive ──
assert_go_red "a dead pane with no exit status read as alive" "$PKG" "$TMUX_GO" \
  'if f[0] != "1" {' \
  'if f[0] != "1" || len(f) < 2 || f[1] == "" {' \
  '^TestTeardownRecordsASignalDeathAfterTheLastPoll$' \
  "--- FAIL: TestTeardownRecordsASignalDeathAfterTheLastPoll" \
  "a signal death after the last poll is not recorded"

# ── 29. a dead pane's pid not taken from new-session ──
assert_go_red "a dead pane's pid not taken from new-session's output" "$PKG" "$PROBE" \
  $'\tif dead {\n\t\tpid = printed\n\t}' \
  $'\tif dead {\n\t\t_ = printed\n\t}' \
  '^TestRunListsADaemonLeftByAnAgentThatExitsAtOnce$' \
  "--- FAIL: TestRunListsADaemonLeftByAnAgentThatExitsAtOnce" \
  "exited before tmux reported its pid"

# ── 30. the member-holds-the-group arm removed ──
assert_go_red "the group rule's member-holds-the-group arm removed" "$PKG" "$PROC" \
  'return t.leads() && r.PGID == t.root && (held || t.startedInTime(r))' \
  'return t.leads() && r.PGID == t.root && t.startedInTime(r)' \
  '^TestTrackerAdoptsALateOrphanWhileAMemberHoldsTheGroup$' \
  "--- FAIL: TestTrackerAdoptsALateOrphanWhileAMemberHoldsTheGroup" \
  "members = [11]; want [11 12]"

# ── 31. a group holder counted without its identity checked ──
assert_go_red "a member pid counted as holding the group without its identity checked" "$PKG" "$PROC" \
  'if r, ok := table[pid]; ok && r.PGID == t.root && t.stillOurs(r) {' \
  'if r, ok := table[pid]; ok && r.PGID == t.root {' \
  '^TestTrackerRefusesARecycledLeadersChildren$' \
  "--- FAIL: TestTrackerRefusesARecycledLeadersChildren" \
  "pid 22 started 40 minutes after the agent was gone"

# ── 32. a member in another group counted as holding the agent's ──
assert_go_red "a member in a group of its own counted as holding the agent's group" "$PKG" "$PROC" \
  'if r, ok := table[pid]; ok && r.PGID == t.root && t.stillOurs(r) {' \
  'if r, ok := table[pid]; ok && t.stillOurs(r) {' \
  '^TestTrackerHoldsTheGroupOnlyThroughAMemberInIt$' \
  "--- FAIL: TestTrackerHoldsTheGroupOnlyThroughAMemberInIt" \
  "members = [11 22]; want [11]"

# ── 33. the root's first sight taken after it was found gone ──
assert_go_red "a never-sampled root's pid taken for the root after it was found gone" "$PKG" "$PROC" \
  'if ok && !t.seenRoot && t.goneAt.IsZero() {' \
  'if ok && !t.seenRoot {' \
  '^TestTrackerTakesNoRootOnceItWasFoundGone$' \
  "--- FAIL: TestTrackerTakesNoRootOnceItWasFoundGone" \
  "members = [10 22]; want none"

# ── 34. probeStub's cleanup not waiting for the pane's monitor ──
assert_go_red "probeStub's cleanup not waiting for the stub's pane monitor" "$CMD_OF" "$PROBE_TEST" \
  'deadline := start.Add(probeStubSettle)' \
  'deadline := start' \
  '^TestProbeFailsLoudlyWhenThePaneNeverStarts$' \
  "--- FAIL: TestProbeFailsLoudlyWhenThePaneNeverStarts" \
  "has not written state/pane.status, its last write"

# ── 35. teardown not ending the tmux session ──
assert_go_red "teardown not ending the tmux session of a probe that gave up" "$CMD_OF" "$PROBE" \
  'p.sess.kill()' \
  '_ = p.sess' \
  '^TestProbeFailsLoudlyWhenThePaneNeverStarts$' \
  "--- FAIL: TestProbeFailsLoudlyWhenThePaneNeverStarts" \
  "the probe gave up without ending its tmux session"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
