#!/usr/bin/env bash
# shell-lib-suite.sh — run a directory's `*_test.sh` files so that "every one
# of them passed" and "the loop stopped early" cannot print the same thing
# (#1639).
#
# This file is sourced, not executed:
#
#   . tools/lib/shell-lib-suite.sh
#   rc=0
#   shell_lib_suite_run tools/lib posix-lint_test.sh || rc=$?
#   exit "$rc"
#
# A caller that also needs to hand-run a file OUTSIDE the globbed directory
# (smoke-test.sh's three replaydata/ suites are the reason this exists) goes
# through `shell_lib_suite_exec <file>` instead of a bare `bash "$file"`, so
# that file joins the same run-scoped ledger `shell_lib_suite_run` populates —
# see shell_lib_suite_exec's own header below for why (#1828).
#
# Shell options, both directions, because the convention above depends on them
# and every other library here now says so (#1633, #1635):
#
#   this file  requires nothing of the caller's options and changes none of
#              them. shell_lib_suite_run RETURNS its verdict — 0, 1 or 2 —
#              whether or not `-e` is set, and runs every file it found
#              regardless of what any of them did.
#   the caller must keep `$?` reachable if it wants to distinguish the three.
#              Under `-e` a bare non-zero return aborts the caller on that
#              line, which is fine when the call is the step's last statement
#              but loses the code otherwise — write `|| rc=$?` (#1629).
#
# ---------------------------------------------------------------------------
# Why this exists
#
# There were two implementations of this loop and they disagreed about the one
# thing that matters. `.github/workflows/test.yml`'s step was:
#
#     for t in tools/lib/*_test.sh; do
#       case "$t" in */posix-lint_test.sh) continue ;; esac
#       echo "== $t =="
#       bash "$t"
#     done
#
# with no `|| rc=1`. That file declares no `shell:` and no `defaults:`, so the
# step runs under GitHub's documented default for such a step, `bash -e {0}` —
# errexit ONLY, no pipefail (measured off run 31960152598's own step header;
# `bash --noprofile --norc -eo pipefail` is what `shell: bash` gives, and this
# comment claimed it until #1650). The FIRST failing file aborted the step,
# which `-e` alone is enough to do; every later file in glob
# order never ran, and NOTHING in the log said so — the output simply ended
# after that file's own `== header ==`. Measured, three fixtures with the first
# and the last failing: only the first one's header and body appear, and the
# step exits 1. A failure in `changed-files_test.sh` (first alphabetically)
# therefore hid the other eight, one round trip each.
#
# `tools/preflight.sh`'s `shell_lib_tests` — the local mirror of that same
# step — did the opposite (`bash "$t" || rc=1`) and ran all of them. So CI and
# the pre-push hook judged the same corpus by two implementations that could,
# and did, disagree. This is the one implementation both now call, for the
# reason `.github/workflows/macos-swift.yml` gives for sharing
# `tools/lib/swift-suite.sh`: "CI and the pre-push hook judge a run by the same
# rules rather than by two implementations that can disagree."
#
# The two callers still differ in SCOPE, deliberately: test.yml skips
# `posix-lint_test.sh`, which needs a static bashism linter the macos image
# does not ship (linux.yml runs it, and the gate it tests, for that reason).
# That difference is now an ARGUMENT rather than a second loop — and a skip
# naming a file that does not exist is a hard refusal (below), so it cannot
# silently stop matching the way a `case` pattern in a duplicated loop could.
#
# ---------------------------------------------------------------------------
# The empty-corpus refusal is not defensive noise
#
# Both old spellings got this wrong, in opposite directions, and both were
# measured rather than reasoned about:
#
#   test.yml's      `for t in dir/*_test.sh` with nullglob OFF (bash's default,
#                   and neither GitHub's `-e` nor `shell: bash`'s added
#                   `-o pipefail` changes it) iterates
#                   ONCE with the literal unexpanded pattern, so the step died
#                   with `bash: dir/*_test.sh: No such file or directory` and
#                   exit 127 — non-zero, but reading as a missing file rather
#                   than as "the corpus this gate exists to run is empty".
#   preflight's     `[[ -e "$t" ]] || continue` filtered that literal out and
#                   returned 0. A corpus that vanished passed SILENTLY, which
#                   is AGENTS.md's "absence of a finding and inability to look
#                   must never produce the same output" in its purest form.
#
# So finding nothing is a named refusal here, and the `[ -e ]` filter is kept
# so the answer is the same whether or not the caller has `nullglob` set.
#
# ---------------------------------------------------------------------------
# Exit statuses
#
#   0  every file that ran passed
#   1  at least one file FAILED — and every other file still ran, which is the
#      whole point
#   2  the run could not be judged at all: no directory, no corpus, a skip that
#      matches nothing, a census that does not add up, or the same file asked
#      to run twice in this process (#1828 — see shell_lib_suite_exec below).
#      Distinct from 1 because "nine tests, one red" and "nothing was checked"
#      are different answers, and 2 is also what makes this function drivable
#      by shell-lib-errexit_test.sh, whose recipes need a status a bare
#      errexit abort (always 1) cannot forge.
#
#   3  INCOMPLETE: no file failed, but the time limit (below) left files that
#      were never started. Not a pass. Run the same command again: with the
#      pass ledger on and a strict run, every file this call passed comes
#      back CACHED and the next call starts where this one stopped. Only a
#      caller that set SHELL_LIB_SUITE_LIMIT can get it; a failure outranks it
#      (1), so "one red, some unstarted" still reads as a failure.
#
#   A file that SKIPPED ITSELF (below) is neither: it is not counted as ran or
#   as failed, the census names it, and on its own it leaves the status at 0.
#
# ---------------------------------------------------------------------------
# The self-skip status (follow-up to #2202)
#
# A test file that cannot run on THIS host at all — not "found nothing", but
# "could not look" — exits SHELL_LIB_SUITE_SKIP_STATUS after writing one line
# saying why into the file named by $SHELL_LIB_SUITE_SKIP_NOTE, which
# shell_lib_suite_exec hands every file it runs. The runner then reports it as
# SKIPPED ITSELF, with that reason, in its own census column; never as a pass.
# The one user today is swift_mutation_skip_without_xctest
# (tools/lib/swift-mutation-assert.sh): a Swift mutation fixture on a Mac with
# the Command Line Tools and no XCTest.framework.
#
# The status and the note travel TOGETHER, and the status alone is not enough.
# 77 is the automake test-driver's SKIP code, which is why it was picked, but
# it is still just a number a test file can exit with by accident — the same
# shared-channel problem SHELL_LIB_SUITE_EXEC_REFUSED below was introduced for
# (#1828: a test file's own `exit 2` read as a refusal). So 77 with an empty
# note is a FAILURE, named as such: a skip that cannot say why reads exactly
# like a crash that happened to exit 77.
#
# When $SHELL_LIB_SUITE_SKIP_LOG names a file, every self-skip is also appended
# there as `<basename><TAB><reason>`. That is how tools/preflight.sh's tools
# gate learns which files were not graded: under --budget the gate runs in a
# background subshell, so no variable set in here reaches the summary table.
# A failure to append is a FAILURE of that file rather than a silent omission,
# for the same reason.
SHELL_LIB_SUITE_SKIP_STATUS=77

# ---------------------------------------------------------------------------
# The time limit: a resumable run
#
# Off unless the caller sets SHELL_LIB_SUITE_LIMIT, a whole number of seconds
# this call may take, counted from the moment shell_lib_suite_run starts.
# tools/preflight.sh sets it from what is left of --budget; test.yml and
# smoke-test.sh do not, so CI runs every file. With a limit, a file that has to
# RUN (not one that is skipped by name or CACHED) is started only while at
# least SHELL_LIB_SUITE_FILE_BOUND seconds (default 300) are left. The first
# file that does not fit, and every file after it, is DEFERRED: printed, not
# keyed, not run, counted in the census, and the run returns 3 instead of 0.
#
# Why a bound per file and not "stop at the limit": the alternative is to be
# killed in the middle of a file by the caller's budget, which is the TIMEOUT
# this exists to replace. On the Factory host on 2026-12-21 the suite was 147
# files, one half of it took 1811 s, and single mutation suites took 4 to 4.5
# minutes, so a 300 s bound holds each of them (docs/ci-gates.md, "A resumable
# tools/lib run"). A deferred file is the finished answer "not started, start
# here next"; a killed one is no answer.
#
# Why it resumes: every file that passes a strict run is recorded in the pass
# ledger as soon as it finishes (above), so the next call with the same inputs
# reports it CACHED and reaches the first deferred file at once. Without the
# ledger, or in a lax run, nothing is recorded and the next call starts over;
# the closing lines say so instead of promising a resume.
#
# Both variables are EMPTIED for the files this runner executes (see
# shell_lib_suite_exec), for the same reason SHELL_LIB_SUITE_SKIP_LOG is: a
# test file that drives a runner of its own must not inherit the caller's
# limit.
SHELL_LIB_SUITE_INCOMPLETE_STATUS=3
SHELL_LIB_SUITE_DEFAULT_FILE_BOUND=300

# The glob is a variable so the census message can name it, not so callers can
# change it — nothing passes one, and `*_test.sh` is the convention every
# caller and every test file in tools/lib/ already follows.
SHELL_LIB_SUITE_GLOB='*_test.sh'

# ---------------------------------------------------------------------------
# The once-per-process ledger (#1828)
#
# PR #1827's own defect: `shell_lib_suite_run "$SCRIPT_DIR/lib"` already runs
# every file the glob finds, and a few lines below that call smoke-test.sh
# used to carry hand-written `bash "$SCRIPT_DIR/lib/<name>_test.sh" || rc=1`
# lines for two of the SAME files — re-added after #1803's cleanup removed
# them once already. Both suites ran twice for a full PR cycle: two
# `shell-lib-suite:` census lines, two `ALL PASS`, and nothing in the log said
# "this file already ran" — a reviewer caught it by counting PASS lines by
# hand. `shell_lib_suite_run` already refuses an empty corpus, a skip that
# matches nothing, and a census that does not add up; none of those catch a
# file that runs a second time as a SEPARATE statement outside the loop, so
# this ledger is what does.
#
# It is a plain `\n`-delimited string, not an associative array, for the same
# reason the skip list a few lines below is one: this file is sourced under
# whatever bash the caller has, and `declare -A` needs bash 4+, which macOS's
# stock /bin/bash (3.2.57) is not — the same constraint tools/lib/gate-budget.sh's
# header states, and every caller of THIS file runs under that shell at least
# once (test.yml's step declaring no `shell:`, and any developer's
# `tools/preflight.sh`).
#
# It lives at FILE scope, not inside a function, so it is run-scoped rather
# than call-scoped: it survives across multiple `shell_lib_suite_run` calls
# and hand `shell_lib_suite_exec` calls in the same process, which is exactly
# the shape smoke-test.sh needs — one globbed suite under lib/, plus three
# hand-run files that live outside it and must never be flagged as duplicates
# of one another or of anything the glob found.
SHELL_LIB_SUITE_LEDGER=$'\n'

# Whether the LAST shell_lib_suite_exec call refused structurally, as opposed
# to running a file that then failed. It exists because exit status alone
# cannot carry both answers: exec returns what `bash "$file"` returned, and a
# test file is free to exit 2 itself. Reading 2 as "the ledger refused" made a
# single such file abort the whole run before its census line — a truncated
# run that reads exactly like a clean one, which is the defect this file was
# written to remove. The flag is set ONLY on the refusal paths, so the caller
# asks the right question instead of inferring it from a shared number.
SHELL_LIB_SUITE_EXEC_REFUSED=0

# The first line the LAST shell_lib_suite_exec call's file wrote into its
# $SHELL_LIB_SUITE_SKIP_NOTE, or empty. Read only when that file exited
# SHELL_LIB_SUITE_SKIP_STATUS; any other status leaves it empty.
SHELL_LIB_SUITE_EXEC_SKIP_REASON=""

# shell_lib_suite_exec <file> — run ONE test file, recording it into the
# process-wide ledger above and refusing a second execution of the same
# (canonicalized) file rather than silently running it twice. Returns what
# `bash "$file"` returns (0 or non-zero) on a first run, or 2 on a structural
# refusal (an empty name, a path that cannot be canonicalized, or a repeat) —
# the same "2 means this could not be judged, not that it failed" convention
# `shell_lib_suite_run` uses.
#
# `shell_lib_suite_run`'s own loop calls this for every file it globs, so a
# file discovered by the glob and ALSO hand-run a few lines below the call
# (#1827's exact shape) is caught the moment the hand-run line executes —
# whether that line comes before or after the `shell_lib_suite_run` call in
# the caller's script, since the ledger does not care about order, only about
# whether a canonical path has been seen before in this process.
#
# Canonicalization is done HERE, inline, rather than through a separate
# helper: `$SCRIPT_DIR/lib/x_test.sh` and `$SCRIPT_DIR/../scripts/lib/x_test.sh`
# must compare equal in the ledger above, and doing that needs an absolute,
# symlink-resolved path — deliberately NOT `realpath` or `readlink -f`, since
# the stock macOS `/bin/readlink` has no `-f`, `realpath` is not guaranteed to
# be on PATH, and a canonicalizer that refuses on a bare macOS box would make
# the ledger unusable on the exact machine most of this file's own header
# incidents were measured on. `cd … && pwd -P` resolves symlinks and relative
# components using nothing but a builtin and a POSIX utility.
#
# A path whose DIRECTORY cannot be entered (renamed, never existed, a typo)
# is refused rather than answered with the un-resolved string: two different
# spellings of a directory that does not exist would canonicalize to two
# different bogus strings and the ledger would never catch the duplicate it
# exists to catch. Per AGENTS.md — a verification mechanism must fail loudly
# when it cannot run — silently falling back here would be indistinguishable
# from "this file never ran before", which is the one answer that must never
# be given by mistake.
shell_lib_suite_exec() {
  local file="${1:-}" raw_dir dir base canon note st
  SHELL_LIB_SUITE_EXEC_REFUSED=0
  SHELL_LIB_SUITE_EXEC_SKIP_REASON=""
  if [ -z "$file" ]; then
    SHELL_LIB_SUITE_EXEC_REFUSED=1
    printf 'shell-lib-suite: refusing — exec was asked to run an empty file name.\n' >&2
    return 2
  fi
  raw_dir=$(dirname "$file")
  base=${file##*/}
  if ! dir=$(cd "$raw_dir" 2>/dev/null && pwd -P); then
    printf 'shell-lib-suite: refusing — %s could not be canonicalized: %s does not exist or cannot be entered, so the ledger cannot tell whether this file already ran.\n' \
      "$file" "$raw_dir" >&2
    SHELL_LIB_SUITE_EXEC_REFUSED=1
    return 2
  fi
  canon="$dir/$base"
  case "$SHELL_LIB_SUITE_LEDGER" in
    *$'\n'"$canon"$'\n'*)
      printf 'shell-lib-suite: refusing — %s already ran once in this process (resolved to %s). A file run twice and a file run once must not both read as one clean pass — the second run means a duplicate was re-added somewhere, not that there is a second data point.\n' \
        "$file" "$canon" >&2
      SHELL_LIB_SUITE_EXEC_REFUSED=1
      return 2
      ;;
  esac
  # The note file for the self-skip status (header). Created before the ledger
  # records the file, so a refusal here leaves the file runnable later: it was
  # never run, and the ledger must not claim it was.
  if ! note=$(mktemp "${TMPDIR:-/tmp}/shell-lib-suite-note.XXXXXX"); then
    printf 'shell-lib-suite: refusing — could not create the skip-note file for %s, so a self-skip could not be told from a crash.\n' \
      "$file" >&2
    SHELL_LIB_SUITE_EXEC_REFUSED=1
    return 2
  fi
  SHELL_LIB_SUITE_LEDGER="$SHELL_LIB_SUITE_LEDGER$canon"$'\n'
  # `|| st=$?`, not a bare statement: the call is no longer the function's last
  # line, so under a caller's `-e` a failing file would otherwise abort here and
  # leave the note behind. The status itself is unchanged either way.
  #
  # SHELL_LIB_SUITE_SKIP_LOG is EMPTIED for the child: it belongs to whoever
  # called this runner. A caller can pass it through the environment —
  # tools/preflight.sh exports it in attest mode (#2239), so the runner inside
  # smoke-test.sh reports to the attestation, and shell-lib-self-skip_test.sh's
  # run_suite does too — and a child test file might drive the runner over a
  # scratch corpus of its own and append its deliberate self-skips to the
  # caller's ledger.
  # The time limit's two variables are emptied the same way (see "The time
  # limit" above): a child's own runner is unbounded unless it sets one. They
  # sit on a line of their own so the SKIP_LOG/SKIP_NOTE line below stays
  # what swift-fixture-xctest-skip-mutations_test.sh's row 8 anchors on.
  st=0
  SHELL_LIB_SUITE_LIMIT="" SHELL_LIB_SUITE_FILE_BOUND="" \
  SHELL_LIB_SUITE_SKIP_LOG="" SHELL_LIB_SUITE_SKIP_NOTE="$note" bash "$file" || st=$?
  if [ "$st" -eq "$SHELL_LIB_SUITE_SKIP_STATUS" ] && [ -s "$note" ]; then
    SHELL_LIB_SUITE_EXEC_SKIP_REASON=$(sed -n '1p' "$note")
  fi
  rm -f "$note"
  return "$st"
}

# ---------------------------------------------------------------------------
# The per-file pass ledger (#2238)
#
# Off unless the caller sets SHELL_LIB_SUITE_CACHE (tools/preflight.sh does,
# as a plain shell variable; test.yml and smoke-test.sh do not, so CI runs
# every file). `on`: a file whose exact inputs passed a strict run before is
# not run, and prints `== <file> == CACHED <hash> (passed <timestamp>)`;
# `record` (--no-cache): every file runs. In both, a file that exits 0 in a
# strict run is recorded, as soon as it finishes, so a run killed by a budget
# keeps what it already passed. A file that FAILED, skipped itself (77) or was
# refused is never recorded. The key and the input set are
# tools/lib/gate-ledger.sh's gate_ledger_suite_key, which the caller must have
# sourced and opened; without it every file runs and the census says so.
#
# CACHED files get their own census column, shown only when non-zero, and
# the census still has to add up.

# _shell_lib_suite_cache_lookup <file> — 0 when <file> is CACHED (the line to
# print is in GATE_LEDGER_SUITE_HIT). Keys the file either way, so a pass can
# be recorded after it runs.
_shell_lib_suite_cache_lookup() {
  case "${SHELL_LIB_SUITE_CACHE:-}" in
    on) gate_ledger_suite_lookup "$1" ;;
    record)
      gate_ledger_suite_key "$1" || :
      return 1 ;;
    *) return 1 ;;
  esac
}

# shell_lib_suite_run <dir> [skip-basename ...]
shell_lib_suite_run() {
  local dir="${1:-}"
  if [ $# -gt 0 ]; then shift; fi

  if [ -z "$dir" ]; then
    printf 'shell-lib-suite: refusing — no directory was named.\n' >&2
    return 2
  fi
  if [ ! -d "$dir" ]; then
    printf 'shell-lib-suite: refusing — %s is not a directory, so the corpus could not be read.\n' "$dir" >&2
    return 2
  fi

  # `[ -e ]` rather than a bare glob expansion: with nullglob OFF (the default,
  # and what both of GitHub's invocations — `bash -e` for a step declaring
  # nothing, `bash --noprofile --norc -e -o pipefail` for `shell: bash` — run
  # with) an empty
  # directory yields the literal pattern, and with nullglob ON it yields
  # nothing. Both land on `found == 0` below, so the refusal does not depend on
  # a shell option the caller may or may not have set.
  local files=() f
  for f in "$dir"/$SHELL_LIB_SUITE_GLOB; do
    if [ -e "$f" ]; then files+=("$f"); fi
  done

  local found=${#files[@]}
  if [ "$found" -eq 0 ]; then
    printf 'shell-lib-suite: refusing — no %s files under %s. A corpus that vanished and a corpus that passed must not print the same thing.\n' \
      "$SHELL_LIB_SUITE_GLOB" "$dir" >&2
    return 2
  fi

  # The skip list, validated BEFORE anything runs. A skip that names no file is
  # a hard refusal rather than a no-op: the one thing a by-name exclusion must
  # never do is silently stop excluding — or silently stop being needed —
  # because from the log both look exactly like a clean run.
  local skiplist=$'\n' skip base matched
  for skip in ${1+"$@"}; do
    case "$skip" in
      '')
        printf 'shell-lib-suite: refusing — an empty skip name was passed.\n' >&2
        return 2 ;;
      */*)
        printf 'shell-lib-suite: refusing — the skip %s is a path; name a bare file name so the match is unambiguous.\n' "$skip" >&2
        return 2 ;;
    esac
    matched=0
    for f in "${files[@]}"; do
      if [ "${f##*/}" = "$skip" ]; then matched=1; fi
    done
    if [ "$matched" -eq 0 ]; then
      printf 'shell-lib-suite: refusing — the skip list names %s, which matches no file under %s. Either it was renamed or it is gone; a skip that stopped matching is indistinguishable from a clean run.\n' \
        "$skip" "$dir" >&2
      return 2
    fi
    skiplist="$skiplist$skip"$'\n'
  done

  # The time limit, validated before anything runs, like the skip list: a
  # limit that silently is not one lets the caller's budget kill a file
  # mid-run, the outcome it was set to prevent.
  local limit="${SHELL_LIB_SUITE_LIMIT:-}" bound="${SHELL_LIB_SUITE_FILE_BOUND:-$SHELL_LIB_SUITE_DEFAULT_FILE_BOUND}"
  local started=$SECONDS deferring=0 deferred=0 first_deferred="" left
  # A leading zero is refused too: bash arithmetic reads `08` as a bad octal
  # number and `010` as 8.
  case "$limit" in
    '' | 0) ;;
    *[!0-9]* | 0*)
      printf 'shell-lib-suite: refusing — SHELL_LIB_SUITE_LIMIT must be a whole number of seconds, got %s.\n' "$limit" >&2
      return 2 ;;
  esac
  case "$bound" in
    '' | *[!0-9]* | 0*)
      printf 'shell-lib-suite: refusing — SHELL_LIB_SUITE_FILE_BOUND must be a whole number of seconds above 0, got %s.\n' "$bound" >&2
      return 2 ;;
  esac

  local rc=0 ran=0 skipped=0 failed=0 failed_names="" skipped_names="" is_skip
  local self_skipped=0 self_skipped_names="" exec_rc is_self_skip cached=0
  if [ -n "${SHELL_LIB_SUITE_CACHE:-}" ]; then
    if ! command -v gate_ledger_suite_key >/dev/null 2>&1; then
      printf 'shell-lib-suite: SHELL_LIB_SUITE_CACHE is set but tools/lib/gate-ledger.sh is not loaded — every file runs and nothing is recorded.\n' >&2
      SHELL_LIB_SUITE_CACHE=""
    elif ! _gate_ledger_strict; then
      printf 'shell-lib-suite: not a strict run, so no pass is recorded (a lax mutation suite on a dirty tree\n'
      printf 'shell-lib-suite: exits 0 without running). MUTATION_FIXTURES_STRICT=1 on a committed tree records them.\n'
    fi
  fi
  for f in "${files[@]}"; do
    base="${f##*/}"
    is_skip=0
    case "$skiplist" in
      *$'\n'"$base"$'\n'*) is_skip=1 ;;
    esac
    if [ "$is_skip" -eq 1 ]; then
      skipped=$((skipped + 1))
      skipped_names="$skipped_names $base"
      printf '== %s == SKIPPED by name\n' "$f"
      continue
    fi
    # Once one file is deferred, every later one is too, without a ledger
    # lookup: a lookup costs a snapshot and a hash (about 0.4 s a file on the
    # Factory host), which is time the limit says is gone, and a later call
    # reaches these files anyway.
    if [ "$deferring" -eq 1 ]; then
      deferred=$((deferred + 1))
      printf '== %s == DEFERRED\n' "$f"
      continue
    fi
    if _shell_lib_suite_cache_lookup "$f"; then
      cached=$((cached + 1))
      printf '== %s == %s\n' "$f" "$GATE_LEDGER_SUITE_HIT"
      continue
    fi
    if [ -n "$limit" ]; then
      left=$((limit - (SECONDS - started)))
      if [ "$left" -lt "$bound" ]; then
        if [ "$left" -lt 0 ]; then left=0; fi
        deferring=1
        deferred=$((deferred + 1))
        first_deferred=$base
        printf '== %s == DEFERRED: %ds left of the %ds limit, under the %ds a file is allowed\n' \
          "$f" "$left" "$limit" "$bound"
        continue
      fi
    fi
    printf '== %s ==\n' "$f"
    # `if shell_lib_suite_exec …` and not a bare call, for the same errexit
    # reason the old `if bash "$f"` comment gave. Going through
    # shell_lib_suite_exec (rather than calling `bash "$f"` here directly) is
    # what makes a hand-run duplicate of THIS file, added anywhere else in the
    # same process, a refusal instead of a silent second pass (#1828).
    is_self_skip=0
    if shell_lib_suite_exec "$f"; then
      # Exit 0 only: a failure, a self-skip and a refusal all land in the else
      # arm and are never recorded.
      if [ -n "${SHELL_LIB_SUITE_CACHE:-}" ]; then
        gate_ledger_suite_record || :
      fi
    else
      # In an `else` arm `$?` is still the condition's status: the file's own.
      exec_rc=$?
      if [ "$SHELL_LIB_SUITE_EXEC_REFUSED" -eq 1 ]; then
        # A structural refusal from the ledger or the canonicalizer, not a
        # test failure — shell_lib_suite_exec already said why, to stderr.
        # Gated on the flag and NOT on exec_rc: a test file may exit 2 on its
        # own, and reading that as a refusal aborted the run before its
        # census (#1828).
        # Returned immediately, before the census: a run that could not be
        # judged does not get to print one, same as the empty-corpus and
        # skip-list refusals above.
        return 2
      fi
      if [ "$exec_rc" -eq "$SHELL_LIB_SUITE_SKIP_STATUS" ]; then
        if [ -z "$SHELL_LIB_SUITE_EXEC_SKIP_REASON" ]; then
          printf 'shell-lib-suite: %s exited %d, the self-skip status, but wrote no reason into $SHELL_LIB_SUITE_SKIP_NOTE — counted as a FAILURE: a skip that cannot say why reads exactly like a crash that happened to exit %d.\n' \
            "$base" "$exec_rc" "$exec_rc" >&2
        elif [ -n "${SHELL_LIB_SUITE_SKIP_LOG:-}" ] &&
             ! printf '%s\t%s\n' "$base" "$SHELL_LIB_SUITE_EXEC_SKIP_REASON" >>"$SHELL_LIB_SUITE_SKIP_LOG"; then
          printf 'shell-lib-suite: %s skipped itself, but the skip could not be recorded in %s — counted as a FAILURE, because a caller reading that file would otherwise report it as graded.\n' \
            "$base" "$SHELL_LIB_SUITE_SKIP_LOG" >&2
        else
          is_self_skip=1
        fi
      fi
      if [ "$is_self_skip" -eq 0 ]; then
        rc=1
        failed=$((failed + 1))
        failed_names="$failed_names $base"
      fi
    fi
    # One counter per file, in every arm: the census below is what notices an
    # arm that forgot to count.
    if [ "$is_self_skip" -eq 1 ]; then
      self_skipped=$((self_skipped + 1))
      self_skipped_names="$self_skipped_names $base"
      printf '== %s == SKIPPED ITSELF: %s\n' "$f" "$SHELL_LIB_SUITE_EXEC_SKIP_REASON"
    else
      ran=$((ran + 1))
    fi
  done

  # The census. Printed on every path that got this far, pass or fail, because
  # a count of what was actually executed is the single line that tells a
  # truncated run from a clean one — which is the defect this file exists to
  # remove, and it had no line of its own in either predecessor.
  # The self-skip column is appended only when non-zero, so a run with none
  # prints the census byte-for-byte as before (shell-lib-suite_test.sh and any
  # reader keyed on it). "ran" counts the files that were GRADED; a file that
  # skipped itself was executed but not graded, so it is not in it.
  skipped_names="${skipped_names# }"
  local self_col=""
  if [ "$self_skipped" -gt 0 ]; then
    self_col=", self-skipped $self_skipped (${self_skipped_names# })"
  fi
  if [ "$cached" -gt 0 ]; then
    self_col="$self_col, cached $cached"
  fi
  if [ "$deferred" -gt 0 ]; then
    self_col="$self_col, deferred $deferred (from $first_deferred)"
  fi
  printf 'shell-lib-suite: %s — found %d, skipped %d (%s), ran %d, failed %d%s\n' \
    "$dir" "$found" "$skipped" "${skipped_names:-none}" "$ran" "$failed" "$self_col"
  if [ -n "$failed_names" ]; then
    printf 'shell-lib-suite: FAILED:%s\n' "$failed_names" >&2
  fi
  if [ "$self_skipped" -gt 0 ]; then
    printf 'shell-lib-suite: %d file(s) SKIPPED THEMSELVES and were not graded on this host:%s\n' \
      "$self_skipped" "$self_skipped_names"
  fi
  # What to do about the deferred files, and whether doing it will resume.
  # Whether this call recorded its passes is the test the loop applied: a
  # cache setting that survived the load check above, an open ledger, and a
  # strict run.
  if [ "$deferred" -gt 0 ]; then
    printf 'shell-lib-suite: INCOMPLETE — %d file(s) not started, from %s on: less than the %ds a file is allowed was left of the %ds limit. Not a pass.\n' \
      "$deferred" "$first_deferred" "$bound" "$limit"
    if [ $((ran + self_skipped)) -eq 0 ]; then
      printf 'shell-lib-suite: this call started no file at all, so running it again stops at %s again. Give it more time, or lower SHELL_LIB_SUITE_FILE_BOUND.\n' \
        "$first_deferred"
    elif [ -n "${SHELL_LIB_SUITE_CACHE:-}" ] && [ "${GATE_LEDGER_STATE:-}" = on ] && _gate_ledger_strict; then
      printf 'shell-lib-suite: run the same command again: what this call passed comes back CACHED, and the next call starts at %s.\n' \
        "$first_deferred"
    else
      printf 'shell-lib-suite: nothing this call passed was recorded (no pass ledger, or not a strict run), so running it again starts over. MUTATION_FIXTURES_STRICT=1 on a committed tree records the passes.\n'
    fi
  fi

  # ...and the census has to add up. This cannot catch an abort — an aborted
  # run never reaches this line at all, and that case is held instead by
  # shell-lib-errexit_test.sh, which drives this function under a caller's `-e`
  # and grades what it returns. What it DOES catch is the next edit to the loop
  # above: a `continue`, a `break` or an early `return` that skips a file
  # without counting it, which is exactly the shape of the defect being fixed.
  if [ $((ran + skipped + self_skipped + cached + deferred)) -ne "$found" ]; then
    # The cached and deferred terms only when there is one, so a run with no
    # ledger and no limit prints the refusal exactly as before
    # (shell-lib-suite_test.sh pins it).
    local cached_term=""
    if [ "$cached" -gt 0 ]; then cached_term=" + $cached cached"; fi
    if [ "$deferred" -gt 0 ]; then cached_term="$cached_term + $deferred deferred"; fi
    printf 'shell-lib-suite: refusing — the census does not add up: %d ran + %d skipped + %d self-skipped%s != %d found. The loop did not reach every file it discovered.\n' \
      "$ran" "$skipped" "$self_skipped" "$cached_term" "$found" >&2
    return 2
  fi
  # A failure outranks INCOMPLETE: "one red, some unstarted" is a red run.
  if [ "$rc" -eq 0 ] && [ "$deferred" -gt 0 ]; then
    return "$SHELL_LIB_SUITE_INCOMPLETE_STATUS"
  fi
  return "$rc"
}
