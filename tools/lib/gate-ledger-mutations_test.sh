#!/usr/bin/env bash
# gate-ledger-mutations_test.sh — the committed mutation fixtures for
# tools/lib/gate-ledger_test.sh (#2238).
#
# The pass ledger ADDS a way for a gate to read as passed without running, so
# every rule that keeps a CACHED honest is broken here once, and the lock test
# must go red for the stated reason each time:
#
#   1. an input set that drops a path (the ARS gate's core/) — editing that
#      path leaves the gate CACHED;
#   2. a per-suite derivation that loses `go list -deps` — a package a Go row
#      reaches only through an import drops out of its key;
#   3. an unreadable ledger read as a hit — CACHED from a file nobody read;
#   4. a malformed ledger read past its bad line — CACHED from a torn file;
#   5. a tools/lib pass recorded from a lax run — a mutation suite that exited
#      0 on a dirty tree without running would read as passed;
#   6. scope dropped from the key — a --changed pass answers an unscoped run;
#   7. a pass recorded although its inputs changed while it ran;
#   8. a self-skip (exit 77) recorded — a file that could not run reads CACHED;
#   9. a TIMEOUT recorded — a killed gate reads CACHED;
#  10. a gate's row deleted from gate-inputs.sh — the completeness tripwire;
#  11. a web tree's set narrowed below its own trigger (the Claude Code panel
#      without platforms/web) — the trigger-versus-set tripwire.
#  12–19. review round 1: the rig smoke test (which runs mutation suites)
#      keyed as any strictness, or its pass recorded from a lax run; a
#      one-file fixture gate's lax pass recorded as strict; a Go set without
#      the other workspace modules' go.mod; a web set without a file its tests
#      name from outside the tree; the onboarding-factory tests (whose
#      internal/matrix walks the whole repo) keyed on less than the whole
#      tree, and a mutation suite over that package kept bounded; an ars
#      digest that follows only `ars --version`.
#
# Every row drives the real tools/mutate.sh through tools/lib/mutation-assert.sh,
# which owns the stale-anchor guard and the byte-for-byte restore.
set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
# shellcheck disable=SC2034  # read by assert_mutation_is_red in the sourced mutation-assert.sh, not here
LOCK_TEST="tools/lib/gate-ledger_test.sh"

. "$DIR/mutation-assert.sh"

need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: gate-ledger-mutations — $1 not found" >&2; exit 1; }; }
need bash
need git
need go

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: gate-ledger-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "gate-ledger-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/gate-ledger-mutations_test.sh" >&2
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
  "catches an unreadable ledger read as a hit" \
  "tools/lib/gate-ledger.sh" \
  $'nothing is reported CACHED from it. Fix its permissions or delete it."\n    return 2' \
  $'nothing is reported CACHED from it. Fix its permissions or delete it."\n    return 0' \
  "an unreadable ledger did not make the gate run loudly"

assert_mutation_is_red \
  "catches a malformed ledger read past its bad line" \
  "tools/lib/gate-ledger-scan.awk" \
  'if (bad != "") { print bad; exit 3 }' \
  'if (bad != "" && 0) { print bad; exit 3 }' \
  "a malformed ledger still produced CACHED"

assert_mutation_is_red \
  "catches a tools/lib pass recorded from a lax run" \
  "tools/lib/gate-ledger.sh" \
  $'  _gate_ledger_strict || return 0\n' \
  $'\n' \
  "a lax run recorded a tools/lib pass"

assert_mutation_is_red \
  "catches a key that drops the --changed scope" \
  "tools/preflight.sh" \
  'GK_SCOPE="changed:$(' \
  'GK_SCOPE="full"; : "$(' \
  "a --changed pass answered an unscoped run"

assert_mutation_is_red \
  "catches a pass recorded although its inputs changed while it ran" \
  "tools/preflight.sh" \
  '&& [[ "$post" == "$GK_INPUT" ]]; then' \
  '&& true; then' \
  "a pass over moving inputs was recorded"

assert_mutation_is_red \
  "catches a self-skip recorded as a pass" \
  "tools/lib/shell-lib-suite.sh" \
  $'          is_self_skip=1\n' \
  $'          is_self_skip=1; [ -z "${SHELL_LIB_SUITE_CACHE:-}" ] || gate_ledger_suite_record || :\n' \
  "a self-skip was recorded in the ledger"

assert_mutation_is_red \
  "catches a TIMEOUT recorded as a pass" \
  "tools/preflight.sh" \
  '    NAMES+=("$name"); RESULTS+=("TIMEOUT")' \
  '    NAMES+=("$name"); RESULTS+=("TIMEOUT"); [[ "$keyed" == 1 ]] && gate_cache_record' \
  "a TIMEOUT was recorded as a pass"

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

# Review round 1 (#2238): each fix below has its own row.
assert_mutation_is_red \
  "catches a gate that runs mutation suites keyed as any strictness" \
  "tools/lib/gate-inputs.sh" \
  '      GATE_INPUT_STRICT=1 ;;' \
  '      ;;' \
  "a lax smoke-test pass was recorded"

assert_mutation_is_red \
  "catches a strict gate's pass recorded from a lax run" \
  "tools/preflight.sh" \
  '  if [[ "$GK_STRICT" == strict ]] && ! _gate_ledger_strict; then' \
  '  if false; then' \
  "a lax smoke-test pass was recorded"

assert_mutation_is_red \
  "catches a one-file gate's lax pass recorded as strict" \
  "tools/preflight.sh" \
  '    gate_ledger_suite_record || echo "  (not recorded in the pass ledger)"' \
  '    gate_ledger_record "$GK_ID" full strict "$GK_INPUT" "$GK_TC" || echo "  (not recorded in the pass ledger)"' \
  "a lax pass of a one-file tools/lib gate was recorded"

assert_mutation_is_red \
  "catches a Go set without the other workspace modules' go.mod" \
  "tools/lib/gate-ledger.sh" \
  $'      if [ -e "$root/$m/$f" ]; then printf \'%s\\n\' "$m/$f"; fi' \
  '      :' \
  "Go gates that leave out a workspace module's go.mod"

assert_mutation_is_red \
  "catches a web set without a file its tests name from outside the tree" \
  "tools/lib/gate-ledger.sh" \
  'platforms/macos/Irrlicht/Theme/Tokens.swift platforms/macos/Irrlicht/Views/HistoryAutonomyView.swift' \
  'platforms/macos/Irrlicht/Views/HistoryAutonomyView.swift' \
  "[web: platforms/web: platforms/macos/Irrlicht/Theme/Tokens.swift]"

assert_mutation_is_red \
  "catches a gate over a whole-repo-walking package keyed on less" \
  "tools/lib/gate-inputs.sh" \
  $'      _gate_input_set .\n      GATE_INPUT_TOOLS="go shell" ;;' \
  $'      _gate_input_go tools/onboarding-factory core replaydata platforms/web\n      GATE_INPUT_TOOLS="go shell" ;;' \
  "declares less than the whole tree"

assert_mutation_is_red \
  "catches a suite over a whole-repo-walking package kept bounded" \
  "tools/lib/gate-ledger.sh" \
  $'        echo "gate-ledger: $suite tests $h, whose tests walk the whole repository; keyed on the whole tree" >&2\n        return 3 ;;' \
  '        : ;;' \
  "a suite testing internal/matrix kept a bounded set"

assert_mutation_is_red \
  "catches an ars digest that follows only --version" \
  "tools/lib/gate-ledger.sh" \
  $'"$(git hash-object "$a" 2>/dev/null || echo unreadable)"' \
  '"same"' \
  "a different ars binary kept the same toolchain digest"

if [[ $fails -gt 0 ]]; then
  echo "gate-ledger-mutations: $fails FAILED"
  exit 1
fi
echo "gate-ledger-mutations: ALL PASS"
