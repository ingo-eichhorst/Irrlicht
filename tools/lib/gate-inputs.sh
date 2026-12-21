#!/usr/bin/env bash
# gate-inputs.sh — what every tools/preflight.sh gate reads (#2238): the input
# sets the pass ledger (tools/lib/gate-ledger.sh) hashes, keyed by the gate's
# name as the summary table prints it. Sourced by tools/preflight.sh after
# gate-ledger.sh; never executed. docs/ci-gates.md ("The input sets") prints
# the same table with the probe behind each row.
#
#   gate_inputs "<gate name>"
#     0  declared. GATE_INPUT_PATHS: repo-relative paths, one per line, `.`
#        for the whole tree, the runner's own scripts included.
#        GATE_INPUT_TOOLS: gate_ledger_toolchain names. GATE_INPUT_SCOPE:
#        `core-packages` when the command narrows itself to the changed core
#        packages under --changed, else empty. GATE_INPUT_ORIGIN: 1 when the
#        gate also compares against origin/main.
#     1  always runs; GATE_INPUT_ALWAYS says why.
#     2  no row for that name. preflight runs such a gate, unless its command
#        is exactly `bash tools/lib/<file>_test.sh`, which it keys as the
#        suite runner keys that file.
#
# A new gate needs a row here or a reason to always run:
# tools/lib/gate-ledger_test.sh fails on a gate name preflight runs that this
# table does not answer, and on a declared set that leaves out a file the
# gate's own --changed trigger matches.
#
# Shell options: requires nothing of the caller's and changes none.

# The GATE_INPUT_* variables are this file's output, read by tools/preflight.sh.
# shellcheck disable=SC2034

# Every declared set includes the scripts that run the gate and compute its
# key: a change to how a gate is run or keyed re-runs it.
GATE_INPUT_RUNNER="tools/preflight.sh tools/lib/gate-inputs.sh tools/lib/gate-ledger.sh tools/lib/gate-ledger-scan.awk tools/lib/gate-ledger-tokens.awk tools/lib/gate-budget.sh tools/lib/changed-files.sh"

GATE_INPUT_PATHS=""
GATE_INPUT_TOOLS=""
GATE_INPUT_SCOPE=""
GATE_INPUT_ORIGIN=0
GATE_INPUT_ALWAYS=""

# _gate_input_set <path...> — GATE_INPUT_PATHS from the arguments plus the runner.
_gate_input_set() {
  local IFS=$' \t\n'
  local p
  GATE_INPUT_PATHS=""
  for p in "$@" $GATE_INPUT_RUNNER; do
    GATE_INPUT_PATHS="$GATE_INPUT_PATHS$p"$'\n'
  done
}

# _gate_input_web <tree> — a web tree plus the files its tests import from
# outside it (gate-ledger.sh's _gate_ledger_package_reads, the same lists as
# the web gates' trigger regexes in preflight.sh).
_gate_input_web() {
  # shellcheck disable=SC2046  # one path per line, none with whitespace
  _gate_input_set "$1" $(_gate_ledger_package_reads "$1")
  GATE_INPUT_TOOLS="node"
}

gate_inputs() {
  GATE_INPUT_PATHS=""
  GATE_INPUT_TOOLS=""
  GATE_INPUT_SCOPE=""
  GATE_INPUT_ORIGIN=0
  GATE_INPUT_ALWAYS=""
  case "$1" in
    # -- always run ---------------------------------------------------------
    "skill-file lint" | "gofmt")
      # Under a second each on the Factory host (2026-12-21: `--only skills`
      # 0 s, `gofmt -l core/ tools/` 0 s, by $SECONDS), so a key, at about
      # 0.1 s, would save nothing.
      GATE_INPUT_ALWAYS="under a second; a key would cost about as much as the gate"
      return 1 ;;
    "tools/lib shell-lib tests")
      GATE_INPUT_ALWAYS="cached file by file inside the runner instead (tools/lib/shell-lib-suite.sh): a record for the whole gate would hide the files that skip themselves"
      return 1 ;;
    "security scan (govulncheck + gosec + npm audit)")
      GATE_INPUT_ALWAYS="reads a live vulnerability database, so unchanged inputs can fail tomorrow"
      return 1 ;;
    "linux parity (build + go test ./... -race + replay-fixtures)")
      GATE_INPUT_ALWAYS="builds a Docker image from the network"
      return 1 ;;

    # -- posix, bash, site ---------------------------------------------------
    "POSIX sh lint (#!/bin/sh bashisms)")
      # Its corpus is every #!/bin/sh script, found by walking the tree.
      _gate_input_set .
      GATE_INPUT_TOOLS="posix" ;;
    "bash lint (shellcheck)")
      # Its corpus is every bash script, found by walking the tree.
      _gate_input_set .
      GATE_INPUT_TOOLS="shell" ;;
    "static-site lint")
      # site-lint.sh reads the pages under site/ and nothing else. Its test
      # file is in the set only because the gate's --changed trigger names it
      # (the trigger is shared with "static-site lint tests"), and a set is
      # never narrower than its trigger.
      _gate_input_set site tools/site-lint.sh tools/lib/site-lint_test.sh
      GATE_INPUT_TOOLS="shell" ;;

    # -- tools ----------------------------------------------------------------
    "state-vocabulary lint (incomplete state enumerations)")
      # Its corpus is every tracked file (the gate's own comment in preflight.sh).
      _gate_input_set .
      GATE_INPUT_TOOLS="shell" ;;

    # -- arch -----------------------------------------------------------------
    "ARS architecture gate")
      # ars-gate.sh scans core/ (its DIR default) against a scan of origin/main,
      # and pins the ars version it installs.
      _gate_input_set core tools/ars-gate.sh
      GATE_INPUT_TOOLS="go jq"
      GATE_INPUT_ORIGIN=1 ;;

    # -- go -------------------------------------------------------------------
    "go vet (core)")
      _gate_input_set core go.work go.work.sum
      GATE_INPUT_TOOLS="go"
      GATE_INPUT_SCOPE=core-packages ;;
    "core module tests")
      # core tests open replaydata/, platforms/web/ and
      # platforms/herdr/irrlicht-usage, and ui_release_tree_test.go reads
      # tools/build-release.sh: the #2238 §6 probe in docs/ci-gates.md.
      _gate_input_set core replaydata platforms/web platforms/herdr tools/build-release.sh go.work go.work.sum
      GATE_INPUT_TOOLS="go"
      GATE_INPUT_SCOPE=core-packages ;;
    "go vet (onboarding-factory)")
      _gate_input_set tools/onboarding-factory core go.work go.work.sum
      GATE_INPUT_TOOLS="go" ;;
    "onboarding-factory tests")
      # Its tests read replaydata/ and platforms/web/ (the viewer serves the
      # dashboard) and run the rig's shell libraries under tools/onboarding-factory.
      _gate_input_set tools/onboarding-factory core replaydata platforms/web go.work go.work.sum
      GATE_INPUT_TOOLS="go shell" ;;
    "elfdans-drive builds")
      _gate_input_set tools/elfdans-drive core go.work go.work.sum
      GATE_INPUT_TOOLS="go" ;;
    "seed-autonomy-spans tests")
      _gate_input_set tools/seed-autonomy-spans core go.work go.work.sum
      GATE_INPUT_TOOLS="go" ;;
    "autonomy-backfill tests")
      _gate_input_set tools/autonomy-backfill core go.work go.work.sum
      GATE_INPUT_TOOLS="go" ;;
    "Claude Desktop helper tests")
      _gate_input_set tools/onboarding-factory/desktop-helper
      GATE_INPUT_TOOLS="swift shell" ;;
    "replaydata validate")
      _gate_input_set replaydata tools/onboarding-factory core go.work go.work.sum
      GATE_INPUT_TOOLS="go" ;;
    "recording-rig smoke test")
      # Runs the rig's shell suites, which drive scripts across tools/,
      # replaydata/ and the daemon: every code tree, none of the prose.
      _gate_input_set core replaydata tools platforms go.work go.work.sum version.json
      GATE_INPUT_TOOLS="go shell" ;;
    "replay fixtures")
      _gate_input_set replaydata tools/onboarding-factory tools/replay-fixtures.sh core go.work go.work.sum
      GATE_INPUT_TOOLS="go shell" ;;

    # -- web ------------------------------------------------------------------
    "web: platforms/web") _gate_input_web platforms/web ;;
    "web: onboarding-factory viewer") _gate_input_web tools/onboarding-factory/internal/viewer/web ;;
    "web: Claude Code panel") _gate_input_web platforms/claude-code ;;
    "web: Herdr mod") _gate_input_web platforms/herdr ;;
    "web: platforms/vscode") _gate_input_web platforms/vscode ;;

    # -- swift ----------------------------------------------------------------
    "macOS Swift build" | "macOS Swift build + test")
      _gate_input_set platforms/macos tools/lib/swift-suite.sh tools/lib/swift-suite_test.sh .github/workflows/macos-swift.yml
      GATE_INPUT_TOOLS="swift" ;;

    *) return 2 ;;
  esac
  return 0
}
