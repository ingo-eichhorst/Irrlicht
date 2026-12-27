#!/usr/bin/env bash
# curate-segment-layout_test.sh — the middle hop of a segment layout's path
# into a recording (#2199). The mistral-vibe-v3 driver writes segments.json
# beside the merged journal it names in transcript.path
# (replaydata/agents/mistral-vibe-v3/driver-stub_test.sh shows that), and
# promote-recording.sh's populate_recording copies a staged segments.json into
# the recording (tools/onboarding-factory/scripts/lib/
# recording-profile-manifest_test.sh shows that). Between them,
# tools/curate-lifecycle-fixture.sh must carry the file from beside the
# transcript into the staged cell, and this runs it to show it does:
#
#   1. a transcript with segments.json beside it → the staged cell gets the
#      same bytes;
#   2. a transcript without one → the staged cell gets none;
#   3. a multi-session run (IRRLICHT_EXTRA_TRANSCRIPTS) → the staged cell gets
#      one layout for the concatenation, each session's segments moved to where
#      its transcript starts and named by session (#2190);
#   4. such a run that has a layout for only some of its transcripts, a
#      transcript in a directory that names no session of the run, or a layout
#      of another schema_version → curate refuses.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
CURATE="$REPO_ROOT/tools/curate-lifecycle-fixture.sh"
NAME="curate-segment-layout"

command -v jq >/dev/null || { echo "FAIL: $NAME — jq not found" >&2; exit 1; }
[[ -f "$CURATE" ]] || { echo "FAIL: $NAME — $CURATE is missing" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1"; fails=$((fails + 1)); return 0; }

SID="6fa8ed43-24d0-e578-676b-b084370488a3"

# stage <case> [with-layout] — a recording naming SID and a merged journal at
# <case>/archive/SID/transcript.jsonl, with segments.json beside it when asked.
stage() {
  local c="$TMP/$1"
  mkdir -p "$c/archive/$SID"
  printf '{"seq":1,"ts":"2026-11-30T22:43:10Z","kind":"transcript_new","session_id":"%s"}\n' "$SID" > "$c/recording.jsonl"
  printf '{"sequence":1}\n{"sequence":2}\n' > "$c/archive/$SID/transcript.jsonl"
  if [[ "${2:-}" == "with-layout" ]]; then
    printf '{"schema_version":1,"segments":[{"name":"0000000000000001.jsonl","offset":0},{"name":"0000000000000002.jsonl","offset":16}]}\n' \
      > "$c/archive/$SID/segments.json"
  fi
  return 0
}

# curate <case> [env assignments…] — run the real script into <case>/agents
# and echo its exit code; its output goes to <case>/curate.out. run-cell.sh's
# two variables are unset first, so a caller's own cannot reach a case.
curate() {
  local c="$TMP/$1"; shift
  env -u IRRLICHT_EXTRA_TRANSCRIPTS -u IRRLICHT_EXTRA_SESSION_IDS "$@" bash "$CURATE" -d "$c/agents" "$c/recording.jsonl" "$SID" "$c/archive/$SID/transcript.jsonl" \
    mistral-vibe-v3 2-1_basic-turn > "$c/curate.out" 2>&1
  echo $?
}

cell() { echo "$TMP/$1/agents/mistral-vibe-v3/scenarios/2-1_basic-turn"; }

echo "== a transcript with a segment layout beside it =="
stage layout with-layout
rc="$(curate layout)"
if [[ "$rc" == "0" ]] && cmp -s "$TMP/layout/archive/$SID/segments.json" "$(cell layout)/segments.json"; then
  pass "the staged cell carries segments.json, byte for byte"
else
  fail "the staged cell carries segments.json, byte for byte — rc=$rc, $(tr '\n' ' ' < "$TMP/layout/curate.out" | cut -c1-240)"
fi
# The run must have done its ordinary work too, or the check above could pass
# on a curate that copied only this one file.
if [[ -s "$(cell layout)/events.jsonl" && -s "$(cell layout)/transcript.jsonl" ]]; then
  pass "the same run staged events.jsonl and transcript.jsonl"
else
  fail "the same run staged events.jsonl and transcript.jsonl — $(ls "$(cell layout)" 2>&1 | tr '\n' ' ')"
fi

echo "== a transcript without one =="
stage plain
rc="$(curate plain)"
if [[ "$rc" == "0" && -s "$(cell plain)/transcript.jsonl" && ! -e "$(cell plain)/segments.json" ]]; then
  pass "no layout beside the transcript, none in the staged cell"
else
  fail "no layout beside the transcript, none in the staged cell — rc=$rc, $(ls "$(cell plain)" 2>&1 | tr '\n' ' ')"
fi

SID2="0dbd0fee-9d9c-1edb-e427-88209472ae00"
# stage_two <case> — stage's session with a layout, and SID2 beside it: a
# 48-byte transcript whose second segment starts at 32 and whose last is empty.
stage_two() {
  local c="$TMP/$1"
  stage "$1" with-layout
  mkdir -p "$c/archive/$SID2"
  printf '{"seq":2,"ts":"2026-11-30T22:44:10Z","kind":"transcript_new","session_id":"%s"}\n' "$SID2" >> "$c/recording.jsonl"
  printf '{"sequence":1}\n\n{"sequence":2}\n\n{"sequence":3}\n\n' > "$c/archive/$SID2/transcript.jsonl"
  printf '{"schema_version":1,"segments":[{"name":"0000000000000001.jsonl","offset":0},{"name":"0000000000000003.jsonl","offset":32},{"name":"0000000000000004.jsonl","offset":48}]}\n' \
    > "$c/archive/$SID2/segments.json"
}
# curate_two <case> — as run-cell.sh calls it: every transcript in run order,
# and the ids after the first.
curate_two() {
  curate "$1" "IRRLICHT_EXTRA_SESSION_IDS=$SID2" \
    "IRRLICHT_EXTRA_TRANSCRIPTS=$TMP/$1/archive/$SID/transcript.jsonl"$'\n'"$TMP/$1/archive/$SID2/transcript.jsonl"
}
refused() { # <case> <label> <pattern>
  local rc; rc="$(curate_two "$1")"
  if [[ "$rc" != "0" ]] && grep -q -- "$3" "$TMP/$1/curate.out"; then
    pass "$2"
  else
    fail "$2 — rc=$rc, $(tr '\n' ' ' < "$TMP/$1/curate.out" | cut -c1-240)"
  fi
  return 0
}

echo "== a multi-session run with layouts =="
stage_two multi
rc="$(curate_two multi)"
want="{\"schema_version\":2,\"segments\":[{\"name\":\"0000000000000001.jsonl\",\"offset\":0,\"session\":\"$SID\"},{\"name\":\"0000000000000002.jsonl\",\"offset\":16,\"session\":\"$SID\"},{\"name\":\"0000000000000001.jsonl\",\"offset\":FIRST,\"session\":\"$SID2\"},{\"name\":\"0000000000000003.jsonl\",\"offset\":THIRD,\"session\":\"$SID2\"},{\"name\":\"0000000000000004.jsonl\",\"offset\":END,\"session\":\"$SID2\"}]}"
first="$(wc -c < "$TMP/multi/archive/$SID/transcript.jsonl" | tr -d ' ')"
want="${want/FIRST/$first}"; want="${want/THIRD/$((first + 32))}"; want="${want/END/$((first + 48))}"
got="$(cat "$(cell multi)/segments.json" 2>/dev/null)"
if [[ "$rc" == "0" && "$got" == "$want" ]]; then
  pass "one layout for the concatenation: each session's segments, moved to where its transcript starts"
else
  fail "one layout for the concatenation — rc=$rc, got $got, want $want, $(tr '\n' ' ' < "$TMP/multi/curate.out" | cut -c1-240)"
fi
if cat "$TMP/multi/archive/$SID/transcript.jsonl" "$TMP/multi/archive/$SID2/transcript.jsonl" | cmp -s - "$(cell multi)/transcript.jsonl"; then
  pass "the staged transcript is the two, in run order"
else
  fail "the staged transcript is the two, in run order"
fi

echo "== multi-session runs it refuses =="
stage_two partial
rm "$TMP/partial/archive/$SID2/segments.json"
refused partial "a layout for only one of two transcripts is refused" "1 of this run's transcripts have no segments.json and 1 do"
stage_two stranger
jq -c --arg s "$SID2" 'select(.session_id != $s)' "$TMP/stranger/recording.jsonl" > "$TMP/stranger/r" && mv "$TMP/stranger/r" "$TMP/stranger/recording.jsonl"
mv "$TMP/stranger/archive/$SID2" "$TMP/stranger/archive/other"
rc="$(curate stranger "IRRLICHT_EXTRA_TRANSCRIPTS=$TMP/stranger/archive/$SID/transcript.jsonl"$'\n'"$TMP/stranger/archive/other/transcript.jsonl")"
if [[ "$rc" != "0" ]] && grep -q "names no session of this run (other)" "$TMP/stranger/curate.out"; then
  pass "a transcript in a directory that names no session of the run is refused"
else
  fail "a transcript in a directory that names no session of the run is refused — rc=$rc, $(tr '\n' ' ' < "$TMP/stranger/curate.out" | cut -c1-240)"
fi
stage_two version
jq -c '.schema_version = 2' "$TMP/version/archive/$SID2/segments.json" > "$TMP/version/s" && mv "$TMP/version/s" "$TMP/version/archive/$SID2/segments.json"
refused version "a layout of another schema_version is refused" "schema_version 2, want 1"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "$NAME: ALL PASS"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
