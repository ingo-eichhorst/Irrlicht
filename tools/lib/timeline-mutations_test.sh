#!/usr/bin/env bash
# timeline-mutations_test.sh — the committed mutation fixtures for `of
# timeline`'s fail-loud rules (#2224).
#
# WHY THIS FILE EXISTS. `of timeline` merges a run bundle's evidence into one
# time-sorted view, and its whole value rests on one promise: nothing is left
# out silently. A lane that is missing, a line with no time, a source that
# cannot be read — each is named in the header, never dropped. Those are checks
# with no "before the fix" to run red (the verb is new), so per AGENTS.md and
# docs/testing-philosophy.md each one earns its place by being seen to fail
# when the thing it protects is broken. One row per breakage, because one
# combined mutation could go red while any single rule was unguarded:
#
#   1. AN ABSENT LANE IS DROPPED FROM THE HEADER. A bundle from a daemon
#      without #2222's trace would then print six lanes, and a reader could not
#      tell "no decision happened" from "the decision trace was never there".
#   2. AN UNTIMED LINE IS NOT COUNTED. A line with no time would vanish from
#      the header's tally: the view would look complete while missing it.
#   3. AN UNREADABLE DIRECTORY READS AS EMPTY. filepath.Glob drops I/O errors,
#      which is why the lane reader lists directories itself; a lane it could
#      not read would print as "absent (file not in bundle)".
#   4. AN UNKNOWN --session IS ACCEPTED. A typo would print only the entries
#      that carry no session, which reads as "that session did nothing".
#   5. A DIRECTORY WITH NO LANE SOURCE IS ACCEPTED. Seven "absent" lines and
#      exit 0 would read as a run that did nothing, not as the wrong directory.
#   6. EQUAL TIMESTAMPS SORT IN ANOTHER LANE ORDER. This row guards the lock
#      test TestEqualTimestampsKeepTheFixedLaneOrder, which passes by
#      construction: it shows the lock can see a wrong order at all.
#   7. AN EMPTY SOURCE READS AS UNTIMED. "untimed" claims lines that carry no
#      time; an empty daemon.log (the live check on 2026-12-17 got one) has
#      none, and is present with no entries.
#   8. TIES ARE NOT BROKEN BY LANE AT ALL. Load appends lanes in Lanes order
#      before its stable sort, so row 6's lock stays green when the tie-break
#      is removed outright (the review of PR #2249 ran that mutation: every
#      test green). Only a direct sortEntries call with the lanes reversed
#      sees it, and this row shows that test can.
#   9. A LIBRARY CALLER GETS AN INVERTED WINDOW. The CLI refuses --from later
#      than --to before Load runs, so only a direct Load call sees Load's own
#      check; without it another caller gets an empty view.
#  10. A FORMAT WITH NO PER-LINE TIME READS AS EMPTY. aider's .md transcript
#      has no timed lines and no untimed ones; only the typed flag keeps its
#      lane untimed rather than "present, 0 entries, empty".
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale-anchor guard, the no-op replacement refusal, and the byte-for-byte
# restore that never touches git state (worktrees share the parent repo's .git
# dir, so `git checkout --` / `git restore` / `git reset --hard` are banned
# repo-wide).

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"

# A missing tool is a hard failure, not a skip: exiting 0 here would read as a
# PASS to preflight's shell_lib_tests.
need() { command -v "$1" >/dev/null 2>&1 || { echo "FAIL: timeline-mutations — $1 not found" >&2; exit 1; }; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: timeline-mutations — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

# mutate.sh refuses (exit 4) against a dirty tree, because its post-restore
# emptiness check could prove nothing then. A dirty tree must not silently
# pass: it is a hard failure in CI and under MUTATION_FIXTURES_STRICT=1, and a
# loud skip on a developer's dirty worktree.
if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "timeline-mutations: CANNOT RUN — the worktree is dirty, and mutate.sh needs a clean" >&2
  echo "  tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/timeline-mutations_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0
skips=0
LANES="tools/onboarding-factory/internal/timeline/lanes.go"
TIMELINE="tools/onboarding-factory/internal/timeline/timeline.go"
CLI_PKG="./tools/onboarding-factory/cmd/of/"
LIB_PKG="./tools/onboarding-factory/internal/timeline/"

# assert_go_test_goes_red <label> <file> <anchor> <replacement> <pkg> <run-regex> <want-in-output>
#
# Applies one mutation and requires the named Go tests to FAIL under it, and
# to fail for the right reason: a mutation that leaves the tests green means
# the check does not reach what it claims to cover, and one that goes red
# because the package no longer compiles proves nothing about the assertion.
assert_go_test_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" pkg="$5" run="$6" want="$7"
  local out rc

  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c "go test $pkg -run '$run' -count=1 2>&1; echo GO_TEST_RC=\$?" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE anchor means the surrounding text"
    echo "      moved and this fixture needs its anchor updated; it does NOT mean the check is fine."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  if grep -q 'GO_TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the tests stayed GREEN under the mutation, so they do not reach what they"
    echo "      claim to protect."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  if grep -qE '^# |build failed|cannot use|undefined:' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD rather than the check."
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the tests failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | sed 's/^/      | /'
    fails=$((fails + 1))
    return
  fi
  echo "ok  $label"
}

# ── 1. An absent lane is dropped from the header ────────────────────────────
assert_go_test_goes_red \
  "an absent lane is named in the header, never dropped" \
  "$TIMELINE" \
  $'\t\tr.Lanes = append(r.Lanes, rep)\n' \
  $'\t\tif rep.Status != StatusAbsent {\n\t\t\tr.Lanes = append(r.Lanes, rep)\n\t\t}\n' \
  "$CLI_PKG" \
  "TestTimelineReportsAnAbsentDecisionLaneAndStillPrintsTheRest" \
  "the header does not name the decision lane as absent"

# ── 2. An untimed line is not counted ───────────────────────────────────────
assert_go_test_goes_red \
  "a line with no time is counted as untimed" \
  "$LANES" \
  $'\tcase lineUntimed:\n\t\ts.Untimed++\n' \
  $'\tcase lineUntimed:\n' \
  "$CLI_PKG" \
  "TestTimelineMergesTheBundleIntoOneTimeSortedView" \
  "timeline differs from bundle.timeline.golden"

# ── 3. An unreadable directory reads as empty ───────────────────────────────
# The test behind this row skips under root, which reads a mode-000 directory;
# its mutation would then stay green for want of a subject, not of a guard.
if [[ "$(id -u)" == "0" ]]; then
  echo "SKIP: an unreadable directory is reported, not read as absent — running as root"
  skips=$((skips + 1))
else
  assert_go_test_goes_red \
    "an unreadable directory is reported, not read as absent" \
    "$LANES" \
    $'\tif err != nil {\n\t\treturn nil, err\n\t}\n\tnames := make(' \
    $'\tif err != nil {\n\t\treturn nil, nil\n\t}\n\tnames := make(' \
    "$LIB_PKG" \
    "TestAnUnreadableSourceIsReportedNotTreatedAsAbsent" \
    "want unreadable with the permission error"
fi

# ── 4. An unknown --session is accepted ─────────────────────────────────────
assert_go_test_goes_red \
  "a --session no lane names is refused" \
  "$TIMELINE" \
  $'\t\treturn "", fmt.Errorf("session %q appears in no lane", want)' \
  $'\t\treturn want, nil' \
  "$CLI_PKG" \
  "TestTimelineRefusesASessionNoLaneNames" \
  "unknown session: exit 0"

# ── 5. A directory with no lane source is accepted ──────────────────────────
assert_go_test_goes_red \
  "a directory with no lane source is refused" \
  "$TIMELINE" \
  $'\tif allAbsent(r.Lanes) {' \
  $'\tif allAbsent(r.Lanes) && len(r.Lanes) == 0 {' \
  "$CLI_PKG" \
  "TestTimelineRefusesADirectoryWithNoLaneSource" \
  "naming no lane source"

# ── 6. Equal timestamps sort in another lane order ──────────────────────────
assert_go_test_goes_red \
  "equal timestamps keep the fixed lane order (guards the lock)" \
  "$TIMELINE" \
  $'\t\treturn rank[a.Lane] - rank[b.Lane]' \
  $'\t\treturn rank[b.Lane] - rank[a.Lane]' \
  "$LIB_PKG" \
  "TestEqualTimestampsKeepTheFixedLaneOrder" \
  "lane order at one millisecond"

# ── 7. An empty source reads as untimed ─────────────────────────────────────
assert_go_test_goes_red \
  "an empty source is present with no entries, not untimed" \
  "$LANES" \
  $'\tcase len(lr.sources) > 0:\n\t\trep.Status = StatusPresent' \
  $'\tcase len(lr.sources) > 0:\n\t\trep.Status = StatusUntimed' \
  "$LIB_PKG" \
  "TestAnEmptySourceIsPresentWithNoEntries" \
  "want present, 0 entries, noted empty"

# ── 8. Ties are not broken by lane at all ───────────────────────────────────
assert_go_test_goes_red \
  "ties are broken by the fixed lane order, whatever the input order" \
  "$TIMELINE" \
  $'\t\treturn rank[a.Lane] - rank[b.Lane]' \
  $'\t\treturn 0' \
  "$LIB_PKG" \
  "TestSortEntriesOrdersTiesByLaneWhateverTheInputOrder" \
  "sorted as"

# ── 9. A library caller gets an inverted window ────────────────────────────
assert_go_test_goes_red \
  "Load refuses an inverted window, not only the CLI" \
  "$TIMELINE" \
  $'\tif err := opts.Filter.Validate(); err != nil {' \
  $'\tif err := opts.Filter.Validate(); err != nil && false {' \
  "$LIB_PKG" \
  "TestLoadRefusesAnInvertedWindow" \
  "want ErrInvertedWindow"

# ── 10. A format with no per-line time reads as empty ──────────────────────
assert_go_test_goes_red \
  "a transcript format with no per-line time is untimed, not empty" \
  "tools/onboarding-factory/internal/timeline/transcript.go" \
  $', wholeFileUntimed: true}' \
  $'}' \
  "$LIB_PKG" \
  "TestASourceWithNoTimedLineIsUntimedNotAbsent" \
  "transcript: status"

if (( skips > 0 )) && [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
  echo "FAIL: timeline-mutations — $skips row(s) skipped, which CI/strict mode treats as a failure"
  exit 1
fi
if (( fails > 0 )); then
  echo "FAIL: timeline-mutations — $fails row(s) did not go red as they should"
  exit 1
fi
echo "timeline-mutations: ALL PASS"
