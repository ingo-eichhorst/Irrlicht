#!/usr/bin/env bash
# vibe-hook-folder-mutations_test.sh — committed mutation fixtures for issue
# #2189: the mistral-vibe hook receiver accepting Vibe 3.x's session-folder
# transcript_path.
#
# #2189 adds a directory mode to hookjson's PathConfiner and a second
# confinement in the receiver, for the journal segment found in the folder.
# Those are guards: no base had them, so their tests could not run red before
# the change. Each mutation below loosens one check instead, and its named
# test must go red — failing on the case that check alone refuses.
#
# tools/mutate.sh owns the mechanics this file must not re-improvise.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="vibe-hook-folder-mutations"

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
CONFINE="core/adapters/inbound/agents/hookjson/confine.go"
HOOKS="core/adapters/inbound/agents/vibe/hooks.go"
PATHRULE="core/pkg/transcript/vibe_cwd.go"
HOOKJSON_PKG="./core/adapters/inbound/agents/hookjson/..."
VIBE_PKG="./core/adapters/inbound/agents/vibe/..."

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkg> <run> <want>
#
# <want> is matched against the test output; a subtest's FAIL line names the
# case, so it pins WHICH case went red, not only that something did.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      check's source moved and this fixture needs updating — it does NOT mean the"
    echo "      check is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the check does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:|declared and not used' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the check. A fixture that"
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

CONTAINED=$'\tconfined, ok := containedInAny(roots, resolved)\n'

# ── 1. a folder must lie inside a declared root ──
assert_go_test_goes_red \
  "the directory mode accepts a resolved folder wherever it is" \
  "$CONFINE" "$CONTAINED" $'\tconfined, ok := resolved, true\n' \
  "$HOOKJSON_PKG" 'TestConfine_DirectoryMode$' \
  '--- FAIL: TestConfine_DirectoryMode/a_folder_outside_every_root'
assert_go_test_goes_red \
  "the receiver: a folder outside the root reaches the segment check" \
  "$CONFINE" "$CONTAINED" $'\tconfined, ok := resolved, true\n' \
  "$VIBE_PKG" 'TestPostAgentHook_A3xFolderEscapesAreRefused$' \
  '--- FAIL: TestPostAgentHook_A3xFolderEscapesAreRefused/a_folder_outside_the_root'
assert_go_test_goes_red \
  "the receiver: a parent traversal out of the root reaches the segment check" \
  "$CONFINE" "$CONTAINED" $'\tconfined, ok := resolved, true\n' \
  "$VIBE_PKG" 'TestPostAgentHook_A3xFolderEscapesAreRefused$' \
  '--- FAIL: TestPostAgentHook_A3xFolderEscapesAreRefused/a_parent_traversal_out_of_the_root'

# ── 2. the folder is resolved in full before containment ──
RESOLVE=$'\tresolved, err := filepath.EvalSymlinks(raw)\n'
LEAF_UNRESOLVED=$'\tresolved, err := filepath.EvalSymlinks(filepath.Dir(raw))\n\tresolved = filepath.Join(resolved, filepath.Base(raw))\n'
CLEANED_FIRST=$'\tresolved, err := filepath.EvalSymlinks(filepath.Clean(raw))\n'
assert_go_test_goes_red \
  "the directory mode leaves the folder itself unresolved: an in-tree symlink out passes" \
  "$CONFINE" "$RESOLVE" "$LEAF_UNRESOLVED" \
  "$HOOKJSON_PKG" 'TestConfine_DirectoryMode$' \
  '--- FAIL: TestConfine_DirectoryMode/an_in-tree_symlink_to_a_folder_outside'
assert_go_test_goes_red \
  "the receiver: a symlinked session folder reaches the segment check" \
  "$CONFINE" "$RESOLVE" "$LEAF_UNRESOLVED" \
  "$VIBE_PKG" 'TestPostAgentHook_A3xFolderEscapesAreRefused$' \
  '--- FAIL: TestPostAgentHook_A3xFolderEscapesAreRefused/a_symlinked_folder'
assert_go_test_goes_red \
  "the directory mode cleans the path as a string before resolving it: .. through a symlink passes" \
  "$CONFINE" "$RESOLVE" "$CLEANED_FIRST" \
  "$HOOKJSON_PKG" 'TestConfine_DirectoryMode$' \
  '--- FAIL: TestConfine_DirectoryMode/parent_traversal_through_an_in-tree_symlink'

# ── 3. the adapter's shape decides which folders are accepted ──
SHAPE=$'\tif !c.dirShape(confined) {'
NO_SHAPE=$'\tif !c.dirShape(confined) && false {'
assert_go_test_goes_red \
  "the directory mode accepts any folder in the tree" \
  "$CONFINE" "$SHAPE" "$NO_SHAPE" \
  "$HOOKJSON_PKG" 'TestConfine_DirectoryMode$' \
  '--- FAIL: TestConfine_DirectoryMode/a_folder_the_shape_does_not_accept'
assert_go_test_goes_red \
  "the receiver: a folder not under unified/ is accepted" \
  "$CONFINE" "$SHAPE" "$NO_SHAPE" \
  "$VIBE_PKG" 'TestPostAgentHook_A3xFolderEscapesAreRefused$' \
  '--- FAIL: TestPostAgentHook_A3xFolderEscapesAreRefused/a_folder_not_under_unified'

# ── 4. the directory mode accepts only directories ──
assert_go_test_goes_red \
  "the directory mode accepts a file without the transcript suffix" \
  "$CONFINE" \
  $'\tif fi, err := os.Stat(confined); err != nil || !fi.IsDir() {' \
  $'\tif _, err := os.Stat(confined); err != nil {' \
  "$HOOKJSON_PKG" 'TestConfine_DirectoryMode$' \
  '--- FAIL: TestConfine_DirectoryMode/a_file_without_the_suffix'

# ── 5. the segment found in the folder is confined before it is dispatched ──
assert_go_test_goes_red \
  "the receiver dispatches the segment unconfined: a journal symlinked out is followed" \
  "$HOOKS" \
  $'\ttranscriptPath, reason := confiner.Confine(segment)\n' \
  $'\ttranscriptPath, reason := segment, hookjson.RejectNone\n' \
  "$VIBE_PKG" 'TestPostAgentHook_A3xJournalSymlinkOutOfTheRootIsRefused$' \
  'want nothing'

# ── 6. a subagent's post_agent is not dispatched ──
assert_go_test_goes_red \
  "a subagent's store is taken for a session folder" \
  "$PATHRULE" \
  $'\tif strings.HasPrefix(filepath.Base(sessionDir), vibeChildStorePrefix) {' \
  $'\tif strings.HasPrefix(filepath.Base(sessionDir), vibeChildStorePrefix) && false {' \
  "$VIBE_PKG" 'TestPostAgentHook_A3xSubagentFolderIsDroppedQuietly$' \
  'neither the child nor the parent'

if [[ $fails -gt 0 ]]; then
  echo "$NAME: $fails FAILED"
  exit 1
fi
echo "$NAME: ALL PASS"
