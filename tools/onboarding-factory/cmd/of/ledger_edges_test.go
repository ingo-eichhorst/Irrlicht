package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The tests in this file answer the foreman's review of PR #2251 (the
// 41bb7e502..5fb201242 delta). Each one was run against 5fb201242's code
// merged with main (4ec1fbdf2) before the fix and seen to fail; the PR body
// quotes those failures.

// appendTopLevel adds raw members to the end of a JSON object file. A hand
// edit is the only way to lay down a repeated key or a key in another case:
// setHold round-trips through a map, which keeps one key of each spelling.
func appendTopLevel(t *testing.T, path, members string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.TrimRight(string(b), " \t\n")
	if !strings.HasSuffix(body, "}") {
		t.Fatalf("%s does not end in a JSON object:\n%s", path, b)
	}
	write(t, path, strings.TrimSuffix(body, "}")+",\n  "+members+"\n}\n")
}

func cellMetadataPath(root, agent, folder string) string {
	return filepath.Join(root, "replaydata", "agents", agent, "scenarios", folder, "metadata.json")
}

// topLevelHoldCases are the top-level spellings of a hold every reader of a
// cell must refuse alike (the review's finding 1). encoding/json reads a key
// in another case as the hold and jq or Python do not. A repeated "hold"
// splits no reader (Go, jq and Python all keep the last; see ParseCellHold)
// but would drop one of the two holds in silence.
var topLevelHoldCases = []struct {
	name, members, want string
}{
	{"another case", `"Hold": {"reason": "r", "explained": false}`, `"Hold"`},
	{"upper case", `"HOLD": {"reason": "flicker", "explained": false, "pr": 7}`, `"HOLD"`},
	{"hold then HOLD", `"hold": {"reason": "A", "explained": true}, "HOLD": {"reason": "B", "explained": false}`, `"HOLD"`},
	{"a repeated hold", `"hold": {"reason": "A", "explained": true}, "hold": {"reason": "B", "explained": false}`, `duplicate top-level key "hold"`},
}

// TestValidateTopLevelHoldKey: the top-level "hold" key matches exactly and
// once, like the keys inside a hold.
func TestValidateTopLevelHoldKey(t *testing.T) {
	for _, tc := range topLevelHoldCases {
		t.Run(tc.name, func(t *testing.T) {
			root := ledgerRepo(t)
			appendTopLevel(t, cellMetadataPath(root, "codex", "5-1_five"), tc.members)
			code, _, errOut := runOf("validate", "--repo-root", root)
			if code != exitFail {
				t.Fatalf("of validate exit=%d; want %d; stderr=%q", code, exitFail, errOut)
			}
			if !strings.Contains(errOut, "5-1_five/metadata.json") || !strings.Contains(errOut, tc.want) {
				t.Errorf("finding lacks the cell or %q:\n%s", tc.want, errOut)
			}
		})
	}
}

// TestCellWriteTopLevelHoldKey: `of cell write` refuses the same spellings
// rather than writing one of two holds as "hold" and dropping the other.
func TestCellWriteTopLevelHoldKey(t *testing.T) {
	for _, tc := range topLevelHoldCases {
		t.Run(tc.name, func(t *testing.T) {
			root := ledgerRepo(t)
			target := cellMetadataPath(root, "codex", "5-1_five")
			before, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			in := filepath.Join(t.TempDir(), "metadata.json")
			write(t, in, `{"scenario_id": "five", "details": {"assessment": {"agent_supports": "yes", "daemon_capability": "bug", "driver_capability": "ready"}}}`)
			appendTopLevel(t, in, tc.members)
			code, _, errOut := runOf("cell", "write", "--agent", "codex", "--scenario", "five", "--file", in, "--repo-root", root)
			if code != exitFail || !strings.Contains(errOut, tc.want) {
				t.Fatalf("of cell write exit=%d stderr=%q; want %d naming %s", code, errOut, exitFail, tc.want)
			}
			after, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != string(before) {
				t.Errorf("a refused write changed the cell on disk:\n%s", after)
			}
		})
	}
}

// TestLedgerHoldKeyMatchesExactly: the ledger reads the hold the way `of
// validate` does, so a "HOLD" is named invalid rather than counted as held.
func TestLedgerHoldKeyMatchesExactly(t *testing.T) {
	root := ledgerRepo(t)
	appendTopLevel(t, cellMetadataPath(root, "codex", "5-1_five"), `"HOLD": {"reason": "flicker", "explained": false}`)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if got.Holds.Held != 1 || got.Holds.NotExplained != 1 {
		t.Errorf("holds = %d held, %d not explained; want 1 and 1: only 4-1_four's \"hold\" counts", got.Holds.Held, got.Holds.NotExplained)
	}
	if len(got.Holds.Invalid) != 1 || got.Holds.Invalid[0].Folder != "5-1_five" || !strings.Contains(got.Holds.Invalid[0].Error, `"HOLD"`) {
		t.Errorf("invalid = %+v; want 5-1_five named for its \"HOLD\" key", got.Holds.Invalid)
	}
}

// TestLedgerRecordingStartedAtShapes covers the recording_started_at values
// promote-recording.sh does not normally write.
//
// A number (the review's finding 2, the value 1779491436) stopped the whole
// matrix load at 5fb201242, so `of status`, `of validate` and `of ledger` all
// failed on one hand-edited manifest. Now the recording is counted as undated
// and named, as it was before 5fb201242. That half is red-first.
//
// The hyphenated form is promote-recording.sh's fallback when no staged event
// carries a ts: the promote time as `date -u +%Y-%m-%dT%H-%M-%SZ`, which is
// not RFC 3339. It reads as undated too. That half is a lock: it passed
// before the fix.
func TestLedgerRecordingStartedAtShapes(t *testing.T) {
	root := ledgerRepo(t)
	recording(t, root, "codex", "2-1_two", "rN", false)
	write(t, filepath.Join(root, "replaydata", "agents", "codex", "scenarios", "2-1_two", "recordings", "rN", "manifest.json"),
		`{"recording_started_at": 1779491436, "promoted_at": "2026-12-16T00:00:00Z"}`+"\n")
	datedRecording(t, root, "codex", "3-1_three", "rF", "2026-12-14T10-05-00Z")
	runs := t.TempDir()
	bundle(t, runs, "codex/2-1_two-20261214T120000Z", "n1", "2-1_two", "STAGED", "2026-12-14T12:00:00Z", "2026-12-14T12:05:00Z")
	// rF's promote time is inside f1; the fallback names no run.
	bundle(t, runs, "codex/3-1_three-20261214T100000Z", "f1", "3-1_three", "STAGED", "2026-12-14T10:00:00Z", "2026-12-14T10:10:00Z")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	for _, args := range [][]string{
		{"status", "--summary", "--repo-root", root},
		{"status", "--repo-root", root},
		{"validate", "--repo-root", root},
	} {
		if code, _, errOut := runOf(args...); code != exitOK {
			t.Errorf("of %s exit=%d; want %d: one recording's manifest must not stop the matrix; stderr=%q",
				strings.Join(args[:len(args)-2], " "), code, exitOK, errOut)
		}
	}

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	cells := map[string]int{}
	names := map[string]string{}
	for _, c := range got.Runs.Cells {
		cells[c.Folder] = c.UndatedRecordings
		names[c.Folder] = strings.Join(c.UndatedNames, ",")
	}
	if cells["2-1_two"] != 1 || names["2-1_two"] != "rN" {
		t.Errorf("2-1_two undated = %d %q; want 1, rN (all: %v %v)", cells["2-1_two"], names["2-1_two"], cells, names)
	}
	if cells["3-1_three"] != 1 || names["3-1_three"] != "rF" {
		t.Errorf("3-1_three undated = %d %q; want 1, rF (all: %v %v)", cells["3-1_three"], names["3-1_three"], cells, names)
	}
	for _, r := range got.Runs.List {
		if r.Outcome == "promoted" {
			t.Errorf("run %s promoted by %q; want no run joined to an undated recording", r.RunID, r.Recording)
		}
	}
	code, out, _ := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK || !strings.Contains(out, "1 committed recording(s) carry no readable recording_started_at, so they join no run: rN") {
		t.Errorf("text output (exit %d) does not name the undated recording:\n%s", code, out)
	}
}

// TestLedgerNamesAnUnreadableCell (the review's finding 6): a cell whose
// metadata.json cannot be decoded is named, not dropped, and, its scenario
// told, is not counted as settled.
func TestLedgerNamesAnUnreadableCell(t *testing.T) {
	t.Run("a held cell that no longer parses", func(t *testing.T) {
		root := ledgerRepo(t)
		path := cellMetadataPath(root, "codex", "4-1_four")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		write(t, path, strings.TrimSuffix(strings.TrimRight(string(b), "\n"), "}")) // the closing brace dropped
		t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))

		got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
		if len(got.UnreadableCells) != 1 || got.UnreadableCells[0].Folder != "4-1_four" || got.UnreadableCells[0].Error == "" {
			t.Fatalf("unreadable cells = %+v; want 4-1_four named with its error", got.UnreadableCells)
		}
		if got.UnreadableCells[0].Scenario != "four" {
			t.Errorf("unreadable 4-1_four scenario = %q; want four, from the catalog's folder name", got.UnreadableCells[0].Scenario)
		}
		code, out, _ := runOf("ledger", "codex", "--repo-root", root)
		if code != exitOK || !strings.Contains(out, "UNREADABLE cell 4-1_four") ||
			!strings.Contains(out, "held cells: 0, not explained: 0 (1 cell unreadable") {
			t.Errorf("text output (exit %d) does not name the unreadable cell:\n%s", code, out)
		}
	})
	t.Run("a cell the capability model would settle", func(t *testing.T) {
		// maturityRepo's codex has foreground-subagent on disk, dead by the
		// model. Unreadable, the matrix synthesizes it in its place.
		root := maturityRepo(t)
		write(t, cellMetadataPath(root, "codex", "foreground-subagent"), `{"scenario_id": "foreground-subagent", "details": 5}`)
		t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))

		got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
		assertKeptOutOfSettled(t, got, "foreground-subagent")
		if got.Settled.Cells != 5 {
			t.Errorf("settled = %d cells; want 5 (6 less the unreadable cell)", got.Settled.Cells)
		}
		if len(got.UnreadableCells) != 1 || got.UnreadableCells[0].Scenario != "foreground-subagent" {
			t.Errorf("unreadable cells = %+v; want foreground-subagent", got.UnreadableCells)
		}
	})
}

func assertKeptOutOfSettled(t *testing.T, got ledgerOut, scenario string) {
	t.Helper()
	for _, c := range got.Settled.List {
		if c.Scenario == scenario {
			t.Errorf("settled lists %+v; want the unreadable cell kept out of the settled count", c)
		}
	}
}

// TestLedgerUnreadableLineClaimsOnlyWhatHolds (the #2251 r2 review's finding
// 2): the UNREADABLE line says the cell is kept out of the settled count only
// when its scenario can be told, and says `of validate` rejects it only when
// `of validate` does.
func TestLedgerUnreadableLineClaimsOnlyWhatHolds(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) (root, folder string)
		// keptOut: the cell's scenario can be told, so the ledger keeps the
		// cell out of the settled count.
		keptOut bool
		// standIn is the scenario the capability model settles in the
		// cell's place when keptOut is false.
		standIn string
	}{
		{"a scenario the file tells", func(t *testing.T) (string, string) {
			root := ledgerRepo(t)
			write(t, cellMetadataPath(root, "codex", "4-1_four"), `{"scenario_id": "four", "details": 5}`)
			return root, "4-1_four"
		}, true, ""},
		{"a scenario nothing tells, on a pair the model declares dead", func(t *testing.T) (string, string) {
			// The reviewer's repro: a folder name that is no catalog row's,
			// and JSON too broken for scenario_id to decode.
			root := maturityRepo(t)
			from := filepath.Dir(cellMetadataPath(root, "codex", "foreground-subagent"))
			to := filepath.Join(filepath.Dir(from), "9-9_fg-variant")
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(to, "metadata.json"), `{"scenario_id": "foreground-subagent", "details": {`)
			return root, "9-9_fg-variant"
		}, false, "foreground-subagent"},
		{"a metadata.json that cannot be read", func(t *testing.T) (string, string) {
			root := ledgerRepo(t)
			path := cellMetadataPath(root, "codex", "4-1_four")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o755); err != nil { // reading it gives EISDIR
				t.Fatal(err)
			}
			return root, "4-1_four"
		}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, folder := tc.setup(t)
			t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))
			line := unreadableLine(t, root, folder)

			if got := strings.Contains(line, "counted neither as settled"); got != tc.keptOut {
				t.Errorf("line says kept out of settled = %v; want %v:\n%s", got, tc.keptOut, line)
			}
			if !tc.keptOut {
				assertStandInClaim(t, root, line, tc.standIn)
			}
			assertValidateClaim(t, root, line, folder)
		})
	}
}

// unreadableLine runs `of ledger codex` and returns the line that names
// folder's cell as unreadable.
func unreadableLine(t *testing.T, root, folder string) string {
	t.Helper()
	code, out, errOut := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("of ledger exit=%d stderr=%q", code, errOut)
	}
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "UNREADABLE cell "+folder+":") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("no UNREADABLE line names %s:\n%s", folder, out)
	}
	return line
}

// assertStandInClaim requires line to say that the cell may still count as
// settled, and the ledger to settle standIn, the scenario that makes it true.
func assertStandInClaim(t *testing.T, root, line, standIn string) {
	t.Helper()
	if !strings.Contains(line, "may still count as settled") {
		t.Errorf("line does not say the cell may still count as settled:\n%s", line)
	}
	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	found := false
	for _, c := range got.Settled.List {
		found = found || c.Scenario == standIn
	}
	if !found {
		t.Errorf("settled lists no %s; the line's claim that the model's stand-in counts is not what the fixture shows", standIn)
	}
}

// assertValidateClaim requires `of validate` to reject folder's metadata.json
// when line says that it does.
func assertValidateClaim(t *testing.T, root, line, folder string) {
	t.Helper()
	vcode, _, verr := runOf("validate", "--repo-root", root)
	rejects := vcode == exitFail && strings.Contains(verr, folder+"/metadata.json")
	if strings.Contains(line, "`of validate` rejects it") && !rejects {
		t.Errorf("line says `of validate` rejects it, but of validate exit=%d names no %s/metadata.json:\n%s\nstderr: %s", vcode, folder, line, verr)
	}
}

// TestLedgerOneRecordingPromotesOneRun (the review's finding 7): rA started
// inside both g1 and e1. It promotes one run, the latest-starting one, so
// promoted never exceeds the cell's committed recordings.
func TestLedgerOneRecordingPromotesOneRun(t *testing.T) {
	root := ledgerRepo(t)
	runs := t.TempDir()
	bundle(t, runs, "codex/1-1_one-20261210T090000Z", "g1", "1-1_one", "STAGED", "2026-12-10T09:00:00Z", "2026-12-10T09:01:00Z")
	bundle(t, runs, "codex/1-1_one-20261210T090020Z", "e1", "1-1_one", "STAGED", "2026-12-10T09:00:20Z", "2026-12-10T09:00:30Z")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	outcome := map[string]string{}
	for _, r := range got.Runs.List {
		outcome[r.RunID] = r.Outcome + " " + r.Recording
	}
	if outcome["e1"] != "promoted rA" || outcome["g1"] != "STAGED " {
		t.Errorf("outcomes = %v; want e1 promoted by rA and g1 STAGED", outcome)
	}
	if got.Runs.Outcomes["promoted"] != 1 {
		t.Errorf("promoted = %d; want 1, one run per recording", got.Runs.Outcomes["promoted"])
	}
}

// TestLedgerReportsARunInProgress (the review's finding 8a): run-bundle.sh
// creates the bundle when a run starts and fills it when the run ends, so a
// bundle with no manifest, or with the runner's own manifest copied ahead of
// the stamped one, is a run in progress, not a broken bundle.
func TestLedgerReportsARunInProgress(t *testing.T) {
	root := ledgerRepo(t)
	runs := ledgerBundles(t)
	mkdir := func(rel string) {
		if err := os.MkdirAll(filepath.Join(runs, rel), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mkdir("codex/2-1_two-20261213T050000")                                                        // armed: run-cell.sh's name, no Z
	write(t, filepath.Join(runs, "codex", "2-1_two-20261213T060000Z", "driver.log"), "copying\n") // mid-copy
	write(t, filepath.Join(runs, "codex", "3-1_three-20261213T070000Z", "run-manifest.json"),
		`{"adapter": "codex", "scenario": "3-1_three", "verdict": "STAGED", "execution_profile": "cli-local"}`+"\n")
	mkdir("_multi/two-20261213T080000-4242") // a multi run: whose it is cannot be told yet
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if len(got.Runs.Unreadable) != 0 {
		t.Errorf("unreadable = %+v; want none: a run in progress is not a broken bundle", got.Runs.Unreadable)
	}
	if intOr(got.Runs.Total, -1) != 4 {
		t.Errorf("total = %d; want 4, runs in progress not counted", intOr(got.Runs.Total, -1))
	}
	type seen struct{ folder, stagedAt, verdict string }
	inProgress := map[string]seen{}
	for _, p := range got.Runs.InProgress {
		inProgress[filepath.Base(p.Bundle)] = seen{p.Folder, p.StagedAt, p.Verdict}
	}
	want := map[string]seen{
		"2-1_two-20261213T050000":    {"2-1_two", "2026-12-13T05:00:00Z", ""},
		"2-1_two-20261213T060000Z":   {"2-1_two", "2026-12-13T06:00:00Z", ""},
		"3-1_three-20261213T070000Z": {"3-1_three", "2026-12-13T07:00:00Z", "STAGED"},
		"two-20261213T080000-4242":   {"2-1_two", "2026-12-13T08:00:00Z", ""},
	}
	if len(inProgress) != len(want) {
		t.Fatalf("in progress = %+v; want %v", got.Runs.InProgress, want)
	}
	for bundle, w := range want {
		if inProgress[bundle] != w {
			t.Errorf("in progress %s = %+v; want %+v", bundle, inProgress[bundle], w)
		}
	}
	code, out, _ := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK || !strings.Contains(out, "4 run(s) in progress, not counted") || strings.Contains(out, "UNREADABLE") {
		t.Errorf("text output (exit %d) does not show the runs in progress:\n%s", code, out)
	}
}

// TestLedgerFollowsASymlinkedBundle (the review's finding 8b): a bundle entry
// that is a symlink is followed when it leads to a directory and named when it
// leads nowhere, never skipped.
func TestLedgerFollowsASymlinkedBundle(t *testing.T) {
	root := ledgerRepo(t)
	runs := ledgerBundles(t)
	elsewhere := t.TempDir()
	bundle(t, elsewhere, "linked", "s1", "1-1_one", "STAGED", "2026-12-14T00:00:00Z", "2026-12-14T00:01:00Z")
	if err := os.Symlink(filepath.Join(elsewhere, "linked"), filepath.Join(runs, "codex", "1-1_one-20261214T000000Z")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "gone"), filepath.Join(runs, "codex", "1-1_one-20261215T000000Z")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	ids := map[string]bool{}
	for _, r := range got.Runs.List {
		ids[r.RunID] = true
	}
	if intOr(got.Runs.Total, -1) != 5 || !ids["s1"] {
		t.Errorf("total = %d, runs %v; want 5 with the symlinked s1 followed", intOr(got.Runs.Total, -1), ids)
	}
	if len(got.Runs.Unreadable) != 1 || !strings.HasSuffix(got.Runs.Unreadable[0].Bundle, "1-1_one-20261215T000000Z") ||
		!strings.Contains(got.Runs.Unreadable[0].Error, "symlink") {
		t.Errorf("unreadable = %+v; want the dangling symlink named", got.Runs.Unreadable)
	}
}

// TestLedgerUnknownExecutionProfile (the review's finding 8c): a profile the
// ledger does not know is a bundle it cannot read. It is not "another
// profile", whose hint names a --profile value that is refused.
func TestLedgerUnknownExecutionProfile(t *testing.T) {
	root := ledgerRepo(t)
	runs := ledgerBundles(t)
	write(t, filepath.Join(runs, "codex", "2-1_two-20261213T040000Z", "run-manifest.json"),
		`{"run_id": "p1", "scenario": "2-1_two", "verdict": "STAGED", "execution_profile": "cli_local", "started_at": "2026-12-13T04:00:00Z", "ended_at": "2026-12-13T04:01:00Z"}`+"\n")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if got.Runs.OtherProfile != 0 {
		t.Errorf("other profile = %d; want 0: cli_local is not a profile", got.Runs.OtherProfile)
	}
	if len(got.Runs.Unreadable) != 1 || !strings.Contains(got.Runs.Unreadable[0].Error, `"cli_local"`) {
		t.Errorf("unreadable = %+v; want the bundle named for its execution_profile", got.Runs.Unreadable)
	}
	code, out, _ := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK || strings.Contains(out, "use --profile") {
		t.Errorf("text output (exit %d) suggests a --profile for an unknown profile:\n%s", code, out)
	}
}
