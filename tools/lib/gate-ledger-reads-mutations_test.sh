#!/usr/bin/env bash
# gate-ledger-reads-mutations_test.sh — committed mutation fixtures for
# tools/lib/gate-ledger_test.sh (#2238): the reads a set must cover from
# outside its own tree, and the Go workspace's module list.
#
# One of four gate-ledger-*-mutations_test.sh files (see
# gate-ledger-record-mutations_test.sh for why the ledger needs them). This
# file drops a read from a set, or makes the workspace module list shrink
# silently:
#
#   1. a Go set without the other workspace modules' go.mod;
#   2. a web set without a file its tests name by a path literal (Tokens.swift);
#   3. a web set without a file its tests read through a helper that joins a
#      repo directory onto a bare file name (session_error.go, via goSrc);
#   4. a web set without a file its `npm test` sources from a shell test
#      (tools/lib/checker-assert.sh);
#   5. a go.work Use entry without a usable DiskPath read as no module;
#   6. an absolute go.work use path dropped;
#   7. a use path leaving the repository kept;
#   8. an empty GATE_LEDGER_ROOT read as the current directory.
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
  "catches a Go set without the other workspace modules' go.mod" \
  "tools/lib/gate-ledger.sh" \
  $'      if [[ -e "$root/$m/$f" ]]; then printf \'%s\\n\' "$m/$f"; fi' \
  '      :' \
  "Go gates that leave out a workspace module's go.mod"

assert_mutation_is_red \
  "catches a web set without a file its tests name from outside the tree" \
  "tools/lib/gate-ledger.sh" \
  'platforms/macos/Irrlicht/Theme/Tokens.swift platforms/macos/Irrlicht/Views/HistoryAutonomyView.swift' \
  'platforms/macos/Irrlicht/Views/HistoryAutonomyView.swift' \
  "[web: platforms/web: platforms/macos/Irrlicht/Theme/Tokens.swift]"

assert_mutation_is_red \
  "catches a web set without a file a helper joins onto a repo directory" \
  "tools/lib/gate-ledger.sh" \
  'core/domain/session/metrics.go core/domain/session/session_error.go \' \
  'core/domain/session/metrics.go \' \
  "[web: platforms/web: core/domain/session/session_error.go]"

assert_mutation_is_red \
  "catches a web set without a file its npm test sources" \
  "tools/lib/gate-ledger.sh" \
  '      tools/lib/checker-assert.sh tools/mutate.sh ;;' \
  '      tools/mutate.sh ;;' \
  "[web: platforms/vscode: tools/lib/checker-assert.sh]"

assert_mutation_is_red \
  "catches a go.work Use entry without a DiskPath read as no module" \
  "tools/lib/gate-ledger.sh" \
  '.DiskPath | if type == "string" and length > 0 then . else error("bad DiskPath") end end'"'" \
  '.DiskPath end'"'" \
  "a go.work Use entry without a usable DiskPath was not loud"

assert_mutation_is_red \
  "catches an absolute go.work use path dropped" \
  "tools/lib/gate-ledger.sh" \
  $'      /*)\n        _gate_ledger_loud "$root/go.work uses $m, an absolute path; only a module inside the repository can be keyed."\n        return 2 ;;' \
  '      /*) ;;' \
  "a go.work use path outside the repository was not loud: [use /"

assert_mutation_is_red \
  "catches a use path that leaves the repository kept" \
  "tools/lib/gate-ledger.sh" \
  'if (d < 0) exit 1 }' \
  '}' \
  "[use ../outside: exit 0]"

assert_mutation_is_red \
  "catches an empty GATE_LEDGER_ROOT read as the current directory" \
  "tools/lib/gate-ledger.sh" \
  '  local root=${GATE_LEDGER_ROOT:-}' \
  '  local root=${GATE_LEDGER_ROOT:-.}' \
  "an empty root in a subdirectory lost the module list"

if [[ $fails -gt 0 ]]; then
  echo "$SELF: $fails FAILED"
  exit 1
fi
echo "$SELF: ALL PASS"
