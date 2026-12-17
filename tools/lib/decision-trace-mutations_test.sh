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
#      recordBypass, which the guard must catch.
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
  "--- FAIL: TestDecisionTrace_LeavesTheRecordingUnchanged"

assert_go_test_goes_red \
  "a bypass transition recorded without recordBypass" \
  "core/application/services/session_detector_activity.go" \
  'd.recordBypass("force-ready", lifecycle.Event{' \
  'd.record(lifecycle.Event{' \
  "$SERVICES" \
  "TestRecordBypass_EveryOtherTransitionRecordGoesThroughIt" \
  "records a state transition without recordBypass"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
