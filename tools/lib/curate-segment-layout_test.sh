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
#   3. a multi-session run (IRRLICHT_EXTRA_TRANSCRIPTS) with one → curate
#      refuses, since its transcript is a concatenation the layout does not
#      describe.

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
# and echo its exit code; its output goes to <case>/curate.out.
curate() {
  local c="$TMP/$1"; shift
  env "$@" bash "$CURATE" -d "$c/agents" "$c/recording.jsonl" "$SID" "$c/archive/$SID/transcript.jsonl" \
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

echo "== a multi-session run with a layout =="
stage multi with-layout
rc="$(curate multi "IRRLICHT_EXTRA_TRANSCRIPTS=$TMP/multi/archive/$SID/transcript.jsonl")"
if [[ "$rc" != "0" ]] && grep -q "a layout for the concatenation is not implemented" "$TMP/multi/curate.out"; then
  pass "curate refuses to carry a layout into a concatenated transcript"
else
  fail "curate refuses to carry a layout into a concatenated transcript — rc=$rc, $(tr '\n' ' ' < "$TMP/multi/curate.out" | cut -c1-240)"
fi

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "$NAME: ALL PASS"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
