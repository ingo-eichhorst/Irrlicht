#!/usr/bin/env bash
# journal-archive_test.sh — the archive's parts one at a time, called directly
# (no driver, no tmux, no timing). Plain bash, run directly or via
# tools/onboarding-factory/scripts/smoke-test.sh. driver-stub_test.sh runs the
# same functions end to end inside the driver.
#
# The corpus is #2188's capture, committed with the vibe adapter's tests: four
# segments whose names chain by record count (1+14=15, 15+27=42, 42+29=71).
# Each case below builds the live store by hand, calls archive_once,
# journal_merge or journal_gaps, and checks the result against those segments.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../../.." && pwd)"
CORPUS="$ROOT/core/adapters/inbound/agents/vibe/testdata/vibe-3.1.5/unified/6fa8ed43-24d0-e578-676b-b084370488a3/journal"
S1="$CORPUS/0000000000000001.jsonl"
S15="$CORPUS/0000000000000015.jsonl"
for f in "$S1" "$S15" "$CORPUS/0000000000000042.jsonl" "$CORPUS/0000000000000071.jsonl"; do
  [[ -s "$f" ]] || { echo "journal-archive_test: corpus segment missing: $f" >&2; exit 2; }
done
command -v jq >/dev/null || { echo "journal-archive_test: jq is required" >&2; exit 2; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { echo "  PASS: $1"; return 0; }
fail() { echo "  FAIL: $1"; fails=$((fails + 1)); return 0; }
same_bytes() { # <label> <want-file> <got-file>
  if cmp -s "$2" "$3"; then pass "$1"; else fail "$1 — $(wc -l < "$3" 2>/dev/null || echo 0) lines, want $(wc -l < "$2")"; fi
  return 0
}

# shellcheck source=journal-archive.sh
source "$HERE/journal-archive.sh"

# fresh <case> — a new UNIFIED_ROOT and JOURNAL_ARCHIVE for one case.
fresh() {
  UNIFIED_ROOT="$TMP/$1/unified"
  JOURNAL_ARCHIVE="$TMP/$1/archive"
  RUN_PRE_DIRS=""
  mkdir -p "$UNIFIED_ROOT/s/journal" "$JOURNAL_ARCHIVE"
  J="$UNIFIED_ROOT/s/journal"
  return 0
}

echo "== a segment that grows is copied again =="
fresh grow
head -n 5 "$S1" > "$J/0000000000000001.jsonl"
archive_once
cat "$S1" > "$J/0000000000000001.jsonl"
archive_once
journal_merge s
same_bytes "the merged journal is the grown segment, not its first copy" "$S1" "$JOURNAL_ARCHIVE/s/transcript.jsonl"

echo "== a copy cut mid-line, its segment gone before the next pass =="
fresh cut
{ head -n 5 "$S1"; sed -n 6p "$S1" | head -c 40; } > "$J/0000000000000001.jsonl"
archive_once
rm "$J/0000000000000001.jsonl"
cp "$S15" "$J/0000000000000015.jsonl"
archive_once
journal_merge s
{ head -n 5 "$S1"; cat "$S15"; } > "$TMP/cut-want.jsonl"
same_bytes "the cut line is dropped and the next segment's first line survives" "$TMP/cut-want.jsonl" "$JOURNAL_ARCHIVE/s/transcript.jsonl"
gaps="$(journal_gaps s)"
[[ "$gaps" == "after segment 0000000000000001 the journal continues at record 6, but the next archived segment is 0000000000000015" ]] \
  && pass "journal_gaps names the lost records (record 6 expected, segment 0015 found)" \
  || fail "journal_gaps names the lost records — got [$gaps]"

echo "== the whole corpus, segments rolling away as Vibe unlinks them =="
fresh roll
laid=()
for f in "$CORPUS"/*.jsonl; do
  cp "$f" "$J/${f##*/}"
  laid+=("${f##*/}")
  (( ${#laid[@]} >= 3 )) && rm -f "$J/${laid[$(( ${#laid[@]} - 3 ))]}"
  archive_once
done
journal_merge s
cat "$CORPUS"/*.jsonl > "$TMP/roll-want.jsonl"
same_bytes "all four segments merged, two of them no longer on disk" "$TMP/roll-want.jsonl" "$JOURNAL_ARCHIVE/s/transcript.jsonl"
gaps="$(journal_gaps s)"
[[ -z "$gaps" ]] && pass "a chain with no hole reports no gap" || fail "a chain with no hole reports no gap — got [$gaps]"

echo "== a journal whose first segments were never archived =="
fresh start
cp "$CORPUS/0000000000000042.jsonl" "$CORPUS/0000000000000071.jsonl" "$J/"
archive_once
gaps="$(journal_gaps s)"
[[ "$gaps" == "the journal starts at record 1, but the first archived segment is 0000000000000042" ]] \
  && pass "journal_gaps names a hole at the start (record 1 expected, segment 0042 found)" \
  || fail "journal_gaps names a hole at the start — got [$gaps]"

echo "== only this run's stores are archived =="
fresh scope
mkdir -p "$UNIFIED_ROOT/earlier/journal" "$UNIFIED_ROOT/child-d21b4c8ff71a3c91b862ce47/journal"
cp "$S1" "$UNIFIED_ROOT/earlier/journal/0000000000000001.jsonl"
# shellcheck disable=SC2034  # read by the sourced journal-archive.sh (archive_once)
RUN_PRE_DIRS="$UNIFIED_ROOT/earlier"
cp "$S1" "$UNIFIED_ROOT/child-d21b4c8ff71a3c91b862ce47/journal/0000000000000001.jsonl"
cp "$S1" "$J/0000000000000001.jsonl"
archive_once
got="$(ls "$JOURNAL_ARCHIVE" | tr '\n' ' ' | sed 's/ $//')"
[[ "$got" == "s" ]] && pass "neither a store from before the run nor a child-* store is archived" \
                    || fail "neither a store from before the run nor a child-* store is archived — archived [$got]"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "journal-archive_test: ALL PASS"
else
  echo "journal-archive_test: $fails FAILED" >&2
  exit 1
fi
