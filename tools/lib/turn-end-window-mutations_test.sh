#!/usr/bin/env bash
# turn-end-window-mutations_test.sh — committed mutation fixtures for issue
# #2334: what the debounce window does once a hook has ended the turn it was
# opened in, and the answer text Vibe 3's hook carries.
#
# The defect tests were seen red before the fix. What they cannot show is that
# the locks beside them guard anything, because those pass before and after it.
# Each mutation below breaks one part of the change and requires the named test
# to go red. noteHookPass's early return for events that are no hook's has no
# row: removing it turned no test red.
#
#
#   1. no rule at all → the queued turn, the question in the tail and the
#      steady writes wait for the old window again.
#   2. the window dropped at the hook → the finished turn's first record gets a
#      pass of its own and starts a false working.
#   3. a wait too short for the turn's last records → the same.
#   4. later writes move the end of the wait → steady writes postpone it.
#   5. the rule applied to a session the turn-end hook left working → an
#      unfinished reply shows ready.
#   6. the rule kept after a later hook began new work → the same.
#   7. the rule applied after a hook that does not end the turn → a pass runs
#      while the agent is still writing.
#   8. Vibe's receiver without the answer text, and 9. without the verdict on
#      it → the target gets less than the hook's body said.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise. Modeled
# on vibe-hook-folder-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="turn-end-window-mutations"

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
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running this mutation)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0
WINDOW="core/application/services/session_detector_activity.go"
CONSTS="core/application/services/session_detector.go"
RECEIVER="core/adapters/inbound/agents/vibe/hooks.go"
SERVICES_PKG="./core/application/services/"
VIBE_PKG="./core/adapters/inbound/agents/vibe/"

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkgs> <run> <want>...
#
# One mutate-and-test cycle per mutation: <pkgs> may name several packages and
# <run> several tests, and EVERY <want> must appear in the output. A subtest's
# FAIL line names its case, so each <want> pins WHICH case went red, not only
# that something did.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkgs="$5" run="$6"
  shift 6
  local out rc want

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkgs -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      check's source moved and this fixture needs updating — it does NOT mean the"
    echo "      check is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the tests stayed GREEN under the mutation, so the check does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the check. A fixture that"
    echo "      cannot compile proves nothing about the behavior it is meant to exercise."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL: $label — the tests failed, but not with every expected message."
      echo "      wanted to find: $want"
      echo "$out" | quote_output
      fails=$((fails + 1))
      return
    fi
  done
  echo "ok  $label"
}

RULE=$'\tif entry.turnEnded {\n'
MARK=$'\t\tentry.turnEnded = ev.Terminal && res.state != session.StateWorking\n'

# ── 1. the rule itself ──
assert_go_test_goes_red \
  "the turn-end hook changes nothing about the window" \
  "$WINDOW" "$RULE" \
  $'\tif entry.turnEnded && false {\n' \
  "$SERVICES_PKG" 'TestHookTurnEnd_(QueuedTurnShowsWorking|QuestionInTheTailShowsWaiting|SteadyWritesDoNotPostponeTheNextTurn)$' \
  '--- FAIL: TestHookTurnEnd_QueuedTurnShowsWorking' \
  '--- FAIL: TestHookTurnEnd_QuestionInTheTailShowsWaiting' \
  '--- FAIL: TestHookTurnEnd_SteadyWritesDoNotPostponeTheNextTurn'

# ── 2. and 3. the records that finish the old turn are read together ──
assert_go_test_goes_red \
  "the window is dropped at the hook, so the next record gets a pass at once" \
  "$WINDOW" "$MARK" \
  $'\t\tif ev.Terminal && res.state != session.StateWorking {\n\t\t\tentry.timer.Stop()\n\t\t\tdelete(d.debounce, ev.SessionID)\n\t\t}\n' \
  "$SERVICES_PKG" 'TestHookTurnEnd_FinishedTurnsTailStaysReady$' \
  'state transitions = [ready working'
assert_go_test_goes_red \
  "the wait ends before the finished turn's last records are written" \
  "$CONSTS" \
  $'const turnEndSettleWindow = 250 * time.Millisecond\n' \
  $'const turnEndSettleWindow = 0 * time.Millisecond\n' \
  "$SERVICES_PKG" 'TestHookTurnEnd_FinishedTurnsTailStaysReady$' \
  'state transitions = [ready working'

# ── 4. later writes do not move the end of the wait ──
assert_go_test_goes_red \
  "every write after the hook starts the wait again" \
  "$WINDOW" \
  $'\t\tentry.turnEnded, entry.capped = false, true\n' \
  $'\t\tentry.capped = true\n' \
  "$SERVICES_PKG" 'TestHookTurnEnd_SteadyWritesDoNotPostponeTheNextTurn$' \
  'after steady writes: state = "ready", want "working"'

# ── 5. and 6. a working session keeps the ordinary window ──
WORKING_LOCK='TestHookTurnEnd_WorkingSessionKeepsExtendingTheWindow$'
WORKING_FAIL='--- FAIL: TestHookTurnEnd_WorkingSessionKeepsExtendingTheWindow/'
assert_go_test_goes_red \
  "a session the turn-end hook left working gets the short window" \
  "$WINDOW" "$MARK" \
  $'\t\tentry.turnEnded = ev.Terminal\n' \
  "$SERVICES_PKG" "$WORKING_LOCK" \
  "${WORKING_FAIL}the_turn-end_hook_left_it_working"
assert_go_test_goes_red \
  "a later hook does not end the rule" \
  "$WINDOW" "$MARK" \
  $'\t\tentry.turnEnded = entry.turnEnded || (ev.Terminal && res.state != session.StateWorking)\n' \
  "$SERVICES_PKG" "$WORKING_LOCK" \
  "${WORKING_FAIL}a_later_hook_put_it_back_to_working"

# ── 7. only a turn-end hook shortens the window ──
assert_go_test_goes_red \
  "every hook that leaves the session not working shortens the window" \
  "$WINDOW" "$MARK" \
  $'\t\tentry.turnEnded = res.state != session.StateWorking\n' \
  "$SERVICES_PKG" 'TestHookTurnEnd_OtherHooksLeaveTheWindowAlone$' \
  'a pass ran during steady writes'

# ── 8. and 9. Vibe 3's answer text ──
assert_go_test_goes_red \
  "the receiver hands on no answer text" \
  "$RECEIVER" \
  $'\t\t\ttailer.TruncateAssistantText(payload.ResponseText),\n' \
  $'\t\t\t"",\n' \
  "$VIBE_PKG" 'TestPostAgentHook_3xAnswerTextReachesTheTarget$' \
  '--- FAIL: TestPostAgentHook_3xAnswerTextReachesTheTarget/the_measured_answer'
assert_go_test_goes_red \
  "the receiver hands on no verdict on the answer" \
  "$RECEIVER" \
  $'\t\t\tsession.ProseIndicatesWaiting(tailer.WaitingScanWindow(payload.ResponseText)))\n' \
  $'\t\t\tsession.ProseIndicatesWaiting(""))\n' \
  "$VIBE_PKG" 'TestPostAgentHook_3xAnswerTextReachesTheTarget$' \
  '--- FAIL: TestPostAgentHook_3xAnswerTextReachesTheTarget/a_question'

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
