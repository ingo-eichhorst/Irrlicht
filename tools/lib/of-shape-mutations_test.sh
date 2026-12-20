#!/usr/bin/env bash
# of-shape-mutations_test.sh — committed mutation fixture for issue #2232
# (`of shape`, the transcript format diff).
#
# `of shape` is new, so most of its guards have no "before the fix" to run
# red. Each mutation below breaks one of them and requires the test that
# protects it to go red with that test's own message:
#
#   1. the census ignores tool names (the triage's named mutation): the
#      read_file -> read rename then reads as no change;
#   2. an agent missing from the discriminator table is censused anyway, with
#      an empty discriminator, instead of being refused as unsupported;
#   3. a transcript with no records is censused, so nothing against nothing
#      exits 0;
#   4. --corpus counts what one transcript lacks, so a transcript missing a
#      tool another recording calls reads as changed;
#   5. claudecode's snapshot.trackedFileBackups stops being a data path, so
#      /Users/... file paths are censused as key names;
#   6. the verb wires --corpus to the one-recording comparison, which also
#      counts removals (review finding 3 on PR #2250);
#   7. the corpus keeps the transcript under test, so a just-promoted
#      recording can never show an addition (review finding 1);
#   8. paths naming two different agents are compared with one
#      discriminator instead of refused (review finding 4);
#   9. a ToolPaths entry names a key the agent never writes, here codex's
#      tool name spelled payload.tool_name, which empties the tool-name axis
#      (review finding 2).
#
# Rows 10-15 come from the second review of PR #2250 (findings numbered as
# in that review):
#
#  10. the corpus leaves out only the same FILE as the transcript (os.SameFile,
#      as at 2dae38129), so a cp or zstd copy of it stays in the union and the
#      transcript can never show an addition (finding 1);
#  11. the post-loop refusal is deleted, leaving only the pre-loop
#      len(paths) == 0 check of f79d824d5, so a transcript that is its
#      agent's only recording is compared with 0 transcripts and exits 1
#      (finding 2);
#  12-14. the three arms of the table guard row 9 does not reach: a TypeKeys
#      entry crossing an array ("[]"), a TypeKeys entry that yields no record
#      type, and a DataPaths entry that is not a key (finding 3);
#  15. the table guard's scan skips a line it cannot parse again, as at
#      2dae38129 (finding 4).
#
# Row 16 comes from the third review of PR #2250 (nit 3):
#
#  16. the corpus walk skips a recording directory whose link leads nowhere
#      instead of refusing it by name.
#
# tools/mutate.sh owns the mechanics (exact-once anchor, byte-for-byte
# restore) and this file must not re-improvise them.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME=of-shape-mutations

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
  if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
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

CMD_PKG=./tools/onboarding-factory/cmd/of/
SHAPE_PKG=./tools/onboarding-factory/internal/shape/
CENSUS=tools/onboarding-factory/internal/shape/census.go

# 1. The census stops collecting tool names.
assert_go_test_goes_red \
  "the census ignores tool names" \
  "$CENSUS" \
  $'\t\tcollectStrings(rec, strings.Split(p, "."), c.ToolNames)\n' \
  $'\t\t_ = p // mutation: tool names ignored\n' \
  "$CMD_PKG" '^TestShape_ToolRenameIsAFormatChange$' \
  "exit=0; want 1 (changed)"

# 2. An agent missing from the table is censused with an empty discriminator.
assert_go_test_goes_red \
  "an agent missing from the table is censused instead of refused" \
  "$CENSUS" \
  $'\td, ok := Lookup(agent)\n\tif !ok {\n\t\treturn nil, unsupported("agent %q is not in the shape discriminator table", agent)\n\t}\n' \
  $'\td, _ := Lookup(agent) // mutation: no unsupported refusal\n' \
  "$CMD_PKG" '^TestShape_AgentMissingFromTableIsUnsupported$' \
  "exit=0; want 2 (cannot read)"

# 3. A transcript with no records is censused, so nothing against nothing
# reads as unchanged.
assert_go_test_goes_red \
  "a transcript with no records is censused" \
  "$CENSUS" \
  $'\tif c.Records == 0 {\n\t\treturn nil, digest{}, unreadable("%s holds no records", path)\n\t}\n' \
  $'\t// mutation: no empty-transcript refusal\n' \
  "$CMD_PKG" '^TestShape_CannotLookExitsTwo$' \
  "exit=0; want 2"

# 4. --corpus stops discarding what the transcript lacks.
assert_go_test_goes_red \
  "--corpus counts removals" \
  tools/onboarding-factory/internal/shape/diff.go \
  $'\tif mode == AgainstCorpus {\n' \
  $'\tif false && mode == AgainstCorpus { // mutation: removals count against the corpus\n' \
  "$CMD_PKG" '^TestShape_CorpusExcludesTheTranscriptItselfAndCountsOnlyAdditions$' \
  "against a corpus only additions count"

# 5. A map keyed by file paths is censused key by key.
assert_go_test_goes_red \
  "claudecode's file-path-keyed snapshot map is censused as key names" \
  tools/onboarding-factory/internal/shape/table.go \
  $'"toolUseResult", "snapshot.trackedFileBackups"}' \
  $'"toolUseResult" /* mutation: trackedFileBackups censused */}' \
  "$SHAPE_PKG" '^TestCorpus_KeysAreFormatNotData$' \
  "looks like data, not a key name"

# 6. The verb asks for the one-recording comparison under --corpus.
assert_go_test_goes_red \
  "the verb wires --corpus to the one-recording comparison" \
  tools/onboarding-factory/cmd/of/shape.go \
  $'return c, shape.AgainstCorpus, err' \
  $'return c, shape.AgainstRecording, err // mutation: removals count' \
  "$CMD_PKG" '^TestShape_CorpusExcludesTheTranscriptItselfAndCountsOnlyAdditions$' \
  "against a corpus only additions count"

# 7. The corpus keeps the transcript under test.
assert_go_test_goes_red \
  "the corpus includes the transcript under test" \
  tools/onboarding-factory/internal/shape/diff.go \
  $'\t\tif exclude != "" && sum == self {\n' \
  $'\t\tif false && exclude != "" && sum == self { // mutation: self included\n' \
  "$CMD_PKG" '^TestShape_CorpusExcludesTheTranscriptItselfAndCountsOnlyAdditions$' \
  "exit=0; want 1 (changed: brand_new is new to the corpus)"

# 8. Sources naming different agents are no longer refused.
assert_go_test_goes_red \
  "paths naming two different agents are compared" \
  tools/onboarding-factory/cmd/of/shape.go \
  $'\t\tcase s.Agent != first.Agent:\n' \
  $'\t\tcase false: // mutation: no agent-mismatch refusal\n' \
  "$CMD_PKG" '^TestShape_PathsNamingDifferentAgentsAreRefused$' \
  "exit=1; want 2"

# 9. A ToolPaths entry that names nothing in the agent's recordings.
assert_go_test_goes_red \
  "a ToolPaths entry names a key the agent never writes" \
  tools/onboarding-factory/internal/shape/table.go \
  $'ToolPaths: []string{"payload.name"},' \
  $'ToolPaths: []string{"payload.tool_name"}, // mutation: misspelled path' \
  "$SHAPE_PKG" '^TestCorpus_EveryTableEntryMatchesItsAgentsRecordings$' \
  'ToolPaths entry "payload.tool_name" yields no tool name'

DIFF_GO=tools/onboarding-factory/internal/shape/diff.go
TABLE_GO=tools/onboarding-factory/internal/shape/table.go
TABLE_TEST=^TestCorpus_EveryTableEntryMatchesItsAgentsRecordings$

# 10. The corpus leaves out the same file only, not a copy of its content.
assert_go_test_goes_red \
  "the corpus leaves out the transcript's file but not a copy of it" \
  "$DIFF_GO" \
  $'\t\tif exclude != "" && sum == self {\n' \
  $'\t\tpi, errP := os.Stat(p)\n\t\txi, errX := os.Stat(exclude)\n\t\t_, _ = self, sum\n\t\tif errP == nil && errX == nil && os.SameFile(pi, xi) { // mutation: SameFile-only exclusion\n' \
  "$CMD_PKG" '^TestShape_CorpusExcludesCopiesOfTheTranscriptByContent$' \
  "exit=0; want 1 (changed: brand_new is new to the corpus once both copies are left out)"

# 11. Only the pre-loop empty-corpus check is left.
assert_go_test_goes_red \
  "an agent whose only recording is the transcript is compared with nothing" \
  "$DIFF_GO" \
  $'\tif corpus.Transcripts == 0 {\n\t\treturn nil, excluded, unreadable("every JSONL recording of %q under %s (%d) has the content of the transcript under test, so nothing is left to compare it with",\n\t\t\tagent, scenarios, excluded)\n\t}\n' \
  $'\t// mutation: no post-loop refusal; only the pre-loop len(paths) == 0 check is left\n' \
  "$CMD_PKG" '^TestShape_CannotLookExitsTwo$' \
  "exit=1; want 2"

# 12. A TypeKeys entry that crosses an array.
assert_go_test_goes_red \
  "a TypeKeys entry crosses an array" \
  "$TABLE_GO" \
  $'TypeKeys:  []string{"type", "subtype", "attachment.type"},' \
  $'TypeKeys:  []string{"type", "subtype", "attachment.type", "message.content[].type"}, // mutation: crosses an array' \
  "$SHAPE_PKG" "$TABLE_TEST" \
  'TypeKeys entry "message.content[].type" crosses an array'

# 13. A TypeKeys entry that names no record type.
assert_go_test_goes_red \
  "a TypeKeys entry yields no record type" \
  "$TABLE_GO" \
  $'TypeKeys:  []string{"kind"},' \
  $'TypeKeys:  []string{"record_kind"}, // mutation: a key kiro-cli never writes' \
  "$SHAPE_PKG" "$TABLE_TEST" \
  'TypeKeys entry "record_kind" yields no record type'

# 14. A DataPaths entry that is not a key.
assert_go_test_goes_red \
  "a DataPaths entry is not a key" \
  "$TABLE_GO" \
  $'DataPaths: []string{"state.input", "state.metadata"},' \
  $'DataPaths: []string{"state.input", "state.metadataz"}, // mutation: a key opencode never writes' \
  "$SHAPE_PKG" "$TABLE_TEST" \
  'DataPaths entry "state.metadataz" is not a key'

# 15. The table guard's scan skips an unparsable line.
assert_go_test_goes_red \
  "the table guard's scan skips a line it cannot parse" \
  tools/onboarding-factory/internal/shape/corpus_test.go \
  $'\t\t\trec, err := parseRecord(raw, line)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n' \
  $'\t\t\trec, _ := parseRecord(raw, line) // mutation: an unparsable line is skipped\n' \
  "$SHAPE_PKG" '^TestCorpus_TableScanFailsOnAnUnparsableLine$' \
  "scanTableHits returned err=<nil>"

# 16. A recording directory whose link leads nowhere is skipped.
assert_go_test_goes_red \
  "a recording directory whose link leads nowhere is skipped" \
  "$DIFF_GO" \
  $'\t\tinfo, err := os.Stat(dir)\n\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t\tif !info.IsDir() {\n' \
  $'\t\tinfo, err := os.Stat(dir)\n\t\tif err != nil {\n\t\t\tcontinue // mutation: a dangling recording link is skipped\n\t\t}\n\t\tif !info.IsDir() {\n' \
  "$CMD_PKG" '^TestShape_CorpusFollowsASymlinkedRecordingDir$' \
  "a recording symlink that leads nowhere: exit=0"

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
