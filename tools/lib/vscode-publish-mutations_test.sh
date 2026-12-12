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
# refusal, byte-for-byte restore that never touches git state), and runs only
# the case it names (the suite's VSCODE_PUBLISH_TEST_ONLY), so a row costs
# about a second rather than the whole suite.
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

# red <label> <anchor> <replacement> <case title> <assertion>: one row. The
# suite runs only <case title>, and must fail it with
# "FAIL: <case title>: <assertion>".
red() {
  export VSCODE_PUBLISH_TEST_ONLY="$4"
  assert_mutation_is_red "$1" "$S" "$2" "$3" "FAIL: $4: $5"
  unset VSCODE_PUBLISH_TEST_ONLY
}

# The case filter itself: a title the suite does not have must fail it with
# no FAIL: line, so a mistyped title below reads as "could not run" in
# assert_mutation_is_red, never as green.
filter_out="$(cd "$REPO_ROOT" && VSCODE_PUBLISH_TEST_ONLY='no such case' bash "$LOCK_TEST" 2>&1)"
filter_rc=$?
if [[ $filter_rc -eq 0 ]] || grep -q '^FAIL:' <<<"$filter_out" \
    || ! grep -qF "no case named 'no such case'" <<<"$filter_out"; then
  echo "FAIL: the suite's case filter accepted a case it does not have (rc $filter_rc)"
  echo "$filter_out" | sed 's/^/      | /'
  fails=$((fails + 1))
else
  echo "ok  the suite refuses an unknown case"
fi

# ── 1. The read-back always reports the new version ─────────────────────────
red 'a read-back that always confirms is caught by case c' \
  $'        read_listing "$reg"\n        if [[ "$LISTING" == published ]]; then' \
  $'        read_listing "$reg"\n        if true; then' \
  'c: the Marketplace listing still lacks the version after publishing' 'exits 1'

# ── 2. A Marketplace read failure is read as "not found" ────────────────────
red 'a failed vsce show read as absent is caught by case e' \
  $'        LISTING=unreadable\n        LISTING_DETAIL="vsce show exited $rc' \
  $'        LISTING=absent\n        LISTING_DETAIL="vsce show exited $rc' \
  'e: Marketplace listing read fails (mkt_listing=fail)' 'nothing is published there'

# ── 3. An Open VSX read failure is read as "not found" ──────────────────────
red 'an unreadable Open VSX answer read as absent is caught by case e' \
  '        *) LISTING=unreadable; LISTING_DETAIL="GET $url returned HTTP' \
  '        *) LISTING=absent; LISTING_DETAIL="GET $url returned HTTP' \
  'e: Open VSX listing read fails (ovsx_listing=5xx)' 'nothing is published there'

# ── 4. The Open VSX token goes on the command line ──────────────────────────
red 'a token passed as -p is caught by case f' \
  'exec "$TOOLS_DIR/ovsx" publish "$VSIX"' \
  'exec "$TOOLS_DIR/ovsx" publish "$VSIX" -p "$OVSX_SECRET"' \
  'f: a first publish on both registries' 'the Open VSX token is on no command line'

# ── 5. vsce publish inherits the VSCE_ and AZURE_ environment ───────────────
red 'a vsce child that keeps VSCE_PAT is caught by case g' \
  '        unexport_prefixed VSCE_ AZURE_' \
  '        :' \
  'g: the publishing children get only their credentials' 'a stray VSCE_PAT never reaches vsce publish'

# ── 6. The checksum comparison always passes ────────────────────────────────
red 'a .vsix that differs from the release is caught by case h' \
  '[[ "$actual" == "$expected" ]] \' \
  '[[ -n "$actual" ]] \' \
  "h: the .vsix differs from the release's" 'exits 1'

# ── 7. The keychain stays unlocked until exit instead of right after the read
red 'a relock deferred to exit is caught by case i' \
  $'    if [[ -n "$KEYCHAIN_RELOCK" ]]; then\n        if "$KEYCHAIN_HELPER" lock' \
  $'    if false; then\n        if "$KEYCHAIN_HELPER" lock' \
  'i: this run unlocked the keychain' 'locks it again after the item read and before the first publish'

# ── 8. Any Open VSX 200 reads as published (a false "already published") ────
red 'an Open VSX 200 for another version read as published is caught by case e' \
  '                if (type == "object") and .namespace == $ns and .name == $n and .version == $v' \
  '                if (type == "object")' \
  'e: Open VSX listing read fails (ovsx_listing=otherversion)' 'never reads as already published'

# ── 9. Any Open VSX 404 reads as "not published yet" ────────────────────────
# The world is a JSON 404 with another error. An HTML 404 does not reach this
# check, since jq fails to parse it first: this row stayed green against the
# HTML world when it was first run.
red 'an Open VSX 404 that is not "Extension not found" read as absent is caught by case e' \
  '                if (type == "object") and ((.error | type) == "string") and (.error | startswith($want))' \
  '                if true' \
  'e: Open VSX listing read fails (ovsx_listing=other404json)' 'nothing is published there'

# ── 10. Marketplace JSON without .versions reads as absent ──────────────────
red 'a Marketplace answer without versions read as absent is caught by case e' \
  $'        else "unreadable" end\' 2>/dev/null)"' \
  $'        else "absent" end\' 2>/dev/null)"' \
  'e: Marketplace listing read fails (mkt_listing=noversions)' 'nothing is published there'

# ── 11. --check goes on to read credentials and publish ─────────────────────
red '--check falling through to the publish is caught by the check cases' \
  'if [[ -n "$CHECK_ONLY" ]]; then' \
  'if false; then' \
  'check: neither listing reports the version' 'nothing is published'

# ── 12. An unreadable keychain item reads as a missing one ──────────────────
red 'an unreadable keychain item reported as missing is caught by case b' \
  '    if [[ $rc -eq 44 ]]; then' \
  '    if [[ $rc -ne 0 ]]; then' \
  'b: the Open VSX keychain item cannot be read' 'says it could not read the item'

# ── 13. ovsx publish inherits the OVSX_ environment ─────────────────────────
red 'an ovsx child that keeps OVSX_REGISTRY_URL is caught by case g' \
  '        unexport_prefixed OVSX_' \
  '        :' \
  'g: the publishing children get only their credentials' 'a stray OVSX_REGISTRY_URL never reaches ovsx publish'

if [[ $fails -gt 0 ]]; then
  echo "vscode-publish-mutations: $fails FAILED"
  exit 1
fi
echo 'vscode-publish-mutations: ALL PASS'
