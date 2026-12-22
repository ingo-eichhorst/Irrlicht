#!/usr/bin/env bash
# smoke-test.sh — fast, dependency-light checks for the recording-rig shell
# scripts. The rig is re-run at record time but is NOT exercised by
# replay-fixtures.sh / `go test` (those replay static transcripts without
# invoking the drivers), so without this the rig has zero automated coverage —
# which is exactly where a code review found three silent-failure bugs.
#
# Hard gates (fail the run):
#   1. bash -n syntax check on every *.sh under scripts/ (incl. lib/)
#   2. every lib/*_test.sh, discovered (not listed) via shell_lib_suite_run
#   3. the driver-lib and adapter-local suites under replaydata/, hand-run via
#      shell_lib_suite_exec so a duplicate of (2) cannot silently run twice
#      (#1828)
#
# No advisory tier. There used to be one — "shellcheck -S warning, if
# installed" — and #1684 deleted it precisely because it could not fail: see
# the note above the shellcheck stub at the bottom of this file. It survived
# here as a stale header item, numbered 3 twice.
#
# Run directly:  tools/onboarding-factory/scripts/smoke-test.sh
set -uo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
rc=0

echo "== bash -n syntax check =="
while IFS= read -r f; do
  if err="$(bash -n "$f" 2>&1)"; then
    echo "  ok: ${f#"$SCRIPT_DIR"/}"
  else
    echo "  SYNTAX ERROR: ${f#"$SCRIPT_DIR"/}" >&2
    echo "$err" >&2
    rc=1
  fi
done < <(find "$SCRIPT_DIR" -maxdepth 3 -name '*.sh' -type f | sort)

echo ""
echo "== unit tests (lib/*_test.sh) =="
# DISCOVERED, not listed. This block was fourteen hand-written
# `bash "$SCRIPT_DIR/lib/<name>_test.sh" || rc=1` lines, and a suite whose
# membership is typed by hand is a suite a new test file silently never joins:
# #1803 added two and the list did not notice, which is the same
# absence-reads-as-success shape the shellcheck note below this block was
# removed for. shell_lib_suite_run is the repo's existing answer — it refuses
# when the corpus is empty, runs EVERY file rather than stopping at the first
# failure, and prints a found/ran/failed census so a truncated run cannot look
# like a clean one. See tools/lib/shell-lib-suite.sh's header for the CI
# incident it was written against.
#
# `|| rc2=$?` and not a bare call: the function returns 0, 1 or 2, and under
# this file's own options a bare non-zero return would be lost.
# shellcheck source=../../lib/shell-lib-suite.sh
source "$SCRIPT_DIR/../../lib/shell-lib-suite.sh"
# mutation_scope_ci (#2237): on a same-repo PR in CI, the mutation suites here
# (atomic-promote-mutations_test.sh) are skipped by name with the reason, as in
# test.yml's "Test the shared shell libs" step; everywhere else, including
# every local run, they run. The table is cleared afterwards so nothing below
# inherits it.
# shellcheck source=../../lib/mutation-scope.sh
source "$SCRIPT_DIR/../../lib/mutation-scope.sh"
mutation_scope_ci "$SCRIPT_DIR/lib" || rc=1
rc2=0
shell_lib_suite_run "$SCRIPT_DIR/lib" || rc2=$?
# shellcheck disable=SC2034  # read by shell_lib_suite_run in the sourced shell-lib-suite.sh
SHELL_LIB_SUITE_SKIP_TABLE=""
[[ $rc2 -eq 0 ]] || rc=1

# completeness-gate / catalog-drift / consistency gates were retired (#528):
# `of validate` + `of coverage` (Go) now own schema + referential + coverage
# integrity, and a per-scenario shard is the single source for a cell, so the
# catalog↔rollup bijection those bash gates enforced can no longer drift.

echo ""
echo "== unit tests (replaydata/_lib/drive/drive-lib_test.sh) =="
# shell_lib_suite_exec, not a bare `bash … || rc=1`: these three files live
# OUTSIDE scripts/lib/ and are legitimately hand-run rather than discovered by
# the glob above, but hand-run is exactly the shape #1827's reintroduced
# duplicate took — going through the shared ledger means a future re-add of
# one of THESE lines, or a copy of one of them, is refused rather than a
# silent second pass (#1828).
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/_lib/drive/drive-lib_test.sh" || rc=1

echo ""
echo "== unit tests (replaydata/_lib/drive/turn-count_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/_lib/drive/turn-count_test.sh" || rc=1

echo ""
echo "== unit tests (replaydata/_lib/drive/steps_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/_lib/drive/steps_test.sh" || rc=1

# Adapter-local driver libs. codex's boot gates are the only ones with a corpus
# today (#1388) — the strings its interactive driver must recognize before codex
# will accept a prompt. They earn a suite because the failure mode of a string
# that stops matching is silent: the gate stays on screen, the prompt is typed
# into it, and the run records a healthy-looking fixture that fires zero hooks.
echo ""
echo "== unit tests (replaydata/agents/codex/boot-gates_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/agents/codex/boot-gates_test.sh" || rc=1

echo ""
echo "== unit tests (replaydata/agents/deepseek-harness/child-turn_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/agents/deepseek-harness/child-turn_test.sh" || rc=1
echo "== unit tests (replaydata/agents/deepseek-harness/parent-ready_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/agents/deepseek-harness/parent-ready_test.sh" || rc=1
# The shared daemon view parent-ready.sh is now a thin call into (#2225):
# wait_daemon_state's distinct failures. The runners' side of it (the capture,
# the discovery scan and watch) is daemon-visibility_test.sh, run above.
echo "== unit tests (replaydata/_lib/drive/daemon_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/_lib/drive/daemon_test.sh" || rc=1
# The mistral-vibe-v3 column (#2190): its journal archive's parts called
# directly, then the driver run end to end against a stub vibe and a stub tmux
# (the archive over rolling segments, the turn count, the staging contract, the
# launch, the refusals and a journal gap) — everything about the driver that
# does not need a model turn.
echo "== unit tests (replaydata/agents/mistral-vibe-v3/journal-archive_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/agents/mistral-vibe-v3/journal-archive_test.sh" || rc=1
echo "== unit tests (replaydata/agents/mistral-vibe-v3/driver-stub_test.sh) =="
shell_lib_suite_exec "$SCRIPT_DIR/../../../replaydata/agents/mistral-vibe-v3/driver-stub_test.sh" || rc=1

echo ""
# The advisory shellcheck pass that used to live here is gone (#1684). It was
# the shape AGENTS.md rules out: `|| true` per file so findings never moved rc,
# a trailing `echo` so the block always exited 0, and a silent
# `(shellcheck not installed — skipped)` on a runner that ships none — so
# "nothing was found" and "nothing looked" printed the same verdict, and the
# nine real findings in this tree (SC1087, SC2155, and seven SC2034) sat in a
# 100-line log for as long as it existed.
#
# `tools/bash-lint.sh` now covers this whole tree as a REAL gate: it refuses
# rather than skipping when shellcheck is absent, lints one file at a time (a
# multi-file invocation cross-suppresses SC2034), and runs in linux.yml and
# `tools/preflight.sh --only bash`. Two mechanisms where one of them could not
# fail is worse than one that can.
#
# Note the scope that sentence did NOT cover until #1687, because it is the
# tree this file's own suites live in: `replaydata/**` was a declared exclusion
# of that gate, so the three driver-lib suites run above — and every per-agent
# driver they exercise — were read by no static analyser at all, while the
# `bash -n` pass at the top of this file walks only `scripts/`. #1687 removed
# the exclusion, so the deferral above is now true of the recording rig as
# well as of the factory scripts.
echo "== shellcheck =="
echo "  (covered by tools/bash-lint.sh — linux.yml, or tools/preflight.sh --only bash)"

echo ""
if [[ $rc -eq 0 ]]; then
  echo "smoke-test: PASS"
else
  echo "smoke-test: FAIL" >&2
fi
exit $rc
