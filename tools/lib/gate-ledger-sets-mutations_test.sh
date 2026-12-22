#!/usr/bin/env bash
# gate-ledger-sets-mutations_test.sh — committed mutation fixtures for
# tools/lib/gate-ledger_test.sh (#2238): the declared and derived input sets.
#
# One of four gate-ledger-*-mutations_test.sh files (see
# gate-ledger-record-mutations_test.sh for why the ledger needs them). This
# file narrows an input set, or breaks a tripwire over the sets:
#
#   1. an input set that drops a path (the ARS gate's core/) — editing that
#      path leaves the gate CACHED;
#   2. a per-suite derivation that loses `go list -deps` — a package a Go row
#      reaches only through an import drops out of its key;
#   3. a gate's row deleted from gate-inputs.sh — the completeness tripwire;
#   4. a web tree's set narrowed below its own trigger (the Claude Code panel
#      without platforms/web) — the trigger-versus-set tripwire;
#   5. the onboarding-factory tests (whose internal/matrix walks the whole
#      repository) keyed on less than the whole tree;
#   6. a mutation suite over that package kept bounded.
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
  "catches an input set that leaves out a path the gate reads" \
  "tools/lib/gate-inputs.sh" \
  '      _gate_input_go core tools/ars-gate.sh' \
  '      _gate_input_go tools/ars-gate.sh' \
  "editing a declared input left the gate CACHED"

assert_mutation_is_red \
  "catches a suite derivation that loses go list -deps" \
  "tools/lib/gate-ledger.sh" \
  'go list -test -deps -f' \
  'go list -test -f' \
  "the quotainherit suite's set lacks core/domain/session, a -deps edge"

assert_mutation_is_red \
  "catches a gate with no row in gate-inputs.sh" \
  "tools/lib/gate-inputs.sh" \
  '    "replaydata validate")' \
  '    "replaydata validate (renamed)")' \
  "gates with no input set and no reason to always run: [replaydata validate]"

assert_mutation_is_red \
  "catches a declared set narrower than its gate's trigger" \
  "tools/lib/gate-ledger.sh" \
  "    platforms/claude-code) printf '%s\\n' platforms/web ;;" \
  "    platforms/claude-code) : ;;" \
  "a trigger matches files the input set leaves out: [web: Claude Code panel: platforms/web/"

assert_mutation_is_red \
  "catches a gate over a whole-repo-walking package keyed on less" \
  "tools/lib/gate-inputs.sh" \
  $'      _gate_input_set .\n      GATE_INPUT_TOOLS="go shell tmux" ;;' \
  $'      _gate_input_go tools/onboarding-factory core replaydata platforms/web\n      GATE_INPUT_TOOLS="go shell tmux" ;;' \
  "declares less than the whole tree"

assert_mutation_is_red \
  "catches a suite over a whole-repo-walking package kept bounded" \
  "tools/lib/gate-ledger.sh" \
  $'        echo "gate-ledger: $suite tests $h, whose tests walk the whole repository; keyed on the whole tree" >&2\n        return 3 ;;' \
  '        : ;;' \
  "a suite testing internal/matrix kept a bounded set"

if [[ $fails -gt 0 ]]; then
  echo "$SELF: $fails FAILED"
  exit 1
fi
echo "$SELF: ALL PASS"
