#!/usr/bin/env bash
# vibe3-column-mutations_test.sh — committed mutation fixtures for issue
# #2190: the mistral-vibe-v3 replay column's driver and its two libs.
#
# Everything here is ADDED by #2190, so there is no "before the fix" to run
# red: each mutation below removes one rule and requires the bash test that
# guards it to go red with the named message.
#
#   1. the archiver never starts → the merged journal loses the segments Vibe
#      unlinked during the run (driver-stub_test.sh)
#   2. the archiver copies a subagent's child-* store → a second id archived
#   3. the archiver copies a store that existed before the run → ditto
#   4. the version guard accepts a 2.x vibe → the 2.x refusal launches
#   5. the pane runs a bare `vibe` without the forwarded PATH → the tmux
#      server's decoy runs instead of the probed binary
#   6. the VIBE_HOME requirement is dropped → no refusal names it
#   7. the save_dir confinement is dropped → the refusal launches
#   8. turn_count counts every latestTurn with completedAt → the interrupted
#      turn counts (turn-count_test.sh)
#   9. turn_count counts completed records, not distinct ids → a re-stated
#      idle envelope counts twice
#
# Mutations 1, 5 and 7 leave the stub driver run waiting on a turn count it
# never reaches, so each costs the stub test's whole driver budget; this file
# lowers it to 12 s (DRIVER_STUB_TIMEOUT_S), still twice the ~5 s a passing
# run takes on the machine it was written on.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="vibe3-column-mutations"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $tool not found" >&2
    exit 1
  fi
  return 0
}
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
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

V3="replaydata/agents/mistral-vibe-v3"
DRIVER="$V3/driver-interactive.sh"
ARCHIVE="$V3/journal-archive.sh"
COUNTER="$V3/turn-count.sh"
STUB_TEST="$V3/driver-stub_test.sh"
COUNT_TEST="replaydata/_lib/drive/turn-count_test.sh"

# assert_bash_test_goes_red <label> <file> <anchor> <replacement> <test> <want>
#
# Applies one mutation and requires the named bash test to FAIL under it with
# <want> in its output — an assertion naming the rule, not a syntax error.
assert_bash_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" test="$5" want="$6"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    env DRIVER_STUB_TIMEOUT_S=12 bash -c "bash '$test' 2>&1; echo TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      rule's source moved and this fixture needs updating; it does NOT mean the"
    echo "      rule is fine."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  if grep -q 'TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — $test stayed GREEN under the mutation, so it does not guard the rule."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  if grep -qE 'syntax error|unexpected EOF|command not found' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the SCRIPT rather than the rule."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — $test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return 0
  fi
  echo "ok  $label"
  return 0
}

# ── 1. the archiver never starts ──
# As run: start_archiver returns before forking, so only the epilogue's one
# pass archives anything — by then Vibe has unlinked the first two segments.
assert_bash_test_goes_red \
  "the journal archiver never starting" \
  "$ARCHIVE" \
  '  [[ -n "$ARCHIVER_PID" ]] && return 0' \
  '  return 0' \
  "$STUB_TEST" \
  "FAIL: the merged journal is all four segments, byte for byte"

# ── 2. a subagent's store is archived ──
assert_bash_test_goes_red \
  "the archiver copying a child-* store" \
  "$ARCHIVE" \
  '    [[ "$id" == $CHILD_STORE_GLOB ]] && continue' \
  '    :' \
  "$STUB_TEST" \
  "FAIL: only this run's session was archived"

# ── 3. a store from before the run is archived ──
assert_bash_test_goes_red \
  "the archiver copying a store that existed before the run" \
  "$ARCHIVE" \
  '    grep -qxF "$d" <<<"$RUN_PRE_DIRS" && continue' \
  '    :' \
  "$STUB_TEST" \
  "FAIL: only this run's session was archived"

# ── 4. the version guard accepts 2.x ──
assert_bash_test_goes_red \
  "the version guard accepting a 2.x vibe" \
  "$DRIVER" \
  'if [[ ! "$VIBE_VERSION_LINE" =~ ^vibe\ 3\.[0-9]+\.[0-9]+ ]]; then' \
  'if [[ ! "$VIBE_VERSION_LINE" =~ ^vibe\ [23]\.[0-9]+\.[0-9]+ ]]; then' \
  "$STUB_TEST" \
  "FAIL: a 2.x vibe on PATH"

# ── 5. the pane runs a bare vibe on the server's PATH ──
assert_bash_test_goes_red \
  "the pane launching a bare vibe without the forwarded PATH" \
  "$DRIVER" \
  '"VIBE_ENABLE_UPDATE_CHECKS=0" "PATH=$PATH" "$VIBE_BIN"' \
  '"VIBE_ENABLE_UPDATE_CHECKS=0" vibe' \
  "$STUB_TEST" \
  "FAIL: the pane ran the probed vibe, by absolute path"

# ── 6. VIBE_HOME is not required ──
assert_bash_test_goes_red \
  "the driver running without VIBE_HOME" \
  "$DRIVER" \
  'if [[ -z "${VIBE_HOME:-}" ]]; then' \
  'if false; then' \
  "$STUB_TEST" \
  "FAIL: no VIBE_HOME"

# ── 7. save_dir is not confined ──
assert_bash_test_goes_red \
  "the driver accepting a save_dir outside VIBE_HOME" \
  "$DRIVER" \
  'if [[ "$VIBE_SESSION_ROOT" != "$VIBE_HOME_RESOLVED"/* ]]; then' \
  'if false; then' \
  "$STUB_TEST" \
  "FAIL: a save_dir outside VIBE_HOME"

# ── 8. an interrupted turn counts ──
assert_bash_test_goes_red \
  "turn_count counting every latestTurn with completedAt" \
  "$COUNTER" \
  'select(.status == "completed") | .id // empty' \
  'select(.completedAt) | .id // empty' \
  "$COUNT_TEST" \
  "FAIL: four turns, the fourth interrupted -> 3"

# ── 9. completed records, not distinct turns ──
assert_bash_test_goes_red \
  "turn_count counting completed records instead of distinct ids" \
  "$COUNTER" \
  '| sort -u | grep -c . || true' \
  '| grep -c . || true' \
  "$COUNT_TEST" \
  "FAIL: a turn whose idle envelope is re-stated -> 1"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "$NAME: ALL PASS (every mutation went red for its rule)"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
