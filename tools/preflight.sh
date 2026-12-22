#!/usr/bin/env bash
# preflight.sh — run every PR-gating CI check locally, so a failure surfaces on
# your machine in minutes instead of on GitHub Actions after a push. Exit code
# mirrors CI: 0 only if every gate that ran passed. All gates run regardless of
# an earlier failure, and a pass/fail summary prints at the end — so one
# invocation surfaces every problem instead of forcing one push per failure.
#
# Gates run CHEAPEST FIRST, in two phases, rather than in the order CI happens
# to (#1570) — there is no single CI order to mirror anyway, since test.yml,
# web-test.yml, ars-gate.yml, macos-swift.yml and linux.yml are separate
# workflows GitHub runs concurrently. See the "PHASE 1"/"PHASE 2" banners below
# for why the order is load-bearing under --budget, and why cheap-first moves
# this script towards test.yml rather than away from it.
#
# Mirrors:
#   .github/workflows/test.yml      — gofmt, core + onboarding-factory tests,
#                                      of validate, recording-rig smoke test,
#                                      shared shell libs, skill-file lint
#   .github/workflows/web-test.yml  — npm test in each web tree
#   .github/workflows/ars-gate.yml  — ARS architecture-regression gate
#                                      (composite/category score vs origin/main)
#   .github/workflows/macos-swift.yml — swift build + swift test for the
#                                      macOS app (#1509)
#                                      plus its bash-lint step (#1684)
#   .github/workflows/linux.yml     — its replay-fixtures step natively (see
#                                      below); the rest — build + full test
#                                      suite (-race) under Linux, via the
#                                      linux-replay Docker image — is opt-in:
#                                      needs Docker, by far the slowest gate
#
# replay-fixtures is the one PR-gating step that lives in linux.yml but does
# not need Linux to be meaningful: the goldens are byte-identical across
# platforms by construction (that is what the step exists to prove), so a
# recording or parser change that breaks them breaks them here too. Running it
# natively means golden drift — the failure mode a recording sweep produces
# most often — is caught without Docker. Full Linux parity still needs
# --linux, which catches the other two things this cannot: Linux-only
# compilation and timing.
#
# The `security` group has no matching workflow — GitHub Actions doesn't run
# it yet (see .claude/skills/ir:release/SKILL.md's Step 5.5, which runs the
# same tools/security-scan.sh at release time). It's local-only for now
# because govulncheck/gosec/npm audit cost real time (~1 minute) and are
# more valuable as a pre-push gate than on every PR push; a GH Actions
# equivalent can be added later without changing tools/security-scan.sh.
#
# The `tools` group runs the unit tests for the shared shell libs under
# tools/lib/. Unlike `security` it does have a CI counterpart (test.yml's
# "Test the shared shell libs" step) — deliberately, because these are the
# tests of the pre-push gate's own scoping logic, and a gate whose only runner
# is itself is one `--no-verify` away from never running at all.
#
# The tools/lib MUTATION suites (`*-mutations_test.sh`) are a gate of their
# own, "tools/lib mutation suites", at the end of phase 2 (#2237). A same-repo
# PR's CI no longer runs them (test.yml's step names each one SKIPPED, with the
# reason), so this gate is where they run before a merge. Under --changed it
# runs only the suites whose input set the diff touches
# (tools/lib/mutation-scope.sh); under --budget it starts none the pass ledger
# cannot answer, and prints the --chunk calls that run them instead.
#
# The `skills` group lints .claude/skills/**/*.md — the files that tell agents
# how to triage, plan, implement and review. It exists because those files had
# zero mechanical coverage (#1209): PR #1204 changed two of them and this
# script skipped all ten gates, so thirteen green PR checks proved nothing
# about the only files that changed. It mirrors test.yml's "Lint skill files"
# step, for the same reason the `tools` group does.
#
# Usage:
#   tools/preflight.sh                 # everything except the Linux gate
#   tools/preflight.sh --linux         # + full Linux parity via Docker
#   tools/preflight.sh --only go       # just the go-test.yml-equivalent gates
#   tools/preflight.sh --only web      # just the npm test trees
#   tools/preflight.sh --only arch     # just the ARS architecture gate
#   tools/preflight.sh --only security # just govulncheck + gosec + npm audit
#   tools/preflight.sh --only tools    # just the tools/lib shell-lib unit tests
#   tools/preflight.sh --only skills   # just the .claude/skills/**/*.md linter
#   tools/preflight.sh --only site     # just the static-site link + markup lint
#   tools/preflight.sh --only swift    # just the macOS Swift build + test suite
#                                        (a Mac with no XCTest -- Command Line
#                                        Tools only -- builds, then SKIPs the
#                                        test half by name: CI runs it)
#   tools/preflight.sh --only posix    # just the #!/bin/sh POSIX/bashism lint
#   tools/preflight.sh --only bash     # just the shellcheck lint over bash scripts
#   tools/preflight.sh --only linux    # just the Linux Docker gate
#   tools/preflight.sh --changed       # scope every gate to the packages/trees
#                                        this branch changes vs origin/main —
#                                        used by the pre-push hook so a small
#                                        push finishes in seconds. Without it
#                                        the full run above is unchanged. The
#                                        security gate is scoped twice over:
#                                        the trigger regex decides whether it
#                                        runs, then security-scan.sh --changed
#                                        picks which Go modules / web trees to
#                                        scan (issue #1213).
#   tools/preflight.sh --no-cache      # run every gate even when its exact
#                                        inputs already passed (see "the pass
#                                        ledger" below); passes are still
#                                        recorded
#   tools/preflight.sh --attest        # run, strictly and on a clean tree,
#                                        only the gates this host covers in
#                                        tools/lib/local-preflight-covered.tsv
#                                        (#2239). Refuses --changed; composes
#                                        with --only and --budget.
#   tools/preflight.sh --attest --post # the same, then post the
#                                        `local-preflight` commit status on
#                                        the pushed HEAD if every covered gate
#                                        is PASS or CACHED (see "attestation"
#                                        below)
#   tools/preflight.sh --attest --chunk 2/5
#                                      # a slice of every mutation suite, for an
#                                        attestation: each suite it passes is
#                                        recorded for this exact tree, and the
#                                        --attest --post run answers it CACHED.
#                                        Refused with --post.
#   tools/preflight.sh --changed --chunk 2/5
#                                      # only the tools/lib mutation suites,
#                                        and of the ones this diff selects only
#                                        the 2nd of 5 disjoint slices (the
#                                        suites in name order, dealt round-
#                                        robin), so each slice is one
#                                        foreground call: 1/5 .. 5/5 together
#                                        run every selected suite once. Implies
#                                        --only tools; refused with --budget,
#                                        --linux or another --only group.
#                                        Under --changed or --chunk the suites
#                                        run with MUTATION_FIXTURES_STRICT=1,
#                                        so a dirty tree fails them instead of
#                                        letting them exit 0 unrun.
#   tools/preflight.sh --budget 540    # bound the WHOLE run to 540s of wall
#                                        clock. Each gate gets whatever is
#                                        left; one that outlives it is killed
#                                        and reported TIMEOUT by name, and
#                                        every gate after it is reported
#                                        NOT RUN. Both exit non-zero — neither
#                                        is a pass, and neither is a SKIP.
#                                        0 (the default) is unbounded, which is
#                                        what a manual run gets: the full run
#                                        is byte-for-byte what it was.
#
# --budget exists because the pre-push hook's failure mode was the one thing
# AGENTS.md rules out (#1570): on a one-file core/ diff the run measured 621s
# against an automated caller's 600s command budget, so the CALLER killed it
# from outside — no summary, no gate name, no exit code, the commit already
# made and the push not sent. The documented recovery, `git push --no-verify`,
# then disables every gate including the sub-second ones nobody ran. A budget
# the run enforces itself turns that silence into a named refusal.
#
# The pass ledger (#2238): a gate whose exact inputs already passed is not run
# again. It reports CACHED <hash> (passed <timestamp>), a fourth status beside
# SKIP, NOT RUN and TIMEOUT, and counts as a pass. The key is the gate, its
# scope, its strictness, a hash of the files it reads (tools/lib/gate-inputs.sh
# declares them) and the toolchain versions it uses; the ledger is
# .build/preflight-ledger.tsv, local to the worktree. PREFLIGHT_LEDGER=<path>
# moves it, PREFLIGHT_LEDGER=off disables it (nothing read, nothing written).
# docs/ci-gates.md, "The pass ledger", has the rules.
#
# The attestation (#2239): `--attest --post` posts the `local-preflight`
# commit status that CI's decide jobs read (#2264). The host is the one the `gh` login
# maps to in tools/lib/local-preflight-covered.tsv, and only the gates that
# host's rows cover run. The post names the first failed precondition and
# posts nothing: a clean tree, HEAD pushed, a strict unscoped run with a mapped
# login, and every covered gate PASS or CACHED with no file skipping itself.
# tools/lib/local-preflight.sh holds the contract; docs/ci-gates.md, "The
# local-preflight attestation", is the spec.
#
# PLATFORMS overrides the Linux gate's docker --platform (default: linux/amd64,
# matching linux.yml's ubuntu-latest runner — QEMU-emulated on Apple Silicon,
# which is slow but is what CI actually runs; only override for other checks).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
# `|| exit 2` and not a bare cd (#1684): every gate below is scoped by a
# repo-root-relative regex and several shell out to `git`, so a failed cd would
# run the whole suite against the caller's tree and report the result as CI
# parity.
cd "$ROOT_DIR" || exit 2

RUN_LINUX=0
ONLY=""
CHANGED=0
BUDGET=0
NO_CACHE=0
ATTEST=0
POST=0
CHUNK=""
CHUNK_GIVEN=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --linux) RUN_LINUX=1; shift ;;
    --only)  ONLY="${2:-}"; shift 2 ;;
    --changed) CHANGED=1; shift ;;
    --budget) BUDGET="${2:-}"; shift 2 ;;
    --no-cache) NO_CACHE=1; shift ;;
    --attest) ATTEST=1; shift ;;
    --post) POST=1; shift ;;
    # Not `shift 2`: with no value after the flag that would shift nothing and
    # loop forever. An empty value is refused by the check below.
    --chunk) CHUNK_GIVEN=1; CHUNK="${2:-}"; shift; [[ $# -gt 0 ]] && shift ;;
    # Print the whole leading comment block — including the Usage section,
    # which the previous fixed line range had already drifted past.
    -h|--help) awk 'NR>1 && /^#/ {print; next} NR>1 {exit}' "$0"; exit 0 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done
# An unrecognised --only value used to select no group at all: every `want`
# returned false, no gate ran, the summary printed empty and the script exited
# 0. `tools/preflight.sh --only skils` was a fully green run that checked
# nothing — the same silent-pass shape #1209 is about, reachable by one typo,
# in the harness that hosts the gate for it.
# Not `GROUPS` — that is a bash built-in holding the caller's supplementary
# group IDs, and assigning to it silently does nothing, so the check would
# compare against a list of numeric gids and reject every real group name.
VALID_GROUPS=(go web arch tools skills site posix bash security swift linux)
if [[ -n "$ONLY" ]]; then
  known=0
  for g in "${VALID_GROUPS[@]}"; do [[ "$ONLY" == "$g" ]] && known=1; done
  if [[ "$known" != 1 ]]; then
    echo "unknown --only group: $ONLY (valid: ${VALID_GROUPS[*]})" >&2
    exit 2
  fi
fi

[[ "$ONLY" == "linux" ]] && RUN_LINUX=1

# --chunk k/n (#2237): the k-th of n disjoint slices of the mutation suites
# this run selects, and nothing else.
CHUNK_K=0 CHUNK_N=0
if [[ "$CHUNK_GIVEN" == 1 ]]; then
  chunk_re='^([1-9][0-9]*)/([1-9][0-9]*)$'
  if [[ ! "$CHUNK" =~ $chunk_re ]]; then
    echo "--chunk wants k/n with 1 <= k <= n, such as --chunk 2/5; got '$CHUNK'" >&2
    exit 2
  fi
  CHUNK_K=${BASH_REMATCH[1]} CHUNK_N=${BASH_REMATCH[2]}
  if [[ "$CHUNK_K" -gt "$CHUNK_N" ]]; then
    echo "--chunk $CHUNK: k is larger than n, so the slice would be empty" >&2
    exit 2
  fi
  if [[ -n "$ONLY" && "$ONLY" != tools ]]; then
    echo "--chunk runs only the tools group's mutation suites; it cannot be combined with --only $ONLY" >&2
    exit 2
  fi
  if [[ "$RUN_LINUX" == 1 ]]; then
    echo "--chunk runs only the tools group's mutation suites; it cannot be combined with --linux" >&2
    exit 2
  fi
  # Checked here, before the attest block asks gh for a login: the refusal
  # does not depend on one. --attest alone is fine: the slice records each
  # suite it passes, and the posting run needs a record for every one.
  if [[ "$POST" == 1 ]]; then
    echo "--chunk runs a slice of one gate, and a posted attestation speaks for whole gates: it cannot be combined with --post" >&2
    exit 2
  fi
  ONLY=tools
fi

# ---- attest mode (#2239) --------------------------------------------------
# --attest runs only the gates this host covers, strictly, on a clean tree;
# --post then posts the `local-preflight` status (local_preflight_post, at the
# end). The re-run advice a TIMEOUT or NOT RUN prints names --attest then,
# since --changed is refused.
ATTEST_HOST="" ATTEST_HEAD="" ATTEST_GATES="" ATTEST_GROUPS="" ATTEST_SELF_SKIPS="" ATTEST_RESULTS=""
# attest_cleanup — remove attest mode's temp files. The ledger's EXIT trap runs
# it, so a run that exits early once the ledger is open leaves none behind
# (preflight-attest_test.sh drives the exit a bad --budget makes).
attest_cleanup() {
  if [[ -n "$ATTEST_SELF_SKIPS" ]]; then rm -f "$ATTEST_SELF_SKIPS"; fi
  if [[ -n "$ATTEST_RESULTS" ]]; then rm -f "$ATTEST_RESULTS"; fi
}
RERUN_HINT="--changed --only"
if [[ "$POST" == 1 && "$ATTEST" != 1 ]]; then
  echo "--post posts an attestation, so it needs --attest" >&2
  exit 2
fi
if [[ "$ATTEST" == 1 ]]; then
  # --changed scopes gates to the diff and answers from `changed:` ledger
  # records; an attestation speaks for the whole tree.
  if [[ "$CHANGED" == 1 ]]; then
    echo "--attest refuses --changed: an attested gate must have run, or be CACHED, over the whole tree" >&2
    exit 2
  fi
  RERUN_HINT="--attest --only"
  # Fatal: without it nothing says which gates this host may claim.
  # shellcheck source=lib/local-preflight.sh
  . "$SCRIPT_DIR/lib/local-preflight.sh" || {
    echo "cannot load $SCRIPT_DIR/lib/local-preflight.sh — refusing to attest blind" >&2
    exit 2
  }
  local_preflight_list_check "$ROOT_DIR/$LOCAL_PREFLIGHT_LIST" || exit 2
  # The host comes from the gh login, never from a flag or the hostname: the
  # login is what the verifier (#2264) checks a status's creator against.
  if ! attest_login=$(gh api user --jq .login 2>/dev/null) || [[ -z "$attest_login" ]]; then
    echo "attest: \`gh api user\` did not answer, so this host is unknown — refusing to attest" >&2
    exit 2
  fi
  if ! ATTEST_HOST=$(local_preflight_host_for_login "$ROOT_DIR/$LOCAL_PREFLIGHT_LIST" "$attest_login"); then
    echo "attest: the gh login $attest_login maps to no host in $LOCAL_PREFLIGHT_LIST — refusing to attest" >&2
    exit 2
  fi
  attest_covered=$(local_preflight_covered "$ROOT_DIR/$LOCAL_PREFLIGHT_LIST" "$ATTEST_HOST")
  if [[ -z "$attest_covered" ]]; then
    echo "attest: host $ATTEST_HOST covers no gate in $LOCAL_PREFLIGHT_LIST — nothing to attest" >&2
    exit 2
  fi
  # Newline-framed, so attest_covers matches whole names only.
  ATTEST_GATES=$'\n'$(cut -f2 <<<"$attest_covered")$'\n'
  ATTEST_GROUPS=$'\n'$(cut -f1 <<<"$attest_covered" | sort -u)$'\n'
  if [[ -n "$ONLY" && "$ATTEST_GROUPS" != *$'\n'"$ONLY"$'\n'* ]]; then
    echo "attest: host $ATTEST_HOST covers no gate in group $ONLY (it covers:$(tr '\n' ' ' <<<"$ATTEST_GROUPS"))" >&2
    exit 2
  fi
  if ! attest_dirty=$(git status --porcelain); then
    echo "attest: git status failed, so the tree's state is unknown — refusing to attest" >&2
    exit 2
  fi
  if [[ -n "$attest_dirty" ]]; then
    echo "attest: the worktree has uncommitted changes, and an attestation speaks for a commit. Commit first:" >&2
    printf '%s\n' "$attest_dirty" | sed 's/^/    /' >&2
    exit 2
  fi
  ATTEST_HEAD=$(git rev-parse --verify -q 'HEAD^{commit}') || {
    echo "attest: HEAD names no commit — refusing to attest" >&2
    exit 2
  }
  # Strict: a mutation suite on a dirty tree exits 0 without running unless
  # this is set, and a strict-keyed gate is recorded only then.
  export MUTATION_FIXTURES_STRICT=1
  # A gate that runs a shell-lib runner (smoke-test.sh, and the tools group's
  # suite) appends each file that skipped itself here (shell-lib-suite.sh);
  # run_gate then reports that gate SKIP and records nothing, and the
  # attestation refuses unless the log stays empty. The tools group leaves
  # this variable alone in attest mode (#2264), so its suite reports here too.
  ATTEST_SELF_SKIPS=$(mktemp "${TMPDIR:-/tmp}/preflight-attest-self-skips.XXXXXX") || {
    echo "attest: cannot create the self-skip log — refusing to attest a run whose skips would read as passes" >&2
    exit 2
  }
  export SHELL_LIB_SUITE_SKIP_LOG="$ATTEST_SELF_SKIPS"
  echo "attest: host $ATTEST_HOST (gh login $attest_login), HEAD $ATTEST_HEAD, strict."
  echo "attest: only the gates $LOCAL_PREFLIGHT_LIST covers for this host run:"
  while IFS=$'\t' read -r attest_g attest_n; do
    echo "attest:   $attest_n  ($attest_g)"
  done <<<"$attest_covered"
  echo "attest: no other gate runs, and the attestation speaks for none of them."
fi

# attest_covers <framed-list> <name> — true when <name> is in the list.
attest_covers() {
  [[ "$1" == *$'\n'"$2"$'\n'* ]]
}

# attest_skips <gate> — in attest mode, true (after naming it) when this host
# does not cover <gate>: it gets no row and no run, and the attestation does
# not speak for it. run_gate asks this first, and so do the swift group's two
# SKIP rows, which are appended outside run_gate. run_gate_scoped appends its
# own SKIP only under --changed, which attest mode refuses. The mutation-suite
# gate asks it before planning, since its plan can append a row of its own
# (#2237); fixture_gate appends none.
attest_skips() {
  [[ "$ATTEST" == 1 ]] && ! attest_covers "$ATTEST_GATES" "$1" || return 1
  echo "  ($1: not covered on host $ATTEST_HOST — not run, not attested)"
}

# attest_skip_mark — the attest self-skip log's size in bytes, or `unreadable`.
# run_gate compares it before and after a gate.
attest_skip_mark() {
  local n
  n=$(wc -c <"$ATTEST_SELF_SKIPS" 2>/dev/null) || { echo unreadable; return 0; }
  echo $((n))
}

# ---- wall-clock budget (#1570) -------------------------------------------
# Sourced unconditionally, and fatally: without it every gate would run
# unbounded, which is precisely the behaviour --budget was passed to prevent.
# A bound that silently is not one is worse than no bound, because the caller
# stops watching for the outcome it was promised protection from.
# shellcheck source=lib/gate-budget.sh
. "$SCRIPT_DIR/lib/gate-budget.sh" || {
  echo "cannot load $SCRIPT_DIR/lib/gate-budget.sh — refusing to run a budgeted gate set with no budget" >&2
  exit 2
}
# ---- the shared shell-lib suite runner (#1639) ----------------------------
# Sourced unconditionally and fatally, for the same reason as the budget above:
# `shell_lib_tests` would otherwise be an unbound command, and a `tools` gate
# that cannot run must not be able to look like one that found nothing.
# shellcheck source=lib/shell-lib-suite.sh
. "$SCRIPT_DIR/lib/shell-lib-suite.sh" || {
  echo "cannot load $SCRIPT_DIR/lib/shell-lib-suite.sh — refusing to run the shell-lib gate blind" >&2
  exit 2
}
# ---- which mutation suites run (#2237) -------------------------------------
# Fatal too: without it the tools gate could not tell the mutation suites from
# the rest, and the mutation-suite gate could not select them.
# shellcheck source=lib/mutation-scope.sh
. "$SCRIPT_DIR/lib/mutation-scope.sh" || {
  echo "cannot load $SCRIPT_DIR/lib/mutation-scope.sh — refusing to run the tools gates blind" >&2
  exit 2
}

# ---- the pass ledger (#2238) ---------------------------------------------
# NOT fatal, unlike the two libraries above, and on purpose: without them a
# gate could read as passed when it never ran, but without these every gate
# simply runs, which is what a run did before the ledger existed. Loud all the
# same, so a cache that silently stopped working is not mistaken for inputs
# that keep changing.
GATE_LEDGER_STATE=unloaded
# shellcheck source=lib/gate-ledger.sh
if . "$SCRIPT_DIR/lib/gate-ledger.sh" && . "$SCRIPT_DIR/lib/gate-inputs.sh"; then
  gate_ledger_open "$ROOT_DIR" "${PREFLIGHT_LEDGER-}"
  trap 'gate_ledger_close; attest_cleanup' EXIT
else
  GATE_LEDGER_STATE=unloaded
  echo "cache: cannot load $SCRIPT_DIR/lib/gate-ledger.sh or gate-inputs.sh — every gate runs and nothing is recorded." >&2
fi
if [[ "$NO_CACHE" == 1 && "$GATE_LEDGER_STATE" == on ]]; then
  echo "cache: --no-cache — every gate runs; a pass is still recorded."
fi

budget_open "$BUDGET" || exit 2
if [[ "$CHUNK_GIVEN" == 1 ]] && budget_is_bounded; then
  # Under a budget the mutation gate starts no suite the ledger cannot answer,
  # so a bounded chunk could only ever report NOT RUN.
  echo "--chunk cannot be combined with --budget: a chunk is how the mutation suites a budget will not start get run" >&2
  exit 2
fi
if budget_is_bounded; then
  echo "budget: this run is bounded to ${BUDGET}s of wall clock in total."
  echo "budget: a gate that outlives what is left is KILLED and reported TIMEOUT;"
  echo "budget: gates after it are reported NOT RUN. Neither is a pass, and both"
  echo "budget: exit non-zero. Re-run any of them unbounded with"
  echo "budget:   tools/preflight.sh $RERUN_HINT <group>"
fi

want() {
  local group="$1"
  [[ -z "$ONLY" || "$ONLY" == "$group" ]] || return 1
  # Attest mode: a group holding no gate this host covers does not run.
  [[ "$ATTEST" != 1 ]] || attest_covers "$ATTEST_GROUPS" "$group"
}

# ---- --changed scoping ---------------------------------------------------
# In --changed mode (the pre-push hook's path) every gate is limited to the
# files this branch changes vs origin/main, so a push only re-runs the checks
# its own diff can actually break. Without --changed, CHANGED_FILES stays
# empty and changed_matches always returns true, so every gate runs
# unconditionally — the manual `tools/preflight.sh` full run is byte-for-byte
# identical to before.
#
# The changed set itself comes from tools/lib/changed-files.sh, shared with
# tools/security-scan.sh --changed. That gate decides whether to run from this
# set and then scopes its own scanners from the same one, so both layers must
# agree on what "changed" means (issue #1213).
CHANGED_FILES=""
if [[ "$CHANGED" == 1 ]]; then
  # Fatal, not a silent full-skip: without the lib the changed set would stay
  # empty, every scoped gate would record SKIP, and the run would exit 0 — a
  # green pre-push hook that ran nothing at all. Sourcing and checking in one
  # step also covers a lib that exists but is malformed, which a readability
  # test would wave through.
  # shellcheck source=lib/changed-files.sh
  . "$SCRIPT_DIR/lib/changed-files.sh" || {
    echo "cannot load $SCRIPT_DIR/lib/changed-files.sh — refusing to pass a run that would skip every gate" >&2
    exit 2
  }
  CHANGED_FILES=$(changed_files_vs_origin_main) || exit 2
fi

# changed_matches <extended-regex> — true when NOT scoping (full run) or when
# some changed file matches. Lets a full-mode gate stay unconditional.
changed_matches() {
  local re="$1"
  [[ "$CHANGED" == 1 ]] || return 0
  grep -qE "$re" <<<"$CHANGED_FILES"
}

NAMES=()
RESULTS=()
overall=0
# Set by the swift group when it skips the test half for want of XCTest; read
# by the closing note after the summary table.
SWIFT_TEST_SKIPPED_NO_XCTEST=0
# The tools/lib files that SKIPPED THEMSELVES in the tools gate, one
# `<basename><TAB><reason>` line each (tools/lib/shell-lib-suite.sh's self-skip
# status). Set by the tools group; read by the closing note.
SHELL_LIB_SELF_SKIPS=""
SEPARATOR="=============================================================="

# The group whose gates are currently being run, so a TIMEOUT can name the
# exact `--only` value that re-runs it unbounded. Set by each `if want …`
# block below; the advice is useless without it.
CURRENT_GROUP=""

# ---- the pass ledger: key, lookup, record (#2238) --------------------------
# gate_cache_key <name> <cmd...> — compute the gate's ledger key into GK_*.
# 1 when the gate always runs, is not declared, or its inputs cannot be hashed
# (gate-ledger.sh said why). A scope SKIP never gets here: run_gate_scoped
# decides SKIP before run_gate is called, with no ledger lookup.
GK_ID="" GK_SCOPE="" GK_STRICT="" GK_INPUT="" GK_TC="" GK_SUITE=0
gate_cache_key() {
  local name="$1" rc=0 tree
  shift
  GK_ID="" GK_SUITE=0
  [[ "$GATE_LEDGER_STATE" == on ]] || return 1
  gate_inputs "$name" || rc=$?
  if [[ "$rc" -eq 2 && $# -eq 2 && "$1" == bash && "$2" == tools/lib/*_test.sh ]]; then
    # A gate that runs exactly one tools/lib file (static-site lint tests; the
    # fixture gates did until #2237 folded them into the mutation-suite
    # gate) is keyed as the suite runner keys that file, so both read and write
    # one record, and like every tools/lib record it is written only from a
    # strict run.
    gate_ledger_suite_key "$2" || return 1
    GK_ID=$_GATE_LEDGER_SK_ID GK_SCOPE=full GK_STRICT=strict
    GK_INPUT=$_GATE_LEDGER_SK_INPUT GK_TC=$_GATE_LEDGER_SK_TC GK_SUITE=1
    attest_rekey "$name"
    return
  fi
  [[ "$rc" -eq 0 ]] || return 1
  tree=$(gate_ledger_snapshot) || return 1
  GK_INPUT=$(gate_cache_input "$tree") || return 1
  # shellcheck disable=SC2086  # a list of toolchain names
  gate_ledger_toolchain $GATE_INPUT_TOOLS || return 1
  GK_TC=$GATE_LEDGER_TOOLCHAIN
  GK_SCOPE=full
  # The two core gates narrow themselves to the changed packages when
  # core_run_scoped says so. Their scope is then a digest of the very list
  # they test (changed_core_packages), so a scoped pass never answers an
  # unscoped lookup, nor one for other packages.
  if [[ "$GATE_INPUT_SCOPE" == core-packages ]] && core_run_scoped; then
    GK_SCOPE="changed:$(changed_core_packages | git hash-object --stdin)" || return 1
  fi
  # A gate that runs shell test suites (GATE_INPUT_STRICT) is keyed and
  # recorded like a tools/lib file: strict only.
  GK_STRICT=any
  if [[ "$GATE_INPUT_STRICT" == 1 ]]; then GK_STRICT=strict; fi
  GK_ID=$name
  attest_rekey "$name"
}

# attest_rekey <name> — in attest mode (#2264), key the gate for the
# attestation alone: id `attest:<name>`, which only an attest run looks up
# or writes, and the whole tree as its input instead of the paths
# gate-inputs.sh lists. So a posting run answers CACHED only from a pass an
# attest run recorded on this exact tree, never from a record another strict
# run made (which carries no trace of a self-skip) or one keyed on a
# hand-listed set (which misses an undeclared read). Outside attest mode it
# changes nothing.
attest_rekey() {
  [[ "$ATTEST" == 1 ]] || return 0
  local tree
  tree=$(gate_ledger_snapshot) || return 1
  GK_INPUT=$(gate_cache_input "$tree") || return 1
  GK_ID="attest:$1" GK_SCOPE=full GK_STRICT=strict GK_SUITE=0
}

# gate_cache_input <tree> — the declared paths' digest (in attest mode the
# tree itself), plus the local origin/main ref for a gate that compares
# against it.
gate_cache_input() {
  local h o
  if [[ "$ATTEST" == 1 ]]; then
    h=$1   # the whole tree (attest_rekey)
  else
    # shellcheck disable=SC2086  # one path per line, none with whitespace
    h=$(IFS=$'\n'; gate_ledger_input_hash "$1" $GATE_INPUT_PATHS) || return 1
  fi
  if [[ "$GATE_INPUT_ORIGIN" == 1 ]]; then
    if ! o=$(git rev-parse --verify -q 'origin/main^{commit}'); then
      _gate_ledger_loud "no local origin/main to key this gate on — not cached."
      return 1
    fi
    h=$(printf '%s\norigin/main %s\n' "$h" "$o" | git hash-object --stdin) || return 1
  fi
  printf '%s\n' "$h"
}

# gate_cache_lookup — print the passed-at of a record matching GK_*. A full
# record also answers a scoped lookup: the unscoped run covered more.
gate_cache_lookup() {
  gate_ledger_lookup "$GK_ID" "$GK_SCOPE" "$GK_STRICT" "$GK_INPUT" "$GK_TC" && return 0
  [[ "$GK_SCOPE" != full ]] || return 1
  gate_ledger_lookup "$GK_ID" full "$GK_STRICT" "$GK_INPUT" "$GK_TC"
}

# gate_cache_record — after a PASS: record GK_* when the inputs are still what
# they were before the gate ran. A gate that rewrites what it reads, an edit
# made meanwhile, or ars-gate.sh fetching a newer origin/main changes them,
# and then nothing is recorded.
gate_cache_record() {
  local tree post
  if [[ "$GK_SUITE" == 1 ]]; then
    gate_ledger_suite_record || echo "  (not recorded in the pass ledger)"
    return 0
  fi
  if [[ "$GK_STRICT" == strict ]] && ! _gate_ledger_strict; then
    echo "  (not recorded in the pass ledger: not a strict run, and this gate runs mutation suites that exit 0 without running in one)"
    return 0
  fi
  if tree=$(gate_ledger_snapshot) && post=$(gate_cache_input "$tree") && [[ "$post" == "$GK_INPUT" ]]; then
    gate_ledger_record "$GK_ID" "$GK_SCOPE" "$GK_STRICT" "$GK_INPUT" "$GK_TC" ||
      echo "  (not recorded in the pass ledger)"
  else
    echo "  (not recorded in the pass ledger: its inputs changed while it ran)"
  fi
  return 0
}

run_gate() {
  local name="$1"; shift
  # Attest mode (#2239): a gate this host does not cover gets no row and no
  # run. The attestation does not speak for it.
  if attest_skips "$name"; then return 0; fi
  # The ledger is asked BEFORE the budget (#2238): a CACHED gate costs a hash,
  # not a run, so it is a finished answer even when nothing is left to run
  # with. Only a gate that has to run can be NOT RUN.
  local keyed=0 when
  if gate_cache_key "$name" "$@"; then
    keyed=1
    if [[ "$NO_CACHE" != 1 ]] && when=$(gate_cache_lookup); then
      echo
      echo "$SEPARATOR"
      echo "  $name  — CACHED ${GK_INPUT:0:12} (passed $when)"
      echo "$SEPARATOR"
      NAMES+=("$name"); RESULTS+=("CACHED")
      return 0
    fi
  fi
  # Checked BEFORE the banner: a gate with nothing left is one that did not
  # run, which is a different claim from one that ran and was killed, and the
  # reader has to be able to tell them apart. Both refuse the push.
  if budget_exhausted; then
    echo
    echo "$SEPARATOR"
    echo "  $name  — NOT RUN (the ${BUDGET_TOTAL_SECONDS}s budget was already spent)"
    echo "$SEPARATOR"
    # One line, not a paragraph: every gate behind the one that overran prints
    # this, and six copies of the same explanation bury the TIMEOUT above them.
    # The reasoning is stated once, in the closing block after the summary.
    echo "  Never started — that is not a SKIP and not a pass."
    echo "  Run it:  tools/preflight.sh $RERUN_HINT ${CURRENT_GROUP:-<group>}"
    NAMES+=("$name"); RESULTS+=("NOT RUN")
    overall=1
    return 0
  fi
  echo
  echo "$SEPARATOR"
  echo "  $name"
  echo "$SEPARATOR"
  local allowed rc skip_mark=""
  allowed=$(budget_remaining)   # 0 when unbounded — budget_run reads that as "no bound"
  if [[ "$ATTEST" == 1 ]]; then skip_mark=$(attest_skip_mark); fi
  budget_run "$allowed" "$@"
  rc=$?
  # BUDGET_LAST_TIMED_OUT, not `rc == 124`: a gate is free to exit 124 on its
  # own, and reporting that as a timeout would send the reader hunting for
  # time nobody spent.
  if [[ "$BUDGET_LAST_TIMED_OUT" -eq 1 ]]; then
    echo
    echo "  $name — TIMEOUT."
    echo "  Killed after ${allowed}s: all that was left of this run's ${BUDGET_TOTAL_SECONDS}s budget."
    echo "  It did NOT finish, so nothing it covers is known to pass."
    echo "  Run it unbounded:  tools/preflight.sh $RERUN_HINT ${CURRENT_GROUP:-<group>}"
    NAMES+=("$name"); RESULTS+=("TIMEOUT")
    overall=1
  elif [[ "$rc" -eq 0 && "$ATTEST" == 1 &&
          ( "$skip_mark" == unreadable || "$(attest_skip_mark)" != "$skip_mark" ) ]]; then
    # Attest mode: a file skipped itself inside this gate (or the log cannot
    # be read). Its exit 0 is not a pass, and recording it would let the next
    # run answer CACHED without seeing the skip.
    echo
    echo "  $name — exited 0, but a file inside it skipped itself (or the self-skip"
    echo "  log could not be read): SKIP, not recorded in the pass ledger."
    NAMES+=("$name"); RESULTS+=("SKIP")
  elif [[ "$rc" -eq 0 ]]; then
    NAMES+=("$name"); RESULTS+=("PASS")
    if [[ "$keyed" == 1 ]]; then gate_cache_record; fi
  else
    NAMES+=("$name"); RESULTS+=("FAIL")
    overall=1
  fi
  return 0
}

# run_gate_scoped <extended-regex> <name> <cmd...> — like run_gate, but in
# --changed mode records SKIP (no effect on the exit code) unless a changed
# file matches <extended-regex>. In full mode it always runs, so behaviour is
# unchanged there.
run_gate_scoped() {
  local re="$1"; shift
  local name="$1"
  if ! changed_matches "$re"; then
    echo
    echo "$SEPARATOR"
    echo "  $name  — SKIP (no changed files match)"
    echo "$SEPARATOR"
    NAMES+=("$name"); RESULTS+=("SKIP")
    return 0
  fi
  run_gate "$@"
}

# ---- gate implementations -------------------------------------------------
# Each group's helper is defined here; the two PHASES below decide the order
# the gates run in. Phase 1 is the cheap, deterministic set — seconds at most,
# no test binaries, no network — and Phase 2 is everything that costs real
# time.
#
# That split is load-bearing, not cosmetic (#1570). Under --budget a run can
# end before it reaches its last gate, so the order decides WHICH gates survive
# a squeeze — and the cheap ones have to be the survivors. `skill-file lint`
# and `POSIX sh lint` are the only coverage their file families have anywhere,
# and each costs a fraction of a second; paying for them behind four minutes of
# `go test` is backwards. test.yml already makes this argument for this gate,
# in these words: "Runs first, before setup-go: it needs no toolchain and takes
# a fraction of a second, and behind the Go suites a `go test` failure would
# abort the job and leave a skills-only PR with no skill feedback at all." So
# ordering cheap-first moves preflight TOWARDS the workflow it mirrors.

# -- go ---------------------------------------------------------------------
gofmt_check() {
  local unformatted
  unformatted=$(gofmt -l core/ tools/)
  if [[ -n "$unformatted" ]]; then
    echo "$unformatted"
    echo "run: gofmt -w $unformatted"
    return 1
  fi
}

# go vet — deliberately NOT the small "high confidence" subset (atomic,
# bool, buildtags, directive, errorsas, ifaceassert, nilfunc, printf,
# stringintconv) that `go test` runs automatically before compiling test
# binaries. That subset EXCLUDES copylocks, the check that flags a struct
# holding a sync.Mutex (or any other sync.Locker) getting copied by value —
# a real defect `go test`, even under `-race`, does not reach unless the
# copy happens to be exercised concurrently at runtime. #1823: nothing in
# this repo ran full `go vet` anywhere before this (`git grep -n "go vet"
# -- tools/preflight.sh tools/lib` returned nothing), so every agent that
# ran it during the #1796 epic did so only because a human typed it into
# their prompt. tools/lib/go-vet-copylocks_test.sh carries the committed
# proof: a copylocks violation that leaves `go test` green and this red.
#
# Scoped and placed alongside `core_module_tests`/the onboarding-factory
# `go test` call below (Phase 2, same trigger regexes), not unscoped in
# Phase 1 next to gofmt: unlike gofmt, `go vet` has no CI-parity gate to
# mirror (`.github/workflows/test.yml` runs gofmt but never vet) and costs
# 10-100x gofmt's ~0.1s (measured ~9.3s cold-cache for `./core/...` alone),
# so running it unconditionally under `--changed` broke that mode's own
# documented contract (line 73-74: "scope every gate to the packages/trees
# this branch changes") for no CI-parity reason. Two independent gates,
# not one chained with `&&`: a chain would let a core/ vet failure
# short-circuit past an unrelated onboarding-factory violation and hide it
# until the first one is fixed and the gate re-run.
#
# `go_vet_core` (below `core_module_tests`) goes one level further than the
# trigger regex: it reuses `changed_core_packages` so a single-package
# `--changed` diff vets that one package, not `./core/...` whole — matching
# `core_module_tests`'s own scoping exactly, not just its trigger. The
# onboarding-factory `go test` gate was already unscoped to its own module
# before this change, so `go vet (onboarding-factory)` matches its sibling
# as-is with no equivalent helper needed.

# changed_core_packages — import paths of the changed core/ packages that
# still exist (renames/deletions are dropped by the `go list` guard), plus the
# module-root package irrlicht/core that hosts architecture_test.go. Including
# that root package means the hexagonal-layering rules are re-checked on every
# scoped run regardless of which package changed, since architecture_test.go
# loads the whole module ("./...") itself.
changed_core_packages() {
  local pkgs=("irrlicht/core") dir
  while IFS= read -r dir; do
    [[ -z "$dir" ]] && continue
    go list "irrlicht/$dir" >/dev/null 2>&1 && pkgs+=("irrlicht/$dir")
  done < <(grep -E '^core/.*\.go$' <<<"$CHANGED_FILES" | sed -E 's#/[^/]+\.go$##' | sort -u)
  printf '%s\n' "${pkgs[@]}" | sort -u
  return 0   # callers read stdout; the pkgs list is never empty (arch root)
}

# core_run_scoped — true when the two core gates narrow themselves to the
# changed packages: a --changed run whose diff leaves core/go.mod and go.sum
# alone. A go.mod/go.sum change can alter any package's build, so that falls
# back to the full run. One predicate for both commands and for their pass
# ledger key (#2238), so a scoped run can never be recorded as a full one.
core_run_scoped() {
  [[ "$CHANGED" == 1 ]] && ! changed_matches '^core/go\.(mod|sum)$'
}

# core_module_tests — full module under -race in full mode; in --changed mode,
# only the changed packages (plus the arch-test root), per core_run_scoped.
core_module_tests() {
  if ! core_run_scoped; then
    go test ./core/... -race -count=1
    return
  fi
  local pkgs
  pkgs=$(changed_core_packages)
  echo "scoped to changed packages:"
  printf '  %s\n' $pkgs
  go test $pkgs -race -count=1
}

# go_vet_core — same package-list scoping as core_module_tests immediately
# above (same helper, same go.mod/go.sum fallback-to-full rule), so a
# single-package `--changed` diff pays for one package's vet, not the whole
# module's. Kept as its own function rather than a parameter to
# core_module_tests: `go vet` and `go test -race` are different gates with
# different names in the summary (#1823 review — chaining them with `&&`
# would let one mask the other's failure), so they stay two call sites that
# happen to share this one piece of scoping logic.
go_vet_core() {
  if ! core_run_scoped; then
    go vet ./core/...
    return
  fi
  local pkgs
  pkgs=$(changed_core_packages)
  echo "scoped to changed packages:"
  printf '  %s\n' $pkgs
  go vet $pkgs
}

# -- web (mirrors web-test.yml) ---------------------------------------------
web_tree() {
  local dir="$1"
  # --ignore-scripts mirrors web-test.yml: no dependency lifecycle script runs
  # at install time. Keep the two in step, or preflight stops being CI parity.
  ( cd "$dir" && npm ci --ignore-scripts && npm test )
  return $?
}

# -- tools (mirrors test.yml's "Test the shared shell libs" step) ------------
# Not a mirror any more — the SAME implementation (#1639). This used to be a
# second copy of the loop, and the two copies disagreed about the one thing
# that matters: this one collected every file's status, CI's aborted on the
# first failing file with the rest never run and nothing saying so. One
# implementation, for the reason macos-swift.yml gives for sharing
# swift-suite.sh: CI and the pre-push hook judge a run by the same rules rather
# than by two implementations that can disagree.
#
# The one difference that remains is deliberate and is now an ARGUMENT: CI
# passes `posix-lint_test.sh` as a skip because the macos runner ships no
# static bashism linter (linux.yml runs that file). A developer machine is
# expected to have one — the `posix` gate above refuses rather than skipping
# without it — so nothing is skipped here.
shell_lib_tests() {
  # Everything but the mutation suites, which are the "tools/lib mutation
  # suites" gate in phase 2 (#2237). A local, so it narrows this call only.
  # shellcheck disable=SC2034  # read by shell_lib_suite_run in the sourced shell-lib-suite.sh
  local SHELL_LIB_SUITE_EXCLUDE="$MUTATION_SCOPE_PATTERN"
  shell_lib_suite_run tools/lib
  return $?
}

# fixture_gate <extended-regex> <name> bash tools/lib/<x>-mutations_test.sh —
# one more reason for that mutation suite to run under --changed (#2190). It
# used to be a gate of its own, for a fixture whose files the tools trigger
# does not match; since #2237 every mutation suite runs in the mutation-suite
# gate, selected by its input set, and a changed file matching <regex> selects
# it too. The fixtures that read their regex off the fixture_gate line above
# their own (cli-version, probe, nightly, agent-preflight) still find it there.
MUTATION_EXTRA_EDGES=""
fixture_gate() {
  local re="$1" name="$2"
  shift 2
  if [[ $# -ne 2 || "$1" != bash || "$2" != tools/lib/$MUTATION_SCOPE_PATTERN ]]; then
    echo "fixture_gate \"$name\": the command must be \`bash tools/lib/<x>$MUTATION_SCOPE_PATTERN\`, since it is folded into the mutation-suite gate; got: $*" >&2
    exit 2
  fi
  MUTATION_EXTRA_EDGES="$MUTATION_EXTRA_EDGES${2##*/}"$'\t'"$re"$'\t'"$name"$'\n'
}

# -- the mutation-suite gate (#2237) ----------------------------------------
# Suites per --chunk call when the gate prints its chunk commands. Measured on
# the Factory host on 2026-12-22 (docs/ci-gates.md, "Mutation suites"): 85
# suites took 3,498 s, 41 s on average, and selecting them 27-42 s per call.
# Five average about 250 s a call; the chunk holding the slowest suite
# (pr-merge-candidates, 332 s) about 540 s, inside a 600 s call.
MUTATION_SUITES_PER_CHUNK=5
# Strict under --changed and --chunk: there the suites are what stands in for
# the CI run a same-repo PR no longer gets, so one that cannot run on a dirty
# tree must fail rather than exit 0 (tools/mutate.sh's precondition). Strict
# too whenever the suites already are: tools/mutate.sh and
# swift_mutation_skip_without_xctest read a non-empty CI or
# MUTATION_FIXTURES_STRICT (which --attest exports) as strict, and the plan
# must then skip the suites that cannot run here rather than let them fail.
MUTATION_STRICT=0
if [[ "$CHANGED" == 1 || "$CHUNK_GIVEN" == 1 || -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
  MUTATION_STRICT=1
fi
# Set by mutation_suites_plan: the runner's skip table, and the chunk commands
# a NOT RUN printed (read by the closing note).
MUTATION_SKIP_TABLE=""
MUTATION_CHUNK_CMDS=""

# mutation_gate_row <result> <why> — record the gate's row without running it.
mutation_gate_row() {
  echo
  echo "$SEPARATOR"
  echo "  tools/lib mutation suites  — $1 ($2)"
  echo "$SEPARATOR"
  NAMES+=("tools/lib mutation suites"); RESULTS+=("$1")
}

# mutation_suites_plan — decide which mutation suites run, print why, and set
# MUTATION_SKIP_TABLE. 0: run the gate. 1: it recorded the gate's row itself
# (nothing selected, an empty chunk, or NOT RUN under a budget).
mutation_suites_plan() {
  local suites=() s sel="" all_why="" verdict suite why gone e_suite e_re e_name hit grc
  local runnable=() run_why=() exempt=() probe="" i j kept=() uncached=() n k prefix
  local lookup=gate_ledger_suite_lookup
  while IFS= read -r s; do
    [[ -n "$s" ]] && suites+=("$s")
  done < <(for s in tools/lib/$MUTATION_SCOPE_PATTERN; do [[ -e "$s" ]] && printf '%s\n' "$s"; done | LC_ALL=C sort)
  if [[ ${#suites[@]} -eq 0 ]]; then
    mutation_gate_row SKIP "there is no tools/lib/$MUTATION_SCOPE_PATTERN"
    return 1
  fi

  # Which suites the diff can break. Every path that cannot decide runs all.
  if [[ "$CHANGED" != 1 ]]; then
    all_why="a run without --changed runs every suite"
  elif ! gone=$(mutation_scope_gone_paths); then
    all_why="git could not list the paths this branch deletes, so every suite runs"
  else
    sel=$(mutation_scope_select "$CHANGED_FILES" "$gone" "${suites[@]}") || sel=""
    if [[ "$(grep -c . <<<"$sel")" != "${#suites[@]}" ]]; then
      echo "mutation suites: the selection answered $(grep -c . <<<"$sel") lines for ${#suites[@]} suites — every suite runs" >&2
      all_why="the selection could not be read, so every suite runs"
    fi
  fi
  if [[ -n "$all_why" ]]; then
    sel=""
    for s in "${suites[@]}"; do
      sel="${sel}run"$'\t'"$s"$'\t'"$all_why"$'\n'
    done
  fi

  # Classify each: a fixture_gate regex (above) selects its suite too; the
  # suites that skip themselves without XCTest are test.yml's to grade on
  # every PR, so on a host with none they are not this gate's.
  MUTATION_SKIP_TABLE=""
  while IFS=$'\t' read -r verdict suite why; do
    [[ -n "$suite" ]] || continue
    if [[ "$verdict" == skip && -n "$MUTATION_EXTRA_EDGES" ]]; then
      while IFS=$'\t' read -r e_suite e_re e_name; do
        [[ "$e_suite" == "${suite##*/}" ]] || continue
        grc=0
        hit=$(grep -m1 -E -- "$e_re" <<<"$CHANGED_FILES") || grc=$?
        if [[ "$grc" -eq 0 ]]; then
          verdict=run why="$hit matches its fixture_gate trigger (\"$e_name\")"
        elif [[ "$grc" -ne 1 ]]; then
          verdict=run why="its fixture_gate trigger (\"$e_name\") could not be matched (grep exit $grc)"
        fi
      done <<<"$MUTATION_EXTRA_EDGES"
    fi
    if [[ "$verdict" != run ]]; then
      MUTATION_SKIP_TABLE="$MUTATION_SKIP_TABLE${suite##*/}"$'\t'"$why"$'\n'
      continue
    fi
    if mutation_scope_needs_xctest "$suite"; then
      [[ -n "$probe" ]] || probe=$(swift_xctest_probe)
      if [[ "$probe" == absent ]]; then
        if [[ "$MUTATION_STRICT" == 1 ]]; then
          # A strict run would FAIL it (swift_mutation_skip_without_xctest
          # refuses to skip under strict), so it is skipped here, by name,
          # and listed with the files that skipped themselves.
          why="no XCTest on this host (swift_xctest_probe=absent): it would skip itself, which MUTATION_FIXTURES_STRICT makes a failure, so it is not run here; test.yml runs it on every PR (#2237)"
          MUTATION_SKIP_TABLE="$MUTATION_SKIP_TABLE${suite##*/}"$'\t'"$why"$'\n'
          printf '%s\t%s\n' "${suite##*/}" "$why" >>"$SHELL_LIB_SUITE_SKIP_LOG"
          continue
        fi
        exempt+=("$suite")
      fi
    fi
    runnable+=("$suite"); run_why+=("$why")
  done <<<"$sel"

  # An attestation speaks for every suite (#2264): --changed is refused, and
  # the slices are dealt below, so what is left to skip one here is a missing
  # XCTest. Then the gate is SKIP and starts none, in a slice too: no run
  # could end in anything but a post that refuses.
  if [[ "$ATTEST" == 1 && -n "$MUTATION_SKIP_TABLE" ]]; then
    while IFS=$'\t' read -r suite why; do
      [[ -n "$suite" ]] && echo "  == tools/lib/$suite == SKIPPED: $why"
    done <<<"$MUTATION_SKIP_TABLE"
    mutation_gate_row SKIP "an attested run needs every one of the ${#suites[@]} suites, and $(grep -c . <<<"$MUTATION_SKIP_TABLE") cannot run here: none was started"
    return 1
  fi

  if [[ ${#runnable[@]} -eq 0 ]]; then
    while IFS=$'\t' read -r suite why; do
      [[ -n "$suite" ]] && echo "  == tools/lib/$suite == SKIPPED: $why"
    done <<<"$MUTATION_SKIP_TABLE"
    mutation_gate_row SKIP "none of the ${#suites[@]} suites runs: each is named above with its reason"
    return 1
  fi

  # --chunk k/n: deal the selected suites round-robin, in name order.
  if [[ "$CHUNK_GIVEN" == 1 ]]; then
    for i in "${!runnable[@]}"; do
      j=$(( i % CHUNK_N + 1 ))
      if [[ "$j" -eq "$CHUNK_K" ]]; then
        kept+=("$i")
      else
        MUTATION_SKIP_TABLE="$MUTATION_SKIP_TABLE${runnable[$i]##*/}"$'\t'"selected (${run_why[$i]}); it runs in --chunk $j/$CHUNK_N"$'\n'
      fi
    done
    if [[ ${#kept[@]} -eq 0 ]]; then
      mutation_gate_row SKIP "--chunk $CHUNK holds none of the ${#runnable[@]} selected suites"
      return 1
    fi
  else
    kept=("${!runnable[@]}")
  fi

  echo
  echo "mutation suites: ${#kept[@]} of ${#suites[@]} selected for this run${CHUNK:+ (--chunk $CHUNK of ${#runnable[@]} selected)}:"
  for i in "${kept[@]}"; do
    echo "  ${runnable[$i]##*/} — ${run_why[$i]}"
  done
  if [[ "$MUTATION_STRICT" == 1 ]]; then
    echo "mutation suites: they run with MUTATION_FIXTURES_STRICT=1, so on a dirty tree they fail rather than exit 0 unrun."
  fi

  # Under a budget, none starts that the ledger cannot answer: a suite takes
  # seconds to ten minutes, and one killed mid-row has broken a tracked file.
  # An attest run asks for the records attest runs made (#2264), not those.
  [[ "$ATTEST" == 1 ]] && lookup=gate_ledger_suite_attest_lookup
  if budget_is_bounded; then
    for i in "${kept[@]}"; do
      s=${runnable[$i]}
      case " ${exempt[*]-} " in *" $s "*) continue ;; esac
      if [[ "$NO_CACHE" == 1 ]] || ! "$lookup" "$s" 2>/dev/null; then
        uncached+=("${s##*/}")
      fi
    done
    if [[ ${#uncached[@]} -gt 0 ]]; then
      n=$(( (${#uncached[@]} + MUTATION_SUITES_PER_CHUNK - 1) / MUTATION_SUITES_PER_CHUNK ))
      prefix="tools/preflight.sh"
      if [[ "$CHANGED" == 1 ]]; then prefix="$prefix --changed"; fi
      if [[ "$ATTEST" == 1 ]]; then prefix="$prefix --attest"; fi
      MUTATION_CHUNK_CMDS=""
      for (( k = 1; k <= n; k++ )); do
        MUTATION_CHUNK_CMDS="${MUTATION_CHUNK_CMDS}$prefix --chunk $k/$n"$'\n'
      done
      mutation_gate_row "NOT RUN" "${#uncached[@]} selected suite(s) have no passing record for these inputs"
      echo "  Under --budget no mutation suite starts unless the pass ledger already holds a"
      echo "  pass for its exact inputs (ledger: $GATE_LEDGER_STATE$([[ "$NO_CACHE" == 1 ]] && echo ', and --no-cache reads none')). These have none:"
      printf '    %s\n' "${uncached[@]}"
      echo "  Run them, each line as its own foreground call (a strict run records its passes):"
      sed -n 's/^./    &/p' <<<"$MUTATION_CHUNK_CMDS"
      overall=1
      return 1
    fi
  fi
  return 0
}

# mutation_suites_plan_bounded — mutation_suites_plan, inside the budget.
# Planning derives every suite's input set (mutation_scope_select), and under
# --budget the ledger lookups derive the kept ones again: 27-42 s on this tree
# for the selection alone (docs/ci-gates.md, "Mutation suites", has the
# command). Unbounded, it runs in this shell.
# Bounded, it runs through budget_run like a gate, so it is part of what
# --budget bounds: one that outlives what is left is killed and reported
# TIMEOUT by name. What this shell needs from it (the skip table, the chunk
# commands, the rows it appended, overall) comes back through a file, since
# budget_run's subshell can set nothing here.
mutation_suites_plan_bounded() {
  local state allowed mutation_plan_rc=""
  if ! budget_is_bounded; then
    mutation_suites_plan
    return $?
  fi
  state=$(mktemp "${TMPDIR:-/tmp}/preflight-mutation-plan.XXXXXX") || {
    mutation_gate_row "NOT RUN" "cannot create the file its plan reports through"
    overall=1
    return 1
  }
  allowed=$(budget_remaining)
  # A budget already spent is this gate's own NOT RUN, not run_gate's: that
  # one's hint, an unbounded `--only tools`, would run every selected suite in
  # one call. And 0 is what budget_run would read as "no bound".
  if [[ "$allowed" -le 0 ]]; then
    rm -f "$state"
    mutation_gate_row "NOT RUN" "the ${BUDGET_TOTAL_SECONDS}s budget ran out before this gate was planned"
    overall=1
    return 1
  fi
  budget_run "$allowed" mutation_suites_plan_into "$state"
  if [[ "$BUDGET_LAST_TIMED_OUT" == 1 ]]; then
    rm -f "$state"
    mutation_gate_row TIMEOUT "choosing which suites run was killed after ${allowed}s, all that was left of the ${BUDGET_TOTAL_SECONDS}s budget"
    overall=1
    return 1
  fi
  # shellcheck source=/dev/null  # written by mutation_suites_plan_into
  . "$state"
  rm -f "$state"
  if [[ -z "$mutation_plan_rc" ]]; then
    mutation_gate_row FAIL "its plan exited without reporting back"
    overall=1
    return 1
  fi
  return "$mutation_plan_rc"
}

# mutation_suites_plan_into <file> — mutation_suites_plan in budget_run's
# subshell; then what the parent needs, as shell it sources: the skip table,
# the chunk commands, the rows appended, overall, and the plan's status last.
mutation_suites_plan_into() {
  local n0=${#NAMES[@]} rc=0 i
  mutation_suites_plan || rc=$?
  {
    printf 'MUTATION_SKIP_TABLE=%q\n' "$MUTATION_SKIP_TABLE"
    printf 'MUTATION_CHUNK_CMDS=%q\n' "$MUTATION_CHUNK_CMDS"
    for (( i = n0; i < ${#NAMES[@]}; i++ )); do
      printf 'NAMES+=(%q); RESULTS+=(%q)\n' "${NAMES[$i]}" "${RESULTS[$i]}"
    done
    if [[ "$overall" == 1 ]]; then echo 'overall=1'; fi
    printf 'mutation_plan_rc=%d\n' "$rc"
  } >"$1"
}

# tools_skip_log_open / tools_skip_log_close — the tools group's own self-skip
# log, around each tools gate that runs the shell-lib runner. A file that skips
# itself (a Swift mutation fixture on a Mac with no XCTest) leaves the suite's
# status at 0, so its gate reads PASS for what it GRADED. Which files it could
# not grade comes back through this file: under --budget a gate runs in a
# background subshell, and no variable set there reaches this shell. Opening is
# fatal if the file cannot be created — those files would then read as part of
# the PASS. Closing appends what it holds to SHELL_LIB_SELF_SKIPS, the tools
# group's SKIP row and the closing note.
#
# Attest mode (#2264) opens no log of its own: it exported the attest log for
# every gate, and a file that skips itself inside a tools gate must reach that
# one, so that run_gate reports the gate SKIP and records nothing, and the post
# refuses.
tools_skip_log_open() {
  if [[ "$ATTEST" != 1 ]]; then
    SHELL_LIB_SUITE_SKIP_LOG=$(mktemp "${TMPDIR:-/tmp}/preflight-self-skips.XXXXXX") || {
      echo "cannot create the shell-lib self-skip ledger — refusing to run a tools gate whose skips would read as passes" >&2
      exit 2
    }
  fi
}
tools_skip_log_close() {
  local got
  if [[ "$ATTEST" == 1 ]]; then return 0; fi
  got=$(cat "$SHELL_LIB_SUITE_SKIP_LOG")
  if [[ -n "$got" ]]; then SHELL_LIB_SELF_SKIPS="${SHELL_LIB_SELF_SKIPS:+$SHELL_LIB_SELF_SKIPS$'\n'}$got"; fi
  rm -f "$SHELL_LIB_SUITE_SKIP_LOG"
  unset SHELL_LIB_SUITE_SKIP_LOG
}

# mutation_suites_run — the gate's command: the runner over the mutation
# suites alone, with the plan's skip table.
mutation_suites_run() {
  # shellcheck disable=SC2034  # both read by shell_lib_suite_run in the sourced shell-lib-suite.sh
  local SHELL_LIB_SUITE_GLOB="$MUTATION_SCOPE_PATTERN" SHELL_LIB_SUITE_SKIP_TABLE="$MUTATION_SKIP_TABLE"
  if [[ "$MUTATION_STRICT" == 1 ]]; then
    local -x MUTATION_FIXTURES_STRICT=1
  fi
  shell_lib_suite_run tools/lib
  return $?
}

# ===========================================================================
#  PHASE 1 — the cheap, deterministic gates. Sub-second to ~16s each.
# ===========================================================================

# ---- posix group (mirrors linux.yml's "Lint POSIX sh scripts" step) --------
# The #!/bin/sh corpus includes site/install.sh, site/relay.sh,
# tools/linux-replay-entrypoint.sh and tools/git-hooks/shim. The gate
# re-lints the full corpus whenever it fires — it is a fraction of a second, and
# the trigger cannot enumerate them anyway, because a NEW POSIX script is
# exactly the file the gate most needs to see on the push that adds it. So the
# regex is deliberately loose:
# any *.sh, any extensionless file under tools/ or site/, plus the linter and
# its own corpus. Over-firing costs milliseconds; under-firing is #1209's
# silent-skip shape again.
#
# Unlike the CI step this gate can legitimately be unrunnable on a developer
# machine that has neither checkbashisms nor shellcheck. It still FAILS rather
# than skipping in that case — the script says what to `brew install`. A gate
# whose absence looks like a pass is the defect #1423 was filed about, and
# preflight is not the place to reintroduce it.
#
# The extensionless alternatives are not decoration: `tools/git-hooks/pre-push`
# is already a tracked script with no suffix, and a `#!/bin/sh` file called
# `site/install` would match nothing in a `\.sh$`-only trigger — skipping the
# gate on precisely the push that introduces the script it exists to check.
if want posix; then
  CURRENT_GROUP=posix
  run_gate_scoped '\.sh$|^(tools|site)/[^/]*$|^tools/git-hooks/|^tools/lib/testdata/posix-lint/' \
                  "POSIX sh lint (#!/bin/sh bashisms)" tools/posix-lint.sh
fi

# ---- bash group (mirrors linux.yml's "Lint bash scripts" step) --------------
# The sibling of the posix gate, over the OTHER shell family: 83 bash files /
# ~19k lines that no static linter read at all until #1684, including the
# bounded gate runner, the pre-push hook's own scoping rules and every
# extract-and-execute workflow lock — the machinery that decides whether the
# gates above pass.
#
# Same loose trigger as the posix gate, and for the same reason: the whole
# corpus is re-linted whenever it fires (a couple of seconds), because a NEW
# bash script is exactly the file the gate most needs to see on the push that
# adds it, and the trigger cannot enumerate one that does not exist yet. The
# `^tools/git-hooks/` alternative is not decoration — `pre-push` is a tracked
# bash script with no suffix.
#
# Like the posix gate, this can legitimately be unrunnable on a machine that has
# no shellcheck installed. It still FAILS rather than skipping — a gate whose
# absence looks like a pass is the defect #1423 was filed about, and preflight
# is not the place to reintroduce it.
if want bash; then
  CURRENT_GROUP=bash
  run_gate_scoped '\.sh$|^(tools|site)/[^/]*$|^tools/git-hooks/|^tools/lib/testdata/bash-lint/' \
                  "bash lint (shellcheck)" tools/bash-lint.sh
fi

# ---- skills group (mirrors test.yml's "Lint skill files" step) ------------
# Scoped to skill markdown plus the linter, so editing a check re-lints the
# corpus it governs. `SKILL.md` matches at any path because skills are not all
# under .claude/skills/ — tools/irrlicht-design-system/ holds one. The whole
# corpus is linted whenever the gate fires rather than just the changed files:
# it is ~23 small files and a fraction of a second, and a finding a
# *neighbouring* file already carries is worth surfacing on the push that
# finally reads it.
if want skills; then
  CURRENT_GROUP=skills
  run_gate_scoped '^\.claude/skills/.*\.md$|(^|/)SKILL\.md$|^tools/skill-lint\.sh$' \
                  "skill-file lint" tools/skill-lint.sh
fi

# ---- site group (#1894) ----
# site/ is published to irrlicht.io and, until this gate, no check opened it: a
# page could link to a file that is not there, leave a tag unclosed, or drop
# out of sitemap.xml, and every CI check stayed green. The whole tree is linted
# whenever the gate fires rather than just the changed pages — 25 files and a
# fraction of a second — because a dead link is usually in the page that was
# NOT edited, pointing at the one that was renamed.
if want site; then
  CURRENT_GROUP=site
  run_gate_scoped '^site/|^tools/site-lint\.sh$|^tools/lib/site-lint_test\.sh$' \
                  "static-site lint" tools/site-lint.sh
  run_gate_scoped '^tools/site-lint\.sh$|^tools/lib/site-lint_test\.sh$|^tools/lib/testdata/site-lint/' \
                  "static-site lint tests" bash tools/lib/site-lint_test.sh
fi

# ---- tools group (mirrors test.yml's "Test the shared shell libs" step) ----
# Scoped to tools/lib/ plus every top-level tools/*.sh rather than naming the
# two current callers: a third script sourcing the lib would otherwise stop
# running these tests without anyone noticing.
if want tools; then
  CURRENT_GROUP=tools
  # The pass ledger, file by file (#2238): the runner keys each file
  # (gate_ledger_suite_key), prints CACHED for one whose exact inputs passed a
  # strict run before, and records a file that passes a strict run. A shell
  # variable, never exported: a test file that drives a runner of its own must
  # not inherit it.
  # shellcheck disable=SC2034  # read by shell_lib_suite_run in the sourced shell-lib-suite.sh
  SHELL_LIB_SUITE_CACHE=""
  if [[ "$GATE_LEDGER_STATE" == on ]]; then
    SHELL_LIB_SUITE_CACHE=on
    # shellcheck disable=SC2034  # as above
    [[ "$NO_CACHE" == 1 ]] && SHELL_LIB_SUITE_CACHE=record
    # Attest mode (#2264) never answers CACHED from those per-file records:
    # any strict run writes them, keyed on the file's own closure rather than
    # the whole tree. It answers only from a pass an attest run recorded on
    # this exact tree, in both tools gates. That is what lets --chunk slices
    # add up to the posting run, and lets that run post inside the 300 s CI's
    # `decide` job waits.
    if [[ "$ATTEST" == 1 ]]; then
      SHELL_LIB_SUITE_CACHE=attest
      # shellcheck disable=SC2034  # as above
      [[ "$NO_CACHE" == 1 ]] && SHELL_LIB_SUITE_CACHE=attest-record
    fi
  fi
fi
if want tools && [[ "$CHUNK_GIVEN" != 1 ]]; then
  # go.work and .github/dependabot.yml are in scope because module-list_test.sh
  # asserts they agree — and a commit touching only one of those two is exactly
  # the commit that breaks the invariant, so leaving them out would skip the
  # test precisely when it matters (#1291).
  # site/install.sh and site/relay.sh are in the trigger set because their
  # tools/lib/*_test.sh harnesses execute them. Without these paths, a push
  # touching only an installer would SKIP the tests that cover it.
  # tools/git-hooks/ is in it for the same reason (#1591): git-hooks_test.sh
  # covers the shim and the hook scripts, and neither matches `^tools/[^/]*\.sh$`
  # — they are extensionless files one directory down.
  # .github/workflows/macos-swift.yml is in it for the same reason again
  # (#1629): swift-suite_test.sh asserts that every step there reading `$?`
  # disarms GitHub's `-e` first, and a commit editing only that workflow is
  # exactly the commit that breaks the invariant — so leaving it out would skip
  # the check precisely when it matters. Since #1646 it earns its place twice
  # over: swift-snapshot-evidence_test.sh EXTRACTS that workflow's "Collect the
  # skipped suites' pixels" step and executes it, so the assertion that a
  # failed reference copy fails the step — rather than shipping an artifact
  # with nothing to compare against — also lives entirely inside this gate. No
  # widening was needed for it; the entry was already here.
  # Since #1702 it earns its place a third time: swift-test-step_test.sh
  # EXTRACTS that workflow's "Test (bounded, streamed under a pty)" step and
  # executes it, so the assertion that a harness which will not load is refused
  # by name — rather than exiting 127 with three `command not found` lines and
  # no diagnosis — lives in this gate too. Again no widening: same file, same
  # entry.
  # .github/workflows/test.yml joins them for the third time (#1639):
  # shell-lib-suite_test.sh asserts that its "Test the shared shell libs" step
  # goes through the shared runner rather than growing its own loop back, and a
  # commit editing only that workflow is again exactly the one that breaks it.
  # .github/workflows/ars.yml joins them for the fourth time (#1641):
  # ars-badge-push_test.sh EXTRACTS that workflow's `run:` steps and executes
  # them, so the assertion that each of them refuses distinguishably — rather
  # than going green with a stale badge — lives entirely in this gate, and a
  # commit editing only ars.yml is once again exactly the one that breaks it.
  # #1654 replaced the step that first earned this entry ("Commit badge
  # update", whose push to main the Protect Main ruleset refused on every run)
  # with a gist PATCH; the entry needed no widening, only the steps behind it
  # changed.
  # .github/workflows/replaydata-deletion-guard.yml joins them for the fifth
  # time (#1645): replaydata-deletion-guard_test.sh EXTRACTS that workflow's
  # "Detect deletions of load-bearing replaydata" step and executes it, so the
  # assertion that an unreadable diff REFUSES rather than printing the pass
  # line lives entirely in this gate. Same story, fifth file: a commit editing
  # only that workflow is exactly the one that breaks it.
  # .github/workflows/codescene-badge.yml and .github/workflows/coverage.yml
  # join them for the sixth time (#1710), and as one entry rather than two:
  # gist-badge-guards_test.sh EXTRACTS each of their gist-write steps and
  # executes it, so the assertions that a transport failure is ANNOUNCED rather
  # than aborting the step silently, and that a non-numeric `%{http_code}` is
  # refused rather than falling through to the success line, live entirely in
  # this gate. Both defects were live on `main` while the two badges they
  # publish were the two that worked, so a commit editing only one of these
  # workflows is exactly the one that breaks it.
  # AGENTS.md joins the trigger for a seventh reason (#1742):
  # agents-md-lint_test.sh holds AGENTS.md itself to a 400-line budget (it is
  # force-injected into every agent session via CLAUDE.md's `@AGENTS.md`
  # import, so a session pays for every line whether or not the task at hand
  # needs it), and a commit editing only AGENTS.md is exactly the one that
  # would otherwise regrow it past that budget unnoticed under `--changed`.
  # .claude/skills/ir:test-mac/ joins the trigger for an eighth reason (#1855):
  # test-mac-script_test.sh DRIVES test-mac.sh end to end against stubs, and
  # test-mac-script-mutations_test.sh breaks each of its gates in turn — gates
  # whose whole failure mode is silence (a daemon started without --record, a
  # backup that was never refreshed, a bundle overwritten while its process was
  # still alive). Same story, eighth entry: a commit editing only that script,
  # or only restore-prod.sh beside it, is exactly the one that breaks them.
  # .claude/skills/ir:pr-merge/ joins the trigger for a ninth reason (#2128):
  # pr-merge-contract_test.sh pins that skill's never-list, merge-command shape
  # and dry-run bound, and a commit editing only the SKILL.md is exactly the one
  # that could drop a rule. It sits before ir:test-mac/ so
  # test-mac-script-mutations_test.sh's anchor, which spans ir:test-mac/ and the
  # workflow list after it, still matches.
  tools_skip_log_open
  run_gate_scoped '^tools/lib/|^tools/[^/]*\.sh$|^tools/git-hooks/|^go\.work$|^\.github/dependabot\.yml$|^site/(install|relay)\.sh$|^AGENTS\.md$|^\.claude/skills/ir:pr-merge/|^\.claude/skills/ir:test-mac/|^\.github/workflows/(ars|codescene-badge|coverage|macos-swift|replaydata-deletion-guard|test)\.yml$' \
                  "tools/lib shell-lib tests" shell_lib_tests
  tools_skip_log_close

  # UNSCOPED, deliberately, and the only gate in this group that is (#1804).
  #
  # Every other gate here has a corpus you can name — tools/lib/, a workflow
  # file, AGENTS.md — so `--changed` can honestly decide the diff cannot break
  # it. This one's corpus is the repository: a file that hand-types three of
  # the four session states, and so goes stale the next time the vocabulary
  # grows, can be a Go file, a Swift view, a stylesheet, an HTML doc page, a
  # markdown README or a shell script, and the stale ones this gate was written
  # against were spread across exactly that range. A trigger regex would
  # therefore have to match everything, and a regex that matches everything is
  # a scoping claim that is not true — the failure mode #1209 named, where a
  # gate silently stops firing on precisely the push it exists to catch.
  #
  # Affordable: ~2.4s of CPU, after the scan's own case-folded index()
  # pre-check discards the lines that cannot qualify. Reproduce with
  # `/usr/bin/time -p tools/state-vocabulary-lint.sh` and read `user` — wall
  # clock on this machine swings between 15s and 21s purely on how many other
  # agents are running, so it is not the figure to quote. It sits in phase 1
  # with the other cheap deterministic gates, so a squeezed `--budget` run
  # keeps it.
  run_gate "state-vocabulary lint (incomplete state enumerations)" \
           tools/state-vocabulary-lint.sh
fi

# ---- go group, cheap half (mirrors test.yml's gofmt step) ------------------
# gofmt is a second of work and is the single most common way a push fails, so
# it runs before anything expensive. Unscoped, exactly as in CI: it reads the
# whole tree, not the diff.
if want go; then
  CURRENT_GROUP=go
  run_gate "gofmt" gofmt_check
fi

# ---- arch group (mirrors ars-gate.yml) -----------------------------------
# ars-gate.sh scans core/, so an ARS regression can only come from a core/
# change. ~16s, which is the boundary of "cheap" — it is the last gate in
# phase 1 for that reason.
if want arch; then
  CURRENT_GROUP=arch
  run_gate_scoped '^core/' "ARS architecture gate" tools/ars-gate.sh
fi

# ===========================================================================
#  PHASE 2 — the gates that cost real time. Measured on a one-file diff under
#  core/adapters/inbound/agents/: core module tests + replay fixtures 250s,
#  security scan 185s. These are the gates a --budget squeeze drops first, and
#  each is reported by name when it does.
# ===========================================================================

# ---- go group, expensive half (mirrors test.yml) --------------------------
if want go; then
  CURRENT_GROUP=go
  run_gate_scoped '^core/.*\.go$|^core/go\.(mod|sum)$' \
                  "go vet (core)"             go_vet_core
  run_gate_scoped '^core/.*\.go$|^core/go\.(mod|sum)$' \
                  "core module tests"        core_module_tests
  run_gate_scoped '^tools/onboarding-factory/.*\.go$' \
                  "go vet (onboarding-factory)" go vet ./tools/onboarding-factory/...
  run_gate_scoped '^tools/onboarding-factory/.*\.go$' \
                  "onboarding-factory tests" go test ./tools/onboarding-factory/... -count=1
  # elfdans-drive imports core's relay envelope and forwarder, so a core
  # refactor can break it — and nothing else compiles it. Without this gate a
  # plain compile error is green until the device test reaches for it, which
  # is the one moment it must work (docs/elfdans-device-test.md Phase 5).
  run_gate_scoped '^tools/elfdans-drive/|^core/adapters/outbound/relay/|^core/domain/session/' \
                  "elfdans-drive builds"      go build ./tools/elfdans-drive/...
  # seed-autonomy-spans (#1905) writes a synthetic span log for QA. Its guard —
  # refuse a span directory this tool did not create — has no "before the fix"
  # to run red, so the mutation fixture in its own tests is the only thing that
  # proves it works, and a test nothing runs proves nothing.
  run_gate_scoped '^tools/seed-autonomy-spans/|^core/adapters/outbound/filesystem/autonomy_tracker\.go$' \
                  "seed-autonomy-spans tests" go test ./tools/seed-autonomy-spans/... -count=1
  # autonomy-backfill (#1905) reconstructs pre-feature Autonomy spans from the
  # daemon's own logs, MARKED as reconstructed. Nothing else compiles it, and
  # its parsers, its restart/orphan drop rules and the guard that refuses a
  # second run over its own output live only in its own tests — a check nothing
  # runs proves nothing. Scoped to include the domain and adapter files it
  # derives its vocabulary and its storage format from, so a change to either
  # is caught here rather than the next time someone runs the tool by hand.
  #
  # Since #1905's subagent work the tool also derives the LOG WORDINGS it
  # matches on — services.NewSessionInfoFormat, SubagentDirName and the two
  # subagent-completion formats — so the two detector files that own them are
  # in the trigger set as well. Without them, rewording one of those messages
  # would leave the tool matching nothing and classifying every subagent run as
  # top-level, with the tripwire that catches it never run.
  run_gate_scoped '^tools/autonomy-backfill/|^core/domain/session/autonomy\.go$|^core/adapters/outbound/filesystem/autonomy_tracker\.go$|^core/application/services/autonomy_span\.go$|^core/application/services/session_detector_subagent\.go$|^core/application/services/session_detector_activity\.go$|^core/application/services/helpers\.go$' \
                  "autonomy-backfill tests"  go test ./tools/autonomy-backfill/... -count=1
  run_gate_scoped '^tools/onboarding-factory/desktop-helper/' \
                  "Claude Desktop helper tests" tools/onboarding-factory/desktop-helper/test.sh
  run_gate_scoped '^replaydata/|^tools/onboarding-factory/' \
                  "replaydata validate"      go run ./tools/onboarding-factory/cmd/of validate
  # The rig's own tests guard two file families that live OUTSIDE
  # tools/onboarding-factory/ (#1333): adapter-tables_test.sh polices
  # tools/promote-recording.sh's CLI-version table against precheck's, and
  # turn-count_test.sh covers replaydata/agents/*/turn-count.sh. Without those
  # two alternatives, `--changed` would pass a push that edits only the file a
  # new test was written to protect — the #1209 shape exactly. The same rule
  # covers every per-column script under replaydata/agents/ (#2190), not one
  # column's: drive-lib_test.sh grades every driver, turn-count_test.sh every
  # counter, and the per-column suites smoke-test.sh runs (codex's boot gates,
  # deepseek-harness's child-turn and parent-ready, mistral-vibe-v3's archive
  # and stub driver) test files beside them; plus the vibe adapter's committed
  # 3.1.5 journals, which turn-count_test.sh and the v3 suites replay.
  run_gate_scoped '^tools/onboarding-factory/|^tools/promote-recording\.sh$|^replaydata/agents/[^/]+/[^/]+\.sh$|^core/adapters/inbound/agents/vibe/testdata/vibe-3\.1\.5|^replaydata/_lib/drive/' \
                  "recording-rig smoke test" bash tools/onboarding-factory/scripts/smoke-test.sh
  # linux.yml's replay-fixtures step, run natively — see the header. Scoped to
  # everything a golden is derived from: the recordings themselves, the replay
  # harness, and the core parsers/tailer the harness drives. ~3 minutes on a
  # full run, which is why the scoping matters for the pre-push hook.
  run_gate_scoped '^replaydata/|^tools/onboarding-factory/|^core/pkg/tailer/|^core/adapters/inbound/agents/' \
                  "replay fixtures"          tools/replay-fixtures.sh
fi

# ---- web group (mirrors web-test.yml) -----------------------------------
if want web; then
  CURRENT_GROUP=web
  # The two core/ paths are not a mistake. sw-contract.test.js pins the
  # diagnostic push's collapse key across languages — testPushTopic in
  # push_observer.go against sw.js's `test`-branch tag, plus the topic space it
  # derives from engine.go — so a push that edits ONLY those Go files is exactly
  # the change that tripwire exists to catch, and a gate scoped to
  # '^platforms/web/' would skip it under --changed (the pre-push hook).
  run_gate_scoped '^platforms/web/|^core/cmd/irrlichtrelay/push_observer\.go$|^core/domain/notify/engine\.go$' \
                  "web: platforms/web"             web_tree platforms/web
  run_gate_scoped '^tools/onboarding-factory/internal/viewer/web/' \
                  "web: onboarding-factory viewer" web_tree tools/onboarding-factory/internal/viewer/web
  # The platforms/web/ half is not a mistake either. The Claude Code panel's
  # lib/quota.parity.test.js imports the dashboard's quotaChips.js as it ships
  # (and, through it, irrlicht.js, the modules irrlicht.js imports, and the
  # dashboard's vitest.setup.js scaffold) and requires identical quota buckets
  # from both. A push that edits only that shared rule is the change the parity
  # test exists to catch, so every top-level module of platforms/web re-runs
  # it under --changed, not only quotaChips.js.
  run_gate_scoped '^platforms/claude-code/|^platforms/web/[^/]+\.js$' \
                  "web: Claude Code panel"         web_tree platforms/claude-code
  # The Herdr mod (platforms/herdr/mods/irrlicht). Its lib/ modules are
  # tested directly. Its main.js imports Herdr's runtime: the vitest suite
  # draws it against recording stand-ins for those modules
  # (test/main.render.test.js, test/stubs/), and `herdr-app check`, which
  # needs Herdr.app and is not in CI, loads it. The claude-code half is the mod's
  # test/address.parity.test.js, which runs the Claude Code panel's ports of
  # the address ladder and formatTokens through the same table as the mod's.
  # The last two paths are read by its test/palette.parity.test.js: the
  # design system's colour tokens the mod's palette copies, and the daemon's
  # canonicalStates its state maps must cover.
  run_gate_scoped '^platforms/herdr/|^platforms/claude-code/lib/(address|format)\.js$|^tools/irrlicht-design-system/colors_and_type\.css$|^core/domain/session/session\.go$' \
                  "web: Herdr mod"                 web_tree platforms/herdr
  # The VS Code extension: unit tests only (vitest, pure modules). Its e2e
  # suite downloads VS Code and is run by hand, not here or in CI. Its unit
  # tests also read session.go (the state vocabulary) and the dashboard's
  # irrlicht.css (the state colours it must match), so those trigger it too.
  run_gate_scoped '^platforms/vscode/|^core/domain/session/session\.go$|^platforms/web/irrlicht\.css$' \
                  "web: platforms/vscode"          web_tree platforms/vscode
fi

# ---- security group (mirrors tools/security-scan.sh's local mode; the same
# script's full mode, with GitHub Dependabot/CodeQL alert checks, runs at
# release time from ir:release's Step 5.5, not here) ------------------------
if want security; then
  CURRENT_GROUP=security
  # In --changed mode the gate's trigger regex only decides whether the scan
  # runs at all; --changed then narrows *which* modules and trees it scans, so
  # a diff that trips the trigger via one tree's lockfile doesn't also audit
  # the other tree or sweep six Go modules (issue #1213).
  security_args=(--local)
  [[ "$CHANGED" == 1 ]] && security_args+=(--changed)
  run_gate_scoped '\.go$|(^|/)go\.(mod|sum)$|(^|/)package(-lock)?\.json$' \
                  "security scan (govulncheck + gosec + npm audit)" \
                  tools/security-scan.sh "${security_args[@]}"
fi

# ---- swift group (goes BEYOND macos-swift.yml, deliberately) --------------
# Sourced unconditionally rather than inside the Darwin guard: a load failure
# must be loud wherever it happens, and `want swift` is decided later.
. "$SCRIPT_DIR/lib/swift-suite.sh" || {
  echo "cannot load $SCRIPT_DIR/lib/swift-suite.sh — refusing to run the Swift gate blind" >&2
  exit 1
}
# The macOS app had no automated floor of any kind until #1509: no CI workflow
# built or tested Swift, and preflight had no Swift gate either, so a
# platforms/macos-only diff ran *every* gate as SKIP and pushed green having
# checked nothing.
#
# Since #1530 macos-swift.yml runs the same suite through the same harness, so
# this gate is no longer the ONLY place the macOS tests run. It is still the
# stronger of the two and the difference is worth naming: a runner has a
# virtual display, a stock font set and no usable audio stack, so a green there
# is a green against a machine the app never ships to. The parity rule
# elsewhere in this file is "mirror CI exactly"; here CI is a floor and this is
# the real gate.
#
# What #1530 removed was the four host dependencies that made a runner
# structurally unable to run it: image snapshots rasterising at the main
# SCREEN's backing scale, a modal Sparkle alert that hung whichever test next
# spun the run loop, #1523's helper deadlock, and a path scorer keyed on the
# process's own $HOME.
#
# `--skip LauncherHarnessTests` matches the workflow exactly and is
# load-bearing beyond speed: that target drives real terminal applications
# through NSRunningApplication, so an unfiltered run on a developer machine
# reaches out and manipulates live windows. It is separately gated on
# TEST_HARNESS=1 in the source; the skip is what holds if that is relaxed.
#
# Scoped to platforms/macos plus the workflow, since nothing else can break it
# — the Swift app talks to the daemon over HTTP, not by importing Go.
swift_build() {
  if ! command -v swift >/dev/null 2>&1; then
    # Loud, not a silent pass: a gate whose absence reads as success is the
    # failure mode #1423 and #1209 were both about. Reachable only ON macOS —
    # see the platform guard below for why a Linux host is a different case.
    echo "swift not found — install Xcode or the Swift toolchain" >&2
    return 1
  fi

  ( cd platforms/macos && swift build ${1+"$@"} --force-resolved-versions )
}

swift_suite() {
  # The tests too, with the command CI's swift-build job runs: this gate is
  # what a covered swift-build row stands for (local-preflight-covered.tsv).
  swift_build --build-tests || return 1

  # The suite runs through tools/lib/swift-suite.sh rather than being invoked
  # directly, because this gate's exit code was not a sufficient signal and the
  # gap was not visible from here. XCTest answers a hung expectation by
  # `abort()`ing the process: the run stops partway (33 of 40 suites, measured),
  # the aggregate total never prints, and every suite that already reported says
  # "0 failures" — because none of them failed, the rest simply never ran. The
  # helper additionally bounds the run, since the other shape of the same fault
  # is a process that never returns at all, which left this gate — and therefore
  # the pre-push hook — hanging indefinitely. See #1523.
  #
  # Both names below: `LauncherTestHarness` is the target, `LauncherHarnessTests`
  # the class. Either alone excludes the harness today; the pair is what keeps
  # that true after a class is added to the target or the target is renamed.
  # This matters more locally than in CI — here an unskipped harness test drives
  # the developer's own live terminal windows.
  local log rc witness wrc
  log=$(mktemp -t irrlicht-swift-suite) || return 1

  # The real-home witness brackets the RUN, not the build: `swift build` writes
  # under ~/Library/Caches and ~/Library/org.swift.swiftpm, neither of which is
  # watched, and a tighter window is less exposed to third-party churn. See
  # tools/lib/swift-suite.sh for what is watched and what deliberately is not.
  #
  # Deliberately NOT also wired into .github/workflows/macos-swift.yml. Its
  # noise floor was measured HERE and not on a GitHub runner: 0 additions across
  # each of two windows bracketing a full suite run, against 4 unrelated
  # background plists across one 870s window of interactive use. A runner's
  # background churn is unmeasured, and a guard that goes red for reasons nobody
  # has characterised gets ignored — this one has to be believed the first time
  # it fires. AGENTS.md already names this gate as the real one and CI as the
  # floor.
  witness=$(mktemp -d -t irrlicht-swift-witness) || return 1
  swift_suite_witness_before "$witness"

  ( cd platforms/macos && swift_suite_run "$log" \
      swift test --force-resolved-versions --skip LauncherTestHarness --skip LauncherHarnessTests )
  rc=$?
  # No `cat "$log"` here: swift_suite_run streams the run live as well as
  # capturing it, so re-printing would double every line.
  swift_suite_verdict "$rc" "$log"
  rc=$?

  # Judged even when the suite hung, aborted or failed — those are precisely
  # the runs on which a `defer`-based cleanup does not run, so a witness that
  # only spoke after a healthy run would be silent exactly when it matters.
  swift_suite_witness_verdict "$witness"
  wrc=$?
  if (( wrc != 0 )); then
    rc=1
  fi

  rm -f "$log"
  rm -rf "$witness"
  return "$rc"
}

if want swift; then
  CURRENT_GROUP=swift
  # macOS-only, and skipped rather than failed elsewhere. The gate mirrors a
  # workflow that is itself `runs-on: macos-latest`, so on Linux it is out of
  # scope, not unmet — without this guard a Linux contributor's plain
  # `tools/preflight.sh` could never go green, since the gate is in the default
  # set and `swift_suite` fails hard on a missing toolchain. The distinction
  # this preserves is the one that matters: "this platform does not run this
  # check" is a SKIP, while "this platform runs it and the tool is missing" is
  # a FAIL — with one named exception, below, for XCTest on a Mac that has
  # only the Command Line Tools.
  #
  # tools/lib/swift-suite.sh is in the trigger set because the harness this
  # gate runs lives there rather than in this file — without it, a push that
  # rewrites the watchdog skips the one gate that exercises it against a real
  # `swift test`. Same reasoning as site/install.sh's entry in the tools gate.
  SWIFT_GATE_RE='^platforms/macos/|^\.github/workflows/macos-swift\.yml$|^tools/preflight\.sh$|^tools/lib/swift-suite(_test)?\.sh$'
  if [[ "$(uname -s)" == "Darwin" ]]; then
    # A Mac with the Command Line Tools and no Xcode has `swift` but no
    # XCTest.framework, so `swift test` cannot run there at all — not today,
    # and not after any fix in this repo. The maintainer decided (2026-12-01)
    # that such a host is not made to install Xcode: its suite runs in CI's
    # macos-swift.yml instead. So on a POSITIVE `absent` from the probe (see
    # tools/lib/swift-suite.sh for why only a positive finding counts) the
    # build half still runs here as a real gate — `swift build` needs no
    # XCTest, and a compile break is the cheapest thing to catch before a
    # push — and the test half is recorded as its own SKIP row, so the summary
    # never shows a PASS for tests nobody ran. `unknown` and `available` run
    # the full gate exactly as before. Scope is checked first: a diff that
    # cannot break the gate is the ordinary SKIP whatever the host has.
    if changed_matches "$SWIFT_GATE_RE" && [[ "$(swift_xctest_probe)" == absent ]]; then
      run_gate "macOS Swift build" swift_build
      if ! attest_skips "macOS Swift test"; then
        echo
        echo "$SEPARATOR"
        echo "  macOS Swift test  — SKIP (no XCTest on this host: CI's macos-swift.yml runs it)"
        echo "$SEPARATOR"
        echo "  This Mac has the Command Line Tools ($(xcode-select -p 2>/dev/null)) and no"
        echo "  XCTest.framework, so \`swift test\` cannot run here. Do not run it by hand:"
        echo "  the PR's macos-swift.yml check is where this suite is judged. CI skips the"
        echo "  seven reference-host-only image-snapshot suites (docs/swift-testing.md),"
        echo "  so those are graded on no machine until it runs on a Mac with Xcode."
        NAMES+=("macOS Swift test"); RESULTS+=("SKIP")
        SWIFT_TEST_SKIPPED_NO_XCTEST=1
      fi
    else
      run_gate_scoped "$SWIFT_GATE_RE" "macOS Swift build + test" swift_suite
    fi
  elif ! attest_skips "macOS Swift build + test"; then
    echo
    echo "$SEPARATOR"
    echo "  macOS Swift build + test  — SKIP (not macOS)"
    echo "$SEPARATOR"
    NAMES+=("macOS Swift build + test"); RESULTS+=("SKIP")
  fi
fi

# ---- tools group, expensive half: the mutation suites (#2237) -------------
# Every tools/lib/*-mutations_test.sh, as one gate, LAST: 89 suites took 73 of
# the 76.5 minutes test.yml's shell-lib step spent on main 83e1c2b9b (run
# 50857991754), and a same-repo PR's CI no longer runs them. Under --changed
# only the suites the diff can break run (mutation_suites_plan); under
# --budget none starts that the pass ledger cannot answer.
if want tools; then
  CURRENT_GROUP=tools
  # More reasons for a mutation suite to run under --changed (see
  # fixture_gate): files its input set does not show, by hand.
  #
  # vibe3-column-mutations_test.sh (#2190): its anchors live in
  # replaydata/agents/mistral-vibe-v3/ and its rules are asserted by
  # turn-count_test.sh, so a commit editing only one of those is exactly the
  # one that can strand an anchor or break a guarded rule.
  fixture_gate '^replaydata/agents/mistral-vibe-v3/[^/]+\.sh$|^replaydata/_lib/drive/turn-count_test\.sh$' \
               "mistral-vibe-v3 mutation fixture" bash tools/lib/vibe3-column-mutations_test.sh
  # nightly-mutations_test.sh (#2231): it mutates the nightly judge and the
  # release lookup in cmd/of/ and the driver scripts/nightly.sh, and judges its
  # rows by their tests (cmd/of/nightly_test.go + testdata/nightly/cases.json,
  # release_test.go, scripts/lib/nightly_test.sh); the suite trigger matches none
  # of them. The fixture reads this regex off the line below and fails when a
  # file in its TRIGGER_PROBES list is missing from it.
  fixture_gate '^tools/onboarding-factory/cmd/of/(nightly|release)(_test)?\.go$|^tools/onboarding-factory/cmd/of/testdata/nightly/|^tools/onboarding-factory/scripts/(nightly\.sh|lib/nightly_test\.sh)$' \
               "nightly mutation fixture" bash tools/lib/nightly-mutations_test.sh
  # cli-version-mutations_test.sh (#2228): it mutates cmd/of's versions.go and
  # write.go and the rig's cli-version.sh and cli-version_test.sh, and judges
  # its rows by versions_test.go's subtest names; the suite trigger matches
  # none of them. The fixture reads this regex off the line below and fails
  # when a file in its TRIGGER_PROBES list is missing from it.
  fixture_gate '^tools/onboarding-factory/cmd/of/(versions|versions_test|write)\.go$|^tools/onboarding-factory/scripts/lib/cli-version(_test)?\.sh$' \
               "cli-version mutation fixture" bash tools/lib/cli-version-mutations_test.sh
  # drive-daemon-mutations_test.sh (#2225): its anchors live in the drive lib
  # (daemon.sh and the capture script), the deepseek driver, the rig's
  # visibility lib, both runners (run-cell.sh and run-cell-multi.sh, whose
  # order the visibility test pins) and promote-recording.sh. Its rows also
  # run run-cell-bundle_test.sh, whose teardown rows observe lib/run-bundle.sh's
  # EXIT handler, so both are listed. The suite trigger above matches none of
  # these but promote-recording.sh (`^tools/[^/]*\.sh$`), listed anyway so the
  # regex names every file the fixture mutates. The other libraries the tests
  # source are not listed. The fixture file itself triggers it too.
  fixture_gate '^replaydata/_lib/drive/(daemon|capture-session-updates)|^replaydata/agents/deepseek-harness/driver-interactive|^tools/onboarding-factory/scripts/(lib/daemon-visibility|lib/run-cell-bundle_test\.sh$|lib/run-bundle\.sh$|run-cell\.sh$|run-cell-multi\.sh$)|^tools/promote-recording\.sh$|^tools/lib/drive-daemon-mutations_test\.sh$' \
               "drive-daemon mutation fixture" bash tools/lib/drive-daemon-mutations_test.sh
  # probe-mutations_test.sh (#2226): it mutates internal/probe/ and judges its
  # rows by cmd/of/probe_test.go, which drives the stubs in testdata/probe/;
  # the suite trigger matches none of them. The fixture reads this regex off
  # the line below and fails when a file in its TRIGGER_PROBES list is missing
  # from it.
  fixture_gate '^tools/onboarding-factory/internal/probe/|^tools/onboarding-factory/cmd/of/probe(_test)?\.go$|^tools/onboarding-factory/cmd/of/testdata/probe/' \
               "of probe mutation fixture" bash tools/lib/probe-mutations_test.sh
  # agent-preflight-mutations_test.sh (#2234): it mutates the rig's
  # agent-preflight.sh and judges its rows by agent-preflight_test.sh, which
  # sits beside it; the suite trigger matches neither. The fixture reads this
  # regex off the line below and fails when a file in its TRIGGER_PROBES list
  # is missing from it.
  fixture_gate '^tools/onboarding-factory/scripts/lib/agent-preflight(_test)?\.sh$' \
               "agent-preflight mutation fixture" bash tools/lib/agent-preflight-mutations_test.sh
  # agent-install-mutations_test.sh (#2230): it mutates the rig's
  # lib/agent-install.sh and is judged by tools/lib/agent-install_test.sh; the
  # suite trigger matches the test but not the library or its CLI. The fixture
  # reads this regex off the line below and fails when a file in its
  # TRIGGER_PROBES list is missing from it.
  fixture_gate '^tools/onboarding-factory/scripts/(lib/)?agent-install\.sh$|^tools/lib/agent-install_test\.sh$' \
               "agent-install mutation fixture" bash tools/lib/agent-install-mutations_test.sh

  # Attest mode asks first: an uncovered gate gets no plan, no printed list
  # and no row of its own, which the plan would otherwise append for a SKIP or
  # a NOT RUN. A host that covers it attests every suite: go-test is never
  # judged covered without it (tools/lib/local-preflight-verify.sh), since a
  # same-repo PR's CI skips the suites this gate runs.
  if ! attest_skips "tools/lib mutation suites"; then
    tools_skip_log_open
    if mutation_suites_plan_bounded; then
      run_gate "tools/lib mutation suites" mutation_suites_run
    fi
    tools_skip_log_close
  fi

  # Its own SKIP row, after both tools gates' rows, so the table never shows a
  # PASS for files nobody graded — the same split the swift group makes for
  # its test half. Only a gate that ran can have written to the log
  # (tools_skip_log_close collected it), and the plan above for the suites it
  # skipped for want of XCTest; a scope SKIP leaves it empty.
  if [[ -n "$SHELL_LIB_SELF_SKIPS" ]]; then
    self_skip_count=$(grep -c . <<<"$SHELL_LIB_SELF_SKIPS")
    echo
    echo "$SEPARATOR"
    echo "  tools/lib fixtures that skipped themselves  — SKIP ($self_skip_count: they could not run here)"
    echo "$SEPARATOR"
    while IFS=$'\t' read -r self_skip_file self_skip_reason; do
      echo "  $self_skip_file — $self_skip_reason"
    done <<<"$SHELL_LIB_SELF_SKIPS"
    NAMES+=("tools/lib fixtures that skipped themselves"); RESULTS+=("SKIP")
  fi
fi

# ---- linux group (mirrors linux.yml, opt-in: --linux or --only linux) ---
linux_parity() {
  command -v docker >/dev/null 2>&1 || { echo "docker not found — install Docker or skip this gate"; return 1; }
  local plat tag
  plat="${PLATFORMS:-linux/amd64}"
  tag="irrlicht-linux-preflight:${plat//[,\/]/-}"
  docker buildx build --platform "$plat" --load -f tools/linux-replay.Dockerfile -t "$tag" . || return 1
  docker run --rm --platform "$plat" "$tag" \
    bash -c "cd /src/core && go build ./... && go test ./... -race -count=1 && cd /src && tools/replay-fixtures.sh"
}

if [[ "$RUN_LINUX" == 1 ]]; then
  CURRENT_GROUP=linux
  run_gate "linux parity (build + go test ./... -race + replay-fixtures)" linux_parity
fi

echo
echo "$SEPARATOR"
echo "  summary"
echo "$SEPARATOR"
if [[ ${#NAMES[@]} -eq 0 ]]; then
  # Belt to the --only braces above: a run that recorded no gate at all is not
  # a pass, whatever selected it down to nothing.
  echo "  (no gates ran — refusing to report a green run that checked nothing)"
  exit 2
fi
for i in "${!NAMES[@]}"; do
  printf "  %-58s %s\n" "${NAMES[$i]}" "${RESULTS[$i]}"
done

# The cached gates, once (#2238): CACHED is a pass, but it is a pass from an
# earlier run, so the summary says how many of its rows did not run now.
cached_count=0
for i in "${!NAMES[@]}"; do
  [[ "${RESULTS[$i]}" == CACHED ]] && cached_count=$((cached_count + 1))
done
if [[ $cached_count -gt 0 ]]; then
  echo
  echo "  $cached_count gate(s) CACHED: their exact inputs already passed (the pass ledger,"
  echo "  ${GATE_LEDGER_FILE#"$GATE_LEDGER_ROOT"/}), so they were not run again. That counts as a pass;"
  echo "  tools/preflight.sh --no-cache runs them anyway."
fi

# Name the unfinished gates once more, after the table (#1570). The table is
# the first thing scrolled past; the sentence that decides whether to push is
# the last thing printed. SKIP is deliberately absent from this list — "this
# diff cannot break it" is a finished answer, where TIMEOUT and NOT RUN are the
# absence of one.
# The mutation-suite gate is left out, and named in its own note below: under
# any budget it starts only the suites the ledger can answer, so a larger one
# is not what finishes it (#2237).
unfinished=()
mutation_unfinished=""
for i in "${!NAMES[@]}"; do
  case "${RESULTS[$i]}" in
    TIMEOUT|"NOT RUN")
      if [[ "${NAMES[$i]}" == "tools/lib mutation suites" ]]; then
        mutation_unfinished=${RESULTS[$i]}
      else
        unfinished+=("${NAMES[$i]} (${RESULTS[$i]})")
      fi ;;
  esac
done
if [[ ${#unfinished[@]} -gt 0 ]]; then
  echo
  echo "  ${#unfinished[@]} gate(s) did not finish inside the ${BUDGET_TOTAL_SECONDS}s budget:"
  printf '    - %s\n' "${unfinished[@]}"
  echo "  They are NOT passes. Run them unbounded before pushing, or push with a"
  echo "  larger budget:  PREPUSH_BUDGET=1800 git push"
fi

# A larger budget does not help the mutation-suite gate (#2237): under any
# budget it starts only suites the ledger can answer.
if [[ -n "$MUTATION_CHUNK_CMDS" ]]; then
  echo
  echo "  tools/lib mutation suites was NOT RUN, and no budget changes that: under"
  echo "  --budget it starts no suite without a passing record. Run, each as its own"
  echo "  foreground call, then push again:"
  sed -n 's/^./    &/p' <<<"$MUTATION_CHUNK_CMDS"
  if [[ "$ATTEST" != 1 ]]; then
    echo "  or run them inside the hook, unbounded:  PREPUSH_BUDGET=0 git push"
  fi
elif [[ -n "$mutation_unfinished" && "$ATTEST" == 1 ]]; then
  echo
  echo "  tools/lib mutation suites was $mutation_unfinished: the budget ran out before it"
  echo "  knew which suites have an attested pass. To get the calls for the rest:"
  echo "    tools/preflight.sh $RERUN_HINT tools --budget 540"
elif [[ -n "$mutation_unfinished" ]]; then
  echo
  echo "  tools/lib mutation suites was $mutation_unfinished: the budget ran out before it"
  echo "  knew which suites to run. A larger budget finishes it only if every selected"
  echo "  suite already has a passing record. To get its --chunk calls, each one"
  echo "  foreground call:  tools/preflight.sh --changed --only tools --budget 540"
  echo "  or run them inside the hook, unbounded:  PREPUSH_BUDGET=0 git push"
fi

# Unlike a scope SKIP, the no-XCTest one is not "this diff cannot break it": the
# diff CAN break the suite, this host just cannot run it. That is not a reason
# to refuse the push (the maintainer's call, see the swift group), but it is a
# reason to say once more, after the table, where the answer will come from.
if [[ "$SWIFT_TEST_SKIPPED_NO_XCTEST" == 1 ]]; then
  echo
  echo "  macOS Swift test was SKIPPED for want of XCTest, not because this diff"
  echo "  cannot break it. Wait for the PR's macos-swift.yml check before calling"
  echo "  the Swift side green."
fi

# The tools-gate counterpart of the note above: a file that skipped itself was
# not graded here, which is not the same as "this diff cannot break it". Each
# line carries the file's own reason — for a Swift mutation fixture, no XCTest
# on this host and the CI step that grades it instead.
if [[ -n "$SHELL_LIB_SELF_SKIPS" ]]; then
  echo
  echo "  $(grep -c . <<<"$SHELL_LIB_SELF_SKIPS") tools/lib fixture(s) SKIPPED THEMSELVES, not because this diff cannot"
  echo "  break them — they could not run here:"
  while IFS=$'\t' read -r self_skip_file self_skip_reason; do
    echo "    - $self_skip_file: $self_skip_reason"
  done <<<"$SHELL_LIB_SELF_SKIPS"
  echo "  Wait for the PR's test.yml check before calling them green."
fi

# ---- attest mode: the closing check and the post (#2239) -------------------
if [[ "$ATTEST" == 1 ]]; then
  echo
  echo "$SEPARATOR"
  echo "  attest — host $ATTEST_HOST"
  echo "$SEPARATOR"
  # What a gate leaves behind is part of what it did, and the attestation
  # vouches for a commit: a tree changed by the run, or a moved HEAD, fails it.
  if ! attest_dirty=$(git status --porcelain) || [[ -n "$attest_dirty" ]]; then
    echo "  The worktree is not clean after the gates ran (or git status failed):"
    printf '%s\n' "$attest_dirty" | sed 's/^/    /'
    overall=1
  fi
  if [[ "$(git rev-parse --verify -q 'HEAD^{commit}')" != "$ATTEST_HEAD" ]]; then
    echo "  HEAD moved while the gates ran; they ran on $ATTEST_HEAD."
    overall=1
  fi
  if [[ -s "$ATTEST_SELF_SKIPS" ]]; then
    echo "  Files skipped themselves inside a covered gate — a self-skip is never a pass:"
    sed 's/^/    /' "$ATTEST_SELF_SKIPS"
    overall=1
  fi
  if [[ "$POST" == 1 ]]; then
    attest_scope=full
    [[ "$CHANGED" == 1 ]] && attest_scope=changed
    if ! ATTEST_RESULTS=$(mktemp "${TMPDIR:-/tmp}/preflight-attest-results.XXXXXX"); then
      echo "  Cannot create the results table — NOT POSTED."
      overall=1
    else
      for i in "${!NAMES[@]}"; do
        printf '%s\t%s\n' "${NAMES[$i]}" "${RESULTS[$i]}"
      done >"$ATTEST_RESULTS"
      if local_preflight_post "$ROOT_DIR" "$ATTEST_RESULTS" "$attest_scope" "$ATTEST_SELF_SKIPS" "$ATTEST_HEAD"; then
        echo "  Posted $LOCAL_PREFLIGHT_CONTEXT on $ATTEST_HEAD."
      else
        overall=1
      fi
    fi
  else
    echo "  Not posted: no --post. Once every chunk is green and the branch is pushed:"
    echo "    tools/preflight.sh --attest --post"
  fi
  attest_cleanup
fi

exit "$overall"
