#!/usr/bin/env bash
# codex-resets-mutations_test.sh — the committed mutation fixtures for the open limit
# resets of a Codex subscription (issue #2380). A guard a change ADDS has no "before
# the fix" to run red (docs/testing-philosophy.md), so each one is broken on purpose
# here and its target test must go red with its own message.
#
# No row runs the real codex: every target test has a script or a stand-in process in
# its place. The rules of the clients are broken in platforms/web/quotaResets.test.js.
#
# Phase 1 — consent
#   C1 the sweep not asking for the grant; end to end
#   C2 grant-all granting the permission; end to end
#   C3 the daemon offering the row and not starting the sweep
#   C4 a revoke leaving what is known
#   C5 a new grant right after a revoke keeping it
# Phase 2 — the run of codex
#   R1 the API key of the daemon passed on
#   R2 another home than the session's
#   R3 codex looked up through PATH
#   R4 a revoke ending codex and leaving what it started
#   R5 a codex that gave no answer left running until the time limit
#   R6 a fifth message sent
#   R7 an output that something else holds open read on after a revoke
# Phase 3 — the answer
#   N1 another account's answer taken
#   N2 an answer without a number read as 0
#   N3 a reset with an unknown status listed
#   N4 the whole title kept, control characters and all
#   N5 an entry that cannot be read spoiling the count
# Phase 4 — what is shown, and when codex runs
#   S1 an expired reset still shown
#   S2 a 0 that nobody said
#   S3 an answer shown after a day
#   S4 the resets put on another account's reading
#   S5 a transcript pass losing them
#   S6 codex run every five minutes
#   S7 an idle account asked every hour
#   S8 codex run in a home that is signed in to another account
# Phase 5 — the daemon's own run is no session
#   O1 in the scanner
#
# Shape follows tools/lib/antigravity-usage-mutations_test.sh: tools/mutate.sh applies
# each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: codex-resets-mutations — $1 not found" >&2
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
  echo "FAIL: codex-resets-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "codex-resets-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/codex-resets-mutations_test.sh" >&2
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

PROGRAM_GO="core/adapters/outbound/codexresets/program.go"
MESSAGES_GO="core/adapters/outbound/codexresets/messages.go"
ANSWER_GO="core/adapters/outbound/codexresets/answer.go"
PERMISSION_GO="core/adapters/outbound/codexresets/permission.go"
AGENTCLI_GO="core/adapters/outbound/agentcli/agentcli.go"
DOMAIN_GO="core/domain/session/limit_resets.go"
SWEEP_GO="core/application/services/codexresetssweep.go"
RESETS_GO="core/application/services/limitresets.go"
ENRICHER_GO="core/application/services/metadata_enricher.go"
POLLER_GO="core/application/services/accountpoller.go"
EFFECTS_GO="core/cmd/irrlichd/codexresets_effects.go"
STARTUP_GO="core/cmd/irrlichd/startup.go"
AGENT_GO="core/adapters/inbound/agents/codex/agent.go"
RESETS_PKG="./core/adapters/outbound/codexresets/"
DOMAIN_PKG="./core/domain/session/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

# C1: without the grant codex must not run at all.
assert_go_test_goes_red \
  "C1 a sweep that does not ask for the grant runs codex unasked" \
  "$EFFECTS_GO" \
  $'\t\treturn perms.Granted(codexresets.Name, agent.AccountAPIPermissionKey) && perms' \
  $'\t\treturn (perms != nil || perms.Granted(codexresets.Name, agent.AccountAPIPermissionKey)) /* mutated (#2380 fixture) */ && perms' \
  "$DAEMON_PKG" \
  "TestCodexLimitResets_EndToEnd" \
  'before any answer: the resets = '

# C2: a grant-all daemon is the recording rig; nobody gave their word there.
assert_go_test_goes_red \
  "C2 a grant-all daemon runs codex with the login of the user" \
  "$PERMISSION_GO" \
  $'\t\t\tRequiresExplicitGrant: true,\n' \
  $'\t\t\tRequiresExplicitGrant: false, // mutated (#2380 fixture)\n' \
  "$DAEMON_PKG" \
  "TestCodexLimitResets_GrantAllGrantsNothing" \
  'a grant-all daemon ran codex 1 times'

# C3: the smoke test reads the line that the sweep logs when it starts.
assert_go_test_goes_red \
  "C3 the consent row is offered and no sweep runs" \
  "$STARTUP_GO" \
  $'\t\tgo deps.CodexResetsSweeper.Run(detectorCtx)\n' \
  $'\t\t_ = deps.CodexResetsSweeper.Run // mutated (#2380 fixture)\n' \
  "$DAEMON_PKG" \
  "TestDaemonStartupSmoke" \
  'the codex-limit-resets consent row is offered, but no sweep runs'

# C4: a second grant starts anew, and does not show what was known before.
assert_go_test_goes_red \
  "C4 a revoke leaves what is known" \
  "$SWEEP_GO" \
  $'\t} else {\n\t\ts.deps.Resets.Forget()\n' \
  $'\t} else {\n\t\t_ = s.deps.Resets.Forget // mutated (#2380 fixture)\n' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_RevokeRemovesAndForgets" \
  'granted again: a shows 2/0, want -'

# C5: the revoke and the new grant came between two ticks.
assert_go_test_goes_red \
  "C5 a new grant shows what was known before the revoke" \
  "$SWEEP_GO" \
  $'\t\tclear(s.failing)\n\t\ts.deps.Resets.Forget()\n' \
  $'\t\tclear(s.failing) // mutated (#2380 fixture)\n' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_ANewGrantStartsAnew" \
  'revoked and granted within a minute: a shows 2/0, want -'

# ── Phase 2 ─────────────────────────────────────────────────────────────────

# R1: with an API key codex could report on another account.
assert_go_test_goes_red \
  "R1 the environment of the daemon reaches codex" \
  "$AGENTCLI_GO" \
  $'slices.Contains(passedOn, name) {' \
  $'name != "PATH" || slices.Contains(passedOn, name) { // mutated (#2380 fixture)' \
  "$RESETS_PKG" \
  "TestProgram_RunsTheOneCommand" \
  'codex got OPENAI_API_KEY='

# R2: the login of an account is in the home of its sessions.
assert_go_test_goes_red \
  "R2 codex runs with another home than the one of the session" \
  "$PROGRAM_GO" \
  $'programPath, homeVariable+"="+p.Home)' \
  $'programPath, homeVariable+"=") // mutated (#2380 fixture)' \
  "$RESETS_PKG" \
  "TestProgram_RunsTheOneCommand" \
  'codex did not get CODEX_HOME=/the/codex/home'

# R3: PATH is set by whoever started the daemon.
assert_go_test_goes_red \
  "R3 codex is taken from a folder in PATH" \
  "$AGENTCLI_GO" \
  $'\tif path, err := pathutil.Resolve(name); err == nil {\n' \
  $'\t_ = pathutil.Resolve // mutated (#2380 fixture)\n\tif path := filepath.Join(os.Getenv("PATH"), name); path != name {\n' \
  "$RESETS_PKG" \
  "TestInstalledCodex_LooksInFixedFoldersOnly" \
  'found through PATH'

# R4: codex and a process it started.
assert_go_test_goes_red \
  "R4 a revoke ends codex alone" \
  "$AGENTCLI_GO" \
  $'syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)' \
  $'syscall.Kill(cmd.Process.Pid, syscall.SIGKILL) /* mutated (#2380 fixture) */' \
  "$RESETS_PKG" \
  "TestProgram_ACancelEndsEverythingCodexStarted" \
  'its child, process'

# R5: the next poll waits for the one before it.
assert_go_test_goes_red \
  "R5 a codex that gave no answer runs on" \
  "$PROGRAM_GO" \
  $'\tif err != nil {\n\t\tend()\n\t}\n' \
  $'\t_ = end // mutated (#2380 fixture)\n' \
  "$RESETS_PKG" \
  "TestProgram_FailuresAreClassifiedAndRepeatNothing/too_much_on_one_line" \
  'codex was waited for'

# R6: the one thing that can never be taken back.
assert_go_test_goes_red \
  "R6 codex is sent a message that is not in the closed list" \
  "$MESSAGES_GO" \
  $'\tdetailed, err := t.read(askDetails, detailsID, account)\n' \
  $'\t_ = t.send(`{"id":4,"method":"account/other"}`) // mutated (#2380 fixture)\n\tdetailed, err := t.read(askDetails, detailsID, account)\n' \
  "$RESETS_PKG" \
  "TestProgram_SendsTheClosedList/two_open" \
  'codex was sent ['

# R7: a process that left the group of codex outlives the revoke.
assert_go_test_goes_red \
  "R7 a revoke leaves the daemon reading" \
  "$PROGRAM_GO" \
  $'\tstop := context.AfterFunc(ctx, func() { _ = out.Close() })\n' \
  $'\tstop := context.AfterFunc(ctx, func() {}) // mutated (#2380 fixture)\n' \
  "$RESETS_PKG" \
  "TestProgram_ACancelEndsTheReadOfAnOutputHeldOpen" \
  'the output was still read 30s after the cancel'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

# N1: codex can be signed in to another account by then.
assert_go_test_goes_red \
  "N1 the answer about another account is taken" \
  "$ANSWER_GO" \
  $'if account == "" || a.AccountID != account {' \
  $'if account == "" { // mutated (#2380 fixture)' \
  "$DAEMON_PKG" \
  "TestCodexLimitResets_AnotherAccountsAnswerIsRefused" \
  'another account'

# N2: no number is unknown, and unknown is never 0.
assert_go_test_goes_red \
  "N2 an answer without a number reads as 0" \
  "$ANSWER_GO" \
  $'\tif a.Resets == nil || a.Resets.AvailableCount == nil || *a.Resets.AvailableCount < 0 {\n\t\treturn keptResetsJSON{}, errNoCount\n' \
  $'\tif a.Resets == nil || a.Resets.AvailableCount == nil || *a.Resets.AvailableCount < 0 {\n\t\treturn keptResetsJSON{}, nil // mutated (#2380 fixture)\n' \
  "$RESETS_PKG" \
  "TestAnswer_Unknown" \
  'a missing field: '

# N3: only a reset that is certainly open has a line of its own.
assert_go_test_goes_red \
  "N3 a reset with an unknown status is listed" \
  "$ANSWER_GO" \
  $'if r.Status != statusAvailable || ' \
  $'if /* mutated (#2380 fixture) */ ' \
  "$RESETS_PKG" \
  "TestAnswer_CountAndList" \
  'an unknown status: '

# N4: the title is another company's text in Irrlicht's window.
assert_go_test_goes_red \
  "N4 a title is kept as it came" \
  "$ANSWER_GO" \
  $'\t\t\ttitle := cleanTitle(*r.Title)\n' \
  $'\t\t\ttitle := *r.Title // mutated (#2380 fixture)\n' \
  "$RESETS_PKG" \
  "FuzzAnswer" \
  'a title that is not clean'

# N5: a new kind of entry must not cost the count.
assert_go_test_goes_red \
  "N5 an entry that cannot be read spoils the list" \
  "$ANSWER_GO" \
  $'\t\tif json.Unmarshal(entry, &r) != nil {\n\t\t\tcontinue\n' \
  $'\t\tif json.Unmarshal(entry, &r) != nil {\n\t\t\treturn nil // mutated (#2380 fixture)\n' \
  "$RESETS_PKG" \
  "TestAnswer_CountAndList" \
  'a status that is no text: '

# ── Phase 4 ─────────────────────────────────────────────────────────────────

# S1: nobody asks again just because a reset expired.
assert_go_test_goes_red \
  "S1 an expired reset is still shown" \
  "$DOMAIN_GO" \
  $'if reset.ExpiresAt == 0 || reset.ExpiresAt > now.Unix() {' \
  $'if reset.ExpiresAt >= 0 || reset.ExpiresAt > now.Unix() { // mutated (#2380 fixture)' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_AnExpiredResetGoesWithoutAnAnswer" \
  'when it expires: a shows 3/2, want 2/1'

# S2: only the provider may say 0.
assert_go_test_goes_red \
  "S2 the last reset expiring reads as 0" \
  "$DOMAIN_GO" \
  $'\t\tif r.Available <= 0 {\n' \
  $'\t\tif r.Available < 0 { // mutated (#2380 fixture)\n' \
  "$DOMAIN_PKG" \
  "TestLimitResets_At" \
  'the last one expired: nobody said 0'

# S3: after a day of failures nobody knows any more.
assert_go_test_goes_red \
  "S3 an answer is shown after a day" \
  "$DOMAIN_GO" \
  $'const LimitResetsMaxAge = 24 * time.Hour' \
  $'const LimitResetsMaxAge = 48 * time.Hour // mutated (#2380 fixture)' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_AGoodAnswerLastsADay" \
  'a day of failures: a shows 2/0, want -'

# S4: two accounts never mix.
assert_go_test_goes_red \
  "S4 a reading shows the resets of another account" \
  "$RESETS_GO" \
  $'\tknown, ok := a.known[account]\n' \
  $'\tknown, ok := a.known[account]\n\tfor _, known = range a.known { // mutated (#2380 fixture)\n\t\tok = true\n\t}\n' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_AccountsNeverMix" \
  'two accounts: '

# S5: the transcript does not carry them.
assert_go_test_goes_red \
  "S5 the next turn loses the resets" \
  "$ENRICHER_GO" \
  $'\te.resets.Stamp(state)\n' \
  $'\t_ = e.resets // mutated (#2380 fixture)\n' \
  "$DAEMON_PKG" \
  "TestCodexLimitResets_EndToEnd" \
  'after a turn: '

# S6: OpenAI refuses who asks too often, and codex with them.
assert_go_test_goes_red \
  "S6 codex runs every five minutes" \
  "$POLLER_GO" \
  $'(req.Idle || now.Sub(e.obs.LastAttempt) < req.MinInterval)' \
  $'(req.Idle || now.Sub(e.obs.LastAttempt) < 0*req.MinInterval) /* mutated (#2380 fixture) */' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_HowOftenCodexRuns" \
  'a minute less than 12 idle hours: codex ran'

# S7: resets change rarely, and nobody is looking.
assert_go_test_goes_red \
  "S7 an idle account is asked every hour" \
  "$SWEEP_GO" \
  $'\tcodexResetsIdleInterval  = 12 * time.Hour\n' \
  $'\tcodexResetsIdleInterval  = time.Hour // mutated (#2380 fixture)\n' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_HowOftenCodexRuns" \
  'a minute less than 12 idle hours: codex ran 12 times, want 1'

# S8: it would answer about that one, or create files where nobody signed in.
assert_go_test_goes_red \
  "S8 codex runs in a home with another login" \
  "$SWEEP_GO" \
  $'ok && seen.Ref == account {' \
  $'ok { // mutated (#2380 fixture)' \
  "$SERVICES_PKG" \
  "TestCodexResetsSweep_AHomeWithAnotherLoginIsNotAsked" \
  'logged in as '

# ── Phase 5 ─────────────────────────────────────────────────────────────────

# O1: an app-server is no session.
assert_go_test_goes_red \
  "O1 the scanner makes a row for the run of the daemon" \
  "$AGENT_GO" \
  $'\t\t\tSessionHostArgv: IsAppServerArgv,\n' \
  $'\t\t\tSessionHostArgv: nil, // mutated (#2380 fixture)\n' \
  "$DAEMON_PKG" \
  "TestCodexLimitResets_OwnRunIsNoSession" \
  'the scanner made a row for the daemon'

if [[ $fails -gt 0 ]]; then
  echo "codex-resets-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "codex-resets-mutations: ok"
