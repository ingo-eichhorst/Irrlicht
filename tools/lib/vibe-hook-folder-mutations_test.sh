#!/usr/bin/env bash
# vibe-hook-folder-mutations_test.sh — committed mutation fixtures for issue
# #2189: the mistral-vibe hook receiver accepting Vibe 3.x's session-folder
# transcript_path.
#
# #2189 adds a directory mode to hookjson's PathConfiner, and the receiver
# lists the accepted folder's journal through an os.Root so that a journal/
# symlink out of the folder is not followed. Those are guards: no base had
# them, so their tests could not run red before the change. Each mutation
# below loosens one check instead, and its named test must go red — failing on
# the case that check refuses.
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
PATHRULE="core/pkg/transcript/vibe_cwd.go"
HOOKJSON_PKG="./core/adapters/inbound/agents/hookjson/..."
VIBE_PKG="./core/adapters/inbound/agents/vibe/..."

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkgs> <run> <want>...
#
# One mutate-and-test cycle per mutation: <pkgs> may name several packages and
# <run> several tests, and EVERY <want> must appear in the output. A subtest's
# FAIL line names its case, so each <want> pins WHICH case went red, not only
# that something did.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkgs="$5" run="$6"
  shift 6
  local out rc want

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkgs -run '$run' -race -count=1 -v 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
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
    echo "FAIL: $label — the tests stayed GREEN under the mutation, so the check does not reach"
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
  for want in "$@"; do
    if ! grep -qF -- "$want" <<<"$out"; then
      echo "FAIL: $label — the tests failed, but not with every expected message."
      echo "      wanted to find: $want"
      echo "$out" | quote_output
      fails=$((fails + 1))
      return
    fi
  done
  echo "ok  $label"
}

UNIFIED="core/adapters/inbound/agents/vibe/unified.go"
BOTH_PKGS="$HOOKJSON_PKG $VIBE_PKG"
DIRMODE='TestConfine_DirectoryMode$'
DIRMODE_FAIL='--- FAIL: TestConfine_DirectoryMode/'
CONTRACT_FAIL='--- FAIL: TestHookPathConfined_SessionFolder/'
REFUSALS='TestPostAgentHook_A3xFolderRefusals$'
REFUSALS_FAIL='--- FAIL: TestPostAgentHook_A3xFolderRefusals/'

# ── 1. a folder must lie inside a declared root ──
# The receiver's side is the shared contract's run on folders: the outside
# folder and the traversal are accepted and their segment is dispatched.
assert_go_test_goes_red \
  "the directory mode accepts a resolved folder wherever it is" \
  "$CONFINE" \
  $'\tconfined, ok := roots.contain(resolved)\n' \
  $'\tconfined, ok := resolved, true\n' \
  "$BOTH_PKGS" "$DIRMODE|TestHookPathConfined_SessionFolder\$" \
  "${DIRMODE_FAIL}a_folder_outside_every_root" \
  "${CONTRACT_FAIL}out_of_tree_path_rejected" \
  "${CONTRACT_FAIL}parent_traversal_rejected"

# ── 2. the folder is resolved in full before containment ──
RESOLVE=$'\tresolved, err := filepath.EvalSymlinks(raw)\n'
assert_go_test_goes_red \
  "the directory mode leaves the folder itself unresolved: an in-tree symlink out passes" \
  "$CONFINE" "$RESOLVE" \
  $'\tresolved, err := filepath.EvalSymlinks(filepath.Dir(raw))\n\tresolved = filepath.Join(resolved, filepath.Base(raw))\n' \
  "$BOTH_PKGS" "$DIRMODE|$REFUSALS" \
  "${DIRMODE_FAIL}an_in-tree_symlink_to_a_folder_outside" \
  "${REFUSALS_FAIL}a_symlinked_folder"
assert_go_test_goes_red \
  "the directory mode cleans the path as a string before resolving it: .. through a symlink passes" \
  "$CONFINE" "$RESOLVE" \
  $'\tresolved, err := filepath.EvalSymlinks(filepath.Clean(raw))\n' \
  "$HOOKJSON_PKG" "$DIRMODE" \
  "${DIRMODE_FAIL}parent_traversal_through_an_in-tree_symlink"

# ── 3. the adapter's shape decides which folders are accepted ──
# With it loosened, the receiver accepts a folder not under unified/ and its
# own session rule then drops it uncounted, without an error line.
assert_go_test_goes_red \
  "the directory mode accepts any folder in the tree" \
  "$CONFINE" \
  $'\tif !c.dirShape(confined) {' \
  $'\tif !c.dirShape(confined) && false {' \
  "$BOTH_PKGS" "$DIRMODE|$REFUSALS" \
  "${DIRMODE_FAIL}a_folder_the_shape_does_not_accept" \
  "${REFUSALS_FAIL}a_folder_not_under_unified"

# ── 4. the directory mode accepts only directories ──
assert_go_test_goes_red \
  "the directory mode accepts a file without the transcript suffix" \
  "$CONFINE" \
  $'\tif fi, err := os.Stat(confined); err != nil || !fi.IsDir() {' \
  $'\tif _, err := os.Stat(confined); err != nil {' \
  "$HOOKJSON_PKG" "$DIRMODE" \
  "${DIRMODE_FAIL}a_file_without_the_suffix"

# ── 5. a path holding ".." is refused before it is stat'ed ──
assert_go_test_goes_red \
  "the directory mode stats a path holding .. (CodeQL's sanitizer gone)" \
  "$CONFINE" \
  $'\tif strings.Contains(confined, "..") {' \
  $'\tif strings.Contains(confined, "..") && false {' \
  "$HOOKJSON_PKG" "$DIRMODE" \
  "${DIRMODE_FAIL}a_store_whose_name_holds_.."

# ── 6. the receiver lists the journal beneath the folder ──
assert_go_test_goes_red \
  "the receiver lists the journal by path: a journal/ symlinked out is followed" \
  "$UNIFIED" \
  $'\tentries, err := listJournalBeneath(dir)\n' \
  $'\tentries, err := os.ReadDir(filepath.Join(dir, transcript.VibeJournalDirName))\n' \
  "$VIBE_PKG" 'TestPostAgentHook_A3xJournalSymlinkOutOfTheFolderIsRefused$' \
  'want nothing'

# ── 7. a subagent's post_agent is not dispatched ──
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
