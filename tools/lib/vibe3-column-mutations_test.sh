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
#   2. the store listing keeps a subagent's child-* store → a second id is
#      archived
#   3. the archiver copies a store that existed before the run → ditto
#   4. the version guard accepts a 2.x vibe → the 2.x refusal launches
#   5. the pane runs a bare `vibe` (PATH still forwarded) → the launch argv
#      no longer names the probed binary
#   6. the pane gets no forwarded PATH → the pane's PATH is the tmux server's
#   7. the VIBE_HOME requirement is dropped and the driver falls back to
#      $HOME/.vibe (the stub test's own HOME) → the refusal launches
#   8. the save_dir confinement is dropped → the refusal launches
#   9. a slot's resolve ignores the stores that existed at its launch → the
#      pre-existing store is a second candidate and nothing is bound
#  10. the archiver copies a segment once and never again → the merged journal
#      is the first, partial copy (journal-archive_test.sh)
#  11. journal_merge keeps every line → a line cut mid-copy survives, glued
#      into the merged journal
#  12. journal_gaps never reports → a lost record goes unnamed
#  16. journal_gaps does not check that the journal starts at record 1 → an
#      archive that missed the first segments reads as whole
#  17. resolve_transcript reports two new stores as "no store" (return 1, not
#      2) → the run is graded readiness_timeout, not a driver fault
#  13. the driver's epilogue ignores a reported gap → a gapped run exits 0
#      (driver-stub_test.sh)
#  14. turn_count counts every latestTurn with completedAt → the interrupted
#      turn counts (turn-count_test.sh)
#  15. turn_count counts completed records, not distinct ids → a re-stated
#      idle envelope counts twice
#  18. journal_merge's segment layout (#2199) leaves out each line's newline
#      → every later segment's offset is short (journal-archive_test.sh)
#  19. the layout is never moved into place → the driver hands the rig a
#      merged journal with no segments.json beside it (driver-stub_test.sh)
#  20. the layout's offsets are written as strings → the Go reader's int64
#      would refuse every layout (journal-archive_test.sh)
#  21. a slash raises EXPECTED_TURNS → the wait_turn after two slashes
#      expects three turns, not one (driver-stub_test.sh, slash section)
#  22. the unprobed-slash refusal never fires → /clear launches a pane and is
#      typed into it
#  23. the staging check reads the slash's whole text, not its command word →
#      "/compact keep the decisions" is refused, and the probed run exits 3
#  24. the refusal of a slash in a bare-launched recipe never fires → the
#      recipe bare-launches and the slash is typed
#  25. slash is dropped from DRIVE_ELICITS → recipe-lint would call every
#      slash recipe a semantic_gap
#  26. the slash arm is a not_implemented stub again → recipe-lint reads no
#      slash arm
#  27. DRIVE_SLASH_REQUIRES_STEP_TYPE is false again → recipe-lint passes a
#      slash typed through a send, past the refusal
#  28. FIRST_PROMPT takes a `!` shell escape as the launch prompt → a slash
#      after one is no longer refused as typed into a bare launch
#  29. the script read swallows jq's failure (`|| true`) → a script jq cannot
#      parse reads as one with no slashes and launches
#  30. /compact is typed but not waited for → a compaction Vibe never journals
#      passes as ok (driver-stub_test.sh, slash-landing section)
#  31. no compaction is remembered from before the slash → the first
#      /compact's record, listed again after the second, is taken for its
#      landing
#  32. the remembered ones are read from the merged transcript, which is as old
#      as the last wait → a compaction journaled between that wait and the
#      slash is taken for its landing
#  33. a terminal compaction counts whatever its message says → one Vibe
#      records as failed passes as landed
#  34. a compaction still in progress counts as terminal → a good /compact is
#      failed on its start entry
#  35. a slash text that does not start with "/" is not refused → " /help" is
#      typed, which Vibe sends to the model as a prompt
#  36. an argument Vibe would ignore is not refused → "/model <name>" is typed
#  37. a slash with no wait_turn since the last send is not refused
#  38. a later send does not count as unwaited-for (only the first step's
#      does) → a slash behind it is typed mid-turn
#  39. a slash in a recipe that relaunches vibe is not refused (driver-stub_test.sh,
#      slash-refuse section)
#  40. a bare launch that never took keys is not a failure → the run goes on,
#      and ends for another reason (life-ready section)
#  41. "Initializing" on the pane does not count as not ready → ditto
#  42. a --resume's pane is read like a bare launch's → a resume that opened
#      a new session is not named; the next wait_turn times out instead
#  43. an /exit that did not end vibe is not a failure → the restart after it
#      runs (life-exit section)
#  44. a sigkill that finds no pane is not a failure (life-kill section)
#  45. a pid that outlives kill -9 is not a failure
#  46. sigkill sends TERM → vibe could end cleanly (life-end section)
#  47. a restart reuses the run's cwd
#  48. a resume starts the slot's pane log anew (life-resume section)
#  49. a step goes on with an unbound slot (life-unbound section)
#  50. an unbound slot beside bound ones does not fail the run → its session
#      is missing from session.uuids without a word
#  51. an exit_clean on a vibe that is already gone is not a failure → a crash
#      reads as a clean exit (life-exit section)
#  52. a sigkill takes the turn it cut short off the count → the wait after a
#      --resume ends a turn early (life-killed section)
#  53. a step after a /goal is not refused → a wait_turn is met by one of the
#      goal's own turns (slash-refuse section)
#  54. the /goal rule does not see a send → ditto for a send
#  55. /goal takes no argument → its objective is refused (slash-typed section)
#
# Each stub-test mutation runs only the section of driver-stub_test.sh it
# targets (DRIVER_STUB_ONLY). As run (each alone through tools/mutate.sh):
# mutation 1 leaves wait_turn polling a turn count that stays 0 until the
# driver budget, which this file lowers to 12 s (DRIVER_STUB_TIMEOUT_S;
# measured 13 s); mutation 8 launches and waits for a store under the
# unconfined save_dir until the refusals section's own 3 s bound. In the
# slash sections (as run 2026-12-02, load average about 6): mutation 22 turns
# slash-refuse's refused slashes into launches under its 3 s bound (measured
# 13 s with six of them; there are five now), and mutation 24 bare-launches
# its four bare-launch cases through the stub tmux's FAKE_TMUX_PANE marker and
# wait_tui_ready's 2 s settle (measured 12 s); mutations 21, 23 and 25-29 took
# 3 s or less. The lifetime sections (39-52) are the slow ones, since several
# cases run their budget out; unmutated, as run 2026-12-27 at a load average of
# about 10: life-unbound 35 s, life-ready 31 s, life-exit 20 s, life-end 12 s,
# life-killed and life-resume 8 s, life-kill 4 s. Every other stub mutation
# finishes within about 5 s (most stop sooner: the refusals, gap, two-store and slash sections
# run alone, and mutations 2 and 9 are refused on two stores).
# resolve_transcript's default wait is clamped to what is left of the deadline,
# so the driver's epilogue adds no wait on top of it.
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
ARCHIVE_TEST="$V3/journal-archive_test.sh"

# assert_bash_test_goes_red <label> <file> <anchor> <replacement> <test> <want> [section]
#
# [section] is driver-stub_test.sh's DRIVER_STUB_ONLY (e2e, refusals, gap,
# twostores, slash-*, life-* …): the stub test runs only the section the
# mutation targets.
#
# Applies one mutation and requires the named bash test to FAIL under it with
# <want> in its output — an assertion naming the rule, not a syntax error.
assert_bash_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" test="$5" want="$6" only="${7:-}"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    env DRIVER_STUB_TIMEOUT_S=12 DRIVER_STUB_ONLY="$only" bash -c "bash '$test' 2>&1; echo TEST_RC=\$?" 2>&1)"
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
  if grep -qE 'syntax error|unexpected EOF|command not found|unbound variable' <<<"$out"; then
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
  "FAIL: the merged journal is all four segments, byte for byte" \
  e2e

# ── 2. the store listing keeps a subagent's store ──
assert_bash_test_goes_red \
  "the store listing keeping a child-* store" \
  "$ARCHIVE" \
  '-type d ! -name "$CHILD_STORE_GLOB"' \
  '-type d' \
  "$STUB_TEST" \
  "FAIL: only this run's session was archived" \
  e2e

# ── 3. a store from before the run is archived ──
assert_bash_test_goes_red \
  "the archiver copying a store that existed before the run" \
  "$ARCHIVE" \
  'done < <(stores_not_in "$RUN_PRE_DIRS")' \
  'done < <(stores_not_in "")' \
  "$STUB_TEST" \
  "FAIL: only this run's session was archived" \
  e2e

# ── 4. the version guard accepts 2.x ──
assert_bash_test_goes_red \
  "the version guard accepting a 2.x vibe" \
  "$DRIVER" \
  'if [[ ! "$VIBE_VERSION_LINE" =~ ^vibe\ 3\.[0-9]+\.[0-9]+ ]]; then' \
  'if [[ ! "$VIBE_VERSION_LINE" =~ ^vibe\ [23]\.[0-9]+\.[0-9]+ ]]; then' \
  "$STUB_TEST" \
  "FAIL: a 2.x vibe on PATH" \
  refusals

# ── 5. the pane runs a bare vibe ──
assert_bash_test_goes_red \
  "the pane launching a bare vibe" \
  "$DRIVER" \
  '"PATH=$PATH" "$VIBE_BIN"' \
  '"PATH=$PATH" vibe' \
  "$STUB_TEST" \
  "FAIL: the pane ran the probed vibe, by absolute path" \
  e2e

# ── 6. the pane gets the tmux server's PATH ──
assert_bash_test_goes_red \
  "the pane launching without the forwarded PATH" \
  "$DRIVER" \
  '"VIBE_ENABLE_UPDATE_CHECKS=0" "PATH=$PATH" "$VIBE_BIN"' \
  '"VIBE_ENABLE_UPDATE_CHECKS=0" "$VIBE_BIN"' \
  "$STUB_TEST" \
  "FAIL: PATH reached the pane" \
  e2e

# ── 7. VIBE_HOME is not required ──
# As run: the guard is gone AND the driver falls back to $HOME/.vibe, so the
# mutation shows what dropping the guard does rather than tripping set -u.
assert_bash_test_goes_red \
  "the driver running without VIBE_HOME" \
  "$DRIVER" \
  'if [[ -z "${VIBE_HOME:-}" ]]; then' \
  'VIBE_HOME="${VIBE_HOME:-$HOME/.vibe}"; if false; then' \
  "$STUB_TEST" \
  "FAIL: no VIBE_HOME" \
  refusals

# ── 8. save_dir is not confined ──
assert_bash_test_goes_red \
  "the driver accepting a save_dir outside VIBE_HOME" \
  "$DRIVER" \
  'if [[ "$VIBE_SESSION_ROOT" != "$VIBE_HOME_RESOLVED"/* ]]; then' \
  'if false; then' \
  "$STUB_TEST" \
  "FAIL: a save_dir outside VIBE_HOME" \
  refusals

# ── 9. a slot ignores its launch-time stores ──
assert_bash_test_goes_red \
  "resolve_transcript ignoring the stores that existed at the slot's launch" \
  "$DRIVER" \
  'done < <(stores_not_in "${SES_PRE_DIRS[$ACTIVE]:-}")' \
  'done < <(stores_not_in "")' \
  "$STUB_TEST" \
  "FAIL: session.uuid is the unified/<id> folder" \
  e2e

# ── 10. a segment is copied once ──
assert_bash_test_goes_red \
  "the archiver copying a segment once and never again" \
  "$ARCHIVE" \
  'if [[ ! -f "$dst" || "$(wc -c 2>/dev/null < "$f" || echo 0)" -ne "$(wc -c < "$dst")" ]]; then' \
  'if [[ ! -f "$dst" ]]; then' \
  "$ARCHIVE_TEST" \
  "FAIL: the merged journal is the grown segment, not its first copy"

# ── 11. journal_merge keeps every line ──
# As run: the segment markers still pass through, so only the line filter is
# gone (#2199 moved the filter into the jq that also passes the markers).
assert_bash_test_goes_red \
  "journal_merge keeping a line cut mid-copy" \
  "$ARCHIVE" \
  'else select((fromjson? | type) == "object") end' \
  'else . end' \
  "$ARCHIVE_TEST" \
  "FAIL: the cut line is dropped and the next segment's first line survives"

# ── 18. the layout counts each line without its newline ──
assert_bash_test_goes_red \
  "journal_merge's layout leaving out each line's newline" \
  "$ARCHIVE" \
  'bytes += length($0) + 1' \
  'bytes += length($0)' \
  "$ARCHIVE_TEST" \
  "FAIL: the layout puts segment N at the byte where line N of the merged journal starts"

# ── 19. the layout is never moved into place ──
assert_bash_test_goes_red \
  "journal_merge never writing segments.json" \
  "$ARCHIVE" \
  '  mv -f "$layout.tmp" "$layout"' \
  '  rm -f "$layout.tmp"' \
  "$STUB_TEST" \
  "FAIL: segments.json beside the merged journal places segment N at line N" \
  e2e

# ── 12. journal_gaps never reports ──
assert_bash_test_goes_red \
  "journal_gaps never reporting a hole" \
  "$ARCHIVE" \
  '    if [[ "$((10#$name))" -ne "$next" ]]; then' \
  '    if false; then' \
  "$ARCHIVE_TEST" \
  "FAIL: journal_gaps names the lost records"

# ── 16. the journal's start is not checked ──
assert_bash_test_goes_red \
  "journal_gaps not checking the journal's start" \
  "$ARCHIVE" \
  '        echo "the journal starts at record 1, but the first archived segment is $name"' \
  '        :' \
  "$ARCHIVE_TEST" \
  "FAIL: journal_gaps names a hole at the start"

# ── 17. two stores read as none ──
assert_bash_test_goes_red \
  "resolve_transcript reporting two new stores as no store" \
  "$DRIVER" \
  "      echo \"[driver] resolve_transcript[s\$ACTIVE]: \$n new session stores, and nothing says which is this slot's: \${cands[*]}\" >&2
      return 2" \
  "      echo \"[driver] resolve_transcript[s\$ACTIVE]: \$n new session stores, and nothing says which is this slot's: \${cands[*]}\" >&2
      return 1" \
  "$STUB_TEST" \
  "FAIL: two new stores: exit 2" \
  twostores

# ── 20. the layout's offsets are strings ──
assert_bash_test_goes_red \
  "journal_merge writing the layout's offsets as strings" \
  "$ARCHIVE" \
  '(.[1] | tonumber)' \
  '.[1]' \
  "$ARCHIVE_TEST" \
  "FAIL: the layout puts segment N at the byte where line N of the merged journal starts"

# ── 13. the epilogue ignores a gap ──
assert_bash_test_goes_red \
  "the driver's epilogue ignoring a reported gap" \
  "$DRIVER" \
  '    [[ "$EXIT_REASON" == "ok" ]] && EXIT_REASON="$EXIT_JOURNAL_GAP"' \
  '    :' \
  "$STUB_TEST" \
  "FAIL: the run exits 4" \
  gap

# ── 14. an interrupted turn counts ──
assert_bash_test_goes_red \
  "turn_count counting every latestTurn with completedAt" \
  "$COUNTER" \
  'select(.status == "completed") | .id // empty' \
  'select(.completedAt) | .id // empty' \
  "$COUNT_TEST" \
  "FAIL: four turns, the fourth interrupted -> 3"

# ── 15. completed records, not distinct turns ──
assert_bash_test_goes_red \
  "turn_count counting completed records instead of distinct ids" \
  "$COUNTER" \
  '| sort -u | grep -c . || true' \
  '| grep -c . || true' \
  "$COUNT_TEST" \
  "FAIL: a turn whose idle envelope is re-stated -> 1"

# ── 21. a slash raises the expected turn count ──
assert_bash_test_goes_red \
  "a slash raising EXPECTED_TURNS" \
  "$DRIVER" \
  '    echo "[driver] slash[s$ACTIVE]: $text ($turns); landing not verified' \
  '    EXPECTED_TURNS=$((EXPECTED_TURNS + 1)); echo "[driver] slash[s$ACTIVE]: $text ($turns); landing not verified' \
  "$STUB_TEST" \
  "FAIL: slash: the turn count is unaffected" \
  slash-typed

# ── 22. an unprobed slash is typed ──
assert_bash_test_goes_red \
  "the unprobed-slash refusal never firing" \
  "$DRIVER" \
  '    if [[ " $PROBED_SLASHES " != *" $cmd "* ]]; then' \
  '    if false; then' \
  "$STUB_TEST" \
  "FAIL: slash: /clear is refused before launch" \
  slash-refuse

# ── 23. the staging check reads the whole text ──
assert_bash_test_goes_red \
  "the staging check reading the slash's whole text" \
  "$DRIVER" \
  '([$t | scan("\\S+")][0] // "-")' \
  '$t' \
  "$STUB_TEST" \
  "FAIL: slash: driver exits 0" \
  slash-typed

# ── 24. a slash in a bare-launched recipe is typed ──
assert_bash_test_goes_red \
  "the bare-launch slash refusal never firing" \
  "$DRIVER" \
  '  if [[ -z "$FIRST_PROMPT" ]]; then' \
  '  if false; then' \
  "$STUB_TEST" \
  "FAIL: slash: a slash as the first step is refused before launch" \
  slash-refuse

# ── 25. slash is not elicited ──
assert_bash_test_goes_red \
  "slash dropped from DRIVE_ELICITS" \
  "$DRIVER" \
  'DRIVE_ELICITS="send slash sleep wait_turn keys session interrupt exit_clean resume restart sigkill start_session"' \
  'DRIVE_ELICITS="send sleep wait_turn keys session interrupt"' \
  "$STUB_TEST" \
  "FAIL: slash: recipe-lint reads slash as a step type the driver elicits" \
  slash-lint

# ── 26. the slash arm is a stub ──
assert_bash_test_goes_red \
  "the slash arm reverting to a not_implemented stub" \
  "$DRIVER" \
  "    slash)           slash_cmd \"\$(jq -r '.text' <<<\"\$step\")\" || break ;;" \
  '    slash)           not_implemented slash || break ;;' \
  "$STUB_TEST" \
  "FAIL: slash: recipe-lint reads slash as a dispatched arm, not a stub" \
  slash-lint

# ── 27. a slash may ride a send ──
assert_bash_test_goes_red \
  "DRIVE_SLASH_REQUIRES_STEP_TYPE back to false" \
  "$DRIVER" \
  'DRIVE_SLASH_REQUIRES_STEP_TYPE=true' \
  'DRIVE_SLASH_REQUIRES_STEP_TYPE=false' \
  "$STUB_TEST" \
  "FAIL: slash: recipe-lint requires a slash to use the slash step, not a send" \
  slash-lint

# ── 28. a ! shell escape becomes the launch prompt ──
assert_bash_test_goes_red \
  "FIRST_PROMPT taking a ! shell escape as the launch prompt" \
  "$DRIVER" \
  'select(.type=="send" and ((.text // "") | startswith("!") | not))' \
  'select(.type=="send")' \
  "$STUB_TEST" \
  "FAIL: slash: a slash after a ! shell escape is refused before launch" \
  slash-refuse

# ── 29. the script read swallows jq's failure ──
assert_bash_test_goes_red \
  "the script read swallowing jq's failure" \
  "$DRIVER" \
  '| @tsv)'"'"' <<<"$SCRIPT_JSON")"' \
  '| @tsv)'"'"' <<<"$SCRIPT_JSON")" || true' \
  "$STUB_TEST" \
  "FAIL: slash: a script jq cannot parse aborts before launch" \
  slash-refuse

# ── 30. /compact is not waited for ──
assert_bash_test_goes_red \
  "the poll for /compact's landing removed" \
  "$DRIVER" \
  '  wait_compact "$before"' \
  '  :' \
  "$STUB_TEST" \
  "FAIL: slash: a /compact Vibe never journals fails the run" \
  slash-landing

# ── 31. no compaction is remembered from before the slash ──
assert_bash_test_goes_red \
  "the poll satisfied by an earlier /compact's record" \
  "$DRIVER" \
  '  before="$(journaled_compactions)"' \
  '  before=""' \
  "$STUB_TEST" \
  "FAIL: slash: an earlier /compact's record, re-listed after the slash, is not the second's landing" \
  slash-landing

# ── 32. the remembered ones are as old as the last wait ──
assert_bash_test_goes_red \
  "the poll satisfied by a record journaled between the last wait and the slash" \
  "$DRIVER" \
  '  compaction_entries "$JOURNAL_ARCHIVE/$UUID/segments"/*.jsonl "$UNIFIED_ROOT/$UUID/journal"/*.jsonl | cut' \
  '  compaction_entries "$TRANSCRIPT" | cut' \
  "$STUB_TEST" \
  "FAIL: slash: a compaction journaled before the slash, after the last wait_turn, is not its landing" \
  slash-landing

# ── 33. a failed compaction reads as landed ──
assert_bash_test_goes_red \
  "a compaction Vibe records as failed read as landed" \
  "$DRIVER" \
  '      if [[ "$message" == "Context compacted" ]]; then' \
  '      if true; then' \
  "$STUB_TEST" \
  "FAIL: slash: a compaction Vibe records as failed fails the run, by its error code" \
  slash-landing

# ── 34. a compaction in progress reads as terminal ──
assert_bash_test_goes_red \
  "a compaction still in progress read as terminal" \
  "$DRIVER" \
  ' and .kind == "compaction" and .generationStatus == "completed")' \
  ' and .kind == "compaction")' \
  "$STUB_TEST" \
  "FAIL: slash: driver exits 0" \
  slash-typed

# ── 35. a text that does not start with / is typed ──
assert_bash_test_goes_red \
  "the leading-slash refusal never firing" \
  "$DRIVER" \
  '    if [[ "$text" != /* ]]; then' \
  '    if false; then' \
  "$STUB_TEST" \
  "FAIL: slash: a text that does not start with / is refused before launch" \
  slash-refuse

# ── 36. an ignored argument is typed ──
assert_bash_test_goes_red \
  "the ignored-argument refusal never firing" \
  "$DRIVER" \
  '    if [[ "$args" == args && ' \
  '    if [[ "$args" == never && ' \
  "$STUB_TEST" \
  "FAIL: slash: an argument Vibe would ignore is refused before launch" \
  slash-refuse

# ── 37. a slash is typed mid-turn ──
assert_bash_test_goes_red \
  "the no-wait_turn refusal never firing" \
  "$DRIVER" \
  '    if [[ "$turn" == sent ]]; then' \
  '    if false; then' \
  "$STUB_TEST" \
  "FAIL: slash: a slash right after the launch send is refused before launch" \
  slash-refuse

# ── 38. only the first send counts as unwaited-for ──
# As run: the first wait_turn ends the watch for good, so the launch-send case
# still refuses and only the later send's goes red.
assert_bash_test_goes_red \
  "a later send not counting as unwaited-for" \
  "$DRIVER" \
  'if $s.type == "send" then "sent" elif $s.type == "wait_turn" then "idle"' \
  'if . == "done" then . elif $s.type == "send" then "sent" elif $s.type == "wait_turn" then "done"' \
  "$STUB_TEST" \
  "FAIL: slash: a slash after a later unwaited send is refused before launch" \
  slash-refuse

# ── 39. a slash in a relaunching recipe is typed ──
assert_bash_test_goes_red \
  "the relaunch refusal never firing" \
  "$DRIVER" \
  '  if jq -e '\''any(.[]; .type == "restart"' \
  '  if false && jq -e '\''any(.[]; .type == "restart"' \
  "$STUB_TEST" \
  "FAIL: slash: a slash in a recipe with a restart is refused before launch" \
  slash-refuse

# ── 40. a launch that never takes keys goes on ──
assert_bash_test_goes_red \
  "a launch that never took keys passing as ready" \
  "$DRIVER" \
  'without '\''Initializing'\'' — vibe is not taking keys" >&2' \
  'without '\''Initializing'\'' — vibe is not taking keys" >&2; return 0' \
  "$STUB_TEST" \
  "FAIL: life-fail: a restarted vibe that never takes keys" \
  life-ready

# ── 41. Initializing reads as ready ──
assert_bash_test_goes_red \
  "Initializing on the pane read as ready" \
  "$DRIVER" \
  ' && "$pane" != *Initializing* ]]' \
  ' ]]' \
  "$STUB_TEST" \
  "FAIL: life-fail: a restarted vibe that never takes keys" \
  life-ready

# ── 42. a resume is read like a bare launch ──
assert_bash_test_goes_red \
  "a --resume that opened a new session read as ready" \
  "$DRIVER" \
  '    wait_tui_ready "Resumed session ${resume_id: -8}"' \
  '    wait_tui_ready "Type /help"' \
  "$STUB_TEST" \
  "FAIL: life-fail: a --resume that did not reopen the session" \
  life-ready

# ── 43. an ignored /exit passes ──
assert_bash_test_goes_red \
  "an /exit that did not end vibe passing" \
  "$DRIVER" \
  '  if require_tmux_session_gone "$SESSION" "$DRIVE_EXIT_CLEAN_CAP_S"; then' \
  '  if require_tmux_session_gone "$SESSION" "$DRIVE_EXIT_CLEAN_CAP_S" || true; then' \
  "$STUB_TEST" \
  "FAIL: life-fail: a vibe that ignores /exit" \
  life-exit

# ── 44. a sigkill with no pane passes ──
assert_bash_test_goes_red \
  "a sigkill that found no pane passing" \
  "$DRIVER" \
  '  if [[ -z "$pid" ]]; then
    echo "[driver] sigkill' \
  '  if false; then
    echo "[driver] sigkill' \
  "$STUB_TEST" \
  "FAIL: life-fail: a sigkill with no pane to kill" \
  life-kill

# ── 45. a surviving pid passes ──
assert_bash_test_goes_red \
  "a pid that outlived kill -9 passing" \
  "$DRIVER" \
  '  if kill -0 "$pid" 2>/dev/null; then' \
  '  if false; then' \
  "$STUB_TEST" \
  "FAIL: life-fail: a pid that outlives kill -9" \
  life-kill

# ── 46. sigkill sends TERM ──
assert_bash_test_goes_red \
  "a sigkill that sends TERM" \
  "$DRIVER" \
  '  sigkill_and_wait "$pid" 2' \
  '  kill -TERM "$pid"; sleep 1' \
  "$STUB_TEST" \
  "FAIL: life-end: the other two died without a signal they could catch" \
  life-end

# ── 47. a restart reuses the run's cwd ──
assert_bash_test_goes_red \
  "a restart in the run's own cwd" \
  "$DRIVER" \
  '  launch_slot "${RUN_CWD}-$((N_SLOTS + 1))"' \
  '  launch_slot "$RUN_CWD"' \
  "$STUB_TEST" \
  "FAIL: life-end: each restart ran in a cwd of its own" \
  life-end

# ── 48. a resume truncates the pane log ──
assert_bash_test_goes_red \
  "a resume that starts the pane log anew" \
  "$DRIVER" \
  '  [[ -n "$resume_id" ]] || : > "$DRIVER_LOG.stdout.$ACTIVE"' \
  '  : > "$DRIVER_LOG.stdout.$ACTIVE"' \
  "$STUB_TEST" \
  "FAIL: life-resume: the slot's pane log keeps both lifetimes" \
  life-resume

# ── 49. a step goes on unbound ──
assert_bash_test_goes_red \
  "a step going on with an unbound slot" \
  "$DRIVER" \
  '  resolve_transcript && return 0
  echo "[driver] $1[s$ACTIVE]: no session store' \
  '  resolve_transcript || true; return 0
  echo "[driver] $1[s$ACTIVE]: no session store' \
  "$STUB_TEST" \
  "FAIL: life-fail: exit_clean on a session that had no prompt" \
  life-unbound

# ── 50. an unbound slot among several passes ──
assert_bash_test_goes_red \
  "an unbound slot beside bound ones passing" \
  "$DRIVER" \
  '    if (( N_SLOTS > 1 )); then' \
  '    if false; then' \
  "$STUB_TEST" \
  "FAIL: life-fail: a last session that had no prompt" \
  life-unbound

# ── 51. an exit_clean with no vibe passes ──
assert_bash_test_goes_red \
  "an exit_clean on a vibe that is already gone passing" \
  "$DRIVER" \
  '  if ! tmux has-session -t "$SESSION" 2>/dev/null; then
    echo "[driver] exit_clean' \
  '  if false; then
    echo "[driver] exit_clean' \
  "$STUB_TEST" \
  "FAIL: life-fail: an exit_clean on a vibe that is already gone" \
  life-exit

# ── 52. a sigkill uncounts the turn it cut short ──
# As step_interrupt does. A killed turn is not an interrupted one: --resume
# completes it.
assert_bash_test_goes_red \
  "a sigkill taking the turn it cut short off the count" \
  "$DRIVER" \
  '  echo "[driver] sigkill[s$ACTIVE]: killed pid' \
  '  EXPECTED_TURNS=$((EXPECTED_TURNS - 1))
  echo "[driver] sigkill[s$ACTIVE]: killed pid' \
  "$STUB_TEST" \
  "FAIL: life-killed: the last wait counts the killed turn" \
  life-killed

# ── 53. a step after a /goal is let through ──
assert_bash_test_goes_red \
  "the refusal of a step after a /goal never firing" \
  "$DRIVER" \
  '  if [[ -n "$late" ]]; then' \
  '  if false; then' \
  "$STUB_TEST" \
  "FAIL: slash: after a /goal, wait_turn is refused before launch" \
  slash-refuse

# ── 54. a send after a /goal is let through ──
assert_bash_test_goes_red \
  "the /goal rule not seeing a send" \
  "$DRIVER" \
  '$s.type != "sleep"' \
  '($s.type | IN("sleep", "send") | not)' \
  "$STUB_TEST" \
  "FAIL: slash: after a /goal, send is refused before launch" \
  slash-refuse

# ── 55. a /goal's objective is refused as an argument ──
assert_bash_test_goes_red \
  "/goal refused for its objective" \
  "$DRIVER" \
  'ARGUMENT_SLASHES="/compact /goal"' \
  'ARGUMENT_SLASHES="/compact"' \
  "$STUB_TEST" \
  "FAIL: slash: a /rewind and a /goal are staged" \
  slash-typed

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "$NAME: ALL PASS (every mutation went red for its rule)"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
