#!/usr/bin/env bash
# gate-ledger-keys-mutations_test.sh — committed mutation fixtures for
# tools/lib/gate-ledger_test.sh (#2238): what a ledger key is made of.
#
# One of four gate-ledger-*-mutations_test.sh files (see
# gate-ledger-record-mutations_test.sh for why the ledger needs them). This
# file breaks the key's scope, strictness and toolchain fields:
#
#   1. scope dropped from the key — a --changed pass answers an unscoped run;
#   2. the rig smoke test (which runs shell test files) keyed as
#      any strictness;
#   3. an ars digest that follows only `ars --version`;
#   4. core module tests not keyed on node, which ui_release_tree_test.go runs;
#   5. onboarding-factory tests not keyed on tmux, without which
#      reap_test.go skips itself;
#   6. the strictness tripwire's old regex, which misses "$CI", ${CI-} and
#      [[ $CI ]].
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore. Each row
# re-runs the whole lock test (about 30 s on the Factory host), so the rows
# are split over four files of at most eight rows each, to fit one
# `tools/preflight.sh --only tools --budget 560` call apiece:
# gate-ledger-{record,keys,sets,reads}-mutations_test.sh.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/gate-ledger_test.sh"
SELF="${0##*/}"
SELF="${SELF%_test.sh}"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: $SELF — $1 not found" >&2; exit 1; }; }
need bash
need git
need go
need jq

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: $SELF — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$SELF: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$SELF""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

assert_mutation_is_red \
  "catches a key that drops the --changed scope" \
  "tools/preflight.sh" \
  'GK_SCOPE="changed:$(' \
  'GK_SCOPE="full"; : "$(' \
  "a --changed pass answered an unscoped run"

assert_mutation_is_red \
  "catches a gate that runs shell test files keyed as any strictness" \
  "tools/lib/gate-inputs.sh" \
  '      GATE_INPUT_STRICT=1 ;;' \
  '      ;;' \
  "a lax smoke-test pass was recorded"

assert_mutation_is_red \
  "catches an ars digest that follows only --version" \
  "tools/lib/gate-ledger.sh" \
  $'"$(git hash-object "$a" 2>/dev/null || echo unreadable)"' \
  '"same"' \
  "a different ars binary kept the same toolchain digest"

assert_mutation_is_red \
  "catches core module tests not keyed on node" \
  "tools/lib/gate-inputs.sh" \
  $'      GATE_INPUT_TOOLS="go node"\n      GATE_INPUT_SCOPE=core-packages ;;' \
  $'      GATE_INPUT_SCOPE=core-packages ;;' \
  "core module tests: the toolchain key ignores node"

assert_mutation_is_red \
  "catches onboarding-factory tests not keyed on tmux" \
  "tools/lib/gate-inputs.sh" \
  'GATE_INPUT_TOOLS="go shell tmux" ;;' \
  'GATE_INPUT_TOOLS="go shell" ;;' \
  "onboarding-factory tests: the toolchain key ignores tmux"

assert_mutation_is_red \
  "catches a strictness regex that misses \"\$CI\", \${CI-} and [[ \$CI ]]" \
  "tools/lib/gate-ledger_test.sh" \
  '|[$][{]?CI([^A-Za-z0-9_]|$)'"'" \
  '|[$][{]?CI[:}]'"'" \
  "the strictness tripwire's regex is wrong"

if [[ $fails -gt 0 ]]; then
  echo "$SELF: $fails FAILED"
  exit 1
fi
echo "$SELF: ALL PASS"
