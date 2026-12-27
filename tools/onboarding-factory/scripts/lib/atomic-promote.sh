#!/usr/bin/env bash
# atomic-promote.sh — build a recording, validate it, and only THEN put it in the
# tree.
#
# Sourced by tools/promote-recording.sh.
#
# Why (#1333, finding B2). promote-recording.sh used to `mkdir -p` the FINAL
# recordings/<name>/ dir, copy into it, and only afterwards run
# expected-validate — so a spec violation printed "the recording is in place but
# the validator is unhappy", exited 3, and left the bad recording committed to
# the tree. Recovery was a manual `rm -rf` before re-promoting (hit on
# 2-8_autonomous-loop-iteration-limit, which promoted at 3/4 before the spec was
# corrected). `of validate` won't catch the leftover either — it gates recording
# COMPLETENESS (events, manifest, transcript, golden), never the manifest's pass
# rate, so a partially-passing recording sits in the tree looking complete.
#
# The candidate is staged inside a scratch dir shaped like a cell:
#
#   <cell>/.promote-tmp.<pid>/expected.jsonl
#   <cell>/.promote-tmp.<pid>/recordings/<name>/…
#
# because expected-validate's contract is `<cell-dir> <recording-name>` — it
# resolves <cell-dir>/recordings/<name>, so the candidate has to be reachable
# that way before it is real. The scratch dir is a sibling of the target (same
# filesystem), so the final `mv` is a rename, not a copy. It is dot-prefixed so
# `recordings/*/` globs and Go's NewestRecordingDir can never see a candidate.
#
# atomic_promote <cell_dir> <rec_name> <populate_fn> [<validate_fn> [keep-passing-flagged]]
#   populate_fn <dir>             fills the candidate recording dir; non-zero aborts
#   validate_fn <cell_dir> <name> echoes a summary; non-zero rejects the
#                                  candidate. A summary of EXACTLY
#                                  $VALIDATE_FAILED_SENTINEL additionally means
#                                  "never reached a single phase" — see the
#                                  known_failing exception below, which
#                                  refuses on that value unconditionally.
#   keep-passing-flagged          promote, with a note on stderr, what return 4
#                                  below refuses
#
# Echoes the validator's summary on stdout (the caller stamps it into
# manifest.json) for EVERY outcome that reaches the validator — a rejected or
# known-failing-promoted recording still has a pass rate worth reporting.
#
# known_failing exception (#1967). A candidate that fails validation is
# normally refused outright (see B2 above). But a cell whose OWN committed
# expected.jsonl meta line already declares known_failing to the JSON
# BOOLEAN `true` is meant to end at a sub-100% pass rate — record/SKILL.md
# Step 3 documents this: the recording is real captured data, not a broken
# run, so it still commits. Before this exception, agents hit the gate's
# blanket refusal here 6+ times (muse onboarding alone: 5 separate cells) and
# worked around it by trimming expected.jsonl to only the passing phases,
# promoting, then restoring the full spec — the same detour the pre-existing
# aider/2-15_shell-escape-command cell shows signs of. The flag is read
# straight from <cell_dir>/expected.jsonl — never a caller-supplied bypass
# flag, which could disagree with what is actually committed.
#
# What this ACTUALLY guarantees (both must hold, checked in this order):
#   1. the validator ran to completion and reported a real graded summary —
#      never the $VALIDATE_FAILED_SENTINEL literal, which means it never
#      reached a single phase. Checked FIRST, before known_failing is even
#      consulted (see "why validate-failed comes first" below).
#   2. AND <cell_dir>/expected.jsonl's own meta line declares known_failing
#      to the JSON BOOLEAN true — never a same-looking non-boolean (see "type-
#      strict boolean" below).
# A cell NOT marked known_failing, or whose validator could not grade it at
# all, keeps the original blanket refusal: see atomic-promote_test.sh's
# "validation fails" case (the lock) and its "must not override an
# UNGRADEABLE file" case, plus atomic-promote-mutations_test.sh, which breaks
# both discriminations in turn and confirms each is actually caught.
#
# Why validate-failed comes first (#1967 QA, second finding). This gate's own
# known_failing read is `head -n1 <cell_dir>/expected.jsonl` — a CHEAP
# meta-line lookup, deliberately not a second full parse of the file. The
# REAL validator reads the WHOLE file. A cell can carry a perfectly valid
# known_failing:true on line 1 and a syntactically broken phase on line 2 —
# head -n1 never sees line 2. QA's live repro on that exact shape:
# expected-validate prints `error: load expected.jsonl: line 2: phase:
# invalid character 't' after object key:value pair`, exits 2, and grades
# nothing; without this ordering the gate promoted the ENTIRELY UNGRADED
# candidate anyway (rc=2, committed, expected_pass_rate stamped with the
# sentinel text itself rather than a real rate) — reproduced end to end.
# known_failing licenses "graded, and some phases failed", never "could not
# be graded at all", so a validate_fn reporting exactly
# $VALIDATE_FAILED_SENTINEL refuses UNCONDITIONALLY before head -n1 is even
# consulted (AGENTS.md: a validator that cannot parse its input checks MORE,
# never less).
#
# Type-strict boolean (#1967 QA, first finding). The known_failing check
# itself MUST be a type-strict boolean equality (`jq -e '.known_failing ==
# true'`), never a raw-string comparison against `"true"`. QA on the first
# version of this fix found that `jq -r '.known_failing // false' == "true"`
# strips JSON quoting, so a JSON STRING "true" reads identically to the JSON
# BOOLEAN true — while the Go validator's ExpectedMeta.KnownFailing is a
# `bool` and hard-errors on a string in that field (json: cannot unmarshal
# string into Go struct field ExpectedMeta.known_failing of type bool) before
# grading a single phase. Under the string-comparison version, that exact
# document reproduced the #1333 hole this whole file exists to close: rc=2,
# candidate committed, expected_pass_rate stamped EMPTY. jq's `==` is
# type-strict (a JSON string is never `==` a JSON boolean), so the fixed
# check fails safe on a string, a number, null, or an object — see
# atomic-promote_test.sh's "non-boolean known_failing" cases.
#
# known_failing with every phase passing is refused too. The flag covers the
# state phases only (expected-validate grades nothing else), so
# tools/replay-fixtures.sh fails the build on such a cell: "PASS (was
# known_failing — drop the flag from expected.jsonl)". Promoting it without a
# word left that to be found after the commit. The gate grades the newest
# cli-local recording and CI runs no other profile, so a caller promoting for
# another profile passes keep-passing-flagged: there the flag can be right for
# the CLI's recording while this one passes.
#
# Returns: 0 promoted · 1 populate/move failed · 2 promoted despite failing
# validation (expected.jsonl declares known_failing:true AND the validator
# actually graded it) · 3 rejected by the validator · 4 refused: known_failing
# is declared and every phase passes. On a 1, 3 or 4 return nothing is added to
# <cell_dir> and no scratch remains. A 2 return promotes exactly like 0 (the caller still gets the failing summary as the pass rate
# to stamp into manifest.json) — callers MUST print something distinct for 2
# so a deliberate known-failing promote never reads the same as a clean pass.

# The literal a validate_fn returns to mean "never reached a single phase" —
# promote-recording.sh's validate_recording() is the one real producer of
# this value today; atomic_promote is the one consumer, below. Named once so
# both sides read the same constant instead of two independently-typed
# copies of the same string silently drifting apart.
readonly VALIDATE_FAILED_SENTINEL="validate-failed"

# declares_known_failing <cell_dir> — the cell's own meta line says so. This MUST
# be `jq -e '... == true'` (type-strict equality on jq's exit status), never
# `jq -r` compared against the bash string "true": a JSON STRING "true" satisfies
# that just as well as the JSON boolean, and only the boolean is what the Go
# validator's ExpectedMeta.KnownFailing bool field accepts. An unreadable or
# missing jq, a malformed line and any non-boolean value all read as false. After
# a failed validation false is the strict answer. After a passed one it is the
# lenient one, but the validator has then parsed the same line itself.
declares_known_failing() {
  head -n1 "$1/expected.jsonl" | jq -e '.known_failing == true' >/dev/null 2>&1
}

atomic_promote() {
  local cell_dir="$1" rec_name="$2" populate_fn="$3" validate_fn="${4:-}" passing_flagged="${5:-}"
  local scratch candidate final summary
  # promote_rc carries the known_failing exception (#1967) through to the
  # final return: the branch below sets it to 2 and falls through to the SAME
  # mv logic a clean pass uses, rather than returning early like the ordinary
  # rejection does. `local promote_rc=0` — not a bare `local promote_rc` — so
  # an interrupt between here and the branch below still returns 0, not an
  # unset/empty value, if the RETURN trap's cleanup were ever reached without
  # the variable being assigned.
  local promote_rc=0
  final="$cell_dir/recordings/$rec_name"
  scratch="$cell_dir/.promote-tmp.$$"
  candidate="$scratch/recordings/$rec_name"

  # The scratch dir holds a full copy of the candidate and lives INSIDE the
  # committed tree, so an interrupt during validation (which shells out to
  # `go run`, i.e. a compile) would otherwise strand it — and `record`'s next
  # documented step is `git add <cell-dir>/`, a directory add that takes
  # dotfiles. The RETURN trap covers every exit from here on, including the
  # caller's Ctrl-C, and .gitignore carries `.promote-tmp*` as the belt.
  trap 'rm -rf "$scratch"' RETURN

  rm -rf "$scratch"
  mkdir -p "$candidate" || return 1

  if ! "$populate_fn" "$candidate"; then
    return 1
  fi

  if [[ -n "$validate_fn" && -f "$cell_dir/expected.jsonl" ]]; then
    cp "$cell_dir/expected.jsonl" "$scratch/expected.jsonl"
    # `if summary=...` rather than `[[ -n ]] && echo` on either branch: an
    # AND-list returns 1 on an empty summary, which under a caller's `set -e`
    # would abort a SUCCESSFUL promote right before the mv.
    if summary="$("$validate_fn" "$scratch" "$rec_name")"; then
      if [[ -n "$summary" ]]; then echo "$summary"; fi
      if declares_known_failing "$cell_dir"; then
        if [[ "$passing_flagged" != "keep-passing-flagged" ]]; then
          return 4
        fi
        echo "atomic_promote: expected.jsonl declares known_failing, but every phase passes; promoted because the caller keeps such a recording" >&2
      fi
    else
      if [[ -n "$summary" ]]; then echo "$summary"; fi
      # #1967 QA (second finding): a validate_fn reporting EXACTLY the
      # $VALIDATE_FAILED_SENTINEL never reached a single phase — see the
      # header comment's "why validate-failed comes first". This MUST be
      # checked BEFORE head -n1, not folded into it: head -n1 only ever sees
      # the meta line and would happily read a valid known_failing:true off
      # line 1 while line 2 is what actually made the validator refuse to
      # grade anything. known_failing licenses "graded, and some phases
      # failed" — never "could not be graded at all" — so this refuses
      # UNCONDITIONALLY, regardless of what the meta line says.
      if [[ "$summary" == "$VALIDATE_FAILED_SENTINEL" ]]; then
        return 3
      fi
      # #1967: known_failing:true is a deliberate, narrow exception to B2 —
      # see the header comment. "Cannot look" and "looked and it wasn't a real
      # boolean" both make declares_known_failing false here, which is the
      # STRICT refusal below, never the lenient bypass. Falls through to the
      # SAME mv logic a clean pass uses (setting promote_rc rather than
      # returning) — a non-known_failing candidate still hits the
      # unconditional `return 3` and never reaches the mv at all.
      if declares_known_failing "$cell_dir"; then
        promote_rc=2
      else
        return 3
      fi
    fi
  fi

  # Never merge into an existing recording: `mv a b` with b present nests it as
  # b/a rather than failing. promote-recording.sh picks a non-colliding name
  # first, so this only fires on a race or a different caller — but the lib
  # advertises atomicity, so it defends itself.
  if [[ -e "$final" ]]; then
    echo "atomic_promote: $final already exists; refusing to merge into it" >&2
    return 1
  fi
  mkdir -p "$cell_dir/recordings"
  if ! mv "$candidate" "$final"; then
    return 1
  fi
  return "$promote_rc"
}
