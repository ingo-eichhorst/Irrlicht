#!/usr/bin/env bash
# changed-files.sh — the shared definition of "what this branch changed", plus
# the per-scanner predicates that decide whether a given Go module or web tree
# is in scope for that change.
#
# It exists so the pre-push hook's two layers of scoping cannot drift apart.
# tools/preflight.sh decides *whether* to run the security gate from the
# changed set; tools/security-scan.sh then decides *which* Go modules and web
# trees inside that gate to scan. If those two answers came from two
# hand-rolled diffs they could disagree about what "changed" means — the same
# class of mismatch issue #1213 is about.
#
# This file is sourced, not executed: it defines functions and returns.
#
#   . "$SCRIPT_DIR/lib/changed-files.sh"
#   CHANGED_FILES=$(changed_files_vs_origin_main)
#   go_module_touched core "$CHANGED_FILES" && ...
#
# Every function here is pure string handling over a caller-supplied set (only
# changed_files_vs_origin_main touches git), so tools/lib/changed-files_test.sh
# can exercise the scoping rules without running a scanner.

# changed_files_vs_origin_main — everything this branch touches relative to
# origin/main: committed since the merge base, unstaged, staged, and untracked
# (excluding anything gitignored). Emits newline-separated repo-relative paths,
# sorted and de-duplicated. Uncommitted work counts because a pre-push run
# should reflect the tree in front of you, not only what is already committed.
#
# The untracked line is #1591's half. `git diff` cannot see a file that was
# never added, and `--cached` only catches it once it is staged — so a brand
# new file selected NO gates while this function's doc said uncommitted work
# counted. That is harmless for the pre-push hook (a file has to be committed
# to be pushed) and wrong for a manual `tools/preflight.sh --changed`, where
# the gates covering a newly written script were silently skipped. A gate
# skipped because a file was invisible is this repo's most-repeated failure
# shape, so this is fixed rather than documented away.
#
# Returns non-zero when no baseline can be established — origin/main never
# fetched, a shallow clone, unrelated histories. That case has to be an error
# rather than an empty set, because an empty set is byte-for-byte what "this
# branch changed nothing" looks like, and it scopes every gate down to a skip:
# a fully green pre-push run that checked nothing. A scoped run against an
# unknown baseline is not a run. Callers are expected to abort.
#
# `git merge-base` already fails under exactly those conditions, so its exit
# status is the check — no separate rev-parse probe needed.
changed_files_vs_origin_main() {
  local base
  if ! base=$(git merge-base origin/main HEAD 2>/dev/null); then
    echo "cannot resolve a merge base with origin/main — scoping to a diff against an unknown baseline would skip every gate. Run 'git fetch origin main'." >&2
    return 1
  fi
  # LC_ALL=C so the order is byte-wise and identical everywhere. No consumer
  # depends on the order today (they all grep or glob the set), but a set whose
  # order changes with the caller's locale is a trap for anyone who later
  # diffs, caches or golden-files it — and it already bit this repo once, as a
  # macOS-green / Linux-CI-red assertion in changed-files_test.sh.
  #
  # core.quotePath=false: git otherwise prints a non-ASCII path in quotes with
  # octal escapes, which matches no `^dir/` trigger and no `dir/` prefix.
  # (A name holding a quote, a backslash or a control character stays quoted.)
  {
    git -c core.quotePath=false diff --name-only "$base" HEAD
    git -c core.quotePath=false diff --name-only HEAD
    git -c core.quotePath=false diff --name-only --cached
    # --full-name and the `:/` pathspec are both load-bearing, and the naive
    # spelling would look right forever: a bare `git ls-files --others` lists
    # only what is under the CALLER'S cwd and prints it cwd-relative, while the
    # three `git diff` lines above are repo-root-relative over the whole repo
    # regardless of cwd. Called from the repo root — which is where preflight
    # and the pre-push hook call it — the two spellings agree exactly. Measured
    # from tools/ with an untracked core/new.go and tools/new.sh: the bare form
    # emits `new.sh` alone, this one emits both, root-relative.
    git -c core.quotePath=false ls-files --others --exclude-standard --full-name -- :/
  } 2>/dev/null | LC_ALL=C sort -u
}

# go_module_touched <module-dir> <changed-files> — true when the changed set
# contains something govulncheck/gosec actually read for this module: a Go
# source file, or the module graph (go.mod/go.sum).
#
# Matching the scanner's own inputs rather than "any path under the module" is
# what keeps the nested tree honest: tools/onboarding-factory/internal/viewer/web
# lives *inside* the tools/onboarding-factory module, so a lockfile-only change
# there must not drag in a full Go vulnerability scan.
go_module_touched() {
  local mod="$1" changed="$2" file
  while IFS= read -r file; do
    # `*` spans `/` in a case pattern, so "$mod"/*.go means a Go file at any
    # depth under the module.
    case "$file" in
      "$mod"/*.go | "$mod"/go.mod | "$mod"/go.sum) return 0 ;;
      # Anything else is not an input this module's scanners read — keep
      # looking; the loop falls through to `return 1` once the set is drained.
      *) ;;
    esac
  done <<<"$changed"
  return 1
}

# web_tree_touched <tree-dir> <changed-files> — true when the changed set
# contains what `npm audit` actually reads for this tree: its manifest or its
# lockfile. A diff that changes neither cannot alter the resolved dependency
# graph, so it cannot introduce (or clear) an advisory there.
web_tree_touched() {
  local tree="$1" changed="$2" file
  while IFS= read -r file; do
    case "$file" in
      "$tree"/package.json | "$tree"/package-lock.json) return 0 ;;
      # Not a manifest or lockfile of this tree — `npm audit` never reads it,
      # so it cannot put the tree in scope. Keep looking.
      *) ;;
    esac
  done <<<"$changed"
  return 1
}
