package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ledgerOut is the test's own reading of `of ledger --json`. It is declared
// here rather than reused from ledger.go so these tests compile — and go red
// on behaviour, not on a build error — against a tree with no ledger at all.
type ledgerOut struct {
	Agent            string `json:"agent"`
	ExecutionProfile string `json:"execution_profile"`
	UnreadableCells  []struct {
		Folder   string `json:"folder"`
		Scenario string `json:"scenario"`
		Error    string `json:"error"`
	} `json:"unreadable_cells"`
	Settled struct {
		Cells      int `json:"cells"`
		Recordings int `json:"recordings"`
		List       []struct {
			Scenario   string `json:"scenario"`
			Folder     string `json:"folder"`
			State      string `json:"state"`
			Structural bool   `json:"structural"`
			Recordings int    `json:"recordings"`
		} `json:"list"`
	} `json:"settled"`
	Runs struct {
		Root         string         `json:"root"`
		Missing      string         `json:"missing"`
		Total        *int           `json:"total"`
		Retries      *int           `json:"retries"`
		Outcomes     map[string]int `json:"outcomes"`
		Unmatched    int            `json:"unmatched"`
		OtherProfile int            `json:"other_profile"`
		InProgress   []struct {
			Bundle   string `json:"bundle"`
			Scenario string `json:"scenario"`
			Folder   string `json:"folder"`
			StagedAt string `json:"staged_at"`
			Verdict  string `json:"verdict"`
			Multi    bool   `json:"multi"`
		} `json:"in_progress"`
		Unreadable []struct {
			Bundle string `json:"bundle"`
			Error  string `json:"error"`
		} `json:"unreadable"`
		Cells []struct {
			Scenario          string         `json:"scenario"`
			Folder            string         `json:"folder"`
			Runs              int            `json:"runs"`
			Retries           int            `json:"retries"`
			Outcomes          map[string]int `json:"outcomes"`
			UndatedRecordings int            `json:"undated_recordings"`
			UndatedNames      []string       `json:"undated_recording_names"`
		} `json:"cells"`
		List []struct {
			RunID     string `json:"run_id"`
			Scenario  string `json:"scenario"`
			Outcome   string `json:"outcome"`
			Recording string `json:"recording"`
			Retry     bool   `json:"retry"`
		} `json:"list"`
	} `json:"runs"`
	Holds struct {
		Held         int `json:"held"`
		NotExplained int `json:"not_explained"`
		ByReason     []struct {
			Reason       string   `json:"reason"`
			Cells        []string `json:"cells"`
			NotExplained int      `json:"not_explained"`
		} `json:"by_reason"`
		Invalid []struct {
			Folder string `json:"folder"`
			Error  string `json:"error"`
		} `json:"invalid"`
	} `json:"holds"`
}

// ledgerRepo is the triage's fixture: one agent (codex) with three settled
// cells, one hold that is not explained, and — written by ledgerBundles —
// four run bundles. Every count the tests assert is stated here, not
// recomputed by the assertions.
//
//	1-1_one    observed        recordings rOld (2026-11-01) and rA (2026-12-10 10:00:30.5 +01:00)
//	2-1_two    observed        recording  rB (2026-12-12 08:00:10Z)
//	3-1_three  observed        recording  rC (2026-11-15 12:00:00Z)
//	4-1_four   pending-record  no recording; hold {post-turn flicker, explained:false, pr 2201}
//	5-1_five   blocked-daemon  not settled
//
// → 3 settled cells, 4 committed live recordings, 1 held cell, 1 not explained.
func ledgerRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "replaydata", "agents", "scenarios.json"), `{
  "meta": {"min_versions": {"codex": "1.0.0"}},
  "scenarios": [
    {"id": "1.1", "name": "one",   "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "2.1", "name": "two",   "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "3.1", "name": "three", "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "4.1", "name": "four",  "description": "d", "process": "p", "acceptance_criteria": "a"},
    {"id": "5.1", "name": "five",  "description": "d", "process": "p", "acceptance_criteria": "a"}
  ]
}`)
	cell(t, root, "codex", "1-1_one", "yes", "full", "ready")
	cell(t, root, "codex", "2-1_two", "yes", "full", "ready")
	cell(t, root, "codex", "3-1_three", "yes", "full", "ready")
	cell(t, root, "codex", "4-1_four", "yes", "full", "ready")
	cell(t, root, "codex", "5-1_five", "yes", "bug", "ready")
	datedRecording(t, root, "codex", "1-1_one", "rOld", "2026-11-01T08:00:00Z")
	// A local offset and a fraction, the shape promote-recording.sh really
	// writes (it copies the staged events' first ts verbatim).
	datedRecording(t, root, "codex", "1-1_one", "rA", "2026-12-10T10:00:30.5+01:00")
	datedRecording(t, root, "codex", "2-1_two", "rB", "2026-12-12T08:00:10Z")
	datedRecording(t, root, "codex", "3-1_three", "rC", "2026-11-15T12:00:00Z")
	setHold(t, root, "codex", "4-1_four", `{"reason": "post-turn flicker", "explained": false, "pr": 2201}`)
	// `of validate`'s Desktop-results gate scans replaydata/agents/claudecode
	// and reports a tree without it, so the validate tests below would go red
	// on that instead of on the hold.
	if err := os.MkdirAll(filepath.Join(root, "replaydata", "agents", "claudecode"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

// ledgerBundles writes the fixture's four run bundles under a fresh root, in
// the layout #2223's run-bundle.sh writes: <root>/<adapter>/<folder>-<ts>/.
//
//	b1  1-1_one   09:00:10–09:05:00 Dec 10  STAGED  → promoted: rA's 09:00:30.5Z is inside it
//	b2  1-1_one   10:00:00–10:03:00 Dec 11  ERROR   → after rA, the first run since: not a retry
//	b3  1-1_one   11:00:00–11:04:00 Dec 11  STAGED  → after rA, the second run since: 1 retry
//	b4  4-1_four  09:00:00–09:02:00 Dec 12  STAGED  → a cell with no recording: 1 run, 0 retries
//
// → 4 runs, 1 retry (2 if the "since the last promoted recording" boundary
// were ignored), outcomes promoted 1, STAGED 2, ERROR 1.
func ledgerBundles(t *testing.T) string {
	t.Helper()
	runs := t.TempDir()
	bundle(t, runs, "codex/1-1_one-20261210T090010Z", "b1", "1-1_one", "STAGED", "2026-12-10T09:00:10Z", "2026-12-10T09:05:00Z")
	bundle(t, runs, "codex/1-1_one-20261211T100000Z", "b2", "1-1_one", "ERROR", "2026-12-11T10:00:00Z", "2026-12-11T10:03:00Z")
	bundle(t, runs, "codex/1-1_one-20261211T110000Z", "b3", "1-1_one", "STAGED", "2026-12-11T11:00:00Z", "2026-12-11T11:04:00Z")
	bundle(t, runs, "codex/4-1_four-20261212T090000Z", "b4", "4-1_four", "STAGED", "2026-12-12T09:00:00Z", "2026-12-12T09:02:00Z")
	return runs
}

// datedRecording writes a complete recording whose manifest carries the
// recording_started_at promote-recording.sh stamps.
func datedRecording(t *testing.T, root, agent, folder, name, startedAt string) {
	t.Helper()
	recording(t, root, agent, folder, name, false)
	write(t, filepath.Join(root, "replaydata", "agents", agent, "scenarios", folder, "recordings", name, "manifest.json"),
		`{"recording_started_at": "`+startedAt+`", "promoted_at": "2026-12-16T00:00:00Z"}`+"\n")
}

// setHold adds a top-level "hold" to a cell's metadata.json, the way `of
// cell write` lays one down.
func setHold(t *testing.T, root, agent, folder, hold string) {
	t.Helper()
	path := filepath.Join(root, "replaydata", "agents", agent, "scenarios", folder, "metadata.json")
	var meta map[string]json.RawMessage
	mustReadJSON(t, path, &meta)
	meta["hold"] = json.RawMessage(hold)
	writeJSONFixture(t, path, meta)
}

// bundle writes one run bundle's run-manifest.json: the fields run-cell.sh
// writes plus the ones #2223's run-bundle.sh stamps.
func bundle(t *testing.T, runs, sub, runID, folder, verdict, startedAt, endedAt string) {
	t.Helper()
	dir := filepath.Join(runs, sub)
	writeJSONFixture(t, filepath.Join(dir, "run-manifest.json"), map[string]any{
		"run_id": runID, "adapter": "codex", "scenario": folder, "verdict": verdict,
		"execution_profile": "cli-local", "started_at": startedAt, "ended_at": endedAt,
		"exit_code": 0, "bundle_dir": dir,
	})
}

func ledgerJSON(t *testing.T, args ...string) ledgerOut {
	t.Helper()
	code, out, errOut := runOf(append([]string{"ledger"}, args...)...)
	if code != exitOK {
		t.Fatalf("of ledger %v: exit=%d stderr=%q stdout=%q", args, code, errOut, out)
	}
	var got ledgerOut
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("of ledger %v: not JSON: %v\n%s", args, err, out)
	}
	return got
}

func intOr(p *int, missing int) int {
	if p == nil {
		return missing
	}
	return *p
}

// TestLedgerCountsTheFixture is the triage's red-first test: exact counts
// over a fixture whose every number is stated in ledgerRepo and ledgerBundles.
func TestLedgerCountsTheFixture(t *testing.T) {
	root := ledgerRepo(t)
	runs := ledgerBundles(t)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)

	if got.Agent != "codex" || got.ExecutionProfile != "cli-local" {
		t.Errorf("agent/profile = %q/%q; want codex/cli-local", got.Agent, got.ExecutionProfile)
	}
	assertFixtureSettled(t, got)

	if got.Runs.Root != runs || got.Runs.Missing != "" {
		t.Errorf("runs root=%q missing=%q; want root %q and nothing missing", got.Runs.Root, got.Runs.Missing, runs)
	}
	assertFixtureRunCounts(t, got)
	assertFixtureRunList(t, got)
	if got.Runs.Unmatched != 0 || len(got.Runs.Unreadable) != 0 {
		t.Errorf("unmatched=%d unreadable=%v; want none", got.Runs.Unmatched, got.Runs.Unreadable)
	}

	if got.Holds.Held != 1 || got.Holds.NotExplained != 1 {
		t.Errorf("holds = %d held, %d not explained; want 1 and 1", got.Holds.Held, got.Holds.NotExplained)
	}
	if len(got.Holds.ByReason) != 1 || got.Holds.ByReason[0].Reason != "post-turn flicker" ||
		strings.Join(got.Holds.ByReason[0].Cells, ",") != "4-1_four" {
		t.Errorf("holds by reason = %+v; want one group, post-turn flicker → 4-1_four", got.Holds.ByReason)
	}
}

// assertFixtureSettled checks the settled cells and recordings ledgerRepo states.
func assertFixtureSettled(t *testing.T, got ledgerOut) {
	t.Helper()
	if got.Settled.Cells != 3 || got.Settled.Recordings != 4 {
		t.Errorf("settled = %d cells, %d recordings; want 3 cells, 4 recordings", got.Settled.Cells, got.Settled.Recordings)
	}
	perCell := map[string]int{}
	for _, c := range got.Settled.List {
		perCell[c.Folder] = c.Recordings
	}
	for folder, want := range map[string]int{"1-1_one": 2, "2-1_two": 1, "3-1_three": 1} {
		if perCell[folder] != want {
			t.Errorf("settled %s recordings = %d; want %d (all: %v)", folder, perCell[folder], want, perCell)
		}
	}
	if len(got.Settled.List) != 3 {
		t.Errorf("settled list has %d cells; want 3: %+v", len(got.Settled.List), got.Settled.List)
	}
}

// assertFixtureRunCounts checks the run, retry and outcome counts ledgerBundles
// states.
func assertFixtureRunCounts(t *testing.T, got ledgerOut) {
	t.Helper()
	if intOr(got.Runs.Total, -1) != 4 {
		t.Errorf("runs total = %d; want 4", intOr(got.Runs.Total, -1))
	}
	if intOr(got.Runs.Retries, -1) != 1 {
		t.Errorf("retries = %d; want 1 (b3 is the only run after the first since rA)", intOr(got.Runs.Retries, -1))
	}
	for outcome, want := range map[string]int{"promoted": 1, "STAGED": 2, "ERROR": 1} {
		if got.Runs.Outcomes[outcome] != want {
			t.Errorf("outcome %s = %d; want %d (all: %v)", outcome, got.Runs.Outcomes[outcome], want, got.Runs.Outcomes)
		}
	}
	if len(got.Runs.Outcomes) != 3 {
		t.Errorf("outcomes = %v; want exactly promoted, STAGED, ERROR", got.Runs.Outcomes)
	}
}

// assertFixtureRunList checks each of ledgerBundles' runs: its outcome, and
// that b3 alone is a retry.
func assertFixtureRunList(t *testing.T, got ledgerOut) {
	t.Helper()
	byRun := map[string]string{}
	retry := map[string]bool{}
	for _, r := range got.Runs.List {
		byRun[r.RunID] = r.Outcome
		retry[r.RunID] = r.Retry
	}
	for id, want := range map[string]string{"b1": "promoted", "b2": "ERROR", "b3": "STAGED", "b4": "STAGED"} {
		if byRun[id] != want {
			t.Errorf("run %s outcome = %q; want %q", id, byRun[id], want)
		}
	}
	if !retry["b3"] || retry["b1"] || retry["b2"] || retry["b4"] {
		t.Errorf("retry flags = %v; want only b3", retry)
	}
}

// TestLedgerTextNamesTheCounts pins the human rendering of the same fixture,
// so the text cannot drift from --json.
func TestLedgerTextNamesTheCounts(t *testing.T) {
	root := ledgerRepo(t)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", ledgerBundles(t))

	code, out, errOut := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	for _, want := range []string{
		"settled cells: 3 (3 observed, 0 dead by the capability model), committed live recordings: 4",
		"runs: 4, retries: 1",
		"promoted 1",
		"held cells: 1, not explained: 1",
		"post-turn flicker",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text output lacks %q:\n%s", want, out)
		}
	}
}

// TestLedgerMissingBundleRootIsNotZero is the fail-loud rule: a bundle root
// that does not exist is reported as such, never as 0 runs.
func TestLedgerMissingBundleRootIsNotZero(t *testing.T) {
	root := ledgerRepo(t)
	missing := filepath.Join(t.TempDir(), "no-such-runs")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", missing)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if got.Runs.Missing != "no bundles at "+missing {
		t.Errorf("runs.missing = %q; want %q", got.Runs.Missing, "no bundles at "+missing)
	}
	if got.Runs.Total != nil || got.Runs.Retries != nil {
		t.Errorf("runs total=%v retries=%v; want both absent, never 0, when no bundle root exists",
			got.Runs.Total, got.Runs.Retries)
	}
	// The committed half still answers without bundles.
	if got.Settled.Cells != 3 || got.Holds.NotExplained != 1 {
		t.Errorf("settled=%d not_explained=%d; want 3 and 1 without bundles", got.Settled.Cells, got.Holds.NotExplained)
	}

	code, out, _ := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("text exit=%d", code)
	}
	if !strings.Contains(out, "runs: no bundles at "+missing) {
		t.Errorf("text output lacks %q:\n%s", "runs: no bundles at "+missing, out)
	}
	if strings.Contains(out, "runs: 0") {
		t.Errorf("text output reads a missing bundle root as 0 runs:\n%s", out)
	}
}

// TestValidateRejectsHoldWithoutReason is the triage's second red-first test.
func TestValidateRejectsHoldWithoutReason(t *testing.T) {
	root := ledgerRepo(t)
	setHold(t, root, "codex", "4-1_four", `{"explained": false, "pr": 2201}`)

	code, _, errOut := runOf("validate", "--repo-root", root)
	if code != exitFail {
		t.Fatalf("of validate exit=%d; want %d for a hold with no reason; stderr=%q", code, exitFail, errOut)
	}
	if !strings.Contains(errOut, "4-1_four/metadata.json") || !strings.Contains(errOut, "hold") ||
		!strings.Contains(errOut, "reason") {
		t.Errorf("the finding does not name the cell, the hold and its reason:\n%s", errOut)
	}
}

// TestValidateHoldSchema pins the rest of the hold's schema: each row is one
// way a hold can be malformed, and each must fail `of validate` by name.
func TestValidateHoldSchema(t *testing.T) {
	for _, tc := range []struct {
		name, hold, want string
	}{
		{"an unknown key", `{"reason": "r", "explained": false, "note": "x"}`, `unknown field "note"`},
		// encoding/json matches field names case-insensitively, so a decode
		// into a struct accepts both of these (the #2251 review's finding 3).
		{"a key in another case", `{"REASON": "r", "Explained": false}`, `unknown field "REASON"`},
		{"a duplicate key", `{"reason": "a", "reason": "b", "explained": false}`, `duplicate field "reason"`},
		{"a blank reason", `{"reason": "  ", "explained": false}`, "reason"},
		{"no explained", `{"reason": "r"}`, "explained"},
		{"a string explained", `{"reason": "r", "explained": "no"}`, "explained"},
		{"a string pr", `{"reason": "r", "explained": true, "pr": "#2201"}`, "pr"},
		{"a zero pr", `{"reason": "r", "explained": true, "pr": 0}`, "pr"},
		{"a null hold", `null`, "hold"},
		{"an array hold", `[]`, "hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ledgerRepo(t)
			setHold(t, root, "codex", "4-1_four", tc.hold)
			code, _, errOut := runOf("validate", "--repo-root", root)
			if code != exitFail {
				t.Fatalf("of validate exit=%d; want %d; stderr=%q", code, exitFail, errOut)
			}
			if !strings.Contains(errOut, "4-1_four/metadata.json") || !strings.Contains(errOut, tc.want) {
				t.Errorf("finding lacks the cell or %q:\n%s", tc.want, errOut)
			}
		})
	}
	t.Run("a well-formed hold validates", func(t *testing.T) {
		root := ledgerRepo(t)
		if code, _, errOut := runOf("validate", "--repo-root", root); code != exitOK {
			t.Fatalf("of validate exit=%d on the fixture's own hold; stderr=%q", code, errOut)
		}
	})
}

// TestCellWriteKeepsAndChecksTheHold: `of cell write` is the hold's writer,
// so it must carry the record to disk and refuse a malformed one.
func TestCellWriteKeepsAndChecksTheHold(t *testing.T) {
	root := ledgerRepo(t)
	in := filepath.Join(t.TempDir(), "metadata.json")
	write(t, in, `{
  "scenario_id": "five",
  "details": {"assessment": {"agent_supports": "yes", "daemon_capability": "bug", "driver_capability": "ready"}},
  "hold": {"reason": "stop census", "explained": true, "pr": 2201}
}`)
	code, _, errOut := runOf("cell", "write", "--agent", "codex", "--scenario", "five", "--file", in, "--repo-root", root)
	if code != exitOK {
		t.Fatalf("of cell write exit=%d stderr=%q", code, errOut)
	}
	b, err := os.ReadFile(filepath.Join(root, "replaydata", "agents", "codex", "scenarios", "5-1_five", "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk struct {
		Hold *struct {
			Reason    string `json:"reason"`
			Explained bool   `json:"explained"`
			PR        int    `json:"pr"`
		} `json:"hold"`
	}
	if err := json.Unmarshal(b, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.Hold == nil || onDisk.Hold.Reason != "stop census" || !onDisk.Hold.Explained || onDisk.Hold.PR != 2201 {
		t.Fatalf("of cell write did not carry the hold to disk:\n%s", b)
	}

	write(t, in, `{"scenario_id": "five", "hold": {"explained": false}}`)
	code, _, errOut = runOf("cell", "write", "--agent", "codex", "--scenario", "five", "--file", in, "--repo-root", root)
	if code != exitFail || !strings.Contains(errOut, "reason") {
		t.Fatalf("of cell write exit=%d stderr=%q; want %d naming the missing reason", code, errOut, exitFail)
	}
	after, err := os.ReadFile(filepath.Join(root, "replaydata", "agents", "codex", "scenarios", "5-1_five", "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(b) {
		t.Errorf("a refused write changed the cell on disk")
	}
}

// TestLedgerSettledIncludesModelDeadCells pins "settled" to the predicate
// `of status --summary`'s core column uses (matrix.SettledState): observed, or
// the dead state the capability model derives. maturityRepo's codex has four
// observed core cells, foreground-subagent dead on disk, and
// background-subagent synthesized by the model with no directory.
func TestLedgerSettledIncludesModelDeadCells(t *testing.T) {
	root := maturityRepo(t)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))
	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)

	if got.Settled.Cells != 6 || got.Settled.Recordings != 4 {
		t.Errorf("settled = %d cells, %d recordings; want 6 cells, 4 recordings", got.Settled.Cells, got.Settled.Recordings)
	}
	structural := map[string]string{}
	for _, c := range got.Settled.List {
		if c.Structural {
			structural[c.Scenario] = c.Folder
		}
	}
	if len(structural) != 2 || structural["foreground-subagent"] != "foreground-subagent" {
		t.Errorf("structural cells = %v; want foreground-subagent (on disk) and background-subagent (modelled)", structural)
	}
	if folder, ok := structural["background-subagent"]; !ok || folder != "" {
		t.Errorf("background-subagent = %q, present %v; want the synthesized cell, with no folder", folder, ok)
	}
}

// TestLedgerReadsMultiAdapterBundles: run-cell-multi.sh's bundles live under
// _multi/, name their adapters in cross_adapter and the scenario by coverage
// id. One that names the agent counts; one that does not is not its run.
func TestLedgerReadsMultiAdapterBundles(t *testing.T) {
	root := ledgerRepo(t)
	runs := t.TempDir()
	multi := func(sub, runID string, adapters []string, startedAt, endedAt string) {
		writeJSONFixture(t, filepath.Join(runs, "_multi", sub, "run-manifest.json"), map[string]any{
			"run_id": runID, "scenario": "two", "verdict": "STAGED", "cross_adapter": adapters,
			"started_at": startedAt, "ended_at": endedAt,
		})
	}
	// rB, 2-1_two's recording, started 08:00:10Z: inside m1.
	multi("two-20261212T080000Z-111", "m1", []string{"claudecode", "codex"}, "2026-12-12T08:00:00Z", "2026-12-12T08:05:00Z")
	multi("two-20261212T090000Z-222", "m2", []string{"claudecode", "aider"}, "2026-12-12T09:00:00Z", "2026-12-12T09:05:00Z")
	// Two multi manifests that cannot say whose run they are: a bare null, and
	// one with no cross_adapter. Neither may vanish from the report.
	write(t, filepath.Join(runs, "_multi", "two-20261212T100000Z-333", "run-manifest.json"), "null\n")
	write(t, filepath.Join(runs, "_multi", "two-20261212T110000Z-444", "run-manifest.json"),
		`{"run_id": "m4", "scenario": "two", "verdict": "ERROR", "started_at": "2026-12-12T11:00:00Z", "ended_at": "2026-12-12T11:01:00Z"}`+"\n")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if intOr(got.Runs.Total, -1) != 1 || got.Runs.Outcomes["promoted"] != 1 {
		t.Fatalf("total=%d outcomes=%v; want the one multi run that names codex, promoted", intOr(got.Runs.Total, -1), got.Runs.Outcomes)
	}
	if len(got.Runs.List) != 1 || got.Runs.List[0].RunID != "m1" || got.Runs.List[0].Scenario != "two" {
		t.Errorf("runs = %+v; want m1 joined to scenario two", got.Runs.List)
	}
	if len(got.Runs.Unreadable) != 2 {
		t.Fatalf("unreadable = %+v; want the two multi bundles that name no adapter", got.Runs.Unreadable)
	}
	for _, u := range got.Runs.Unreadable {
		if !strings.Contains(u.Error, "cross_adapter") {
			t.Errorf("unreadable %+v; want an error naming the missing cross_adapter", u)
		}
	}
}

// TestLedgerNamesWhatItCannotCount: a bundle the ledger cannot read, a run of
// a scenario the agent has no cell for, and a run of another execution
// profile are each reported, never silently dropped from the counts.
func TestLedgerNamesWhatItCannotCount(t *testing.T) {
	root := ledgerRepo(t)
	runs := ledgerBundles(t)
	// A run-manifest.json that cannot be read: here a directory by that name.
	// A bundle with no manifest at all is a run still in progress, which
	// TestLedgerReportsARunInProgress covers.
	if err := os.MkdirAll(filepath.Join(runs, "codex", "2-1_two-20261213T000000Z", "run-manifest.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(runs, "codex", "2-1_two-20261213T010000Z", "run-manifest.json"), "{not json\n")
	write(t, filepath.Join(runs, "codex", "2-1_two-20261213T020000Z", "run-manifest.json"),
		`{"run_id": "x", "scenario": "2-1_two", "verdict": "ERROR", "ended_at": "2026-12-13T02:01:00Z"}`+"\n")
	bundle(t, runs, "codex/9-9_nine-20261213T030000Z", "b5", "9-9_nine", "ERROR", "2026-12-13T03:00:00Z", "2026-12-13T03:01:00Z")
	write(t, filepath.Join(runs, "codex", "2-1_two-20261213T040000Z", "run-manifest.json"),
		`{"run_id": "d1", "scenario": "2-1_two", "verdict": "STAGED", "execution_profile": "desktop-local", "started_at": "2026-12-13T04:00:00Z", "ended_at": "2026-12-13T04:01:00Z"}`+"\n")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if len(got.Runs.Unreadable) != 3 {
		t.Fatalf("unreadable = %+v; want the three broken bundles", got.Runs.Unreadable)
	}
	for i, want := range []string{"no readable run-manifest.json", "does not parse", "started_at"} {
		if !strings.Contains(got.Runs.Unreadable[i].Error, want) {
			t.Errorf("unreadable[%d] = %+v; want an error naming %q", i, got.Runs.Unreadable[i], want)
		}
	}
	if got.Runs.Unmatched != 1 || intOr(got.Runs.Total, -1) != 5 {
		t.Errorf("unmatched=%d total=%d; want the run of 9-9_nine counted (5) and reported unmatched (1)",
			got.Runs.Unmatched, intOr(got.Runs.Total, -1))
	}
	if intOr(got.Runs.Retries, -1) != 1 {
		t.Errorf("retries = %d; want 1, unchanged by runs that join no cell", intOr(got.Runs.Retries, -1))
	}

	code, out, _ := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK {
		t.Fatalf("text exit=%d", code)
	}
	for _, want := range []string{"UNREADABLE bundle", "1 run(s) name a scenario this agent has no cell for",
		"1 run(s) of another execution profile"} {
		if !strings.Contains(out, want) {
			t.Errorf("text output lacks %q:\n%s", want, out)
		}
	}
}

// TestLedgerGroupsHoldsByReason: holds are grouped by reason, and only the
// ones with explained:false count as not explained.
func TestLedgerGroupsHoldsByReason(t *testing.T) {
	root := ledgerRepo(t)
	setHold(t, root, "codex", "5-1_five", `{"reason": "post-turn flicker", "explained": true}`)
	setHold(t, root, "codex", "3-1_three", `{"reason": "stop census", "explained": false, "pr": 2201}`)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if got.Holds.Held != 3 || got.Holds.NotExplained != 2 {
		t.Errorf("holds = %d held, %d not explained; want 3 and 2", got.Holds.Held, got.Holds.NotExplained)
	}
	type group struct {
		cells        string
		notExplained int
	}
	groups := map[string]group{}
	for _, g := range got.Holds.ByReason {
		groups[g.Reason] = group{strings.Join(g.Cells, ","), g.NotExplained}
	}
	want := map[string]group{
		"post-turn flicker": {"4-1_four,5-1_five", 1},
		"stop census":       {"3-1_three", 1},
	}
	if len(groups) != len(want) {
		t.Fatalf("groups = %v; want %v", groups, want)
	}
	for reason, w := range want {
		if groups[reason] != w {
			t.Errorf("group %q = %+v; want %+v", reason, groups[reason], w)
		}
	}
}

// TestLedgerReportsAnInvalidHold: a hold `of validate` would reject is named
// by the ledger rather than counted or dropped.
func TestLedgerReportsAnInvalidHold(t *testing.T) {
	root := ledgerRepo(t)
	setHold(t, root, "codex", "5-1_five", `{"explained": false}`)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", filepath.Join(t.TempDir(), "none"))

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if got.Holds.Held != 1 || len(got.Holds.Invalid) != 1 || got.Holds.Invalid[0].Folder != "5-1_five" ||
		!strings.Contains(got.Holds.Invalid[0].Error, "reason") {
		t.Errorf("holds = %+v; want 4-1_four held and 5-1_five reported invalid for its reason", got.Holds)
	}
}

// TestLedgerArguments: the agent may come before or after the flags, the
// documented `of ledger <agent> --json` order included, and anything but one
// onboarded agent is a usage error.
func TestLedgerArguments(t *testing.T) {
	root := ledgerRepo(t)
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", ledgerBundles(t))
	if got := ledgerJSON(t, "--json", "--repo-root", root, "codex"); intOr(got.Runs.Total, -1) != 4 {
		t.Errorf("flags before the agent: total = %d; want 4", intOr(got.Runs.Total, -1))
	}
	runsDir := filepath.Join(t.TempDir(), "elsewhere")
	if got := ledgerJSON(t, "codex", "--runs-dir", runsDir, "--json", "--repo-root", root); got.Runs.Missing != "no bundles at "+runsDir {
		t.Errorf("--runs-dir: missing = %q; want it to override the environment", got.Runs.Missing)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no agent", []string{"--repo-root", root}, "want exactly one <agent>"},
		{"two agents", []string{"codex", "aider", "--repo-root", root}, "want exactly one <agent>"},
		{"an unknown agent", []string{"nobody", "--repo-root", root}, `"nobody" is not an onboarded agent`},
		{"an unknown profile", []string{"codex", "--profile", "web", "--repo-root", root}, "unknown execution profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, errOut := runOf(append([]string{"ledger"}, tc.args...)...)
			requireUsageError(t, code, errOut, tc.want)
		})
	}
}

// TestLedgerRetriesOfANeverRecordedCell: a cell with no committed recording
// counts retries from its first run — the number that matters most for a
// held cell that has never been promoted.
func TestLedgerRetriesOfANeverRecordedCell(t *testing.T) {
	root := ledgerRepo(t)
	runs := t.TempDir()
	bundle(t, runs, "codex/4-1_four-20261212T090000Z", "f1", "4-1_four", "ERROR", "2026-12-12T09:00:00Z", "2026-12-12T09:02:00Z")
	bundle(t, runs, "codex/4-1_four-20261212T100000Z", "f2", "4-1_four", "STAGED", "2026-12-12T10:00:00Z", "2026-12-12T10:02:00Z")
	bundle(t, runs, "codex/4-1_four-20261212T110000Z", "f3", "4-1_four", "STAGED", "2026-12-12T11:00:00Z", "2026-12-12T11:02:00Z")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	if intOr(got.Runs.Retries, -1) != 2 || len(got.Runs.Cells) != 1 || got.Runs.Cells[0].Retries != 2 {
		t.Errorf("retries = %d, cells = %+v; want 2 for 4-1_four's three runs and no recording",
			intOr(got.Runs.Retries, -1), got.Runs.Cells)
	}
}

// TestLedgerJoinEdges pins the two edges of the run↔recording join: a
// recording that started in the last second of a run (run-bundle.sh writes
// ended_at to the second, so it reads as later than ended_at at full
// precision), and a recording with no readable recording_started_at, which
// is counted as undated and joins nothing.
func TestLedgerJoinEdges(t *testing.T) {
	root := ledgerRepo(t)
	datedRecording(t, root, "codex", "3-1_three", "rE", "2026-12-14T10:05:00.4Z")
	recording(t, root, "codex", "2-1_two", "rU", false) // manifest {}: no recording_started_at
	runs := t.TempDir()
	bundle(t, runs, "codex/3-1_three-20261214T100000Z", "e1", "3-1_three", "STAGED", "2026-12-14T10:00:00Z", "2026-12-14T10:05:00Z")
	bundle(t, runs, "codex/2-1_two-20261214T120000Z", "u1", "2-1_two", "STAGED", "2026-12-14T12:00:00Z", "2026-12-14T12:05:00Z")
	t.Setenv("IRRLICHT_ONBOARD_RUNS_DIR", runs)

	got := ledgerJSON(t, "codex", "--json", "--repo-root", root)
	outcome := map[string]string{}
	for _, r := range got.Runs.List {
		outcome[r.RunID] = r.Outcome
	}
	if outcome["e1"] != "promoted" {
		t.Errorf("run e1 outcome = %q; want promoted: rE started inside e1's last second", outcome["e1"])
	}
	if outcome["u1"] != "STAGED" {
		t.Errorf("run u1 outcome = %q; want STAGED: an undated recording joins no run", outcome["u1"])
	}
	undated := map[string]int{}
	for _, c := range got.Runs.Cells {
		undated[c.Folder] = c.UndatedRecordings
	}
	if undated["2-1_two"] != 1 || undated["3-1_three"] != 0 {
		t.Errorf("undated recordings = %v; want 2-1_two: 1, 3-1_three: 0", undated)
	}
	code, out, _ := runOf("ledger", "codex", "--repo-root", root)
	if code != exitOK || !strings.Contains(out, "1 committed recording(s) carry no readable recording_started_at") {
		t.Errorf("text output (exit %d) does not name the undated recording:\n%s", code, out)
	}
}
