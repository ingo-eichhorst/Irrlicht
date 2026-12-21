#!/usr/bin/env bash
# ledger-mutations_test.sh — committed mutation fixture for #2227: the hold
# record (shard.ParseHold, checked by `of validate` and `of cell write`) and
# the onboarding ledger (`of ledger`, tools/onboarding-factory/cmd/of/ledger*.go).
#
# WHY THIS FILE EXISTS. The ledger is a derived count and the hold check is a
# schema rule, so both are additions with no "before the fix" for most of
# their behaviour. Each mutation below breaks one thing a test claims to
# protect, and requires that test to go red with its own message:
#
#   1. `of validate` skips the hold check   → a hold with no reason validates
#      (the triage's first mutation);
#   2. a missing bundle root reads as 0 runs → the fail-loud rule is gone
#      (the triage's second mutation);
#   3. the retry boundary is ignored        → every run after a cell's first
#      counts as a retry, even before its last promoted recording;
#   4. no run is joined to its recording    → a promoted run reads as STAGED;
#   5. an unreadable bundle is dropped      → a broken bundle shrinks the
#      counts in silence;
#   6. multi-adapter bundles are not filtered by cross_adapter → another
#      agent's run counts as this one's;
#   7. a run that joins no cell is not reported as unmatched;
#   8. a run of another execution profile is counted;
#   9. `of cell write` skips the hold check → a hold with no reason is written;
#  10. "settled" narrowed to observed       → the cells the capability model
#      settles drop out of the ledger, and it disagrees with the core column;
#  11. a never-recorded cell's retries dropped → a held cell that was never
#      promoted reads as 0 retries however often it was run;
#  12. an undated recording not counted      → a recording with no readable
#      recording_started_at vanishes from the report;
#  13. the join compares at full precision   → a recording that started in a
#      run's last second (ended_at is written to the second) joins nothing;
#  14. the not-explained count inverted      → the headline number is wrong;
#  15. holds not grouped by reason           → each held cell is its own group;
#  16. a duplicate hold key accepted         → the last value silently wins;
#  17. a multi manifest naming no adapter dropped → a broken _multi bundle
#      shrinks every agent's counts in silence;
#  18. hold keys matched in any case         → {"REASON": ...} is accepted;
#  19. the top-level "hold" key matched in any case → "Hold" passes
#      `of validate` while jq and Python see no hold;
#  20. a repeated top-level "hold" accepted  → the last one silently wins;
#  21. one recording promotes every run it is inside → promoted exceeds the
#      cell's committed recordings when runs overlap;
#  22. an unreadable cell kept in "settled"  → the capability model's stand-in
#      for it counts as settled;
#  23. a bundle with no manifest read as broken → a run in progress is listed
#      as UNREADABLE.
#  24. the UNREADABLE line claims "not settled" whatever the scenario → a
#      cell the model's stand-in still counts is said not to count;
#  25. the UNREADABLE line claims `of validate` rejects any such cell → a
#      metadata.json that cannot be read is said to fail validation, and
#      does not.
#
# Mutations 11–15 guard tests that pass on the code they protect (they were
# added after the #2251 review); 16 and 17 guard red-first tests, whose base
# failures the PR body cites. 18 guards a red-first test of c86092de1 (the
# review of the 41bb7e502..5fb201242 delta re-ran it against 41bb7e502's
# hold.go). 19–23 guard tests that were seen red at 0579936a7, before the
# fixes for that review; the PR body quotes those failures. 24 and 25 guard
# TestLedgerUnreadableLineClaimsOnlyWhatHolds, seen red at a908f26bd (the
# #2251 r2 review's finding 2).
#
# tools/mutate.sh owns the mechanics this file must not re-improvise: the
# stale/ambiguous-anchor guards, and the byte-for-byte restore that never
# touches git state. Modeled on segment-layout-mutations_test.sh.

set -uo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$DIR/../.." && pwd)"
MUTATE_SH="$REPO_ROOT/tools/mutate.sh"
NAME="ledger-mutations"

need() {
  local tool="$1"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "FAIL: $NAME — $tool not found" >&2
    exit 1
  fi
  return 0
}
quote_output() { sed 's/^/      | /'; return 0; }
need go
need git

if [[ ! -x "$MUTATE_SH" ]]; then
  echo "FAIL: $NAME — $MUTATE_SH is missing or not executable" >&2
  exit 1
fi

if [[ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]]; then
  echo "$NAME: CANNOT RUN — the worktree is dirty, and mutate.sh needs a" >&2
  echo "  clean tree for its post-restore check to mean anything. Commit or clean up, then:" >&2
  echo "    bash tools/lib/$NAME""_test.sh" >&2
  if [[ -n "${CI:-}" || -n "${MUTATION_FIXTURES_STRICT:-}" ]]; then
    echo "  (failing rather than skipping: CI/strict mode, where a skip is indistinguishable" >&2
    echo "   from a pass and this gate is the only thing re-running these mutations)" >&2
    exit 1
  fi
  echo "  (skipped locally; set MUTATION_FIXTURES_STRICT=1 to make this a failure)" >&2
  exit 0
fi

fails=0

# assert_goes_red <label> <file> <anchor> <replacement> <want> <test-argv…>
#
# Applies one mutation, runs the test command, and requires it to FAIL with
# <want> in its output — the assertion naming the guard, not a build or
# syntax error.
assert_goes_red() {
  local label="$1" file="$2" anchor="$3" replacement="$4" want="$5"
  shift 5
  local out rc
  out="$(cd "$REPO_ROOT" && "$MUTATE_SH" "$file" "$anchor" "$replacement" \
    bash -c '"$@" 2>&1; echo TEST_RC=$?' _ "$@" 2>&1)"
  rc=$?

  if [[ $rc -ne 0 ]]; then
    echo "FAIL: $label — mutate.sh refused (exit $rc). A STALE or ambiguous anchor means the"
    echo "      guard's source moved and this fixture needs updating — it does NOT mean the"
    echo "      guard is fine."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if grep -q 'TEST_RC=0' <<<"$out"; then
    echo "FAIL: $label — the test stayed GREEN under the mutation, so the guard does not reach"
    echo "      what it claims to protect."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if grep -qE '^# |build failed|cannot use|undefined:|syntax error|unexpected EOF|declared and not used|^panic: ' <<<"$out"; then
    echo "FAIL: $label — the mutation broke the BUILD, or crashed, rather than the guard."
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  if ! grep -qF -- "$want" <<<"$out"; then
    echo "FAIL: $label — the test failed, but not with the expected message."
    echo "      wanted to find: $want"
    echo "$out" | quote_output
    fails=$((fails + 1))
    return 0
  fi
  echo "ok  $label"
  return 0
}

OF="./tools/onboarding-factory/cmd/of/"
VALIDATE="tools/onboarding-factory/cmd/of/validate.go"
WRITE="tools/onboarding-factory/cmd/of/write.go"
LEDGER="tools/onboarding-factory/cmd/of/ledger.go"
RUNS="tools/onboarding-factory/cmd/of/ledger_runs.go"
HOLD="tools/onboarding-factory/internal/shard/hold.go"

# ── 1. `of validate` skips the hold check ──
assert_goes_red \
  "of validate skipping the hold check" \
  "$VALIDATE" \
  '	validateCellHold(mb, rel, add)' \
  '	// hold check skipped' \
  "want 1 for a hold with no reason" \
  go test "$OF" -run '^TestValidateRejectsHoldWithoutReason$' -count=1 -v

# ── 2. a missing bundle root reads as 0 runs ──
assert_goes_red \
  "a missing bundle root read as 0 runs" \
  "$RUNS" \
  $'\tcase errors.Is(err, iofs.ErrNotExist):\n\t\tout.Missing = "no bundles at " + root\n\t\treturn out, nil' \
  $'\tcase errors.Is(err, iofs.ErrNotExist):' \
  "want both absent, never 0, when no bundle root exists" \
  go test "$OF" -run '^TestLedgerMissingBundleRootIsNotZero$' -count=1 -v

# ── 3. the retry boundary ignored ──
assert_goes_red \
  "retries counted from the first run rather than from the last promoted recording" \
  "$RUNS" \
  '		if since.IsZero() || r.start.After(since.Truncate(time.Second)) {' \
  '		if since.IsZero() || r.start.After(since.Truncate(time.Second)) || true {' \
  "retries = 2; want 1" \
  go test "$OF" -run '^TestLedgerCountsTheFixture$' -count=1 -v

# ── 4. no run joined to its recording ──
assert_goes_red \
  "a promoted run not joined to its recording" \
  "$RUNS" \
  '			if !at.Before(r.start) && !at.After(r.end) {' \
  '			if false && !at.Before(r.start) && !at.After(r.end) {' \
  'run b1 outcome = "STAGED"; want "promoted"' \
  go test "$OF" -run '^TestLedgerCountsTheFixture$' -count=1 -v

# ── 5. an unreadable bundle dropped ──
assert_goes_red \
  "an unreadable bundle dropped from the report" \
  "$RUNS" \
  $'\t\t\tcase err != nil:\n\t\t\t\tout.Unreadable = append(out.Unreadable, ledgerUnreadable{Bundle: bundleDir, Error: err.Error()})' \
  $'\t\t\tcase err != nil:\n\t\t\t\t_ = bundleDir' \
  "want the three broken bundles" \
  go test "$OF" -run '^TestLedgerNamesWhatItCannotCount$' -count=1 -v

# ── 6. multi-adapter bundles not filtered ──
assert_goes_red \
  "a multi-adapter run that does not name the agent counted" \
  "$RUNS" \
  '	if multi && !slices.Contains(m.CrossAdapter, req.Agent) {' \
  '	if false && multi && !slices.Contains(m.CrossAdapter, req.Agent) {' \
  "want the one multi run that names codex" \
  go test "$OF" -run '^TestLedgerReadsMultiAdapterBundles$' -count=1 -v

# ── 7. a run that joins no cell not reported ──
assert_goes_red \
  "a run of a scenario with no cell not reported as unmatched" \
  "$RUNS" \
  '			out.Unmatched++' \
  '			_ = r' \
  "reported unmatched (1)" \
  go test "$OF" -run '^TestLedgerNamesWhatItCannotCount$' -count=1 -v

# ── 8. a run of another execution profile counted ──
assert_goes_red \
  "a run of another execution profile counted" \
  "$RUNS" \
  '	if profile != req.Profile {' \
  '	if false && profile != req.Profile {' \
  "1 run(s) of another execution profile" \
  go test "$OF" -run '^TestLedgerNamesWhatItCannotCount$' -count=1 -v

# ── 9. `of cell write` skips the hold check ──
assert_goes_red \
  "of cell write writing a hold with no reason" \
  "$WRITE" \
  '	if _, violations := shard.ParseCellHold(b); len(violations) > 0 {' \
  '	if _, violations := shard.ParseCellHold(b); false && len(violations) > 0 {' \
  "want 1 naming the missing reason" \
  go test "$OF" -run '^TestCellWriteKeepsAndChecksTheHold$' -count=1 -v

# ── 10. "settled" narrowed to observed ──
assert_goes_red \
  "settled narrowed to observed cells" \
  "$LEDGER" \
  '		settled, structural := m.SettledState(req.Agent, cs.CoverageID, cs.DisplayState)' \
  '		settled, structural := cs.DisplayState == matrix.StateObserved, false' \
  "settled = 4 cells, 4 recordings; want 6 cells, 4 recordings" \
  go test "$OF" -run '^TestLedgerSettledIncludesModelDeadCells$' -count=1 -v

# ── 11. a never-recorded cell's retries dropped ──
assert_goes_red \
  "retries of a cell with no committed recording dropped" \
  "$RUNS" \
  '		if since.IsZero() || r.start.After(since.Truncate(time.Second)) {' \
  '		if !since.IsZero() && r.start.After(since.Truncate(time.Second)) {' \
  "want 2 for 4-1_four's three runs and no recording" \
  go test "$OF" -run '^TestLedgerRetriesOfANeverRecordedCell$' -count=1 -v

# ── 12. an undated recording not counted ──
assert_goes_red \
  "a recording with no readable recording_started_at not counted" \
  "$RUNS" \
  $'\t\tif parseErr != nil {\n\t\t\tundated = append(undated, rec.Name)' \
  $'\t\tif parseErr != nil {\n\t\t\t_ = parseErr' \
  "want 2-1_two: 1, 3-1_three: 0" \
  go test "$OF" -run '^TestLedgerJoinEdges$' -count=1 -v

# ── 13. the join compares at full precision ──
assert_goes_red \
  "a recording in a run's last second not joined" \
  "$RUNS" \
  '		at := rec.at.Truncate(time.Second)' \
  '		at := rec.at' \
  'run e1 outcome = "STAGED"; want promoted' \
  go test "$OF" -run '^TestLedgerJoinEdges$' -count=1 -v

# ── 14. the not-explained count inverted ──
assert_goes_red \
  "the not-explained count inverted" \
  "$LEDGER" \
  '		if !h.Explained {' \
  '		if h.Explained {' \
  "want 3 and 2" \
  go test "$OF" -run '^TestLedgerGroupsHoldsByReason$' -count=1 -v

# ── 15. holds not grouped by reason ──
assert_goes_red \
  "held cells not grouped by reason" \
  "$LEDGER" \
  '			groups[h.Reason] = g' \
  '			groups[c.Folder] = g' \
  "want {cells:4-1_four,5-1_five notExplained:1}" \
  go test "$OF" -run '^TestLedgerGroupsHoldsByReason$' -count=1 -v

# ── 16. a duplicate hold key accepted ──
assert_goes_red \
  "a hold with a duplicate key accepted" \
  "$HOLD" \
  '		if seen[key] {' \
  '		if false && seen[key] {' \
  "of validate exit=0; want 1" \
  go test "$OF" -run '^TestValidateHoldSchema$/^a_duplicate_key$' -count=1 -v

# ── 17. a multi manifest naming no adapter dropped ──
assert_goes_red \
  "a multi-adapter manifest with no cross_adapter dropped" \
  "$RUNS" \
  '	if multi && len(m.CrossAdapter) == 0 {' \
  '	if false && multi && len(m.CrossAdapter) == 0 {' \
  "want the two multi bundles that name no adapter" \
  go test "$OF" -run '^TestLedgerReadsMultiAdapterBundles$' -count=1 -v

# ── 18. hold keys matched in any case ──
assert_goes_red \
  "a hold key in another case accepted" \
  "$HOLD" \
  '		switch key {' \
  '		switch strings.ToLower(key) {' \
  "of validate exit=0; want 1" \
  go test "$OF" -run '^TestValidateHoldSchema$/^a_key_in_another_case$' -count=1 -v

# ── 19. the top-level "hold" key matched in any case ──
assert_goes_red \
  "a top-level Hold accepted" \
  "$HOLD" \
  '		case strings.EqualFold(key, holdKey):' \
  '		case false && strings.EqualFold(key, holdKey):' \
  "of validate exit=0; want 1" \
  go test "$OF" -run '^TestValidateTopLevelHoldKey$/^another_case$' -count=1 -v

# ── 20. a repeated top-level "hold" accepted ──
assert_goes_red \
  "a repeated top-level hold accepted" \
  "$HOLD" \
  '		case key == holdKey && raw != nil:' \
  '		case false && key == holdKey && raw != nil:' \
  "of validate exit=0; want 1" \
  go test "$OF" -run '^TestValidateTopLevelHoldKey$/^a_repeated_hold$' -count=1 -v

# ── 21. one recording promotes every run it is inside ──
assert_goes_red \
  "one recording promoting every run it started inside" \
  "$RUNS" \
  '				from = r // runs are in start order, so the last match started latest' \
  '				r.Outcome, r.Recording = outcomePromoted, rec.name' \
  "promoted = 2; want 1" \
  go test "$OF" -run '^TestLedgerOneRecordingPromotesOneRun$' -count=1 -v

# ── 22. an unreadable cell kept in "settled" ──
assert_goes_red \
  "an unreadable cell counted as settled by the model" \
  "$LEDGER" \
  '		if unread[cs.CoverageID] {' \
  '		if false && unread[cs.CoverageID] {' \
  "want 5 (6 less the unreadable cell)" \
  go test "$OF" -run '^TestLedgerNamesAnUnreadableCell$' -count=1 -v

# ── 23. a bundle with no manifest read as broken ──
assert_goes_red \
  "a run in progress listed as an unreadable bundle" \
  "$RUNS" \
  '	if errors.Is(err, iofs.ErrNotExist) {' \
  '	if false && errors.Is(err, iofs.ErrNotExist) {' \
  "want none: a run in progress is not a broken bundle" \
  go test "$OF" -run '^TestLedgerReportsARunInProgress$' -count=1 -v

# ── 24. "not settled" claimed for a cell whose scenario cannot be told ──
assert_goes_red \
  "an UNREADABLE line claiming not settled when its scenario cannot be told" \
  "$LEDGER" \
  '	if u.Scenario == "" {' \
  '	if false && u.Scenario == "" {' \
  "line says kept out of settled = true; want false" \
  go test "$OF" -run '^TestLedgerUnreadableLineClaimsOnlyWhatHolds$' -count=1 -v

# ── 25. "`of validate` rejects it" claimed for a file that cannot be read ──
assert_goes_red \
  "an UNREADABLE line claiming validate rejects a file it cannot read" \
  "$LEDGER" \
  '	if u.decodeErr {' \
  '	if true || u.decodeErr {' \
  "line says \`of validate\` rejects it, but of validate exit=0" \
  go test "$OF" -run '^TestLedgerUnreadableLineClaimsOnlyWhatHolds$' -count=1 -v

echo ""
if [[ "$fails" -eq 0 ]]; then
  echo "$NAME: ALL PASS (every mutation went red for its guard)"
else
  echo "$NAME: $fails FAILED" >&2
  exit 1
fi
