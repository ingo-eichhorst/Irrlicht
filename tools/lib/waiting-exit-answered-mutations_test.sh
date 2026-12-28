#!/usr/bin/env bash
# waiting-exit-answered-mutations_test.sh — committed mutation fixture for
# issue #2205: a pass whose transcript recorded the answer to an open prompt
# publishes the session's exit from waiting without the #1366 dwell.
#
# WHY THIS FILE EXISTS. The defect test
# (TestSessionDetector_KiroIDE_AnsweredApprovalLeavesWaitingAtOnce) was seen red
# before the fix; the PR body carries the run. What it cannot show is that each
# piece the change ADDS reaches what it protects: the detector's bypass, the
# tailer's per-pass flag, and the two copies that carry that flag from the
# tailer to the classify pass. The new unit tests have no "before the fix" (the
# flag did not exist), so a mutation is the only red they can have. Each
# mutation below breaks one piece and requires the named test to go red with
# the named message:
#
#   1. isAuthoritativePass without the resolved-prompt term → the Kiro IDE
#      answer's pass is held by the dwell again (1), Vibe 3.x's approval too
#      (1b), and the gate-level test sees no transition (1c).
#   2. the tailer never marking a resolution → the flag stays false on the
#      pass that reads one.
#   3. the tailer not clearing the flag per pass → the pass after a resolution
#      still reports one.
#   4. the tailer marking a resolution that names no open prompt → an orphan
#      resolution reports one.
#   5. MergeMetrics not copying the flag → it never reaches the classify pass
#      live (the #1256 allowlist trap). Proved by the session package's merge
#      test, which builds in about a second, rather than the detector test.
#   6. MetricsConverter.Convert not copying the flag → the same, one layer
#      down, proved by the replayengine conversion test.
#   7. the tailer not marking a user row that names the prompts it drains
#      (junie's shape) → the choice the review of #2205 asked to pin flips
#      silently.
#   8. the new-user-message term dropped, and the pass not setting the flag →
#      the user's reply waits out the dwell again (#2233).
#   9. the debounce window (#2233): extended while the session is not working,
#      not extended while it is, and kept after a no-op pass on a waiting
#      session.
#
# go test runs with -failfast, so a mutant that reddens the Kiro IDE test stops
# after its first subtest instead of waiting out the second one's deadline.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on hook-turn-tail-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: waiting-exit-answered-mutations — $tool not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: waiting-exit-answered-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "waiting-exit-answered-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/waiting-exit-answered-mutations_test.sh" >&2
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
    bash -c "go test $pkg -run '$run' -count=1 -failfast -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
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
    echo "FAIL: $label — the test stayed GREEN under the mutation, so it does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the behaviour. A fixture"
    echo "      that cannot compile proves nothing about what it is meant to exercise."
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

ACTIVITY="core/application/services/session_detector_activity.go"
CLASSIFY="core/application/services/session_detector_classify.go"
TAILER="core/pkg/tailer/tailer.go"
TAILER_EVENTS="core/pkg/tailer/tailer_events.go"
MERGE="core/domain/session/metrics_merge.go"
CONVERTER="core/application/replayengine/metrics.go"
SERVICES="./core/application/services/"
TAILER_PKG="./core/pkg/tailer/"
SESSION_PKG="./core/domain/session/"
REPLAYENGINE_PKG="./core/application/replayengine/"

KIRO_TEST='^TestSessionDetector_KiroIDE_AnsweredApprovalLeavesWaitingAtOnce$'
KIRO_RED='the interaction_resolved row read: state never reached "working"'
TAILER_TEST='^TestTailAndProcess_TranscriptPermissionResolvedThisPass$'

# ── 1. the detector's bypass dropped ──
BYPASS_ANCHOR='(m != nil && (m.TranscriptPermissionResolvedThisPass || m.UserTurnBeganThisPass))'
BYPASS_MUTANT='(m != nil && (m.TranscriptPermissionResolvedThisPass && false || m.UserTurnBeganThisPass))'
assert_go_test_goes_red \
  "isAuthoritativePass without the resolved-prompt term (Kiro IDE)" \
  "$CLASSIFY" "$BYPASS_ANCHOR" "$BYPASS_MUTANT" \
  "$SERVICES" "$KIRO_TEST" "$KIRO_RED"

assert_go_test_goes_red \
  "isAuthoritativePass without the resolved-prompt term (Vibe 3.x)" \
  "$CLASSIFY" "$BYPASS_ANCHOR" "$BYPASS_MUTANT" \
  "$SERVICES" '^TestSessionDetector_VibeUnified_FixtureReplaysStateTransitions$' \
  "state working never held"

assert_go_test_goes_red \
  "isAuthoritativePass without the resolved-prompt term (gate)" \
  "$CLASSIFY" "$BYPASS_ANCHOR" "$BYPASS_MUTANT" \
  "$SERVICES" '^TestClassify_AnAnsweredPromptLeavesWaitingAtOnce$' \
  "expected one waiting→working transition on the answer's pass"

# ── 2. the tailer never marking a resolution ──
assert_go_test_goes_red \
  "applyPermissionDeltas not marking the pass" \
  "$TAILER_EVENTS" \
  $'\tt.metrics.TranscriptPermissionResolvedThisPass = true\n' \
  $'\t// mutated: the resolution is not marked\n' \
  "$TAILER_PKG" "$TAILER_TEST" \
  "its resolution is read: TranscriptPermissionPending=false TranscriptPermissionResolvedThisPass=false"

# ── 3. the flag not cleared per pass ──
assert_go_test_goes_red \
  "TailAndProcess not clearing the flag" \
  "$TAILER" \
  $'\tt.metrics.TranscriptPermissionResolvedThisPass = false\n' \
  $'\t// mutated: the flag is not cleared\n' \
  "$TAILER_PKG" "$TAILER_TEST" \
  "a pass with no resolution after it: TranscriptPermissionPending=false TranscriptPermissionResolvedThisPass=true"

# ── 4. an orphan resolution marked ──
assert_go_test_goes_red \
  "applyPermissionDeltas marking a resolution that names no open prompt" \
  "$TAILER_EVENTS" \
  'if _, open := t.openPermissions[id]; !open {' \
  'if _, open := t.openPermissions[id]; !open && id == "" {' \
  "$TAILER_PKG" "$TAILER_TEST" \
  "a resolution naming no open prompt: TranscriptPermissionPending=false TranscriptPermissionResolvedThisPass=true"

# ── 5. MergeMetrics dropping the flag ──
assert_go_test_goes_red \
  "newMergedMetrics not copying the flag" \
  "$MERGE" \
  $'\t\tTranscriptPermissionResolvedThisPass: newM.TranscriptPermissionResolvedThisPass,\n' \
  $'\t\t// mutated: the flag is not copied\n' \
  "$SESSION_PKG" '^TestMergeMetrics_TakesThisPassesPermissionResolution$' \
  "after merging a pass that set it; newMergedMetrics drops the field"

# ── 6. Convert dropping the flag ──
assert_go_test_goes_red \
  "MetricsConverter.Convert not copying the flag" \
  "$CONVERTER" \
  $'\t\tTranscriptPermissionResolvedThisPass: m.TranscriptPermissionResolvedThisPass,\n' \
  $'\t\t// mutated: the flag is not copied\n' \
  "$REPLAYENGINE_PKG" '^TestTailerToDomain_CopiesTranscriptPermissionResolvedThisPass$' \
  "TranscriptPermissionResolvedThisPass = false after Convert, want true"

# ── 7. a user row's drain not marked ──
assert_go_test_goes_red \
  "applyPermissionDeltas not marking a user row that names its prompts" \
  "$TAILER_EVENTS" \
  $'\tfor _, id := range parsed.PermissionResolvedIDs {\n\t\tt.resolvePermission(id)\n\t}' \
  $'\tfor _, id := range parsed.PermissionResolvedIDs {\n\t\tif parsed.ClearToolNames {\n\t\t\tdelete(t.openPermissions, id)\n\t\t\tcontinue\n\t\t}\n\t\tt.resolvePermission(id)\n\t}' \
  "$TAILER_PKG" "$TAILER_TEST" \
  "a user row names the prompt it supersedes: "

# ── 8. a new user message does not leave waiting at once (#2233) ──
assert_go_test_goes_red \
  "isAuthoritativePass without the new-user-message term" \
  "$CLASSIFY" "$BYPASS_ANCHOR" \
  '(m != nil && (m.TranscriptPermissionResolvedThisPass || m.UserTurnBeganThisPass && false))' \
  "$SERVICES" '^TestClassify_ANewUserMessageLeavesWaitingAtOnce$' \
  "UserTurnBeganThisPass=true: published=false"

assert_go_test_goes_red \
  "the pass not marking a new user message" \
  "$ACTIVITY" \
  'state.Metrics.UserTurnBeganThisPass = userTurns(state.Metrics) > turnsBefore' \
  'state.Metrics.UserTurnBeganThisPass = userTurns(state.Metrics) > turnsBefore && false' \
  "$SERVICES" '^TestDebounce_NoOpFirstRecordDoesNotDelayWorking$' \
  "want working"

# ── 9. the debounce window (#2233) ──
CAP_ANCHOR='entry.capped = res.state != "" && res.state != session.StateWorking'
assert_go_test_goes_red \
  "a session that is not working extending its window" \
  "$ACTIVITY" "$CAP_ANCHOR" 'entry.capped = false' \
  "$SERVICES" '^TestDebounce_SteadyWritesDoNotPostponeThePass$' \
  "of steady writes: state ="

assert_go_test_goes_red \
  "a working session not extending its window" \
  "$ACTIVITY" "$CAP_ANCHOR" 'entry.capped = true' \
  "$SERVICES" '^TestDebounce_WorkingSessionKeepsExtendingTheWindow$' \
  "into steady writes: state ="

assert_go_test_goes_red \
  "a no-op pass on a waiting session keeping its window" \
  "$ACTIVITY" \
  'if res.noOp && res.state == session.StateWaiting &&' \
  'if res.noOp && false && res.state == session.StateWaiting &&' \
  "$SERVICES" '^TestDebounce_NoOpFirstRecordDoesNotDelayWorking$' \
  "want working"

if [[ $fails -gt 0 ]]; then
  echo "waiting-exit-answered-mutations: $fails FAILED"
  exit 1
fi
echo "waiting-exit-answered-mutations: ALL PASS"
