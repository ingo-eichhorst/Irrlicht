#!/usr/bin/env bash
# atomic-promote_test.sh — unit tests for atomic-promote.sh. Plain bash (no
# framework), matching the style of classify-failure_test.sh. Run directly or via
# scripts/smoke-test.sh.
#
# The real validator is `go run ./cmd/expected-validate`, which is far too slow
# and too repo-coupled for a unit test, so atomic_promote takes the validator as
# an injected function and these tests pass fakes.
#
# Why this exists (#1333, finding B2). promote-recording.sh used to mkdir the
# FINAL recording dir, copy into it, and only then validate — printing
# "the recording is in place but the validator is unhappy" and exit 3 with the
# bad recording already committed to the tree. Recovering meant a manual
# `rm -rf` of the promoted directory before re-promoting (hit on
# 2-8_autonomous-loop-iteration-limit). `of validate` doesn't catch the leftover
# either: it gates recording COMPLETENESS (events, manifest, transcript, golden),
# never the manifest's pass rate, so a partially-passing recording sits in the
# tree looking complete.

set -uo pipefail   # NOT -e: assertions capture non-zero return codes

DIR="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=atomic-promote.sh
source "$DIR/atomic-promote.sh"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fails=0
pass() { local label="$1"; echo "  PASS: $label"; return 0; }
fail() { local label="$1" expected="$2" got="$3"; echo "  FAIL: $label — expected [$expected] got [$got]"; fails=$((fails + 1)); return 0; }
assert_eq() {
  local label="$1" expected="$2" got="$3"
  [[ "$got" == "$expected" ]] && pass "$label" || fail "$label" "$expected" "$got"
  return 0
}

# --- injected fakes ------------------------------------------------------
populate_ok()   { printf 'events\n' > "$1/events.jsonl"; printf 'transcript\n' > "$1/transcript.jsonl"; return 0; }
populate_fails() { return 1; }
validate_pass() { echo "4/4 phases"; return 0; }
validate_fail() { echo "3/4 phases"; return 1; }
# $VALIDATE_FAILED_SENTINEL (declared in atomic-promote.sh, sourced above) is
# validate_recording()'s own sentinel (promote-recording.sh) for "never
# reached a single phase" — see the "must not override an UNGRADEABLE file"
# test block below.
validate_ungradeable() { echo "$VALIDATE_FAILED_SENTINEL"; return 1; }

# Count leftover scratch dirs so a "cleaned up on failure" claim is checked, not
# assumed — a stranded .promote-tmp would be the same class of bug.
scratch_count() { find "$1" -maxdepth 1 -name '.promote-tmp*' | wc -l | tr -d ' '; }

new_cell() {
  local d="$TMP/$1"
  mkdir -p "$d/recordings"
  case "${2:-}" in
    with-spec)                 printf '{"schema_version":1}\n' > "$d/expected.jsonl" ;;
    with-known-failing)        printf '{"schema_version":1,"known_failing":true}\n' > "$d/expected.jsonl" ;;
    # Non-boolean known_failing (#1967 QA finding): a JSON STRING/number/null
    # that LOOKS like a boolean must never satisfy the bypass check — see the
    # test block below.
    with-known-failing-string) printf '{"schema_version":1,"known_failing":"true"}\n' > "$d/expected.jsonl" ;;
    with-known-failing-number) printf '{"schema_version":1,"known_failing":1}\n' > "$d/expected.jsonl" ;;
    with-known-failing-null)   printf '{"schema_version":1,"known_failing":null}\n' > "$d/expected.jsonl" ;;
    # A VALID known_failing:true meta line (line 1) with a syntactically
    # broken phase (line 2) — #1967 QA's second finding. atomic_promote's own
    # head -n1 read only ever sees line 1, which is perfectly valid here; the
    # REAL validator (expected-validate) reads the WHOLE file and would
    # hard-error on line 2 before grading a single phase. See the test block
    # below, which fakes exactly that outcome via validate_ungradeable.
    with-known-failing-corrupt-phase)
      printf '{"schema_version":1,"known_failing":true}\n{"phase":"foo" bad}\n' > "$d/expected.jsonl" ;;
    *) ;; # none named: a cell without expected.jsonl
  esac
  echo "$d"
}

echo "== happy path: validated, then moved into place =="
cell="$(new_cell happy with-spec)"
out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_pass)"
rc=$?
assert_eq "returns 0" "0" "$rc"
assert_eq "echoes the validator summary" "4/4 phases" "$out"
[[ -f "$cell/recordings/2026-01-01-00-00-00_irrlichd-x/events.jsonl" ]] \
  && pass "recording is in place" || fail "recording is in place" "events.jsonl" "missing"
assert_eq "no scratch dir left" "0" "$(scratch_count "$cell")"

echo "== validation fails: NOTHING is written (this is B2) =="
cell="$(new_cell reject with-spec)"
out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_fail)"
rc=$?
assert_eq "returns 3" "3" "$rc"
assert_eq "still reports the pass rate" "3/4 phases" "$out"
[[ -e "$cell/recordings/2026-01-01-00-00-00_irrlichd-x" ]] \
  && fail "no recording left behind" "absent" "present" || pass "no recording left behind"
assert_eq "no scratch dir left" "0" "$(scratch_count "$cell")"

echo "== validation fails but the cell declares known_failing:true: promoted anyway (#1967) =="
# The skill's own Step 3 documents this: a sub-100% pass for a cell MEANT to
# end known_failing still commits (real captured data, not a broken run).
# Before #1967 the gate refused this unconditionally, forcing a
# trim/promote/restore workaround — hit 6+ times across the muse onboarding.
cell="$(new_cell knownfailing with-known-failing)"
out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_fail)"
rc=$?
assert_eq "returns 2 (promoted despite failing validation)" "2" "$rc"
assert_eq "still echoes the real (failing) pass rate" "3/4 phases" "$out"
[[ -f "$cell/recordings/2026-01-01-00-00-00_irrlichd-x/events.jsonl" ]] \
  && pass "recording IS in place (deliberate known_failing exception)" \
  || fail "recording IS in place" "events.jsonl" "missing"
assert_eq "no scratch dir left" "0" "$(scratch_count "$cell")"

echo "== every phase passes but the cell declares known_failing:true: refused, nothing written =="
# tools/replay-fixtures.sh fails the build on exactly this pair ("PASS (was
# known_failing — drop the flag ...)"), because the flag covers the state phases
# only. Promoted without a word, it surfaces after the commit.
cell="$(new_cell staleflag with-known-failing)"
out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_pass)"
rc=$?
assert_eq "flagged and passing: returns 4" "4" "$rc"
assert_eq "flagged and passing: still reports the pass rate" "4/4 phases" "$out"
[[ -e "$cell/recordings/2026-01-01-00-00-00_irrlichd-x" ]] \
  && fail "flagged and passing: no recording left behind" "absent" "present" \
  || pass "flagged and passing: no recording left behind"
assert_eq "flagged and passing: no scratch dir left" "0" "$(scratch_count "$cell")"

echo "== the same pair is kept, with a note, when the caller says no gate grades it =="
cell="$(new_cell staleflag-ungated with-known-failing)"
err="$TMP/staleflag-ungated.err"
atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_pass keep-passing-flagged >/dev/null 2>"$err"
rc=$?
assert_eq "kept: returns 0" "0" "$rc"
[[ -f "$cell/recordings/2026-01-01-00-00-00_irrlichd-x/events.jsonl" ]] \
  && pass "kept: recording is in place" || fail "kept: recording is in place" "events.jsonl" "missing"
grep -q 'known_failing' "$err" \
  && pass "kept: stderr names known_failing" || fail "kept: stderr names known_failing" "a note" "$(cat "$err")"

echo "== known_failing must be an actual JSON boolean — a same-shaped string/number/null still refuses (#1967 QA) =="
# `jq -r '.known_failing // false'` compared against the bash string "true"
# strips JSON quoting, so a JSON STRING "true" reads identically to the JSON
# BOOLEAN true. The Go validator's ExpectedMeta.KnownFailing is a real `bool`
# and hard-errors on a string/number/null in that field BEFORE grading a
# single phase — so a bash-side check that accepted any of these would
# promote a completely UNGRADED recording (rc=2, candidate committed,
# expected_pass_rate stamped EMPTY): the exact #1333 hole this file exists to
# close, reopened one type away. Each variant here must refuse exactly like
# an absent/false flag — same assertions as the "validation fails: NOTHING is
# written" B2 case above, just for a value that LOOKS true and isn't one.
for variant in with-known-failing-string with-known-failing-number with-known-failing-null; do
  cell="$(new_cell "nonbool-$variant" "$variant")"
  out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_fail)"
  rc=$?
  assert_eq "$variant: returns 3 (non-boolean known_failing must not bypass)" "3" "$rc"
  [[ -e "$cell/recordings/2026-01-01-00-00-00_irrlichd-x" ]] \
    && fail "$variant: no recording left behind" "absent" "present" \
    || pass "$variant: no recording left behind"
  assert_eq "$variant: no scratch dir left" "0" "$(scratch_count "$cell")"
done

echo "== known_failing must not override an UNGRADEABLE file — 'validate-failed' means the validator never reached a phase (#1967 QA) =="
# The gate's own head -n1 read only ever sees the META line. A cell can carry
# a perfectly valid known_failing:true on line 1 and a syntactically broken
# phase on line 2 — QA's live repro: expected-validate on that shape prints
# `error: load expected.jsonl: line 2: phase: invalid character 't' after
# object key:value pair`, exits 2, and never grades a single phase.
# validate_recording() (promote-recording.sh) turns that into the
# "validate-failed" sentinel. known_failing licenses "graded, and some
# phases failed" — never "could not be graded at all" — so a validate_fn
# reporting exactly that sentinel must refuse (rc=3, nothing written)
# regardless of what head -n1 sees on line 1, exactly like an absent spec.
cell="$(new_cell knownfailing-corrupt with-known-failing-corrupt-phase)"
out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_ungradeable)"
rc=$?
assert_eq "ungradeable file: returns 3 (known_failing must not override the sentinel)" "3" "$rc"
assert_eq "ungradeable file: still echoes the sentinel" "$VALIDATE_FAILED_SENTINEL" "$out"
[[ -e "$cell/recordings/2026-01-01-00-00-00_irrlichd-x" ]] \
  && fail "ungradeable file: no recording left behind" "absent" "present" \
  || pass "ungradeable file: no recording left behind"
assert_eq "ungradeable file: no scratch dir left" "0" "$(scratch_count "$cell")"

echo "== a failed promote must not damage the PREVIOUS good recording =="
cell="$(new_cell keepold with-spec)"
mkdir -p "$cell/recordings/2025-12-31-00-00-00_irrlichd-old"
printf 'good\n' > "$cell/recordings/2025-12-31-00-00-00_irrlichd-old/events.jsonl"
atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_fail >/dev/null
assert_eq "the old recording survives" "good" "$(cat "$cell/recordings/2025-12-31-00-00-00_irrlichd-old/events.jsonl")"

echo "== no expected.jsonl: promotes without validating =="
cell="$(new_cell nospec)"
atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_fail >/dev/null
rc=$?
assert_eq "returns 0 (validator never consulted)" "0" "$rc"
[[ -f "$cell/recordings/2026-01-01-00-00-00_irrlichd-x/events.jsonl" ]] \
  && pass "recording is in place" || fail "recording is in place" "events.jsonl" "missing"

echo "== populate fails: nothing written, nothing stranded =="
cell="$(new_cell popfail with-spec)"
atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_fails validate_pass >/dev/null
rc=$?
assert_eq "returns 1" "1" "$rc"
[[ -e "$cell/recordings/2026-01-01-00-00-00_irrlichd-x" ]] \
  && fail "no recording left behind" "absent" "present" || pass "no recording left behind"
assert_eq "no scratch dir left" "0" "$(scratch_count "$cell")"

echo "== the validator sees the candidate under its own cell dir =="
# expected-validate takes <cell-dir> <recording-name> and resolves
# <cell-dir>/recordings/<name>, so the candidate must be reachable that way
# BEFORE it is moved into the real cell.
cell="$(new_cell reachable with-spec)"
validate_checks_layout() {
  local cd="$1" name="$2"
  [[ -f "$cd/expected.jsonl" ]]              || { echo "no spec"; return 1; }
  [[ -f "$cd/recordings/$name/events.jsonl" ]] || { echo "no candidate"; return 1; }
  echo "4/4 phases"; return 0
}
out="$(atomic_promote "$cell" "2026-01-01-00-00-00_irrlichd-x" populate_ok validate_checks_layout)"
assert_eq "validator resolved spec + candidate" "4/4 phases" "$out"

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "atomic-promote_test: ALL PASS"
else
  echo "atomic-promote_test: $fails FAILED" >&2
  exit 1
fi
