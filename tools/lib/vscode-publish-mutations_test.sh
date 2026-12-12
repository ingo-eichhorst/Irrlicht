#!/usr/bin/env bash
# vscode-publish-mutations_test.sh — the committed mutation fixtures for
# tools/lib/vscode-publish_test.sh (#2174).
#
# WHY THIS FILE EXISTS. tools/vscode-publish.sh is new, so its suite has no
# "before the fix" to run red; per AGENTS.md it earns its place only by being
# seen to fail when a guard it protects is broken. Each row breaks one guard
# in the script and requires the suite to go red naming the case that guards
# it. They are separate rows because one combined mutation could go red while
# one of the guards was actually unguarded.
#
# Every row drives the real tools/mutate.sh (stale-anchor guard, no-op
# refusal, byte-for-byte restore that never touches git state).
set -uo pipefail

DIR=$(cd "$(dirname "$0")" && pwd)
REPO_ROOT=$(cd "$DIR/../.." && pwd)
# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
MUTATE_SH=$REPO_ROOT/tools/mutate.sh
# shellcheck disable=SC2034  # read by assert_mutation_is_red in mutation-assert.sh
LOCK_TEST=tools/lib/vscode-publish_test.sh

# shellcheck source=tools/lib/mutation-assert.sh
. "$DIR/mutation-assert.sh"

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo 'vscode-publish-mutations: CANNOT RUN — worktree is dirty' >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then exit 1; fi
  exit 0
fi

S=tools/vscode-publish.sh
fails=0

# ── 1. The read-back always reports the new version ─────────────────────────
assert_mutation_is_red \
  'a read-back that always confirms is caught by case c' \
  "$S" \
  $'        read_listing "$reg"\n        if [[ "$LISTING" == published ]]; then' \
  $'        read_listing "$reg"\n        if true; then' \
  'FAIL: c: the Marketplace listing still lacks the version after publishing: exits 1'

# ── 2. A Marketplace read failure is read as "not found" ────────────────────
assert_mutation_is_red \
  'a failed vsce show read as absent is caught by case e' \
  "$S" \
  $'        LISTING=unreadable\n        LISTING_DETAIL="vsce show exited $rc' \
  $'        LISTING=absent\n        LISTING_DETAIL="vsce show exited $rc' \
  'FAIL: e: Marketplace listing read fails (mkt_listing=fail): nothing is published there'

# ── 3. An Open VSX read failure is read as "not found" ──────────────────────
assert_mutation_is_red \
  'an unreadable Open VSX answer read as absent is caught by case e' \
  "$S" \
  '        *) LISTING=unreadable; LISTING_DETAIL="GET $url returned HTTP' \
  '        *) LISTING=absent; LISTING_DETAIL="GET $url returned HTTP' \
  'FAIL: e: Open VSX listing read fails (ovsx_listing=5xx): nothing is published there'

# ── 4. The Open VSX token goes on the command line ──────────────────────────
assert_mutation_is_red \
  'a token passed as -p is caught by case g' \
  "$S" \
  'exec "$TOOLS_DIR/ovsx" publish "$VSIX"' \
  'exec "$TOOLS_DIR/ovsx" publish "$VSIX" -p "$OVSX_SECRET"' \
  'the Open VSX token is on no command line'

# ── 5. A stray VSCE_PAT reaches vsce publish ────────────────────────────────
assert_mutation_is_red \
  'keeping VSCE_PAT for vsce publish is caught by case g' \
  "$S" \
  $'        unset VSCE_PAT\n' \
  $'        :\n' \
  'FAIL: g: a stray VSCE_PAT never reaches vsce publish'

# ── 6. The checksum comparison always passes ────────────────────────────────
assert_mutation_is_red \
  'a .vsix that differs from the release is caught by case h' \
  "$S" \
  '[[ "$actual" == "$expected" ]] \' \
  '[[ -n "$actual" ]] \' \
  "FAIL: h: the .vsix differs from the release's: exits 1"

# ── 7. The keychain stays unlocked until exit instead of right after the read
assert_mutation_is_red \
  'a relock deferred to exit is caught by case i' \
  "$S" \
  $'    if [[ -n "$KEYCHAIN_RELOCK" ]]; then\n        if "$KEYCHAIN_HELPER" lock' \
  $'    if false; then\n        if "$KEYCHAIN_HELPER" lock' \
  'FAIL: i: this run unlocked the keychain: locks it again after the item read and before the first publish'

if [[ $fails -gt 0 ]]; then
  echo "vscode-publish-mutations: $fails FAILED"
  exit 1
fi
echo 'vscode-publish-mutations: ALL PASS'
