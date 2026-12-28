#!/usr/bin/env bash
# bg-subagent-reap-mutations_test.sh — committed mutation fixture for issue
# #2184: a running background subagent is no longer promoted to ready after 90s
# of transcript silence, nor reaped as stale after 2 minutes, while its parent
# still awaits it.
#
# WHY THIS FILE EXISTS. The three red-first tests for #2184 were seen red on
# the base (the orphan promotion and the stale reap both took the child). What
# they cannot show is that each piece the fix ADDS reaches what it protects:
# the parser's launch gate, the tailer's two close paths, the ledger and its
# resume-at-EOF publish, the JSON tag the production repository depends on,
# the merge allowlist and the replay converter, and the predicate's two
# conditions. The locks pass on the base by construction. Each mutation below
# breaks one piece and requires the named test to go red with the named
# message:
#
#   0. the parser registers any agentId, not only an async launch → the
#      completed-result test goes red: a finished synchronous agent opens.
#   1. a SubagentCompletion no longer closes a launch → the status-less
#      task-notification test goes red.
#   2. TerminatedBackgroundTaskIDs no longer closes a launch → the
#      queued_command test goes red.
#   3. the ledger restore drops the open set → the restart test goes red.
#   4. the ledger save drops the open set → the restart test goes red.
#   5. the set is published only on a pass that has message history, as it
#      would be from below computeMetrics' early return → the restart test
#      goes red on the resume-at-EOF pass.
#   6. the domain field is tagged json:"-" → the JSON round-trip test goes red.
#      (The services tests stay green under this one: their mockRepo copies
#      structs. That is the reason the round-trip test exists.)
#   7. the merge allowlist drops the field → the merge test goes red.
#   8. the replay converter aliases the tailer's slice → the converter test
#      goes red.
#   9. the predicate ignores both the count and the launched-this-turn mark →
#      the liveness sweep's count-zero row (turn ended) goes red.
#  10. the predicate ignores the open set → the foreground-child lock goes red.
#  11. isOrphanedChild loses the exemption → the promotion red-first test goes
#      red again.
#  12. holdIfChildrenActive no longer passes the pass's own metrics → the
#      same-pass test goes red.
#  13. reapStaleChild loses the exemption → the liveness sweep's red-first row
#      goes red again.
#  14. the exemption also covers a deleted transcript → the deleted-transcript
#      row goes red.
#  15. the exemption also covers a ready child → the ready row goes red.
#  16. a transcript rotation keeps the previous file's launches open → the
#      tailer's rotation test goes red.
#  17. the predicate drops its pending-count term → the count-pending row
#      (turn ended) is reaped.
#  18. the predicate drops its launched-this-turn term → the this-turn row
#      (count still 0, parent reading as done) is reaped.
#  19. the open set is fed only on non-skipped events, as it would be from
#      processParsedEvent → the task-notification close test goes red: both
#      completion shapes are Skip=true.
#  20. the predicate is bounded by the parent's turn state instead, as at
#      adbe7391e → the detector test for the pass between the turn's final
#      reply and turn_duration goes red: the child is promoted.
#  21–26. the tailer's launched-this-turn mark: not set on a launch, not
#      cleared at a turn end, not published, not saved, not restored, not reset
#      on rotation → the claudecode, ledger and rotation tests go red.
#  27–29. the mark's domain plumbing: json:"-", dropped from the merge
#      allowlist, dropped from the replay converter.
#  30–33. Claude Code's system/agents_killed line (PR #2214's acceptance
#      review, finding 1): the parser no longer raises BackgroundAgentsKilled;
#      or the tailer, on it, no longer closes the open launches, no longer
#      clears the mark, or no longer sets the count to 0 → the agents_killed
#      test goes red on the matching assertion.
#  34–35. count-bearing turn ends (finding 2): a count-less turn end clears
#      the mark even after the transcript has shown a count, or the latch that
#      records a count is never set → the finding-2 test goes red: the mark
#      clears on stop_hook_summary before turn_duration.
#  36–37. the ledger save or restore drops that latch → the restart test for
#      it goes red: the first stop_hook_summary after a restart clears the
#      mark again.
#  38. a rotation keeps the latch → the tailer's latch rotation test goes red.
#  39. the latch also gates a transcript that never showed a count → the
#      launched-this-turn test goes red: a Claude Desktop session's
#      stop_hook_summary would no longer end the mark.
#
# Moving the tailer's open/close call from applyMetadata into
# processParsedEvent takes two edits in two files, which tools/mutate.sh does
# not do. Mutation 19 has the same effect in one edit: it skips the call on a
# Skip=true event, which is every event processParsedEvent never sees.
#
# Runs `go test` without -race, unlike the codex fixtures: every mutation
# recompiles its package, and the race detector adds nothing to a red/green
# verdict on a single-goroutine assertion.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on codex-appserver-placeholder-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="bg-subagent-reap-mutations"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $tool not found" >&2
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
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/bg-subagent-reap-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running this mutation)" >&2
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
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guarded source moved and this fixture needs updating — it does NOT mean the"
    echo "      guard is fine."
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
    echo "FAIL: $label — the mutation broke the BUILD rather than the guard. A fixture that"
    echo "      cannot compile proves nothing about the behavior it is meant to exercise."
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

CC="./core/adapters/inbound/agents/claudecode/"
SERVICES="./core/application/services/"
PARSER_EVENTS_FILE="core/adapters/inbound/agents/claudecode/parser_events.go"
PARSER_TOOLS_FILE="core/adapters/inbound/agents/claudecode/parser_tools.go"
TAILER_METRICS="core/pkg/tailer/tailer_metrics.go"
TAILER_BG="core/pkg/tailer/tailer_bg_agents.go"
TAILER_LEDGER="core/pkg/tailer/tailer_ledger.go"
DOMAIN_METRICS="core/domain/session/metrics.go"
DOMAIN_METRICS_MERGE="core/domain/session/metrics_merge.go"
DOMAIN_METRICS_PREDICATES="core/domain/session/metrics_predicates.go"
ROTATION="core/pkg/tailer/rotation_detect.go"
CONVERTER="core/application/replayengine/metrics.go"
REPLAY="./core/application/replayengine/"
DOMAIN="./core/domain/session/"
TAILER="./core/pkg/tailer/"
THIS_TURN='^TestTailer_BackgroundAgent_LaunchedThisTurnUntilTurnEnd$'
SUBAGENT_FILE="core/application/services/session_detector_subagent.go"
PM_FILE="core/application/services/pid_manager_reap.go"
SWEEP='^TestCheckPIDLiveness_BackgroundAgentChildQuietPastStaleAge$'
RESTART='^TestLedger_PersistsOpenBackgroundAgents$'
KILLED='^TestTailer_BackgroundAgent_AgentsKilledStopsEveryLaunch$'
COUNTED='^TestTailer_BackgroundAgent_CountlessTurnEndKeepsTheMarkOnceCountsArrive$'
LATCH_RESTART='^TestLedger_CountBearingTurnEndSurvivesRestart$'

# ── 0. the parser registers any agentId ──
assert_go_test_goes_red \
  "asyncAgentLaunchOf without the async_launched status gate" \
  "$PARSER_TOOLS_FILE" \
  'if status, _ := tur["status"].(string); status != "async_launched" {' \
  'if status, _ := tur["status"].(string); false && status != "async_launched" {' \
  "$CC" \
  '^TestParser_AsyncAgentLaunch_CompletedResultRegistersNothing$' \
  "a completed (synchronous) Agent result is not a background launch"

# ── 1. a SubagentCompletion no longer closes a launch ──
assert_go_test_goes_red \
  "the tailer without the SubagentCompletion close" \
  "$TAILER_BG" \
  $'\tfor _, c := range parsed.SubagentCompletions {\n\t\tdelete(t.openBackgroundAgents, c.AgentID)\n\t}\n' \
  '' \
  "$CC" \
  '^TestTailer_BackgroundAgent_ClosedByStatuslessTaskNotification$' \
  "open after a status-less task-notification"

# ── 2. TerminatedBackgroundTaskIDs no longer closes a launch ──
assert_go_test_goes_red \
  "the tailer without the TerminatedBackgroundTaskIDs close" \
  "$TAILER_BG" \
  $'\tfor _, id := range parsed.TerminatedBackgroundTaskIDs {\n\t\tdelete(t.openBackgroundAgents, id)\n\t}\n' \
  '' \
  "$CC" \
  '^TestTailer_BackgroundAgent_ClosedByQueuedCommandAttachment$' \
  "open after a queued_command completion"

# ── 3. the ledger restore drops the open set ──
assert_go_test_goes_red \
  "SetLedgerState without the open-set restore" \
  "$TAILER_LEDGER" \
  $'\tt.addOpenBackgroundAgents(s.OpenBackgroundAgents)\n' \
  '' \
  "$CC" \
  "$RESTART" \
  "post-restart open"

# ── 4. the ledger save drops the open set ──
assert_go_test_goes_red \
  "GetLedgerState without the open set" \
  "$TAILER_LEDGER" \
  $'\ts.OpenBackgroundAgents = t.openBackgroundAgentIDs()\n' \
  '' \
  "$CC" \
  "$RESTART" \
  "ledger OpenBackgroundAgents"

# ── 5. published only on a pass with message history ──
assert_go_test_goes_red \
  "the open set published only when MessageHistory is non-empty" \
  "$TAILER_METRICS" \
  $'\tt.metrics.OpenBackgroundAgentIDs = t.openBackgroundAgentIDs()\n' \
  $'\tif len(t.metrics.MessageHistory) > 0 {\n\t\tt.metrics.OpenBackgroundAgentIDs = t.openBackgroundAgentIDs()\n\t}\n' \
  "$CC" \
  "$RESTART" \
  "post-restart open"

# ── 6. the domain field is tagged json:"-" ──
assert_go_test_goes_red \
  "SessionMetrics.OpenBackgroundAgentIDs tagged json:\"-\"" \
  "$DOMAIN_METRICS" \
  'OpenBackgroundAgentIDs []string `json:"open_background_agent_ids,omitempty"`' \
  'OpenBackgroundAgentIDs []string `json:"-"`' \
  "./core/domain/session/" \
  '^TestSessionMetrics_OpenBackgroundAgentIDsSurviveJSON$' \
  "after a JSON round-trip"

# ── 7. the merge allowlist drops the field ──
assert_go_test_goes_red \
  "newMergedMetrics without OpenBackgroundAgentIDs" \
  "$DOMAIN_METRICS_MERGE" \
  $'\t\tOpenBackgroundAgentIDs: newM.OpenBackgroundAgentIDs,\n' \
  '' \
  "./core/domain/session/" \
  '^TestMergeMetrics_OpenBackgroundAgentIDsCopiedVerbatim$' \
  "want the new pass's [bbbb2222]"

# ── 8. the replay converter aliases the tailer's slice ──
assert_go_test_goes_red \
  "MetricsConverter.Convert aliasing OpenBackgroundAgentIDs" \
  "core/application/replayengine/metrics.go" \
  'copyStrings(m.OpenBackgroundAgentIDs)' \
  'm.OpenBackgroundAgentIDs' \
  "./core/application/replayengine/" \
  '^TestTailerToDomain_OpenBackgroundAgentIDs$' \
  "aliases the tailer slice"

# ── 9. the predicate ignores the count and the turn ──
assert_go_test_goes_red \
  "AwaitsBackgroundAgent without its may-still-run bound" \
  "$DOMAIN_METRICS_PREDICATES" \
  'return m.PendingBackgroundAgentCount > 0 || m.BackgroundAgentLaunchedThisTurn' \
  'return true' \
  "$SERVICES" \
  "$SWEEP/^background_agent_with_count_zero\$" \
  "the exemption ends when the turn ends with Claude Code counting no agents pending"

# ── 10. the predicate ignores the open set ──
assert_go_test_goes_red \
  "AwaitsBackgroundAgent without the open-set membership" \
  "$DOMAIN_METRICS_PREDICATES" \
  'return ok && slices.Contains(m.OpenBackgroundAgentIDs, id)' \
  'return ok && (id != "" || slices.Contains(m.OpenBackgroundAgentIDs, id))' \
  "$SERVICES" \
  '^TestSessionDetector_ForegroundChild_StillOrphanPromotedWhileOthersPending$' \
  "a foreground child quiet past SubagentQuietWindow must still be"

# ── 11. isOrphanedChild loses the exemption ──
assert_go_test_goes_red \
  "isOrphanedChild without the background-agent exemption" \
  "$SUBAGENT_FILE" \
  $'\tif parentMetrics.AwaitsBackgroundAgent(s.TranscriptPath) {\n\t\treturn false\n\t}\n' \
  '' \
  "$SERVICES" \
  '^TestSessionDetector_BackgroundAgentChild_NotOrphanPromotedWhileOpen$' \
  "was promoted to ready"

# ── 12. holdIfChildrenActive no longer passes the pass's own metrics ──
assert_go_test_goes_red \
  "holdIfChildrenActive without the pass's metrics" \
  "$SUBAGENT_FILE" \
  'd.finishOrphanedChildren(sessionID, metrics)' \
  'd.finishOrphanedChildren(sessionID, nil)' \
  "$SERVICES" \
  '^TestSessionDetector_BackgroundAgentChild_ExemptOnTheSamePassTheCountArrives$' \
  "the pass's own metrics name it an open background agent"

# ── 13. reapStaleChild loses the exemption ──
assert_go_test_goes_red \
  "reapStaleChild without the background-agent exemption" \
  "$PM_FILE" \
  'stale := !snap.awaitedBackgroundAgent && isStaleTranscript(snap.transcriptPath)' \
  'stale := isStaleTranscript(snap.transcriptPath)' \
  "$SERVICES" \
  "$SWEEP/^open_background_agent,_count_pending\$" \
  "was reaped by the liveness sweep, want kept"

# ── 14. the exemption also covers a deleted transcript ──
assert_go_test_goes_red \
  "reapStaleChild exempting a deleted transcript" \
  "$PM_FILE" \
  $'\t\t(isDeletedTranscript(snap.transcriptPath) &&\n' \
  $'\t\t(isDeletedTranscript(snap.transcriptPath) && !snap.awaitedBackgroundAgent &&\n' \
  "$SERVICES" \
  "$SWEEP/^background_agent_whose_transcript_was_deleted\$" \
  "a deleted transcript is reaped whatever the parent says"

# ── 15. the exemption also covers a ready child ──
assert_go_test_goes_red \
  "reapStaleChild exempting a ready child" \
  "$PM_FILE" \
  'if snap.sessionState != session.StateReady && !snap.childTranscriptGone() {' \
  'if (snap.sessionState != session.StateReady || snap.awaitedBackgroundAgent) && !snap.childTranscriptGone() {' \
  "$SERVICES" \
  "$SWEEP/^ready_background_agent\$" \
  "a ready child is reaped whatever the parent says"

# ── 16. a rotation keeps the previous file's launches open ──
assert_go_test_goes_red \
  "resetAccumulatorsForRotation without the open-set reset" \
  "core/pkg/tailer/rotation_detect.go" \
  $'\tt.openBackgroundAgents = make(map[string]struct{})\n' \
  '' \
  "./core/pkg/tailer/" \
  '^TestResetAccumulatorsForRotation_ClearsOpenBackgroundAgents$' \
  "the previous file's launches leaked"

# ── 17. a count above zero no longer exempts once the turn has ended ──
assert_go_test_goes_red \
  "AwaitsBackgroundAgent without the pending-count term" \
  "$DOMAIN_METRICS_PREDICATES" \
  'return m.PendingBackgroundAgentCount > 0 || m.BackgroundAgentLaunchedThisTurn' \
  'return m.BackgroundAgentLaunchedThisTurn' \
  "$SERVICES" \
  "$SWEEP/^open_background_agent,_count_pending\$" \
  "was reaped by the liveness sweep, want kept"

# ── 18. the launching turn no longer exempts before its count arrives ──
assert_go_test_goes_red \
  "AwaitsBackgroundAgent without the launched-this-turn term" \
  "$DOMAIN_METRICS_PREDICATES" \
  'return m.PendingBackgroundAgentCount > 0 || m.BackgroundAgentLaunchedThisTurn' \
  'return m.PendingBackgroundAgentCount > 0' \
  "$SERVICES" \
  "$SWEEP/^open_background_agent_launched_this_turn,_count_not_yet_reported\$" \
  "was reaped by the liveness sweep, want kept"

# ── 19. the open set is fed only on non-skipped events ──
assert_go_test_goes_red \
  "applyMetadata feeding the open set only when the event is not skipped" \
  "$TAILER_METRICS" \
  $'\tt.applyBackgroundAgentDeltas(parsed)\n' \
  $'\tif !parsed.Skip {\n\t\tt.applyBackgroundAgentDeltas(parsed)\n\t}\n' \
  "$CC" \
  '^TestTailer_BackgroundAgent_ClosedByTaskNotification$' \
  "open after aaaa1111's task-notification"

# ── 20. the bound reads the parent's turn state instead (adbe7391e's bound) ──
assert_go_test_goes_red \
  "AwaitsBackgroundAgent bounded by the parent's turn state" \
  "$DOMAIN_METRICS_PREDICATES" \
  'return m.PendingBackgroundAgentCount > 0 || m.BackgroundAgentLaunchedThisTurn' \
  'return m.PendingBackgroundAgentCount > 0 || !m.IsAgentDone()' \
  "$SERVICES" \
  '^TestSessionDetector_BackgroundAgentChild_ExemptWhenTheTurnEndsBeforeItsCount$' \
  "parent pass never logged"

# ── 21. a launch no longer sets the mark ──
assert_go_test_goes_red \
  "the tailer without the launched-this-turn mark" \
  "$TAILER_BG" \
  $'\t\tt.backgroundAgentLaunchedThisTurn = true\n' \
  '' \
  "$CC" \
  "$THIS_TURN" \
  "after a launch BackgroundAgentLaunchedThisTurn = false"

# ── 22. a turn end no longer clears the mark ──
assert_go_test_goes_red \
  "the tailer without the turn-end clear" \
  "$TAILER_BG" \
  $'\t\tt.backgroundAgentLaunchedThisTurn = false\n' \
  '' \
  "$CC" \
  "$THIS_TURN" \
  "after stop_hook_summary BackgroundAgentLaunchedThisTurn = true"

# ── 23. the mark is not published ──
assert_go_test_goes_red \
  "surfaceSporadicMetrics without the launched-this-turn mark" \
  "$TAILER_METRICS" \
  $'\tt.metrics.BackgroundAgentLaunchedThisTurn = t.backgroundAgentLaunchedThisTurn\n' \
  '' \
  "$CC" \
  "$THIS_TURN" \
  "after a launch BackgroundAgentLaunchedThisTurn = false"

# ── 24. the ledger save drops the mark ──
assert_go_test_goes_red \
  "GetLedgerState without the launched-this-turn mark" \
  "$TAILER_LEDGER" \
  $'\ts.BackgroundAgentLaunchedThisTurn = t.backgroundAgentLaunchedThisTurn\n' \
  '' \
  "$CC" \
  "$RESTART" \
  "ledger BackgroundAgentLaunchedThisTurn = false"

# ── 25. the ledger restore drops the mark ──
assert_go_test_goes_red \
  "SetLedgerState without the launched-this-turn mark" \
  "$TAILER_LEDGER" \
  $'\tt.backgroundAgentLaunchedThisTurn = s.BackgroundAgentLaunchedThisTurn\n' \
  '' \
  "$CC" \
  "$RESTART" \
  "post-restart BackgroundAgentLaunchedThisTurn = false"

# ── 26. a rotation keeps the previous file's mark ──
assert_go_test_goes_red \
  "resetAccumulatorsForRotation without the mark reset" \
  "$ROTATION" \
  $'\tt.backgroundAgentLaunchedThisTurn = false\n' \
  '' \
  "$TAILER" \
  '^TestResetAccumulatorsForRotation_ClearsOpenBackgroundAgents$' \
  "the previous file's mark leaked"

# ── 27. the domain field is tagged json:"-" ──
assert_go_test_goes_red \
  "SessionMetrics.BackgroundAgentLaunchedThisTurn tagged json:\"-\"" \
  "$DOMAIN_METRICS" \
  'BackgroundAgentLaunchedThisTurn bool `json:"background_agent_launched_this_turn,omitempty"`' \
  'BackgroundAgentLaunchedThisTurn bool `json:"-"`' \
  "$DOMAIN" \
  '^TestSessionMetrics_OpenBackgroundAgentIDsSurviveJSON$' \
  "BackgroundAgentLaunchedThisTurn is lost"

# ── 28. the merge allowlist drops the mark ──
assert_go_test_goes_red \
  "newMergedMetrics without BackgroundAgentLaunchedThisTurn" \
  "$DOMAIN_METRICS_MERGE" \
  $'\t\tBackgroundAgentLaunchedThisTurn: newM.BackgroundAgentLaunchedThisTurn,\n' \
  '' \
  "$DOMAIN" \
  '^TestMergeMetrics_OpenBackgroundAgentIDsCopiedVerbatim$' \
  "merged BackgroundAgentLaunchedThisTurn = false"

# ── 29. the replay converter drops the mark ──
assert_go_test_goes_red \
  "MetricsConverter.Convert without BackgroundAgentLaunchedThisTurn" \
  "$CONVERTER" \
  $'\t\tBackgroundAgentLaunchedThisTurn:   m.BackgroundAgentLaunchedThisTurn,\n' \
  '' \
  "$REPLAY" \
  '^TestTailerToDomain_BackgroundAgentLaunchedThisTurn$' \
  "BackgroundAgentLaunchedThisTurn = false after Convert"

# ── 30. the parser no longer raises the agents_killed signal ──
assert_go_test_goes_red \
  "handleSystemEvent without BackgroundAgentsKilled" \
  "$PARSER_EVENTS_FILE" \
  $'\t\tev.BackgroundAgentsKilled = true\n' \
  '' \
  "$CC" \
  "$KILLED" \
  "open after agents_killed = [aaaa1111 bbbb2222]"

# ── 31. agents_killed no longer closes the open launches ──
assert_go_test_goes_red \
  "stopAllBackgroundAgents without closing the open set" \
  "$TAILER_BG" \
  $'\tclear(t.openBackgroundAgents)\n' \
  '' \
  "$CC" \
  "$KILLED" \
  "open after agents_killed = [aaaa1111 bbbb2222]"

# ── 32. agents_killed no longer clears the mark ──
assert_go_test_goes_red \
  "stopAllBackgroundAgents without clearing the launched-this-turn mark" \
  "$TAILER_BG" \
  $'\tclear(t.openBackgroundAgents)\n\tt.backgroundAgentLaunchedThisTurn = false\n' \
  $'\tclear(t.openBackgroundAgents)\n' \
  "$CC" \
  "$KILLED" \
  "after agents_killed BackgroundAgentLaunchedThisTurn = true"

# ── 33. agents_killed no longer sets the count to 0 ──
assert_go_test_goes_red \
  "stopAllBackgroundAgents without zeroing the pending count" \
  "$TAILER_BG" \
  $'\tt.lastPendingBackgroundAgentCount = 0\n' \
  '' \
  "$CC" \
  "$KILLED" \
  "after agents_killed PendingBackgroundAgentCount = 1"

# ── 34. a count-less turn end clears the mark after a count was seen ──
assert_go_test_goes_red \
  "the turn-end clear without the count-bearing gate" \
  "$TAILER_BG" \
  'if parsed.EventType == "turn_done" && (carriesCount || !t.turnEndCountSeen) {' \
  'if parsed.EventType == "turn_done" {' \
  "$CC" \
  "$COUNTED" \
  "after stop_hook_summary BackgroundAgentLaunchedThisTurn = false, want true"

# ── 35. the count-seen latch is never set ──
assert_go_test_goes_red \
  "the tailer without setting the count-seen latch" \
  "$TAILER_BG" \
  $'\t\tt.turnEndCountSeen = true\n' \
  '' \
  "$CC" \
  "$COUNTED" \
  "after stop_hook_summary BackgroundAgentLaunchedThisTurn = false, want true"

# ── 36. the ledger save drops the latch ──
assert_go_test_goes_red \
  "GetLedgerState without TurnEndCountSeen" \
  "$TAILER_LEDGER" \
  $'\ts.TurnEndCountSeen = t.turnEndCountSeen\n' \
  '' \
  "$CC" \
  "$LATCH_RESTART" \
  "after a restart, stop_hook_summary cleared BackgroundAgentLaunchedThisTurn"

# ── 37. the ledger restore drops the latch ──
assert_go_test_goes_red \
  "SetLedgerState without TurnEndCountSeen" \
  "$TAILER_LEDGER" \
  $'\tt.turnEndCountSeen = s.TurnEndCountSeen\n' \
  '' \
  "$CC" \
  "$LATCH_RESTART" \
  "after a restart, stop_hook_summary cleared BackgroundAgentLaunchedThisTurn"

# ── 38. a rotation keeps the previous file's latch ──
assert_go_test_goes_red \
  "resetAccumulatorsForRotation without the latch reset" \
  "$ROTATION" \
  $'\tt.turnEndCountSeen = false\n' \
  '' \
  "$TAILER" \
  '^TestResetAccumulatorsForRotation_ForgetsTurnEndCounts$' \
  "the previous file's count latch leaked"

# ── 39. the latch also gates a transcript that never showed a count ──
assert_go_test_goes_red \
  "the turn-end clear gated on a count even before one was seen" \
  "$TAILER_BG" \
  'if parsed.EventType == "turn_done" && (carriesCount || !t.turnEndCountSeen) {' \
  'if parsed.EventType == "turn_done" && carriesCount {' \
  "$CC" \
  "$THIS_TURN" \
  "after stop_hook_summary BackgroundAgentLaunchedThisTurn = true"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
