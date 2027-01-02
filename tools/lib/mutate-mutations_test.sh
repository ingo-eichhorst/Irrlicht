#!/usr/bin/env bash
# mutate-mutations_test.sh — committed mutation fixtures for
# tools/lib/mutate_test.sh, covering tools/mutate.sh's MUTATE_LOG (#2237).
#
# tools/mutation-suites.sh reads that log to decide whether a suite mutated
# anything and whether its subjects row is complete, so each rule of the log is
# broken here and mutate_test.sh must fail for that rule's reason.
#
# The rows are applied by a COPY of tools/mutate.sh: bash reads a script while
# it runs it, so the tool must not rewrite the file it is running from.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/mutate_test.sh"

. "$DIR/mutation-assert.sh"

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "mutate-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a clean tree." >&2
  echo "  Commit or clean up, then: bash tools/lib/mutate-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/mutate-mutations.XXXXXX")" || exit 1
trap 'rm -rf "$TMP"' EXIT
MUTATE_SH="$TMP/mutate.sh"
cp -p "$REPO_ROOT/tools/mutate.sh" "$MUTATE_SH" || { echo "FAIL: mutate-mutations — could not copy tools/mutate.sh" >&2; exit 1; }

M=tools/mutate.sh
fails=0

assert_mutation_is_red "1. an unwritable log that does not refuse is caught" "$M" \
  '  refuse 11 "cannot append' \
  '  : "cannot append' \
  "an unwritable log refuses with its own exit code"

assert_mutation_is_red "2. a test command that inherits the log is caught" "$M" \
  '$(MUTATE_LOG="" "${TEST_CMD[@]}" 2>&1)' \
  '$("${TEST_CMD[@]}" 2>&1)' \
  "the test command does not inherit the log"

# The append and the write, swapped.
append=$(sed -n '/^if \[\[ -n "\${MUTATE_LOG:-}" \]\] &&$/,/^fi$/p' "$MUTATE_SH")
write='cat "$BACKUP.mutated" > "$FILE"'
assert_mutation_is_red "3. a log appended after the write is caught" "$M" \
  "$append"$'\n\n'"$write" \
  "$write"$'\n\n'"$append" \
  "the log is appended before the mutation is written"

if [[ $fails -gt 0 ]]; then
  echo "mutate-mutations: $fails FAILED"
  exit 1
fi
echo "mutate-mutations: ALL PASS"
