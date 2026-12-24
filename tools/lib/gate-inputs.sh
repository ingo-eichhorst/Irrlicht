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
#        gate also compares against origin/main. GATE_INPUT_STRICT: 1 when
#        the gate runs shell test suites that exit 0 without running in a lax
#        run on a dirty tree, so its pass is recorded only from a strict run.
#        GATE_INPUT_TREE: the package root of a gate that tests one web or
#        Swift package, else empty (gate-ledger_test.sh checks the paths its
#        test sources name against the set).
#     1  always runs; the comment on its row says why.
#     2  no row for that name. preflight runs such a gate, unless its command
#        is exactly `bash tools/lib/<file>_test.sh`, which it keys as the
#        suite runner keys that file.
#
# A new gate needs a row here or a reason to always run:
# tools/lib/gate-ledger_test.sh fails on a gate name preflight runs that this
# table does not answer, and on a declared set that leaves out a file the
# gate's own --changed trigger matches. It does NOT check that a set covers
# every file the gate's tests read: the rows below are hand-listed from greps
# of those reads (docs/ci-gates.md, "The probe behind the rows"), and a read
# added later goes unseen except where that test checks repo-path literals
# (the web and Swift test sources).
#
# Shell options: requires nothing of the caller's and changes none.

# The GATE_INPUT_* variables are this file's output, read by tools/preflight.sh.
# shellcheck disable=SC2034

# Every declared set includes the scripts that run the gate and compute its
# key: a change to how a gate is run or keyed re-runs it.
GATE_INPUT_RUNNER="tools/preflight.sh tools/lib/gate-inputs.sh tools/lib/gate-ledger.sh tools/lib/gate-ledger-scan.awk tools/lib/gate-ledger-tokens.awk tools/lib/gate-budget.sh tools/lib/changed-files.sh"

# _gate_input_set <path...> — GATE_INPUT_PATHS from the arguments plus the runner.
_gate_input_set() {
  local IFS=$' \t\n'
  local p
  GATE_INPUT_PATHS=""
  for p in "$@" $GATE_INPUT_RUNNER; do
    GATE_INPUT_PATHS="$GATE_INPUT_PATHS$p"$'\n'
  done
}

# _gate_input_go <path...> — a Go gate's set, toolchain `go`: the arguments
# plus go.work and every workspace module's go.mod/go.sum
# (gate_ledger_workspace_modfiles). In workspace mode a version bump in any
# module's go.mod changes what every other module builds against. A go.work
# it cannot read widens the set to `.`.
_gate_input_go() {
  local mods
  GATE_INPUT_TOOLS="go"
  if ! mods=$(gate_ledger_workspace_modfiles); then
    _gate_input_set .
    return 0
  fi
  # shellcheck disable=SC2086  # one path per line, none with whitespace
  _gate_input_set "$@" $mods
}

# _gate_input_package <tree> [path...] — a web or Swift package's set: the
# tree, the files its tests read from outside it (gate-ledger.sh's
# _gate_ledger_package_reads) and the extra paths. Sets GATE_INPUT_TREE.
_gate_input_package() {
  local tree="$1"
  shift
  # shellcheck disable=SC2046  # one path per line, none with whitespace
  _gate_input_set "$tree" $(_gate_ledger_package_reads "$tree") "$@"
  GATE_INPUT_TREE=$tree
}

# _gate_input_web <tree> — a web tree's package set, toolchain `node`.
_gate_input_web() {
  _gate_input_package "$1"
  GATE_INPUT_TOOLS="node"
}

gate_inputs() {
  GATE_INPUT_PATHS=""
  GATE_INPUT_TOOLS=""
  GATE_INPUT_SCOPE=""
  GATE_INPUT_ORIGIN=0
  GATE_INPUT_STRICT=0
  GATE_INPUT_TREE=""
  case "$1" in
    # -- always run ---------------------------------------------------------
    "skill-file lint" | "gofmt")
      # Under a second each on the Factory host (2026-12-21: `--only skills`
      # 0 s, `gofmt -l core/ tools/` 0 s, by $SECONDS), so a key, at about
      # 0.1 s, would save nothing.
      return 1 ;;
    "tools/lib shell-lib tests")
      # Cached file by file inside the runner instead
      # (tools/lib/shell-lib-suite.sh): a record for the whole gate would
      # hide the files that skip themselves.
      return 1 ;;
    "tools/lib mutation suites")
      # The same, file by file in the runner: the gate's own record would also
      # have to cover which suites the diff selected and which chunk ran.
      return 1 ;;
    "security scan (govulncheck + gosec + npm audit)")
      # Reads a live vulnerability database, so unchanged inputs can fail
      # tomorrow.
      return 1 ;;
    "linux parity (build + go test ./... -race + replay-fixtures)")
      # Builds a Docker image from the network.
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
    "third-party notices")
      # `go list` over core/, the Swift manifest and its pins, the VS Code
      # extension's imports and its lockfile, and the file.
      _gate_input_go core platforms/macos/Package.swift platforms/macos/Package.resolved \
        platforms/vscode/src platforms/vscode/package-lock.json \
        THIRD_PARTY_NOTICES.md tools/third-party-notices.sh
      GATE_INPUT_TOOLS="go shell" ;;

    # -- arch -----------------------------------------------------------------
    "ARS architecture gate")
      # ars-gate.sh scans core/ (its DIR default) against a scan of origin/main,
      # with whichever ars binary it finds (the `ars` toolchain entry).
      _gate_input_go core tools/ars-gate.sh
      GATE_INPUT_TOOLS="go jq ars"
      GATE_INPUT_ORIGIN=1 ;;

    # -- go -------------------------------------------------------------------
    "go vet (core)")
      _gate_input_go core
      GATE_INPUT_SCOPE=core-packages ;;
    "core module tests")
      # Go tests read outside their packages: GATE_LEDGER_GO_TEST_READS, the
      # one hand-kept list (gate-ledger.sh), which the suite derivation uses
      # too. node: core/cmd/irrlichd/ui_release_tree_test.go runs it.
      # shellcheck disable=SC2086  # one path per word, none with whitespace
      _gate_input_go core $GATE_LEDGER_GO_TEST_READS
      GATE_INPUT_TOOLS="go node"
      GATE_INPUT_SCOPE=core-packages ;;
    "go vet (onboarding-factory)")
      _gate_input_go tools/onboarding-factory core ;;
    "onboarding-factory tests")
      # The whole tree: internal/matrix/vocabulary_test.go walks every source
      # and doc file in the repository (docs/, AGENTS.md, .claude/, site/ ...).
      # tmux: internal/probe/reap_test.go skips itself without it.
      _gate_input_set .
      GATE_INPUT_TOOLS="go shell tmux" ;;
    "elfdans-drive builds")
      _gate_input_go tools/elfdans-drive core ;;
    "seed-autonomy-spans tests")
      _gate_input_go tools/seed-autonomy-spans core ;;
    "autonomy-backfill tests")
      _gate_input_go tools/autonomy-backfill core ;;
    "Claude Desktop helper tests")
      _gate_input_set tools/onboarding-factory/desktop-helper
      GATE_INPUT_TOOLS="swift shell" ;;
    "replaydata validate")
      _gate_input_go replaydata tools/onboarding-factory core ;;
    "recording-rig smoke test")
      # Runs the rig's shell suites, which drive scripts across tools/,
      # replaydata/ and the daemon: every code tree, none of the prose. Strict:
      # smoke-test.sh runs shell_lib_suite_run over scripts/lib, and a file
      # there that drives tools/mutate.sh may exit 0 without running in a lax
      # run on a dirty tree.
      _gate_input_go core replaydata tools platforms version.json
      GATE_INPUT_TOOLS="go shell"
      GATE_INPUT_STRICT=1 ;;
    "replay fixtures")
      _gate_input_go replaydata tools/onboarding-factory tools/replay-fixtures.sh core
      GATE_INPUT_TOOLS="go shell" ;;

    # -- web ------------------------------------------------------------------
    "web: platforms/web") _gate_input_web platforms/web ;;
    "web: onboarding-factory viewer") _gate_input_web tools/onboarding-factory/internal/viewer/web ;;
    "web: Claude Code panel") _gate_input_web platforms/claude-code ;;
    "web: Herdr mod") _gate_input_web platforms/herdr ;;
    "web: platforms/vscode") _gate_input_web platforms/vscode ;;

    # -- swift ----------------------------------------------------------------
    "macOS Swift build" | "macOS Swift build + test")
      # The package plus what its tests read from outside it
      # (_gate_ledger_package_reads platforms/macos: core's metrics.go and a
      # push golden, and the workflow).
      _gate_input_package platforms/macos tools/lib/swift-suite.sh tools/lib/swift-suite_test.sh
      GATE_INPUT_TOOLS="swift" ;;

    *) return 2 ;;
  esac
  return 0
}
