#!/usr/bin/env bash
# segment-rotation-mutations_test.sh — committed mutation fixtures for issue
# #2187: following a session across rolling transcript segments.
#
# #2187 adds a guard (a segment's Remove does not end a session whose adapter's
# resolver still names a segment on disk), a follow rule, three re-point
# safeguards (the drain, the size reset, the retarget) and the unwritten-segment
# skip at its two sites, and a rotation that loads the session inside the
# state lock. Each mutation below removes one of them, and its named test in
# core/application/services/session_detector_segment_rotation_test.go (or, for
# the last, session_detector_segments_internal_test.go) must go red. §7 of the issue requires the first one committed; the rest are here
# because each safeguard was added for a measured failure and nothing else
# re-runs that measurement. Row 10 is the exception, a lock row (#2259): it
# widens a race window, and its tests must stay green under it.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="segment-rotation-mutations"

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
LIFECYCLE="core/application/services/session_detector_lifecycle.go"
ACTIVITY="core/application/services/session_detector_activity.go"
ADMISSION="core/application/services/session_detector_admission.go"
SEGMENTS="core/application/services/session_detector_segments.go"
PKG="./core/application/services/..."

assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" run="$5" want="$6"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $PKG -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guard's source moved and this fixture needs updating — it does NOT mean the"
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
  if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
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

# assert_go_test_stays_green is the inverse, for a lock row: the mutation
# widens a timing window instead of removing a guard, and the named tests must
# still PASS under it. Each one is required by name, so a -run selector that
# matches nothing cannot read as a pass, and a mutation that breaks the build is
# reported as that rather than as a red test.
assert_go_test_stays_green() {
  local label="$1" file="$2" anchor="$3" replacement="$4" run="$5"
  shift 5
  local out rc name

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $PKG -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      widened code moved and this fixture needs updating — it does NOT mean the"
    echo "      tests are fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if ! grep -q 'GO_TEST_RC=0' <<<"$out"; then
    if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
      echo "FAIL: $label — the mutation broke the BUILD, so no test ran under the widened"
      echo "      window and this says nothing about the tests."
    else
      echo "FAIL: $label — the tests went RED under the widened window. A test that relies"
      echo "      on Run's loop handling its event before it appends fails this way; the"
      echo "      output below says which test failed and why."
    fi
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  for name in "$@"; do
    if ! grep -qF -- "--- PASS: $name (" <<<"$out"; then
      echo "FAIL: $label — $name reported no PASS, so it never ran under the mutation."
      echo "$out" | quote_output
      fails=$((fails + 1))
      return
    fi
  done
  echo "ok  $label"
}

# ── 1. the removal guard (§7's required fixture) ──
assert_go_test_goes_red \
  "a Remove ignores the resolver and ends a rotating session" \
  "$ACTIVITY" \
  'if next := d.currentSegment(id.Name, ev.TranscriptPath); next != "" {' \
  'if next := d.currentSegment(id.Name, ev.TranscriptPath); next != "" && false {' \
  'TestSessionDetector_SegmentRotation_KeepsSessionAndFollows$' \
  'want "working" kept'

# ── 2. the follow rule's opt-in ──
assert_go_test_goes_red \
  "a resolver adapter no longer follows its newest segment" \
  "$ADMISSION" \
  $'\tif d.rollsSegments(state.Adapter) {\n\t\treturn d.followSegment(state, ev.TranscriptPath)' \
  $'\tif d.rollsSegments(state.Adapter) && false {\n\t\treturn d.followSegment(state, ev.TranscriptPath)' \
  'TestSessionDetector_SegmentRotation_NewerSegmentEventFollows$' \
  'after an event from the newest segment'

# ── 3. the follow rule asks the resolver, so an older segment never wins ──
assert_go_test_goes_red \
  "any existing segment is followed, not only the one the resolver names" \
  "$SEGMENTS" \
  'd.currentSegment(state.Adapter, candidate) == candidate' \
  'd.currentSegment(state.Adapter, candidate) != ""' \
  'TestSessionDetector_SegmentRotation_OlderSegmentEventDoesNotMoveBack$' \
  'after a late event from segment 1'

# ── 4. the drain of the segment the session leaves ──
assert_go_test_goes_red \
  "switchSegment drops the old segment's tailer without reading its tail" \
  "$SEGMENTS" \
  $'\t\tif fi, err := os.Stat(segment); err == nil && fi.Size() > 0 {\n\t\t\td.enricher.RefreshMetrics(state)\n\t\t\td.stashEventTypes(state) // the old segment\'s tail, for the next pass line (#2222)\n\t\t}' \
  $'\t\t_ = os.Stat' \
  'TestSessionDetector_SegmentRotation_OldSegmentTailIsRead$' \
  'want "ready"'

# ── 5. LastTranscriptSize measured the old file ──
assert_go_test_goes_red \
  "switchSegment keeps the old file's size as the growth baseline" \
  "$SEGMENTS" \
  $'\tstate.LastTranscriptSize = 0\n' \
  $'\t_ = state.LastTranscriptSize\n' \
  'TestSessionDetector_SegmentRotation_NoBounceAfterRotation$/^empty_new_segment$' \
  'bounced the ready session'

# ── 6. a late event from the left segment is retargeted ──
assert_go_test_goes_red \
  "an event from the unlinked old segment is processed against its own path" \
  "$ACTIVITY" \
  $'\tev = d.retargetToCurrentSegment(state, ev)\n' \
  $'\t_ = d.retargetToCurrentSegment(state, ev)\n' \
  'TestSessionDetector_SegmentRotation_NoBounceAfterRotation$/^unlinked_old_segment$' \
  'bounced the ready session'

# ── 7. no activity pass over an unwritten segment ──
assert_go_test_goes_red \
  "an activity pass reads the unwritten segment and erases the last event of a running turn" \
  "$ACTIVITY" \
  $'\tif !d.unwrittenSegment(state.Adapter, ev.TranscriptPath) {\n\t\td.enricher.RefreshOnActivity(state, ev.TranscriptPath)\n\t}' \
  $'\td.enricher.RefreshOnActivity(state, ev.TranscriptPath)' \
  'TestSessionDetector_SegmentRotation_UnwrittenSegmentKeepsMetrics$/^activity_working$' \
  'want assistant_message kept'

# ── 8. no startup re-read of an unwritten segment ──
assert_go_test_goes_red \
  "the startup re-evaluation reads the unwritten segment and erases the last event of a running turn" \
  "$LIFECYCLE" \
  $'\tif !d.unwrittenSegment(state.Adapter, state.TranscriptPath) {\n\t\td.enricher.RefreshMetrics(state)\n\t}' \
  $'\td.enricher.RefreshMetrics(state)' \
  'TestSessionDetector_SegmentRotation_UnwrittenSegmentKeepsMetrics$/^startup_working$' \
  'want assistant_message kept'

# ── 9. the rotation loads the session inside the state lock (#2161 shape) ──
assert_go_test_goes_red \
  "onSegmentRotated loads the session before taking the state lock" \
  "$SEGMENTS" \
  $'\td.pidMgr.WithSessionStateLock(func() {\n\t\tstate, err := d.repo.Load(ev.SessionID)\n\t\tif err != nil || state == nil {\n\t\t\treturn\n\t\t}' \
  $'\tstate, err := d.repo.Load(ev.SessionID)\n\tif err != nil || state == nil {\n\t\treturn\n\t}\n\td.pidMgr.WithSessionStateLock(func() {' \
  'TestOnSegmentRotated_NeverOverwritesAConcurrentFollow$' \
  'saved its older copy over it'

# ── 10. the first-step tests hold when Run's loop starts late (#2259) ──
# The one lock row here: its tests must stay GREEN. Run's startup re-evaluation
# reads segment 1 and stores its usage before the event loop handles any event,
# so a test that waited only for that usage could append the turn end while its
# own activity event was still queued, and that event's pass then read the turn
# end instead of switchSegment. With this row's mutation committed and the
# tests still waiting on the stored usage, row 4 stayed green: #2259's CI
# symptom. readFirstStep waits on a barrier instead. The mutation starts the
# loop 200 ms late; with readFirstStep's barrier swapped back for that await on
# the stored usage, both tests below went red under it.
#
# Only these two can go red here, so only their readFirstStep calls are locked.
# TestSessionDetector_SegmentRotation_OldSegmentTailIsRead, the test row 4
# runs, passes under this mutation with or without its readFirstStep call: the
# early read only shows up there in combination with row 4's mutation, and
# mutate.sh applies one mutation per run. Its call site has no deterministic
# lock.
assert_go_test_stays_green \
  "Run's event loop starts 200 ms after the startup re-evaluation" \
  "core/application/services/session_detector_run.go" \
  $'\td.seedFromDisk()\n' \
  $'\td.seedFromDisk()\n\ttime.Sleep(200 * time.Millisecond)\n' \
  'TestDecisionTrace_ARotationListsTheOldSegmentsTail$|TestDecisionTrace_ARecycledSessionIDListsNoneOfItsPredecessorsReads$' \
  TestDecisionTrace_ARotationListsTheOldSegmentsTail \
  TestDecisionTrace_ARecycledSessionIDListsNoneOfItsPredecessorsReads

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
