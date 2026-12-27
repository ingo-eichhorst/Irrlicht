#!/usr/bin/env bash
# segment-layout-mutations_test.sh — committed mutation fixture for issue
# #2199: sidecar replay across a transcript merged from rolling segments, and
# the path that carries the segment layout (segments.json) into a recording.
#
# The defect tests in tools/onboarding-factory/cmd/replay/
# issue2199_segments_test.go were seen red before the change (the PR body
# carries the run). What they cannot show is that each guard the change ADDS
# reaches what it protects, so each mutation below breaks one and requires the
# named test to go red with the named message:
#
#   1. the layout is loaded but never applied → the four-segment replay
#      diverges from the transcript-only replay of the same merged file
#   2. a sized event on a segment the layout does not list is placed at
#      segment 0 (the miss becomes index 0 and the refusal is skipped) → that
#      refusal case replays instead
#   3. no segment-end check → an event reaching into the next segment's bytes
#      replays instead
#   4. the EOF check counts an offset AT the end as past it → the empty last
#      segment journal_merge lists at EOF is refused
#   5. no line-start check → a last segment starting inside a line replays
#      instead (the last one, because an earlier one is also refused by the
#      segment-end check)
#   6. no ascent check → misordered offsets are refused for the wrong reason
#   7. any read error reads as "no layout" → an unreadable segments.json falls
#      through to the single-file reading
#   8. the read error keeps its path → the fallback reason carries an absolute
#      path, so a golden would differ between clones
#   9. promote-recording.sh's allow-list without segments.json → the recording
#      loses the staged layout (recording-profile-manifest_test.sh)
#  10. curate-lifecycle-fixture.sh never copies it → the staged cell has none
#      (curate-segment-layout_test.sh)
#  11. curate joins several sessions' layouts without moving their offsets →
#      the second session's segments point into the first one's bytes
#  12. no strict decoding → a layout with a field this reader does not know
#      replays with the field ignored
#  13. no end-of-input check → content after the layout object is ignored
#  14. journal_merge writing string offsets → the reader refuses the layout
#      the real producer wrote (the producer/reader contract test)
#
# and, for a recording of several sessions (#2190; issue2190_sessions_test.go
# and curate-segment-layout_test.sh):
#
#  15. curate accepts a layout for only some of the transcripts
#  16. curate accepts a transcript in a directory that names no session of the
#      run
#  17. curate joins a layout of another schema_version
#  18. the followed session's bytes run to the end of the transcript → its last
#      event reads the next session's turns
#  19. its offsets stay relative to the whole transcript → a session that is not
#      the first is refused
#  20. a session listed in two places replays one of them
#  21. a record's session is not checked against the version
#  22. a fault in another session's part is ignored
#  23. a followed session the layout does not list replays without one
#  24. bytes before the first session are accepted
#  25. a session may start inside a line
#
# The driver's layout writer has its own mutations in
# vibe3-column-mutations_test.sh (18, 19 and 20), beside the rest of that column's.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on hook-turn-tail-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="segment-layout-mutations"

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
need jq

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
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# assert_goes_red <label> <file> <anchor> <replacement> <want> <test-argv…>
#
# Applies one mutation, runs the test command, and requires it to FAIL with
# <want> in its output — the assertion naming the guard, not a build or
# syntax error.
assert_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" want="$5"
  shift 5
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c '"$@" 2>&1; echo TEST_RC=$?' _ "$@" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guard's source moved and this fixture needs updating — it does NOT mean the"
    echo "      guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if grep -q 'TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if grep -qE '^# |build failed|cannot use|undefined:|syntax error|unexpected EOF|command not found|unbound variable|^panic: ' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD or the SCRIPT, or crashed, rather than the guard."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  echo "ok  $label"
  return 0
}

SIDECAR="tools/onboarding-factory/cmd/replay/replay_sidecar.go"
LAYOUT="tools/onboarding-factory/cmd/replay/segment_layout.go"
REPLAY="./tools/onboarding-factory/cmd/replay/"
PROMOTE="tools/promote-recording.sh"
CURATE="tools/curate-lifecycle-fixture.sh"
ARCHIVE="replaydata/agents/mistral-vibe-v3/journal-archive.sh"
FAILS_LOUDLY='^TestReplayWithSidecar_Issue2199_LayoutFailsLoudly$'
SESSIONS_LOUDLY='^TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly$'

# ── 1. the layout is never applied ──
assert_goes_red \
  "sidecar replay not applying the segment layout" \
  "$SIDECAR" \
  '	return src, layout.mapToTranscript(fswatches)' \
  $'\t_ = layout\n\treturn src, nil' \
  "diverges from the transcript-only replay of the same merged file" \
  go test "$REPLAY" -run '^TestReplayWithSidecar_Issue2199_SegmentedJournalReachesEveryTurn$' -count=1 -v

# ── 2. an unlisted segment is placed anyway ──
assert_goes_red \
  "an event on a segment the layout does not list being placed" \
  "$LAYOUT" \
  '	if i < 0 {' \
  $'\tif i < 0 {\n\t\ti = 0\n\t}\n\tif false {' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutFailsLoudly/a_sized_event_on_a_segment_the_layout_does_not_list" \
  go test "$REPLAY" -run "$FAILS_LOUDLY" -count=1 -v

# ── 3. no segment-end check ──
assert_goes_red \
  "an event reaching past its segment's end being placed" \
  "$LAYOUT" \
  '	if size := l.segmentSize(i); ev.FileSize > size {' \
  '	if size := l.segmentSize(i); false && ev.FileSize > size {' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutFailsLoudly/a_sized_event_past_its_segment's_end" \
  go test "$REPLAY" -run "$FAILS_LOUDLY" -count=1 -v

# ── 4. an offset AT EOF refused ──
assert_goes_red \
  "the EOF check refusing an empty last segment at EOF" \
  "$LAYOUT" \
  '	if s.Offset > int64(len(src)) {' \
  '	if s.Offset >= int64(len(src)) {' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutBoundariesAreAccepted/an_empty_last_segment_at_EOF" \
  go test "$REPLAY" -run '^TestReplayWithSidecar_Issue2199_LayoutBoundariesAreAccepted$' -count=1 -v

# ── 5. no line-start check ──
assert_goes_red \
  "an offset inside a line being accepted" \
  "$LAYOUT" \
  "	if s.Offset > 0 && src[s.Offset-1] != '\\n' {" \
  '	if false {' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutFailsLoudly/an_offset_that_is_not_a_line_start" \
  go test "$REPLAY" -run "$FAILS_LOUDLY" -count=1 -v

# ── 6. no ascent check ──
assert_goes_red \
  "offsets that do not ascend being accepted" \
  "$LAYOUT" \
  '	if prev := l.Segments[i-1].Offset; s.Offset <= prev {' \
  '	if prev := l.Segments[i-1].Offset; false && s.Offset <= prev {' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutFailsLoudly/offsets_that_do_not_ascend" \
  go test "$REPLAY" -run "$FAILS_LOUDLY" -count=1 -v

# ── 7. every read error reads as "no layout" ──
assert_goes_red \
  "an unreadable segments.json read as no layout" \
  "$LAYOUT" \
  '	if errors.Is(err, fs.ErrNotExist) {' \
  '	if err != nil {' \
  "want errSidecarNotDrivable naming an unreadable segments.json" \
  go test "$REPLAY" -run '^TestReplayWithSidecar_Issue2199_UnreadableLayoutFailsLoudly$' -count=1 -v

# ── 8. the read error keeps its path ──
assert_goes_red \
  "the fallback reason carrying segments.json's absolute path" \
  "$LAYOUT" \
  '		return pathErr.Err' \
  '		return err' \
  "contains a path — goldens would differ between clones" \
  go test "$REPLAY" -run '^TestReplayWithSidecar_Issue2199_UnreadableLayoutFailsLoudly$' -count=1 -v

# ── 9. promotion drops the layout ──
assert_goes_red \
  "promote-recording.sh's allow-list without segments.json" \
  "$PROMOTE" \
  'transcript.json segments.json \' \
  'transcript.json \' \
  "FAIL: a staged segment layout reaches the recording (#2199)" \
  bash tools/onboarding-factory/scripts/lib/recording-profile-manifest_test.sh

# ── 10. curate drops the layout ──
assert_goes_red \
  "curate-lifecycle-fixture.sh never copying segments.json" \
  "$CURATE" \
  '    cp "$(dirname "$TRANSCRIPT")/$SEGMENTS_NAME" "$SCENARIO_DIR/$SEGMENTS_NAME"' \
  '    :' \
  "FAIL: the staged cell carries segments.json, byte for byte" \
  bash tools/lib/curate-segment-layout_test.sh

# ── 11. curate joins layouts without moving their offsets ──
assert_goes_red \
  "curate-lifecycle-fixture.sh joining layouts without moving their offsets" \
  "$CURATE" \
  'offset: (.offset + $base)' \
  'offset: .offset' \
  "FAIL: one layout for the concatenation" \
  bash tools/lib/curate-segment-layout_test.sh

# ── 12. a field this reader does not know is ignored ──
assert_goes_red \
  "strict decoding dropped" \
  "$LAYOUT" \
  '	dec.DisallowUnknownFields()' \
  '	_ = dec' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutFailsLoudly/a_field_this_reader_does_not_know" \
  go test "$REPLAY" -run "$FAILS_LOUDLY" -count=1 -v

# ── 13. content after the layout object is ignored ──
assert_goes_red \
  "content after the layout object accepted" \
  "$LAYOUT" \
  '	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {' \
  '	if err := dec.Decode(&struct{}{}); false && !errors.Is(err, io.EOF) {' \
  "--- FAIL: TestReplayWithSidecar_Issue2199_LayoutFailsLoudly/content_after_the_layout_object" \
  go test "$REPLAY" -run "$FAILS_LOUDLY" -count=1 -v

# ── 14. the producer writes what the reader cannot decode ──
assert_goes_red \
  "journal_merge writing string offsets, seen by the reader" \
  "$ARCHIVE" \
  '(.[1] | tonumber)' \
  '.[1]' \
  "replay refuses the layout journal_merge wrote" \
  go test "$REPLAY" -run '^TestIssue2199_JournalMergeWritesWhatReplayReads$' -count=1 -v

# ── 15. a layout for only some transcripts ──
assert_goes_red \
  "a layout for only some transcripts" \
  "$CURATE" \
  '  if (( WITH_LAYOUT > 0 && WITHOUT_LAYOUT > 0 )); then' \
  '  if false; then' \
  "FAIL: a layout for only one of two transcripts is refused" \
  bash tools/lib/curate-segment-layout_test.sh

# ── 16. a transcript whose directory names no session of the run ──
assert_goes_red \
  "a transcript whose directory names no session of the run" \
  "$CURATE" \
  '      if ! grep -qxF -- "$tsession" <<<"$SESSION_SET"; then' \
  '      if false; then' \
  "FAIL: a transcript in a directory that names no session of the run is refused" \
  bash tools/lib/curate-segment-layout_test.sh

# ── 17. a layout of another schema_version joined ──
assert_goes_red \
  "a layout of another schema_version joined" \
  "$CURATE" \
  'if .schema_version != 1 then error' \
  'if false then error' \
  "FAIL: a layout of another schema_version is refused" \
  bash tools/lib/curate-segment-layout_test.sh

# ── 18. the followed session's bytes running to the end of the transcript ──
assert_goes_red \
  "the followed session's bytes running to the end of the transcript" \
  "$LAYOUT" \
  '		end = l.Segments[to].Offset' \
  '		_ = to' \
  "state path is not the primary session's own" \
  go test "$REPLAY" -run '^TestReplayWithSidecar_Issue2190_ReadsOneSessionOfSeveral$' -count=1 -v

# ── 19. the followed session's offsets left relative to the whole transcript ──
assert_goes_red \
  "the followed session's offsets left relative to the whole transcript" \
  "$LAYOUT" \
  '		part.Segments[i].Offset -= start' \
  '		part.Segments[i].Offset -= 0' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_ReadsOneSessionOfSeveral/the_primary_session's_part_is_last" \
  go test "$REPLAY" -run '^TestReplayWithSidecar_Issue2190_ReadsOneSessionOfSeveral$' -count=1 -v

# ── 20. a session listed in two places being replayed ──
assert_goes_red \
  "a session listed in two places being replayed" \
  "$LAYOUT" \
  '		if seen[id] {' \
  '		if false && seen[id] {' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly/a_session_listed_in_two_places" \
  go test "$REPLAY" -run "$SESSIONS_LOUDLY" -count=1 -v

# ── 21. a record's session not checked against the version ──
assert_goes_red \
  "a record's session not checked against the version" \
  "$LAYOUT" \
  'named != (l.SchemaVersion == segmentLayoutSeveralSessions) {' \
  'false && named {' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly/a_segment_without_a_session" \
  go test "$REPLAY" -run "$SESSIONS_LOUDLY" -count=1 -v

# ── 22. a fault in another session's part being ignored ──
assert_goes_red \
  "a fault in another session's part being ignored" \
  "$LAYOUT" \
  '		part, layout, err := l.cut(src, from, to)
		if err != nil {' \
  '		part, layout, err := l.cut(src, from, to)
		if err != nil && id == sessionID {' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly/another_session's_offsets_do_not_ascend" \
  go test "$REPLAY" -run "$SESSIONS_LOUDLY" -count=1 -v

# ── 23. a followed session the layout does not list ──
assert_goes_red \
  "a followed session the layout does not list" \
  "$LAYOUT" \
  '	if layoutOf == nil {' \
  '	if false {' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly/the_primary_session_is_not_listed" \
  go test "$REPLAY" -run "$SESSIONS_LOUDLY" -count=1 -v

# ── 24. bytes before the first session being accepted ──
assert_goes_red \
  "bytes before the first session being accepted" \
  "$LAYOUT" \
  '	if from == 0 && start != 0 {' \
  '	if false {' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly/bytes_before_the_first_session" \
  go test "$REPLAY" -run "$SESSIONS_LOUDLY" -count=1 -v

# ── 25. a session starting inside a line being accepted ──
assert_goes_red \
  "a session starting inside a line being accepted" \
  "$LAYOUT" \
  '	if err := l.Segments[from].checkWithin(src); err != nil {' \
  '	if err := l.Segments[from].checkWithin(src); false && err != nil {' \
  "--- FAIL: TestReplayWithSidecar_Issue2190_SessionLayoutFailsLoudly/another_session_starts_inside_a_line" \
  go test "$REPLAY" -run "$SESSIONS_LOUDLY" -count=1 -v

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "$NAME: ALL PASS (every mutation went red for its guard)"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
