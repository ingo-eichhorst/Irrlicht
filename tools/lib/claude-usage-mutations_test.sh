#!/usr/bin/env bash
# claude-usage-mutations_test.sh — the committed mutation fixtures for Claude's weekly
# limits per model (issue #2410). A guard a change ADDS has no "before the fix" to run
# red (docs/testing-philosophy.md), so each one is broken on purpose here and its
# target test must go red with its own message.
#
# No row runs the real claude: every target test has a script or a stand-in process in
# its place.
#
# Phase 1 — consent
#   C1 the sweep not asking for the grant; end to end
#   C2 grant-all granting the permission; end to end
#   C3 the daemon offering the row and not starting the sweep
#   C4 the sweep not asking for the status line's permission; end to end
# Phase 2 — the run of claude
#   A1 the daemon's whole environment passed on, API keys among it
#   A2 the user's settings loaded, and with them the hooks
#   A3 the whole answer handed on, not the part that is kept
#   A4 claude looked up through PATH
#   A5 a revoke ending claude and leaving what it started
#   A6 a higher limit on what is read
#   A7 the default folder named to claude, which then looks for another login
# Phase 3 — the daemon's own run is no session
#   O1 in the scanner and in the search for a session's process
#   O2 as the process table of Linux shows it
# Phase 4 — which limits
#   L1 a kind of limit that is not known taken for a weekly one
#   L2 a limit without a share shown as 0 %
#   L3 a limit that is not understood forgotten beside a good one
# Phase 5 — which session
#   S1 a limit bound to every session
#   S2 a folder that is signed in to another account
#   S3 the login changed while claude ran
#   S4 a session whose account is not confirmed
#   S5 a session that changed to an API key
#   S6 a session that came back from one
#   S7 the limits that the sessions show when the daemon starts
# Phase 6 — how often
#   T1 claude started again sooner than after 5 minutes
#   T2 claude started for a session that nobody uses
#
# Shape follows tools/lib/antigravity-usage-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: claude-usage-mutations — $1 not found" >&2
    exit 1
  fi
  return 0
}

quote_output() {
  sed 's/^/      | /'
  return 0
}
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: claude-usage-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "claude-usage-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/claude-usage-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkg> <run-regex> <want-in-output>
#
# The test must FAIL under the mutation, must not fail by breaking the build,
# and must print want — a red for the wrong reason is not evidence.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE anchor means the surrounding text"
    echo "      moved and this fixture needs its anchor updated; it does NOT mean the guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the guard."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

PROGRAM_GO="core/adapters/outbound/claudeusage/program.go"
INSTALLED_GO="core/adapters/outbound/claudeusage/installed.go"
ANSWER_GO="core/adapters/outbound/claudeusage/answer.go"
PERMISSION_GO="core/adapters/outbound/claudeusage/permission.go"
LIMITS_GO="core/domain/session/model_limits.go"
SWEEP_GO="core/application/services/claudemodellimits.go"
EFFECTS_GO="core/cmd/irrlichd/claudeusage_effects.go"
STARTUP_GO="core/cmd/irrlichd/startup.go"
PROCESS_GO="core/adapters/inbound/agents/claudecode/process.go"
ACCOUNT_GO="core/adapters/inbound/agents/claudecode/account.go"
USAGE_PKG="./core/adapters/outbound/claudeusage/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"
CLAUDECODE_PKG="./core/adapters/inbound/agents/claudecode/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

# C1: without the grant claude must not run at all.
assert_go_test_goes_red \
  "C1 a sweep that does not ask for the grant runs claude unasked" \
  "$EFFECTS_GO" \
  $'\t\t\treturn perms.Granted(claudeusage.Name, agent.AccountAPIPermissionKey) &&\n' \
  $'\t\t\treturn (true || perms.Granted(claudeusage.Name, agent.AccountAPIPermissionKey)) && // mutated (#2410 fixture)\n' \
  "$DAEMON_PKG" \
  "TestClaudeModelLimits_EndToEnd" \
  'revoked: a limit is shown'

# C4: the consent text says that claude does not run without the status line.
assert_go_test_goes_red \
  "C4 claude runs although the status line is not switched on" \
  "$EFFECTS_GO" \
  $'\t\t\t\tperms.Granted(claudecode.AdapterName, claudecode.PermissionKeyStatusline)\n' \
  $'\t\t\t\t(true || perms.Granted(claudecode.AdapterName, claudecode.PermissionKeyStatusline)) // mutated (#2410 fixture)\n' \
  "$DAEMON_PKG" \
  "TestClaudeModelLimits_EndToEnd" \
  'the account granted too: a limit is shown'

# C2: a grant-all daemon is the recording rig; nobody gave their word there.
assert_go_test_goes_red \
  "C2 a grant-all daemon runs claude with the login of the user" \
  "$PERMISSION_GO" \
  $'\t\t\tRequiresExplicitGrant: true,\n' \
  $'\t\t\tRequiresExplicitGrant: false, // mutated (#2410 fixture)\n' \
  "$DAEMON_PKG" \
  "TestClaudeModelLimits_GrantAllGrantsNothing" \
  'a grant-all daemon ran claude 1 times'

# C3: the smoke test reads the line that the sweep logs when it starts.
assert_go_test_goes_red \
  "C3 the consent row is offered and no sweep runs" \
  "$STARTUP_GO" \
  $'\t\tgo deps.ClaudeLimitsSweeper.Run(detectorCtx)\n' \
  $'\t\t_ = deps.ClaudeLimitsSweeper.Run // mutated (#2410 fixture)\n' \
  "$DAEMON_PKG" \
  "TestDaemonStartupSmoke" \
  'the claude-code-model-limits consent row is offered, but no sweep runs'

# ── Phase 2 ─────────────────────────────────────────────────────────────────

# A1: with an API key claude would report on that key.
assert_go_test_goes_red \
  "A1 the environment of the daemon reaches claude" \
  "$PROGRAM_GO" \
  $'slices.Contains(passedOn, name) {' \
  $'name != "PATH" || slices.Contains(passedOn, name) { // mutated (#2410 fixture)' \
  "$USAGE_PKG" \
  "TestProgram_AsksOneQuestion" \
  'claude got ANTHROPIC_API_KEY='

# A2: claude runs the hooks of the settings it loads.
assert_go_test_goes_red \
  "A2 claude loads the settings of the user" \
  "$PROGRAM_GO" \
  $'\tcmd := exec.CommandContext(ctx, claude, Args()...)\n' \
  $'\tcmd := exec.CommandContext(ctx, claude, slices.DeleteFunc(Args(), func(a string) bool { return a == "--setting-sources" })...) // mutated (#2410 fixture)\n' \
  "$USAGE_PKG" \
  "TestProgram_AsksOneQuestion" \
  'claude ran with'

# A3: what Fetch returns is what the poller keeps.
assert_go_test_goes_red \
  "A3 the whole answer reaches the cache of the poller" \
  "$PROGRAM_GO" \
  $'\tbody, err := Keep(answer)\n' \
  $'\tbody, err := []byte(answer), error(nil) // mutated (#2410 fixture)\n' \
  "$USAGE_PKG" \
  "TestProgram_AsksOneQuestion" \
  'kept {"account":"someone@example.com"'

# A4: PATH is set by whoever started the daemon.
assert_go_test_goes_red \
  "A4 claude is taken from a folder in PATH" \
  "$INSTALLED_GO" \
  $'\tif path, err := pathutil.Resolve("claude"); err == nil {\n' \
  $'\t_ = pathutil.Resolve // mutated (#2410 fixture)\n\tif path := filepath.Join(os.Getenv("PATH"), "claude"); path != "claude" {\n' \
  "$USAGE_PKG" \
  "TestInstalledClaude_LooksInFixedFoldersOnly" \
  'found through PATH'

# A5: claude and a process it started, which are ended in two places.
assert_go_test_goes_red \
  "A5 a revoke ends claude alone" \
  "$PROGRAM_GO" \
  $'cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}\n\tcmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }\n' \
  $'cmd.Cancel = func() error { return syscall.Kill(cmd.Process.Pid, syscall.SIGTERM) } // mutated (#2410 fixture)\n' \
  "$USAGE_PKG" \
  "TestProgram_ACancelEndsEverythingClaudeStarted" \
  'its child, process'

# A6: the test writes 300000 bytes.
assert_go_test_goes_red \
  "A6 more is read of what claude writes" \
  "$PROGRAM_GO" \
  $'\tmaxOutputBytes = 256 << 10\n' \
  $'\tmaxOutputBytes = 299 << 10 // mutated (#2410 fixture): more than the 300000 bytes of the test\n' \
  "$USAGE_PKG" \
  "TestProgram_FailuresSayWhyAndRepeatNothing" \
  'too much: err = provider_error: claude ended without an answer'

# A7: on macOS claude keeps the login of a named folder under another Keychain item.
assert_go_test_goes_red \
  "A7 the default folder is named to claude" \
  "$ACCOUNT_GO" \
  $'err == nil && identityFile == standard {\n' \
  $'err == nil && identityFile == standard+"x" { // mutated (#2410 fixture)\n' \
  "$DAEMON_PKG" \
  "TestClaudeModelLimits_EndToEnd" \
  'runs with the default folder'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

# O1: seen red before the exclusion was written, too.
assert_go_test_goes_red \
  "O1 the scanner makes a row for the run of the daemon" \
  "$PROCESS_GO" \
  $'\treturn isLimitsRun(argv)\n' \
  $'\treturn false && isLimitsRun(argv) // mutated (#2410 fixture)\n' \
  "$DAEMON_PKG" \
  "TestClaudeModelLimits_OwnRunIsNoSession" \
  'the scanner made a row for the daemon'

# O2: on Linux the empty last argument is not read.
assert_go_test_goes_red \
  "O2 the run of the daemon is a session on Linux" \
  "$PROCESS_GO" \
  $'\targs := withoutEmptyEnd(claudeusage.Args())\n' \
  $'\targs := claudeusage.Args() // mutated (#2410 fixture)\n' \
  "$CLAUDECODE_PKG" \
  "TestIsInfraArgv" \
  'run_as_Linux_reads_it'

# ── Phase 4 ─────────────────────────────────────────────────────────────────

# L1: nothing says how long the window of a new kind is.
assert_go_test_goes_red \
  "L1 a kind of limit that is not known is shown as a weekly one" \
  "$ANSWER_GO" \
  $'\tif row.Kind != kindWeeklyOfModel || name == ""' \
  $'\t_ = kindWeeklyOfModel // mutated (#2410 fixture)\n\tif name == ""' \
  "$USAGE_PKG" \
  "TestKeep_ARowIsWholeOrNotKept" \
  'a kind that is not known: kept'

# L2: a value that is missing is not a 0.
assert_go_test_goes_red \
  "L2 a limit without a share is shown as unused" \
  "$ANSWER_GO" \
  $'\tname := strings.TrimSpace(row.Scope.Model.DisplayName)\n' \
  $'\tname := strings.TrimSpace(row.Scope.Model.DisplayName)\n\tif row.Percent == nil { // mutated (#2410 fixture)\n\t\trow.Percent = new(float64)\n\t}\n' \
  "$USAGE_PKG" \
  "TestKeep_ARowIsWholeOrNotKept" \
  'no share: kept'

# L3: the log says why a limit is missing, also when another one is there.
assert_go_test_goes_red \
  "L3 nothing says that one of two limits was not understood" \
  "$ANSWER_GO" \
  $'\t\tkept.NotUnderstood = kept.NotUnderstood || !understood\n' \
  $'\t\tkept.NotUnderstood = !understood // mutated (#2410 fixture)\n' \
  "$USAGE_PKG" \
  "TestKeep_ARowIsWholeOrNotKept" \
  'beside a good row: kept'

# ── Phase 5 ─────────────────────────────────────────────────────────────────

# S1: the limit for Fable says nothing about a session on Opus.
assert_go_test_goes_red \
  "S1 a limit is bound to every session of the account" \
  "$LIMITS_GO" \
  $'\t\tif l.IsFor(model) && ' \
  $'\t\tif (true || l.IsFor(model)) && /* mutated (#2410 fixture) */ ' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_ALimitIsOnTheSessionsOfItsModel" \
  'session opus shows "Fable 7%", want ""'

# S2: claude reports on whoever its folder is signed in to.
assert_go_test_goes_red \
  "S2 claude is asked in a folder of another account" \
  "$SWEEP_GO" \
  $'\tif !ok || login.Ref != account {\n' \
  $'\tif false && !ok { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_AFolderWithAnotherLogin" \
  'a turn while the folder is another account'

# S3: the answer names no account.
assert_go_test_goes_red \
  "S3 an answer counts although the login changed while claude ran" \
  "$SWEEP_GO" \
  $'; !ok || after.Ref != account {\n' \
  $'; !ok && after.Ref != account { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_AFolderWithAnotherLogin" \
  'a switch of the account during the run: session fable shows "Fable 99%"'

# S4: nothing shows that the subscription of that account pays.
assert_go_test_goes_red \
  "S4 a session whose account is not confirmed shows a limit" \
  "$SWEEP_GO" \
  $'\tif reading == nil || reading.AttributionQuality != session.AttributionQualityConfirmed {\n' \
  $'\tif reading == nil { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_NothingWithoutAnAccountThatPays" \
  'after ten turns of each claude ran 2 times, want 0'

# S5: the reading such a session has is from before.
assert_go_test_goes_red \
  "S5 a session that changed to an API key shows a limit" \
  "$SWEEP_GO" \
  $'\tif st.Metrics.BillingArrangement == session.BillingArrangementBYOK &&\n' \
  $'\tif st.Metrics.BillingArrangement == session.BillingArrangementBYOK+"x" && // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_NothingWithoutAnAccountThatPays" \
  'after ten turns of each claude ran 2 times, want 0'

# S6: whatever shows an API key is never taken back.
assert_go_test_goes_red \
  "S6 a session that came back to the plan shows no limit" \
  "$SWEEP_GO" \
  $'\t\ts.deps.Poller.now().Sub(time.Unix(reading.SampledAt, 0)) >= claudeUseWindow {\n' \
  $'\t\ts.deps.Poller.now().Sub(time.Unix(reading.SampledAt, 0)) >= 0*claudeUseWindow { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_AReadingIsNewerThanTheAPIKey" \
  'a turn with a reading: session resumed on the plan shows ""'

# S7: an idle session is no reason to run claude, so its limit must not need a run.
assert_go_test_goes_red \
  "S7 a restart of the daemon takes the limits away" \
  "$SWEEP_GO" \
  $'\t\tif first {\n' \
  $'\t\tif first && ctx == nil { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_ALimitOutlivesTheDaemon" \
  'FAIL: TestClaudeModelLimits_ALimitOutlivesTheDaemon'

# ── Phase 6 ─────────────────────────────────────────────────────────────────

# T1: the poller alone tries again 30 seconds after a failure.
assert_go_test_goes_red \
  "T1 claude is started again right after a failure" \
  "$SWEEP_GO" \
  $'.Sub(last) < claudeRunInterval {\n' \
  $'.Sub(last) < claudeRunInterval-5*time.Minute { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_TheIntervalHoldsAfterAFailureAndAGrant" \
  '5 minutes of turns with a claude that fails'

# T2: the address behind the request is rate limited.
assert_go_test_goes_red \
  "T2 claude runs for a session that nobody uses" \
  "$SWEEP_GO" \
  $'.at) >= claudeUseWindow {\n' \
  $'.at) < 0*claudeUseWindow { // mutated (#2410 fixture)\n' \
  "$SERVICES_PKG" \
  "TestClaudeModelLimits_ClaudeRunsOnlyWhileASessionIsInUse" \
  'an hour with an idle session'

if [[ $fails -gt 0 ]]; then
  echo "claude-usage-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "claude-usage-mutations: ok"
