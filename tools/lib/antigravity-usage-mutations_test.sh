#!/usr/bin/env bash
# antigravity-usage-mutations_test.sh — the committed mutation fixtures for the
# Antigravity plan quota (issue #2366). A guard a change ADDS has no "before the
# fix" to run red (docs/testing-philosophy.md), so each one is broken on purpose
# here and its target test must go red with its own message.
#
# No row runs the real agy: every target test has a script or a stand-in process
# in its place.
#
# Phase 1 — consent
#   C1 the sweep not asking for the grant; end to end
#   C2 grant-all granting the permission; end to end
#   C3 the daemon offering the row and not starting the sweep
# Phase 2 — the run of agy
#   A1 the daemon's whole environment passed on, API keys among it
#   A2 the log option left out, so that agy writes a log that names the account
#   A3 the whole answer handed on, not the allowlisted part
#   A4 agy looked up through PATH
#   A5 a revoke ending agy and leaving what it started
# Phase 3 — the daemon's own run is no session
#   O1 in the scanner
#   O2 in the search for a conversation's process
#   O3 in the host gate's search
# Phase 4 — which windows
#   W1 an unknown bucket shown
#   W2 a model shown another pool's buckets
#   W3 a reset that is past shown
# Phase 5 — which session
#   S1 every model shown the Gemini limits
#   S2 a conversation of the desktop app shown them
#   S3 agy run for a conversation that is not open
#   S4 agy run for a conversation that is open and not in use
#   S5 such a conversation losing its reading to a run that failed
#
# Shape follows tools/lib/copilot-quota-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: antigravity-usage-mutations — $1 not found" >&2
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
  echo "FAIL: antigravity-usage-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "antigravity-usage-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/antigravity-usage-mutations_test.sh" >&2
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

PROGRAM_GO="core/adapters/outbound/antigravityusage/program.go"
INSTALLED_GO="core/adapters/outbound/antigravityusage/installed.go"
ANSWER_GO="core/adapters/outbound/antigravityusage/answer.go"
PERMISSION_GO="core/adapters/outbound/antigravityusage/permission.go"
SWEEP_GO="core/application/services/antigravityusagesweep.go"
EFFECTS_GO="core/cmd/irrlichd/antigravityusage_effects.go"
STARTUP_GO="core/cmd/irrlichd/startup.go"
AGENT_GO="core/adapters/inbound/agents/antigravity/agent.go"
PID_GO="core/adapters/inbound/agents/antigravity/pid.go"
USAGE_PKG="./core/adapters/outbound/antigravityusage/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

# C1: without the grant agy must not run at all.
assert_go_test_goes_red \
  "C1 a sweep that does not ask for the grant runs agy unasked" \
  "$EFFECTS_GO" \
  $'\t\t\treturn perms.Granted(antigravityusage.Name, agent.AccountAPIPermissionKey)\n' \
  $'\t\t\treturn perms != nil || perms.Granted(antigravityusage.Name, agent.AccountAPIPermissionKey) // mutated (#2366 fixture)\n' \
  "$DAEMON_PKG" \
  "TestAntigravityPlan_EndToEnd" \
  'before any answer: a reading is shown'

# C2: a grant-all daemon is the recording rig; nobody gave their word there.
assert_go_test_goes_red \
  "C2 a grant-all daemon runs agy with the login of the user" \
  "$PERMISSION_GO" \
  $'\t\t\tRequiresExplicitGrant: true,\n' \
  $'\t\t\tRequiresExplicitGrant: false, // mutated (#2366 fixture)\n' \
  "$DAEMON_PKG" \
  "TestAntigravityPlan_GrantAllGrantsNothing" \
  'a grant-all daemon ran agy 1 times'

# C3: the smoke test reads the line that the sweep logs when it starts.
assert_go_test_goes_red \
  "C3 the consent row is offered and no sweep runs" \
  "$STARTUP_GO" \
  $'\t\tgo deps.AntigravityUsageSweeper.Run(detectorCtx)\n' \
  $'\t\t_ = deps.AntigravityUsageSweeper.Run // mutated (#2366 fixture)\n' \
  "$DAEMON_PKG" \
  "TestDaemonStartupSmoke" \
  'the antigravity-plan-quota consent row is offered, but no sweep runs'

# ── Phase 2 ─────────────────────────────────────────────────────────────────

# A1: with an API key agy could report on another account.
assert_go_test_goes_red \
  "A1 the environment of the daemon reaches agy" \
  "$PROGRAM_GO" \
  $'slices.Contains(passedOn, name) {' \
  $'name != "PATH" || slices.Contains(passedOn, name) { // mutated (#2366 fixture)' \
  "$USAGE_PKG" \
  "TestProgram_RunsTheOneCommand" \
  'agy got GEMINI_API_KEY='

# A2: agy's log names the account.
assert_go_test_goes_red \
  "A2 agy runs without the option that keeps its log away" \
  "$PROGRAM_GO" \
  $'\tcmd := exec.CommandContext(ctx, agy, usageArgs...)\n' \
  $'\tcmd := exec.CommandContext(ctx, agy, usageArgs[2:]...) // mutated (#2366 fixture)\n' \
  "$USAGE_PKG" \
  "TestProgram_RunsTheOneCommand" \
  'agy ran with "usage --json"'

# A3: what Fetch returns is what the poller keeps.
assert_go_test_goes_red \
  "A3 the whole answer reaches the cache of the poller" \
  "$PROGRAM_GO" \
  $'\tbody, err := Redact(out.Bytes())\n' \
  $'\tbody, err := out.Bytes(), error(nil) // mutated (#2366 fixture)\n' \
  "$USAGE_PKG" \
  "TestProgram_RunsTheOneCommand" \
  'body = {"status":"SUCCESS","email":"someone@example.com"'

# A4: PATH is set by whoever started the daemon.
assert_go_test_goes_red \
  "A4 agy is taken from a folder in PATH" \
  "$INSTALLED_GO" \
  $'\tif path, err := pathutil.Resolve("agy"); err == nil {\n' \
  $'\t_ = pathutil.Resolve // mutated (#2366 fixture)\n\tif path := filepath.Join(os.Getenv("PATH"), "agy"); path != "agy" {\n' \
  "$USAGE_PKG" \
  "TestInstalledAgy_LooksInFixedFoldersOnly" \
  'found through PATH'

# A5: agy and a process it started.
assert_go_test_goes_red \
  "A5 a revoke ends agy alone" \
  "$PROGRAM_GO" \
  $'syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)' \
  $'syscall.Kill(cmd.Process.Pid, syscall.SIGKILL) /* mutated (#2366 fixture) */' \
  "$USAGE_PKG" \
  "TestProgram_ACancelEndsEverythingAgyStarted" \
  'its child, process'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

# O1: seen red before the exclusion was written, too.
assert_go_test_goes_red \
  "O1 the scanner makes a row for the run of the daemon" \
  "$AGENT_GO" \
  $'\t\t\tExcludeArgv:      isUsageRun,\n' \
  $'\t\t\tExcludeArgv:      nil, // mutated (#2366 fixture)\n' \
  "$DAEMON_PKG" \
  "TestAntigravityUsage_OwnRunIsNoSession/agy/the_scanner" \
  'the scanner made a row for the daemon'

# O2: for both names of the executable.
assert_go_test_goes_red \
  "O2 a conversation is bound to the run of the daemon" \
  "$PID_GO" \
  $'\tif isServer(argv) || isUsageRun(argv) {\n' \
  $'\tif isServer(argv) { // mutated (#2366 fixture)\n' \
  "$DAEMON_PKG" \
  "TestAntigravityUsage_OwnRunIsNoSession/the_Homebrew_cask/the_process_of_a_conversation" \
  'may be one'

# O3: the host gate would judge a process without a terminal.
assert_go_test_goes_red \
  "O3 the host gate judges the run of the daemon" \
  "$PID_GO" \
  $'(ProcessName, cwd, disambiguate, isUsageRun)' \
  $'(ProcessName, cwd, disambiguate, nil /* mutated (#2366 fixture) */)' \
  "$DAEMON_PKG" \
  "TestAntigravityUsage_OwnRunIsNoSession/agy/the_process_the_host_gate_judges" \
  'may be one'

# ── Phase 4 ─────────────────────────────────────────────────────────────────

# W1: nothing says what a new bucket counts or how long its window is.
assert_go_test_goes_red \
  "W1 a bucket that is not in the table is shown" \
  "$ANSWER_GO" \
  $'\t\t\tif !known || kind.pool != pool {\n' \
  $'\t\t\tif known && kind.pool != pool { // mutated (#2366 fixture)\n' \
  "$USAGE_PKG" \
  "TestBuildSnapshot_LeavesOutWhatItCannotShow" \
  'an unknown bucket beside a good bucket'

# W2: the two pools are used up separately.
assert_go_test_goes_red \
  "W2 a Gemini model shows the limits of Claude and GPT" \
  "$ANSWER_GO" \
  $'\t\t\tif !known || kind.pool != pool {\n' \
  $'\t\t\tif !known { // mutated (#2366 fixture)\n' \
  "$USAGE_PKG" \
  "TestBuildSnapshot_ShowsThePoolsOwnWindows" \
  'paid, Gemini: windows ='

# W3: such a window says nothing about now.
assert_go_test_goes_red \
  "W3 a window whose reset is past is shown" \
  "$ANSWER_GO" \
  $'\tif err != nil || !reset.After(fetchedAt) || session.ResetTooFarAhead' \
  $'\tif err != nil || /* mutated (#2366 fixture) */ session.ResetTooFarAhead' \
  "$USAGE_PKG" \
  "TestBuildSnapshot_LeavesOutWhatItCannotShow" \
  'a past reset alone'

# W4: the clients make one chip per quota id.
assert_go_test_goes_red \
  "W4 the limits of Claude and GPT stand behind the chip of Gemini" \
  "$ANSWER_GO" \
  $'\t\tQuotaID:             string(pool),\n' \
  $'\t\tQuotaID:             string(PoolGemini), // mutated (#2366 fixture)\n' \
  "$USAGE_PKG" \
  "TestBuildSnapshot_SaysWhereTheReadingComesFrom" \
  'Product:Antigravity (Claude and GPT) ConfirmedAccountRef: QuotaScope:model_group AttributionEvidence:user-asserted QuotaID:Gemini'

# ── Phase 5 ─────────────────────────────────────────────────────────────────

# S1: the model decides which limits a session draws on.
assert_go_test_goes_red \
  "S1 every model shows the Gemini limits" \
  "$SWEEP_GO" \
  $'\treturn antigravityusage.PoolOf(st.Metrics.ModelName)\n' \
  $'\treturn antigravityusage.PoolGemini // mutated (#2366 fixture)\n' \
  "$SERVICES_PKG" \
  "TestAntigravityUsageSweep_BindsByModel" \
  'the sweep wrote'

# S2: nothing shows that the desktop app uses the login of agy.
assert_go_test_goes_red \
  "S2 a conversation of the desktop app shows the limits" \
  "$SWEEP_GO" \
  $' || !s.deps.IsCLI(st.TranscriptPath) || ' \
  $' || /* mutated (#2366 fixture) */ ' \
  "$DAEMON_PKG" \
  "TestAntigravityPlan_EndToEnd" \
  'a conversation of the desktop app shows'

# S3: a closed conversation shows no limits, so it is no reason to run agy.
assert_go_test_goes_red \
  "S3 agy runs for a conversation that is closed" \
  "$SWEEP_GO" \
  $' || st.PID <= 0 || ' \
  $' || /* mutated (#2366 fixture) */ ' \
  "$SERVICES_PKG" \
  "TestAntigravityUsageSweep_WithoutASessionAgyDoesNotRun" \
  'agy ran 1 times, want 0'

# S4: an answer in Google's forum calls polling a risk. Seen red before the rule
# was written, too.
assert_go_test_goes_red \
  "S4 agy runs on for a conversation that nobody uses" \
  "$SWEEP_GO" \
  $'\t\tIdle:           idle,\n' \
  $'\t\tIdle:           false, // mutated (#2366 fixture)\n' \
  "$SERVICES_PKG" \
  "TestAntigravityUsageSweep_AnIdleConversationDoesNotRunAgy" \
  'an hour of an open, idle conversation: agy ran 13 times, want 1'

# S5: the run was not about that conversation.
assert_go_test_goes_red \
  "S5 a failed run takes the reading off a conversation that nobody uses" \
  "$SWEEP_GO" \
  $' && !s.inUse(st) {\n' \
  $' && false { // mutated (#2366 fixture)\n' \
  "$SERVICES_PKG" \
  "TestAntigravityUsageSweep_AnIdleConversationKeepsItsReading" \
  'a failed run after the daemon'

if [[ $fails -gt 0 ]]; then
  echo "antigravity-usage-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "antigravity-usage-mutations: ok"
