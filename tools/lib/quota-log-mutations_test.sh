#!/usr/bin/env bash
# quota-log-mutations_test.sh — the committed mutation fixtures for the log of
# quota readings (issue #2378). A rule a change ADDS has no "before the fix" to
# run red (docs/testing-philosophy.md), so each one is broken on purpose here
# and its target test must go red with its own message.
#
# Phase 1 — what a row is (session/quota_reading.go, filesystem/quota_log.go)
#   V1 a changed percentage not seen as new
#   V2 an unchanged value never stored again
#   V3 99.96 stored as the same value as 100
#   V4 a reset time that moves by seconds seen as new
#   V5 a limit that is no allowance stored
#   V6 a reading from before the log began stored
#   V7 rows kept for ever
#   V8 a stored reading that lost its product stored again
#   V9 trouble with one file stopping the log
#   V10 a reading that a failed poll repeats stored
# Phase 2 — whose reading it is
#   I1 two accounts counted as one subscription
#   I2 two model groups counted as one subscription
#   I3 the name of an API key taken for a model group
#   I4 a separate limit counted as the general one
#   I5 the Codex reader not saying which limit a record is about
# Phase 3 — the past of Codex
#   C1 readings from after the log began filled in
#   C2 a filled-in row not marked
#   C3 the fill-in running again
#   C4 the fill-in running again after the state was lost
#   C5 a read that stopped in the middle stored
#   C6 a revoked permission not stopping the read
#   C7 a file from before the range opened
#   C8 the default sessions folder not looked up in the home folder
#   C9 the daemon asking for no permission; end to end
# Phase 4 — which readings get there
#   R1 an unchanged answer of a poll not handed on
#   R2 a repeated answer after a failed poll handed on
#   R3 a new session's reading not handed on
#   R4 a later reading of a session not handed on
#   R5 the daemon not connecting its sources to the log; end to end
#   R6 the polls left out of that
#
# Shape follows tools/lib/copilot-quota-mutations_test.sh: tools/mutate.sh
# applies each mutation and restores byte-for-byte without touching git.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: quota-log-mutations — $1 not found" >&2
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
  echo "FAIL: quota-log-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# A dirty tree must not silently pass: mutate.sh needs a clean tree for its
# post-restore check. Hard failure in CI/strict mode, a loud skip locally.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "quota-log-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/quota-log-mutations_test.sh" >&2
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

LOG_GO="core/adapters/outbound/filesystem/quota_log.go"
READING_GO="core/domain/session/quota_reading.go"
HISTORY_GO="core/adapters/inbound/agents/codex/limit_history.go"
ROOT_GO="core/adapters/inbound/agents/codex/hookinstaller.go"
LIMITS_GO="core/adapters/inbound/agents/codex/parser_ratelimit.go"
REFRESH_GO="core/application/services/accountrefresh.go"
NEW_SESSION_GO="core/application/services/session_detector_new_session.go"
ACTIVITY_GO="core/application/services/session_detector_activity_pass.go"
STARTUP_GO="core/cmd/irrlichd/startup.go"
MAIN_GO="core/cmd/irrlichd/main.go"
WIRING_GO="core/cmd/irrlichd/quota_log.go"
LOG_PKG="./core/adapters/outbound/filesystem/"
CODEX_PKG="./core/adapters/inbound/agents/codex/"
SERVICES_PKG="./core/application/services/"
DAEMON_PKG="./core/cmd/irrlichd/"

# ── Phase 1 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "V1 a changed percentage is not seen as new" \
  "$READING_GO" \
  'math.Floor(w.UsedPercent*10), w.ResetsAt/60' \
  'math.Floor(w.UsedPercent*0), w.ResetsAt/60' \
  "$LOG_PKG" \
  "TestQuotaLog_ARowPerValueAndHour" \
  'rows = [40], want [40 41]'

assert_go_test_goes_red \
  "V2 an unchanged value is never stored again" \
  "$LOG_GO" \
  'return !stored || r.Hour() > last' \
  'return !stored || last < 0' \
  "$LOG_PKG" \
  "TestQuotaLog_ARowPerValueAndHour" \
  'rows = [40], want [40 40]'

assert_go_test_goes_red \
  "V3 99.96 is stored as the same value as 100" \
  "$READING_GO" \
  'math.Floor(w.UsedPercent*10), w.ResetsAt/60' \
  'math.Round(w.UsedPercent*10), w.ResetsAt/60' \
  "$LOG_PKG" \
  "TestQuotaLog_ARowPerValueAndHour" \
  'rows = [99.96], want [99.96 100]'

assert_go_test_goes_red \
  "V4 a reset time that moves by seconds is seen as new" \
  "$READING_GO" \
  'math.Floor(w.UsedPercent*10), w.ResetsAt/60' \
  'math.Floor(w.UsedPercent*10), w.ResetsAt' \
  "$LOG_PKG" \
  "TestQuotaLog_ARowPerValueAndHour" \
  'rows = [40 40 40], want [40]'

assert_go_test_goes_red \
  "V5 a limit that is no allowance is stored" \
  "$READING_GO" \
  'if s.Windows[i].IsSubscriptionAllowance() {' \
  'if s.Windows[i].UsedPercent >= 0 {' \
  "$LOG_PKG" \
  "TestQuotaLog_LeavesOutWhatSaysNothingNew" \
  'want nothing'

assert_go_test_goes_red \
  "V6 a reading from before the log began is stored" \
  "$LOG_GO" \
  'if row.TS < l.state.Since || !l.seen.isNews(row) {' \
  'if !l.seen.isNews(row) {' \
  "$LOG_PKG" \
  "TestQuotaLog_ARowPerValueAndHour" \
  'rows = [40 41], want [41]'

assert_go_test_goes_red \
  "V7 rows are kept for ever" \
  "$LOG_GO" \
  'r.TS < oldest {' \
  'oldest < 0 {' \
  "$LOG_PKG" \
  "TestQuotaLog_KeepsRowsFor400Days" \
  'rows = [40,41], want [41]'

assert_go_test_goes_red \
  "V8 a stored reading that lost its product is stored again" \
  "$READING_GO" \
  'fmt.Fprintf(h, "%q", r.PlanType)' \
  'fmt.Fprintf(h, "%q %q", r.Product, r.PlanType)' \
  "$LOG_PKG" \
  "TestQuotaLog_ARowPerValueAndHour" \
  'rows = [40 40], want [40]'

assert_go_test_goes_red \
  "V9 trouble with one file stops the log" \
  "$LOG_GO" \
  $'\treturn l, errors.Join(errs...)\n' \
  $'\tif err := errors.Join(errs...); err != nil {\n\t\treturn nil, err\n\t}\n\treturn l, nil\n' \
  "$LOG_PKG" \
  "TestQuotaLog_StoresOnWithAnUnreadableFile" \
  'want a log and the permission error'

assert_go_test_goes_red \
  "V10 a reading that a failed poll repeats is stored" \
  "$READING_GO" \
  's == nil || s.RetrievalFailure != "" || ' \
  's == nil || ' \
  "$LOG_PKG" \
  "TestQuotaLog_LeavesOutWhatSaysNothingNew" \
  'want nothing'

# ── Phase 2 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "I1 two accounts are counted as one subscription" \
  "$READING_GO" \
  '[]string{r.Provider, r.AccountRef, r.QuotaScope, r.QuotaID}' \
  '[]string{r.Provider, r.QuotaScope, r.QuotaID}' \
  "$LOG_PKG" \
  "TestQuotaLog_NeverMixesSubscriptions" \
  'stored {"anthropic_a.jsonl":["a||"]'

assert_go_test_goes_red \
  "I2 two model groups are counted as one subscription" \
  "$READING_GO" \
  '[]string{r.Provider, r.AccountRef, r.QuotaScope, r.QuotaID}' \
  '[]string{r.Provider, r.AccountRef, r.QuotaScope}' \
  "$LOG_PKG" \
  "TestQuotaLog_NeverMixesSubscriptions" \
  'stored {"anthropic_a.jsonl":["a||"]'

assert_go_test_goes_red \
  "I3 the name of an API key is taken for a model group" \
  "$READING_GO" \
  'if s.QuotaScope == QuotaScopeModelGroup || s.QuotaScope == QuotaScopeLimit {' \
  'if s.QuotaID != "" {' \
  "$LOG_PKG" \
  "TestQuotaLog_NeverMixesSubscriptions" \
  '"anthropic_unconfirmed_k.jsonl":["|api_key|k"]'

assert_go_test_goes_red \
  "I4 a separate limit is counted as the general one" \
  "$READING_GO" \
  ' || s.QuotaScope == QuotaScopeLimit {' \
  ' {' \
  "$LOG_PKG" \
  "TestQuotaLog_FillInCodexPast" \
  'FillInCodexPast = 3, <nil>, want 4 rows'

assert_go_test_goes_red \
  "I5 the Codex reader does not say which limit a record is about" \
  "$LIMITS_GO" \
  $'\t\tsnap.QuotaScope, snap.QuotaID = session.QuotaScopeLimit, v\n' \
  $'\t\tsnap.QuotaScope, snap.QuotaID = session.QuotaScopeLimit, ""\n' \
  "$CODEX_PKG" \
  "TestReadLimitHistory_NamesASeparateLimit" \
  'limits = [":" ":" "limit:"], want [":" ":" "limit:codex_other"]'

# ── Phase 3 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "C1 readings from after the log began are filled in" \
  "$LOG_GO" \
  'ok && row.TS < since {' \
  'ok && since > 0 {' \
  "$LOG_PKG" \
  "TestQuotaLog_FillInCodexPast" \
  'FillInCodexPast = 6, <nil>, want 4 rows'

assert_go_test_goes_red \
  "C2 a filled-in row is not marked" \
  "$LOG_GO" \
  'row.AccountRef, row.FilledIn = "", true' \
  'row.AccountRef, row.FilledIn = "", false' \
  "$LOG_PKG" \
  "TestQuotaLog_FillInCodexPast" \
  'is not marked as filled in without an account'

assert_go_test_goes_red \
  "C3 the fill-in runs again" \
  "$LOG_GO" \
  'state.CodexPastDone = true' \
  'state.CodexPastDone = false' \
  "$LOG_PKG" \
  "TestQuotaLog_FillInCodexPast" \
  'FillInCodexPast = 1, <nil>, want 0 rows'

assert_go_test_goes_red \
  "C4 the fill-in runs again after the state was lost" \
  "$LOG_GO" \
  'errors.Is(err, fs.ErrNotExist) && !hasRows' \
  'errors.Is(err, fs.ErrNotExist)' \
  "$LOG_PKG" \
  "TestQuotaLog_LostState/removed" \
  'done = false'

assert_go_test_goes_red \
  "C5 a read that stopped in the middle is stored" \
  "$LOG_GO" \
  $'\tif err != nil {\n\t\treturn 0, err\n\t}\n\t// The files come' \
  $'\tif err != nil && len(rows) == 0 {\n\t\treturn 0, err\n\t}\n\t// The files come' \
  "$LOG_PKG" \
  "TestQuotaLog_FailedFillInStoresNothing" \
  'a failed read gave 1 rows'

assert_go_test_goes_red \
  "C6 a revoked permission does not stop the read" \
  "$HISTORY_GO" \
  $'\t\tcase !granted():\n' \
  $'\t\tcase false:\n' \
  "$CODEX_PKG" \
  "TestReadLimitHistory_NeedsThePermission" \
  'revoked after two files: [1 2 3], <nil>'

assert_go_test_goes_red \
  "C7 a file from before the range is opened" \
  "$HISTORY_GO" \
  'info.ModTime().Before(from)' \
  'info.ModTime().IsZero()' \
  "$CODEX_PKG" \
  "TestReadLimitHistory_FileOlderThanTheRangeIsNotOpened" \
  'permission denied, want none'

assert_go_test_goes_red \
  "C8 the default sessions folder is not looked up in the home folder" \
  "$ROOT_GO" \
  'agentpaths.AbsRoot(sessionsDir())' \
  'agentpaths.AbsRoot("/" + sessionsDir())' \
  "$CODEX_PKG" \
  "TestReadLimitHistory_SessionsFolder" \
  'in the default folder: [], <nil>, want [7]'

# C9 and R5 build and boot the daemon.
assert_go_test_goes_red \
  "C9 the daemon asks for no permission" \
  "$STARTUP_GO" \
  'return deps.PermService.Granted(codex.AdapterName, codex.PermissionKeyTranscripts)' \
  'return deps.PermService.Granted(codex.AdapterName, codex.PermissionKeyTranscripts) || true' \
  "$DAEMON_PKG" \
  "TestDaemonStoresQuotaReadings" \
  'without the permission the log holds ['

# ── Phase 4 ─────────────────────────────────────────────────────────────────

assert_go_test_goes_red \
  "R1 an unchanged answer of a poll is not handed on" \
  "$REFRESH_GO" \
  $'\tp.recordQuota.record(&snap)\n' \
  '' \
  "$SERVICES_PKG" \
  "TestAccountPoller_HandsFreshReadingsToTheRecorder" \
  'recorded readings [] seconds after the first poll'

assert_go_test_goes_red \
  "R2 a repeated answer after a failed poll is handed on" \
  "$REFRESH_GO" \
  $'\t\treturn &snap, err\n\t}\n\tp.recordQuota' \
  $'\t\tp.recordQuota.record(&snap)\n\t\treturn &snap, err\n\t}\n\tp.recordQuota' \
  "$SERVICES_PKG" \
  "TestAccountPoller_HandsFreshReadingsToTheRecorder" \
  'a failed poll recorded a reading'

assert_go_test_goes_red \
  "R3 a new session's reading is not handed on" \
  "$NEW_SESSION_GO" \
  $'\td.recordQuotaReading(state)\n' \
  '' \
  "$SERVICES_PKG" \
  "TestDetector_HandsQuotaReadingsToTheRecorder" \
  'after the session was found, want its reading of 10%'

assert_go_test_goes_red \
  "R4 a later reading of a session is not handed on" \
  "$ACTIVITY_GO" \
  $'\td.recordQuotaReading(state)\n' \
  '' \
  "$SERVICES_PKG" \
  "TestDetector_HandsQuotaReadingsToTheRecorder" \
  'after the activity, want its reading of 20%'

assert_go_test_goes_red \
  "R5 the daemon does not connect its sources to the log" \
  "$MAIN_GO" \
  $'\tconnectQuotaLog(quotaLog, logger, accountPoller, detector)\n' \
  '' \
  "$DAEMON_PKG" \
  "TestDaemonStoresQuotaReadings/granted" \
  'with a new session the log holds ['

assert_go_test_goes_red \
  "R6 the polls are left out of that" \
  "$WIRING_GO" \
  $'\tpolls.SetQuotaRecorder(record)\n' \
  $'\t_ = polls\n' \
  "$DAEMON_PKG" \
  "TestConnectQuotaLog_StoresFromBothSources" \
  'source 0 got no recorder'

if [[ $fails -gt 0 ]]; then
  echo "quota-log-mutations: $fails mutation(s) did not behave as required" >&2
  exit 1
fi
echo "quota-log-mutations: ok"
