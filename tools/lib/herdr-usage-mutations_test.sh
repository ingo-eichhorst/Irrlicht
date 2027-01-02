#!/usr/bin/env bash
# herdr-usage-mutations_test.sh — committed mutation fixtures for issues #2061
# and #2374 (everything from "Herdr refusing a request" on).
#
# #2061 adds cost and token provenance to the daemon (Phase A) and the
# `irrlicht-ls --herdr-usage` mode that turns it into Factory's schema-1 usage
# document (Phase B). Everything it adds is a guard or a derived value with no
# "before the fix" to run red, so each mutation below removes what one piece
# protects and requires a named test to go red with a named message.
#
# Most of them target TestHerdrUsage_PipelineKeepsUnknownsNull, which runs the
# whole path — tailer, tailer→domain conversion, coverage stamp, MergeMetrics,
# served JSON, formatter — so a provenance field dropped at ANY stage of it
# turns a null back into a zero there. The formatter goldens start from a JSON
# fixture and could not see that.
#
# tools/mutate.sh owns the mechanics (exact-once anchor, byte-for-byte
# restore) and this file must not re-improvise them.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME=herdr-usage-mutations

need() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $1 not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a clean tree" >&2
  echo "  for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A stale or ambiguous anchor means the"
    echo "      guard's source moved and this fixture needs updating — not that the guard is fine."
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
  # The red line itself, so a run's log shows what failed and not only that
  # something did.
  grep -F -- "$want" <<<"$out" | head -1 | sed 's/^[[:space:]]*/      red: /'
  return 0
}

LS_PKG=./core/cmd/irrlicht-ls/
PIPELINE=TestHerdrUsage_PipelineKeepsUnknownsNull

# ── Phase A: the unpriced marking ───────────────────────────────────────────
# Without it an unpriced model's 0 is summed into the cost, and the document
# shows the priced part as the whole cost.
assert_go_test_goes_red \
  "not marking an unpriced model prints its partial cost instead of null" \
  "core/pkg/tailer/cost_provenance.go" \
  $'\tp.unpriced[name] = true\n' \
  $'\t_ = name\n' \
  "$LS_PKG" "$PIPELINE" \
  "want null: local-unpriced's tokens were never priced"

# ── Phase A: the provider-cost early return's record ────────────────────────
# applyContribution drops a provider-cost turn's tokens; without the record the
# document prints the dropped tokens as counted zeros.
assert_go_test_goes_red \
  "not recording a provider-cost turn prints its dropped tokens as 0" \
  "core/pkg/tailer/tailer_tokens.go" \
  $'\t\tt.providerCostSeen = true\n\t\treturn\n' \
  $'\t\treturn\n' \
  "$LS_PKG" "$PIPELINE" \
  "the turn's tokens were dropped for its provider cost"

# ── Phase A: the tailer→domain conversion ───────────────────────────────────
assert_go_test_goes_red \
  "MetricsConverter.Convert dropping UnpricedModels" \
  "core/application/replayengine/metrics.go" \
  $'\t\tUnpricedModels:                    copyStrings(m.UnpricedModels),\n' \
  $'\n' \
  "$LS_PKG" "$PIPELINE" \
  "want null: local-unpriced's tokens were never priced"

# ── Phase A: the live merge allowlist ───────────────────────────────────────
assert_go_test_goes_red \
  "newMergedMetrics dropping TokensUnobserved" \
  "core/domain/session/metrics_merge.go" \
  $'\t\tTokensUnobserved: newM.TokensUnobserved,\n' \
  $'\n' \
  "$LS_PKG" "$PIPELINE" \
  "the turn's tokens were dropped for its provider cost"

# ── Phase A: the coverage stamp ─────────────────────────────────────────────
# Without the adapter's declaration every token count is withheld, including
# the ones that were counted.
assert_go_test_goes_red \
  "the metrics adapter not stamping the adapter's coverage" \
  "core/adapters/outbound/metrics/adapter.go" \
  $'\ta.stampUsageCoverage(result, adapter)\n' \
  $'\n' \
  "$LS_PKG" "$PIPELINE" \
  "want 1000000"

# ── Phase A: hermes' store path records its provenance ─────────────────────
assert_go_test_goes_red \
  "hermes not naming the price table for a priced session" \
  "core/adapters/inbound/agents/hermes/metrics.go" \
  $'\tif priced {\n\t\tm.PricingSource = cm.PriceTableSource()\n\t\treturn\n\t}\n' \
  $'\tif priced {\n\t\treturn\n\t}\n' \
  "./core/adapters/inbound/agents/hermes/" "TestPriceSession_RecordsCostProvenance" \
  "want 2, litellm, none"

assert_go_test_goes_red \
  "hermes not listing an unpriced model" \
  "core/adapters/inbound/agents/hermes/metrics.go" \
  $'\tm.UnpricedModels = []string{rawModel}\n' \
  $'\t_ = rawModel\n' \
  "./core/adapters/inbound/agents/hermes/" "TestPriceSession_RecordsCostProvenance" \
  "want none and [gpt-5.6-luna]"

# ── Phase A: the declaration agrees with adapters.json ──────────────────────
# No shipped column says token_usage is "absent", so the mutation creates one:
# Claude Code declares all four token types, and its column now says it has no
# token reporting.
assert_go_test_goes_red \
  "a column saying token_usage is absent while its adapter declares token types" \
  "replaydata/agents/adapters.json" \
  $'    "claudecode": {\n      "maturity": "beta",\n      "capabilities": {\n' \
  $'    "claudecode": {\n      "maturity": "beta",\n      "capabilities": {\n        "token_usage": "absent",\n' \
  "./tools/onboarding-factory/cmd/of/" "TestUsageCoverage_AgreesWithTheCapabilityModel" \
  "says token_usage is absent"

# ── Finished subagents (#2061 review finding 1) ────────────────────────────
# The daemon deletes a subagent's session at parent-ready (cleanupChildren) or
# on the liveness sweep; the record the detector keeps is what still lists it.
assert_go_test_goes_red \
  "not retaining a removed child drops it from the usage document" \
  "core/application/services/session_detector_finished_subagents.go" \
  $'\td.retainFinishedSubagent(state)\n' \
  $'\n' \
  "./core/cmd/irrlichd/" "TestHerdrUsage_ListsSubagentsTheDaemonHasRemoved" \
  "a subagent the daemon removed at parent-ready must still be listed"

assert_go_test_goes_red \
  "reading a removed child's transcript without observe consent" \
  "core/application/services/session_detector_finished_subagents.go" \
  $'\tif !d.observeAllowed(state.Adapter) {\n\t\treturn state.Metrics\n\t}\n' \
  $'\n' \
  "./core/application/services/" "TestSessionDetector_RetainedUsageHonoursObserveConsent" \
  "with observe consent withheld"

assert_go_test_goes_red \
  "keeping the stored metrics instead of the transcript's tail" \
  "core/application/services/session_detector_finished_subagents.go" \
  $'\treturn session.MergeMetrics(fresh, state.Metrics)\n' \
  $'\t_ = fresh\n\treturn state.Metrics\n' \
  "./core/application/services/" "TestSessionDetector_RetainedUsageReadsTheTranscriptTail" \
  "not the stored 5/1"

assert_go_test_goes_red \
  "pruning a root that still exists" \
  "core/adapters/outbound/filesystem/finished_subagents.go" \
  $'\t\tcase rootExists(rootID):\n' \
  $'\t\tcase false && rootExists(rootID):\n' \
  "./core/adapters/outbound/filesystem/" "TestFinishedSubagentStore_PruneOrphansKeepsLiveRootsForever" \
  "want live-child (its root exists)"

assert_go_test_goes_red \
  "never pruning a root that has been gone past the window" \
  "core/adapters/outbound/filesystem/finished_subagents.go" \
  $'\t\tcase now-r.MissingSince > int64(FinishedSubagentRetention/time.Second):\n' \
  $'\t\tcase false:\n' \
  "./core/adapters/outbound/filesystem/" "TestFinishedSubagentStore_PruneOrphansKeepsLiveRootsForever" \
  "after the window:"

assert_go_test_goes_red \
  "listing a still-live subagent twice, once from its stale record" \
  "core/cmd/irrlicht-ls/herdrusage_fetch.go" \
  $'\t\tif f.SessionID == "" || seen[f.SessionID] {\n' \
  $'\t\tif f.SessionID == "" {\n' \
  "$LS_PKG" "TestHerdrUsage_Goldens/finished_subagents" \
  "document differs from testdata/herdr-usage/finished-subagents/want.json"

# ── Not here: Claude Code's ExcludesSubagents evidence ──────────────────────
# TestUsageCoverage_ParentIgnoresSubagentUsageSummary is held by two sites, in
# claudecode/parser.go and parser_usage.go; as run on 2026-11-21 each
# single-site mutation
# left it green and only both together turned it red. mutate.sh takes one
# anchor, so that lock is documented in the test itself instead.

# ── Phase B: the requested pane, and only it ────────────────────────────────
assert_go_test_goes_red \
  "matching sessions regardless of pane answers for every pane" \
  "core/cmd/irrlicht-ls/herdrusage_pane.go" \
  $'\tif l == nil || l.HerdrPaneID != p.paneID {\n' \
  $'\tif l == nil {\n' \
  "$LS_PKG" "TestHerdrUsage_Goldens/two_panes" \
  "document differs from testdata/herdr-usage/two-panes/want-p"

# ── Phase B: the ambiguous-pane refusal ─────────────────────────────────────
assert_go_test_goes_red \
  "answering a pane id seen on two herdr servers instead of refusing" \
  "core/cmd/irrlicht-ls/herdrusage_pane.go" \
  $'\tif want == "" && len(sockets) > 1 {\n' \
  $'\tif false && want == "" && len(sockets) > 1 {\n' \
  "$LS_PKG" "TestHerdrUsage_SamePaneOnTwoServersIsRefused" \
  "exit 0, want 2"

# ── Herdr refusing a request (#2374) ────────────────────────────────────────
# herdr 0.8.0 refused the daemon's pane.list for as long as it has existed, and
# nothing said so. The line in the log is what makes the next such case visible.
LIFECYCLE_PKG=./core/adapters/inbound/agents/processlifecycle/
REFUSAL=TestHerdrRefusalIsLoggedOncePerServerAndCode

assert_go_test_goes_red \
  "not logging a herdr refusal" \
  "core/adapters/inbound/agents/processlifecycle/herdrpane.go" \
  $'\t\tnoteHerdrRefusal(socketPath, call.method, refusedWith)\n' \
  $'\n' \
  "$LIFECYCLE_PKG" "$REFUSAL" \
  "want one per server"

assert_go_test_goes_red \
  "logging a herdr refusal every time" \
  "core/adapters/inbound/agents/processlifecycle/herdrrefusal.go" \
  $'\therdrRefusals.logged[refusal] = true\n' \
  $'\n' \
  "$LIFECYCLE_PKG" "$REFUSAL" \
  "want one per server"

assert_go_test_goes_red \
  "letting an ordinary refusal use up the server's only line" \
  "core/adapters/inbound/agents/processlifecycle/herdrrefusal.go" \
  $'herdrRefusal{socketPath: socketPath, code: code}\n' \
  $'herdrRefusal{socketPath: socketPath}\n' \
  "$LIFECYCLE_PKG" "$REFUSAL" \
  "want a line for each of the third server's two codes"

assert_go_test_goes_red \
  "the daemon not wiring the refusal log" \
  "core/cmd/irrlichd/startup_permissions.go" \
  $'\tprocesslifecycle.LogHerdrRefusals(logger)\n' \
  $'\n' \
  "./core/cmd/irrlichd/" "TestDaemon_LogsAHerdrServerThatRefuses" \
  "the daemon did not log herdr server"

assert_go_test_goes_red \
  "sending pane.list without params" \
  "core/adapters/inbound/agents/processlifecycle/herdrpane.go" \
  $'"id": "irrlicht:" + call.method, "method": call.method, "params": params,\n' \
  $'"id": "irrlicht:" + call.method, "method": call.method,\n' \
  "./core/cmd/irrlichd/" "TestHerdrUsage_PiIsAnsweredInItsFirstTurnAndAfterItsProcessEnded" \
  "into pi's first turn usage is"

assert_go_test_goes_red \
  "scanning again for a pane that was found" \
  "core/adapters/inbound/agents/processlifecycle/herdrpane.go" \
  $'\tRememberHerdrPane(pid, pane, socketPath)\n' \
  $'\n' \
  "$LIFECYCLE_PKG" "TestAdoptHerdrPaneScansOnce" \
  "over 3 reads, want 1"

# ── The process of a pi session that has just begun (#2374) ─────────────────
PI_PID=TestDiscoverPID_FindsThePiANewSessionWasStartedIn

assert_go_test_goes_red \
  "leaving a new pi session without its process until the refresh" \
  "core/adapters/inbound/agents/pi/pid.go" \
  $'\t\treturn startedFor(transcriptPath)\n' \
  $'\t\treturn 0, nil\n' \
  "./core/adapters/inbound/agents/pi/" "$PI_PID" \
  "session of this pi: pid 0"

# Any pi in the directory would do then, and the session it really runs is
# removed as replaced.
assert_go_test_goes_red \
  "giving a new session a pi that was not started for it" \
  "core/adapters/inbound/agents/processlifecycle/discovery.go" \
  $'if started.After(at) || at.Sub(started) > within {\n' \
  $'if started.IsZero() {\n' \
  "./core/adapters/inbound/agents/pi/" "$PI_PID" \
  "this pi had run for longer: pid"

assert_go_test_goes_red \
  "giving a new session a pi that has one already" \
  "core/adapters/inbound/agents/pi/pid.go" \
  $'\twithin := min(headerDelay, header.Timestamp.Sub(previousSession(transcriptPath, header.Timestamp)))\n' \
  $'\twithin := headerDelay\n' \
  "./core/adapters/inbound/agents/pi/" "$PI_PID" \
  "this pi has a session already: pid"

# ── Sessions that ended in a pane (#2374) ───────────────────────────────────
SERVICES_PKG=./core/application/services/
STORE_PKG=./core/adapters/outbound/filesystem/
STORE=core/adapters/outbound/filesystem/finished_sessions.go

assert_go_test_goes_red \
  "not retaining an ended session leaves the pane empty" \
  "core/application/services/session_detector_finished_subagents.go" \
  $'\td.retainFinishedSession(state)\n' \
  $'\n' \
  "./core/cmd/irrlichd/" "TestHerdrUsage_PiIsAnsweredInItsFirstTurnAndAfterItsProcessEnded" \
  "after the process ended usage is"

assert_go_test_goes_red \
  "retaining a session that ended while no daemon ran" \
  "core/application/services/session_detector_finished_sessions.go" \
  $'|| !d.seeded.Load() ||' \
  $'||' \
  "$SERVICES_PKG" "TestSessionDetector_ASessionThatEndedWithoutADaemonIsNotRetained" \
  "want none"

assert_go_test_goes_red \
  "retaining an ended session without the launcher permission" \
  "core/application/services/session_detector_finished_sessions.go" \
  $' || !d.pidMgr.launcherGranted() {\n' \
  $' {\n' \
  "$SERVICES_PKG" "TestSessionDetector_AnEndedSessionIsNotRetainedWithoutTheLauncherPermission" \
  "want none without the permission"

assert_go_test_goes_red \
  "not telling the store which sessions are running" \
  "core/cmd/irrlichd/handlers.go" \
  $'finished.addTo(&resp, r.URL.Query()["include"], sessions)\n' \
  $'finished.addTo(&resp, r.URL.Query()["include"], nil)\n' \
  "./core/cmd/irrlichd/" "TestHandleGetSessions_AnEndedSessionBehindARunningOneStaysGone" \
  "beside the running session 1 ended ones were served"

assert_go_test_goes_red \
  "not repeating a write that failed" \
  "$STORE" \
  $'\tif unchanged && !s.unsaved {\n' \
  $'\tif unchanged {\n' \
  "$STORE_PKG" "TestFinishedSessionStore_AFailedWriteIsRepeated" \
  "want one not to come back"

assert_go_test_goes_red \
  "leaving an expired session on disk until somebody asks" \
  "core/application/services/session_detector_run.go" \
  $'\t\t\td.expireFinishedSessions()\n' \
  $'\n' \
  "$SERVICES_PKG" "TestSessionDetector_AnEndedSessionsUsageLeavesTheDiskUnasked" \
  "want the pane and no session"

assert_go_test_goes_red \
  "keeping an ended session's usage past its 10 minutes" \
  "$STORE" \
  $'\t\tif age >= session.FinishedSessionRetention {\n' \
  $'\t\tif false {\n' \
  "$STORE_PKG" "TestFinishedSessionStore_KeepsUsageForTenMinutes" \
  "want only the pane and the time"

# A record that is only left out beside a running session comes back once that
# session is gone, and a reader of differences charges it to the next run.
assert_go_test_goes_red \
  "hiding a record behind a running session instead of dropping it" \
  "$STORE" \
  $'\terr := s.storeLocked(next)\n\treturn s.records, err' \
  $'\treturn next, nil' \
  "$STORE_PKG" "TestFinishedSessionStore_ARecordBehindARunningSessionIsGoneForGood" \
  "want one not to come back"

assert_go_test_goes_red \
  "keeping an earlier agent's session beside the next one's" \
  "$STORE" \
  $' || old.InPane(pane) && old.FinishedAt <= rec.FirstSeen {\n' \
  $' {\n\t\t\t_ = pane\n' \
  "$STORE_PKG" "TestFinishedSessionStore_TheNextAgentOfThePaneReplacesTheRecord" \
  "one had ended before they began"

assert_go_test_goes_red \
  "listing an ended session beside the one that runs" \
  "core/cmd/irrlicht-ls/herdrusage.go" \
  $'\tif len(doc.Sessions) > 0 {\n\t\treturn doc, nil\n\t}\n' \
  $'\n' \
  "$LS_PKG" "TestHerdrUsage_Goldens/ended_but_another_one_runs" \
  "document differs from testdata/herdr-usage/ended/want-live.json"

assert_go_test_goes_red \
  "an empty document without its reason" \
  "core/cmd/irrlicht-ls/herdrusage.go" \
  $'\t\tdoc.Unavailable = map[string]string{"sessions": noSessionReason(ended)}\n' \
  $'\n' \
  "$LS_PKG" "TestHerdrUsage_Goldens/empty_pane" \
  "document differs from testdata/herdr-usage/two-panes/want-empty.json"

assert_go_test_goes_red \
  "saying nothing ran in a pane whose session ended long ago" \
  "core/cmd/irrlicht-ls/herdrusage_ended.go" \
  $'\tif len(ended) == 0 {\n' \
  $'\tif len(ended) < 2 {\n' \
  "$LS_PKG" "TestHerdrUsage_Goldens/ended_too_long_ago" \
  "document differs from testdata/herdr-usage/ended/want-expired.json"

# ── What a Codex session's usage counts (#2374) ─────────────────────────────
assert_go_test_goes_red \
  "not noticing usage without a count of cache writes" \
  "core/adapters/inbound/agents/codex/parser.go" \
  $'\tp.noteGaps(raw, ev.Tokens, cumBreakdown)\n' \
  $'\n' \
  "$LS_PKG" "$PIPELINE" \
  "tokens.cache_write = 0, want <nil>"

assert_go_test_goes_red \
  "forgetting after a restart what was not counted before it" \
  "core/adapters/inbound/agents/codex/parser_usage.go" \
  $'\t\tp.gaps = tailer.UsageGaps{CacheWrites: p.cursor.Total() > 0}\n' \
  $'\t\tp.gaps = tailer.UsageGaps{}\n' \
  "./core/adapters/inbound/agents/codex/" "TestParser_UsageCoverageFollowsTheFile" \
  "cache_write"

assert_go_test_goes_red \
  "a cost without the cache writes that have no price" \
  "core/pkg/tailer/cost_provenance.go" \
  $'\tif written > 0 && t.capacityMgr != nil &&' \
  $'\tif false && written > 0 && t.capacityMgr != nil &&' \
  "$LS_PKG" "$PIPELINE" \
  "want it to name \"gpt-writes-unpriced (cache writes)\""

# ── The limits of every account (#2374) ─────────────────────────────────────
ACCOUNTS_PKG=./core/adapters/inbound/accounts/
SESSION_PKG=./core/domain/session/
ACCOUNTS_DOC=core/domain/session/accounts_document.go

assert_go_test_goes_red \
  "answering without the user's permission" \
  "core/adapters/inbound/accounts/handler.go" \
  $'\t\tif !granted() {\n' \
  $'\t\tif false && !granted() {\n' \
  "$ACCOUNTS_PKG" "TestHandler" \
  "without the permission: 200"

assert_go_test_goes_red \
  "letting grant-all open the accounts to other programs" \
  "core/adapters/inbound/accounts/permission.go" \
  $'\t\t\tRequiresExplicitGrant: true,\n' \
  $'\n' \
  "./core/cmd/irrlichd/" "TestConsentCatalog_ExplicitGrantPermissionsSurviveGrantAll" \
  "antigravity-plan-quota/account-api"

assert_go_test_goes_red \
  "answering other machines" \
  "core/cmd/irrlichd/accounts.go" \
  $'localhostOnly(accounts.NewHandler(' \
  $'(accounts.NewHandler(' \
  "./core/cmd/irrlichd/" "TestAccountsRouteAnswersLoopbackOnly" \
  "from 192.0.2.10:54321: 200, want 403"

assert_go_test_goes_red \
  "naming an account after an email address" \
  "core/domain/session/account_usage.go" \
  $'strings.Contains(a.Ref, "@")' \
  $'strings.Contains(a.Ref, "\\x00")' \
  "$SESSION_PKG" "TestPublicRef" \
  ", want none"

assert_go_test_goes_red \
  "passing on the figure of a window that has ended" \
  "$ACCOUNTS_DOC" \
  $'\tover := w.Over(now)\n' \
  $'\tover := false && w.Over(now)\n' \
  "$SESSION_PKG" "TestBuildAccountsDocument_Unknowns" \
  "nulls with"

assert_go_test_goes_red \
  "sharing a window whose account is not confirmed" \
  "$ACCOUNTS_DOC" \
  $'\tcase unconfirmed:\n' \
  $'\tcase false && unconfirmed:\n' \
  "$SESSION_PKG" "TestBuildAccountsDocument_Unknowns" \
  "nulls with"

assert_go_test_goes_red \
  "a lower reading of an idle session renewing the age" \
  "core/domain/session/account_usage.go" \
  $'\t\tif next.UsedPercent > w.UsedPercent-minPlanRise && ' \
  $'\t\tif ' \
  "$SERVICES_PKG" "TestAccountUsage_IdleSessionsChangeNothing" \
  ": window = "

assert_go_test_goes_red \
  "giving the cost of the window before to the new one" \
  "core/application/services/account_usage.go" \
  $'\t\tw.dropCostsBefore(taken.SharedSince)\n' \
  $'\n' \
  "$SERVICES_PKG" "TestAccountUsage_ANewWindowStartsAtZero" \
  "sessions = "

assert_go_test_goes_red \
  "overwriting stored windows that could not be read" \
  "core/application/services/account_usage.go" \
  $'\tif t.loadErr != nil {\n\t\treturn // reported at the start\n' \
  $'\tif false {\n\t\treturn // reported at the start\n' \
  "$SERVICES_PKG" "TestAccountUsage_NeverOverwritesWhatItCouldNotRead" \
  "saves over a file that could not be read"

assert_go_test_goes_red \
  "one entry for all logins whose account is not confirmed" \
  "core/application/services/account_usage.go" \
  $'\tif i := session.LoginOf(logins, read); i >= 0 {\n\t\treturn logins[i].Login, true\n' \
  $'\tif i := session.LoginOf(logins, read); i >= -1 {\n\t\treturn logins[max(i, 0)].Login, true\n' \
  "$SERVICES_PKG" "TestAccountUsage_UnconfirmedLoginsStayApart" \
  "logins listed, want"

assert_go_test_goes_red \
  "trusting the zeros of a price cache from before they meant something" \
  "core/pkg/capacity/remote.go" \
  $'\tif cached.Config.Version != cacheVersion {\n' \
  $'\tif false && cached.Config.Version != cacheVersion {\n' \
  "./core/pkg/capacity/" "TestACacheFromBeforeTheFlagKnowsNoZeroRate" \
  "LacksCacheWritePrice(zero) = false, want true"

assert_go_test_goes_red \
  "the daemon not telling the windows what a session costs" \
  "core/cmd/irrlichd/startup_storage.go" \
  $'\tplanUsage.SetCostRecorder(usage.ObserveCost)\n' \
  $'\n' \
  "./core/cmd/irrlichd/" "TestDaemonSharesAWindowAmongItsSessions" \
  "and 10 unattributed"

# herdr cuts off what is longer, which leaves half a JSON document.
assert_go_test_goes_red \
  "printing an accounts document longer than herdr keeps" \
  "core/cmd/irrlicht-ls/herdroutput.go" \
  $'\tif len(out) > limit {\n' \
  $'\tif false && len(out) > limit {\n' \
  "$LS_PKG" "TestHerdrAccounts_StaysWithinTheLimit|TestHerdrUsage_StaysWithinTheLimit" \
  "bytes of at most 60000"

assert_go_test_goes_red \
  "exit 1 instead of 3 while the permission is missing" \
  "core/cmd/irrlicht-ls/herdraccounts.go" \
  $'\t\treturn doc, exitNotAllowed, fmt.Errorf("%s", reason)\n' \
  $'\t\treturn doc, 1, fmt.Errorf("%s", reason)\n' \
  "$LS_PKG" "TestHerdrAccounts_FailuresAreOneStderrLine" \
  "no permission: exit 1"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
