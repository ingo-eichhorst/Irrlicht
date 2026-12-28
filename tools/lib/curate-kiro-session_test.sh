#!/usr/bin/env bash
# curate-kiro-session_test.sh — curate-lifecycle-fixture.sh carries Kiro IDE's
# session.json into the staged cell as transcript.json (#2192), and takes it for
# no other adapter. What happens to it after that is shown by
# kiro-ide-scrub_test.sh and core/adapters/inbound/agents/kirov3/replaystore_test.go.

set -uo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
CURATE="$REPO_ROOT/tools/curate-lifecycle-fixture.sh"
NAME="curate-kiro-session"
SID="sess_7b1f6cf4-0000-4000-8000-000000000001"

[[ -f "$CURATE" ]] || { echo "FAIL: $NAME — $CURATE is missing" >&2; exit 1; }
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; }
fail() { echo "  FAIL: $1 — $2"; fails=$((fails + 1)); }

# curate <case> <adapter> [session.json content] runs the real script on a
# session directory and sets RC and CELL.
curate() {
  local c="$TMP/$1"
  mkdir -p "$c/$SID"
  printf '{"seq":1,"ts":"2026-12-27T15:25:05Z","kind":"transcript_new","session_id":"%s"}\n' "$SID" > "$c/recording.jsonl"
  printf '{"id":"a","timestamp":"2026-12-27T15:25:05Z","payload":{"type":"turn_start"}}\n' > "$c/$SID/messages.jsonl"
  [[ $# -lt 3 ]] || printf '%s\n' "$3" > "$c/$SID/session.json"
  env -u IRRLICHT_EXTRA_TRANSCRIPTS -u IRRLICHT_EXTRA_SESSION_IDS bash "$CURATE" -d "$c/agents" "$c/recording.jsonl" \
    "$SID" "$c/$SID/messages.jsonl" "$2" 2-1_basic-turn > "$c/out" 2>&1
  RC=$?
  CELL="$c/agents/$2/scenarios/2-1_basic-turn"
}
staged_transcript() { # <label>
  if [[ $RC -eq 0 && -s "$CELL/transcript.jsonl" ]]; then pass "$1: curated"; else fail "$1: curated" "exit $RC: $(cat "$CELL/../../../../out" 2>/dev/null)"; fi
}

curate with kiro-ide '{"modelId":"m"}'
staged_transcript "kiro-ide"
if cmp -s "$TMP/with/$SID/session.json" "$CELL/transcript.json"; then
  pass "kiro-ide: session.json is staged as transcript.json"
else
  fail "kiro-ide: session.json is staged as transcript.json" "missing or changed"
fi
curate without kiro-ide
staged_transcript "a session without one"
if [[ ! -e "$CELL/transcript.json" ]]; then pass "a session without one: nothing is staged"; else fail "a session without one: nothing is staged" "transcript.json is there"; fi
curate other muse '{"modelId":"m"}'
staged_transcript "another adapter"
if [[ ! -e "$CELL/transcript.json" ]]; then pass "another adapter: its session.json is left alone"; else fail "another adapter: its session.json is left alone" "it was staged, and no scrubber looks at it"; fi

if (( fails > 0 )); then echo "$NAME: $fails FAILED"; exit 1; fi
echo "$NAME: ALL PASS"
