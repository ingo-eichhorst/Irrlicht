#!/usr/bin/env bash
# decision-trace-mutations_test.sh — committed mutation fixture for issue #2222.
#
# #2222 adds the --record decision trace: one line per classify pass, held and
# unchanged passes included, one per transition authored outside the pass, and
# a static guard holding every such transition to recordBypass. Each row below
# removes one thing those tests protect and requires the named test to go red
# with the named message:
#
#   1. the pass writer dropping held passes — the very line #2206 needed
#      temporary logs to see;
#   2. the trace advancing the recorder's sequence counter instead of reading
#      it, which would renumber every --record run's events.jsonl;
#   3. a bypass site recording its transition with d.record rather than
#      recordBypass, which the guard must catch;
#   4. a non-substantive pass written as an ordinary decision, not a skip;
#   5. a hook's reclassify labelled as a coalesced fswatcher pass;
#   6. the watcher emitting events with no emit stamp, the first hop;
#   7. a segment switch not stashing the old segment's tail it read, so a
#      switch handled outside any pass loses it across the Save/Load before
#      the session's next pass;
#   8. a pass not stashing what its own transcript read found, so the old
#      segment's tail and the new segment's events no longer share its line;
#   9. a coalesced event's pass labelled as an ordinary activity pass;
#  10. a turn-ending event's pass labelled as an immediate one;
#  11. a late event for a deleted session dropped with no skip line;
#  12. the startup re-evaluation changing a state with no bypass line, the
#      only record that change has;
#  13. a torn-down session's unlisted event types outliving it, so a later
#      session with the same ID lists them.
#
# Each row names the assertion message it requires, not only the test: a
# test with several assertions can go red on the wrong one (the #2222 review
# found row 2 credited to a check that could not see it).
#
# tools/mutate.sh owns the mechanics (exact-once anchor, byte-for-byte
# restore) and this file must not re-improvise them.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME=decision-trace-mutations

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
    bash -c "go test $pkg -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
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
}

SERVICES=./core/application/services/
TRACE_GO=core/application/services/session_detector_trace.go

assert_go_test_goes_red \
  "the pass writer drops a pass the dwell held" \
  "$TRACE_GO" \
  $'\td.emitTrace(pt.line)\n' \
  $'\tif pt.line.Dwell == nil || !pt.line.Dwell.Held {\n\t\td.emitTrace(pt.line)\n\t}\n' \
  "$SERVICES" \
  "TestDecisionTrace_AHeldWaitingExitLeavesALine" \
  "no trace line for trace-held was a held activity pass"

assert_go_test_goes_red \
  "the trace advances the recorder's sequence counter" \
  "$TRACE_GO" \
  $'\tline.Seq = d.recordedSeq()\n' \
  $'\tline.Seq = atomic.AddInt64(&d.recorderSeq, 1)\n' \
  "$SERVICES" \
  "TestDecisionTrace_LeavesTheRecordingUnchanged" \
  "tracing changed the recording's numbering"

assert_go_test_goes_red \
  "a bypass transition recorded without recordBypass" \
  "core/application/services/session_detector_activity.go" \
  'd.recordBypass("force-ready", lifecycle.Event{' \
  'd.record(lifecycle.Event{' \
  "$SERVICES" \
  "TestRecordBypass_EveryOtherTransitionRecordGoesThroughIt" \
  "records a state transition without recordBypass"

ACTIVITY_GO=core/application/services/session_detector_activity.go

assert_go_test_goes_red \
  "a non-substantive pass written as a decision" \
  "$ACTIVITY_GO" \
  $'\t\tpass.skip(lifecycle.SkipNoSubstantiveActivity)\n' \
  $'\t\t_ = lifecycle.SkipNoSubstantiveActivity\n' \
  "$SERVICES" \
  "TestDecisionTrace_ANonSubstantivePassIsASkip" \
  'want a "no_substantive_activity" skip with no decision'

assert_go_test_goes_red \
  "a hook's reclassify labelled as a coalesced pass" \
  "$TRACE_GO" \
  $'\t\treturn passOrigin{kind: lifecycle.PassHook}\n' \
  $'\t\treturn passOrigin{kind: lifecycle.PassDebounced}\n' \
  "$SERVICES" \
  "TestDecisionTrace_AHookPassIsNamedHook" \
  "no trace line for trace-hook was a hook pass"

assert_go_test_goes_red \
  "the watcher emitting events with no emit stamp" \
  "core/adapters/inbound/agents/fswatcher/watcher.go" \
  $'\t\tObservedAt: time.Now(),\n' \
  $'\t\tObservedAt: time.Time{},\n' \
  "./core/adapters/inbound/agents/fswatcher/" \
  "TestEmittedEventsCarryTheirEmitInstant" \
  "want the emit instant"

assert_go_test_goes_red \
  "a segment switch that does not stash the old segment's tail" \
  "core/application/services/session_detector_segments.go" \
  $'\t\td.stashEventTypes(state) // the old segment\'s tail, for the next pass line (#2222)\n' \
  $'\t\t// mutated: no stash (#2222 fixture)\n' \
  "$SERVICES" \
  "TestDecisionTrace_ARotationListsTheOldSegmentsTail/create_first" \
  "no trace line for trace-rot-create-first was a line listing the turn end"

assert_go_test_goes_red \
  "a pass that does not stash its own transcript read" \
  "$ACTIVITY_GO" \
  $'\td.stashEventTypes(state)\n' \
  $'\t// mutated: no stash (#2222 fixture)\n' \
  "$SERVICES" \
  "TestDecisionTrace_ARotationListsTheOldSegmentsTail/activity_on_a_written_new_segment" \
  "want the turn end and the new segment's assistant_message on one line"

assert_go_test_goes_red \
  "a coalesced event's pass labelled as an activity pass" \
  "$TRACE_GO" \
  $'\treturn passOrigin{kind: lifecycle.PassDebounced}\n' \
  $'\treturn passOrigin{kind: lifecycle.PassActivity}\n' \
  "$SERVICES" \
  "TestDecisionTrace_ACoalescedEventRunsADebouncedPass" \
  "no trace line for trace-coalesced was a debounced pass"

assert_go_test_goes_red \
  "a turn-ending event's pass labelled as immediate" \
  "$ACTIVITY_GO" \
  'debounce: lifecycle.DebounceTerminal,' \
  'debounce: lifecycle.DebounceImmediate,' \
  "$SERVICES" \
  "TestDecisionTrace_ATerminalEventSkipsTheDebounce" \
  "no trace line for trace-terminal was a terminal activity pass"

assert_go_test_goes_red \
  "a late event for a deleted session dropped with no line" \
  "$ACTIVITY_GO" \
  $'\t\t\t\td.traceSkippedEvent(o, ev, lifecycle.SkipSessionDeleted)\n' \
  $'\t\t\t\t_ = lifecycle.SkipSessionDeleted\n' \
  "$SERVICES" \
  "TestDecisionTrace_AnEventForADeletedSessionIsASkip" \
  "no trace line for trace-deleted was a session_deleted skip"

assert_go_test_goes_red \
  "the startup re-evaluation changes a state with no line" \
  "core/application/services/session_detector_lifecycle.go" \
  $'\t\td.traceBypass("seed-reeval", lifecycle.Event{\n' \
  $'\t\t_ = d.traceBypass\n\t\t_ = (lifecycle.Event{\n' \
  "$SERVICES" \
  "TestDecisionTrace_ASeedReevaluationNamesItsSite" \
  "no trace line for trace-seed was a seed-reeval bypass line"

assert_go_test_goes_red \
  "a torn-down session's unlisted event types outlive it" \
  "core/application/services/session_detector_helpers.go" \
  $'\td.drainEventTypes(sessionID)\n' \
  $'\t// mutated: the stash outlives its session (#2222 fixture)\n' \
  "$SERVICES" \
  "TestDecisionTrace_ARecycledSessionIDListsNoneOfItsPredecessorsReads" \
  "the torn-down session's turn end among them"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
