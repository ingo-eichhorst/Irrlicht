package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The `of record check` tests grade a staging directory synthesised from one
// committed recording: its curated events and transcript, plus a replay report
// copied from its golden — the shape run-cell.sh leaves behind when it ends at
// verdict "STAGED". The committed side (expected.jsonl and the recording the
// soft diff compares against) is copied into a temporary repo root, so a
// perturbation can never touch replaydata/.
//
// The source cell is opencode-v2/5-2_model-identification: it is small and its
// spec declares lifecycle phases, an observations block (model + tokens) and a
// transcript assertion, so three axes are exercised from real data. `of verify`
// grades its committed recording 5/5 phases, 2/2 observation assertions and
// 1/1 transcript assertion (`of verify --agent opencode-v2 --scenario
// model-identification`, run on b308a4684).
const (
	checkAgent     = "opencode-v2"
	checkFolder    = "5-2_model-identification"
	checkRecording = "2026-11-08-11-02-14_irrlichd-0.6.7+77576bf"
)

type checkFixture struct {
	repoRoot, staging string
}

func (f checkFixture) stagedCell() string {
	return filepath.Join(f.staging, "replaydata", "agents", checkAgent, "scenarios", checkFolder)
}

func (f checkFixture) stagedReport() string {
	return filepath.Join(f.staging, "reports", "staged.json")
}

func (f checkFixture) committedCell() string {
	return filepath.Join(f.repoRoot, "replaydata", "agents", checkAgent, "scenarios", checkFolder)
}

// newCheckFixture builds the temporary repo root and staging directory. It
// fails loudly when the committed source recording is gone, because a fixture
// that silently found nothing to copy would grade an empty directory.
func newCheckFixture(t *testing.T) checkFixture {
	t.Helper()
	source := filepath.Join(repoRootFromTest(t), "replaydata", "agents", checkAgent, "scenarios", checkFolder)
	recording := filepath.Join(source, "recordings", checkRecording)
	if _, err := os.Stat(recording); err != nil {
		t.Fatalf("source recording for the check fixture is missing: %v", err)
	}
	f := checkFixture{repoRoot: t.TempDir(), staging: t.TempDir()}

	copyFile(t, filepath.Join(source, "expected.jsonl"), filepath.Join(f.committedCell(), "expected.jsonl"))
	for _, name := range []string{"events.jsonl", "transcript.jsonl", "manifest.json", "transcript.jsonl.replay.json.golden"} {
		copyFile(t, filepath.Join(recording, name), filepath.Join(f.committedCell(), "recordings", checkRecording, name))
	}

	copyFile(t, filepath.Join(recording, "events.jsonl"), filepath.Join(f.stagedCell(), "events.jsonl"))
	copyFile(t, filepath.Join(recording, "transcript.jsonl"), filepath.Join(f.stagedCell(), "transcript.jsonl"))
	copyFile(t, filepath.Join(recording, "transcript.jsonl.replay.json.golden"), f.stagedReport())
	f.writeRunManifest(t, nil)
	return f
}

// writeRunManifest writes the run manifest run-cell.sh writes for a staged
// run of the fixture's cell, with overrides applied; a nil override value
// removes the key.
func (f checkFixture) writeRunManifest(t *testing.T, overrides map[string]any) {
	t.Helper()
	manifest := map[string]any{
		"adapter":           checkAgent,
		"scenario":          checkFolder,
		"verdict":           "STAGED",
		"execution_profile": "cli-local",
		// run-cell.sh writes absolute paths. They point at the directory the
		// run used, which is not where this fixture lives — check must derive
		// every path from its argument, never from these.
		"staging":                   "/nonexistent/.build/refresh/opencode-v2/5-2_model-identification-20261108T100213",
		"staged_fixture_events":     "/nonexistent/events.jsonl",
		"staged_report":             "/nonexistent/reports/staged.json",
		"committed_fixture_present": true,
	}
	for key, value := range overrides {
		if value == nil {
			delete(manifest, key)
		} else {
			manifest[key] = value
		}
	}
	writeJSONFixture(t, filepath.Join(f.staging, "run-manifest.json"), manifest)
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	write(t, to, string(b))
}

// perturb replaces old with replacement in path, and fails unless the bytes
// actually changed: a perturbation that matched nothing would leave the run
// green and make a red-expecting test assert against an unperturbed fixture.
func perturb(t *testing.T, path, old, replacement string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(b, []byte(old), []byte(replacement), 1)
	if bytes.Equal(changed, b) {
		t.Fatalf("perturbation %q did not change %s", old, path)
	}
	if err := os.WriteFile(path, changed, 0o644); err != nil {
		t.Fatal(err)
	}
}

// treeHash hashes every file path, mode and content under root, so a check
// that created, removed, renamed or rewrote anything changes the hash.
func treeHash(t *testing.T, root string) string {
	t.Helper()
	var entries []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		info, err := d.Info()
		if err != nil {
			return err
		}
		entry := rel + " " + info.Mode().String()
		if !d.IsDir() {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			entry += " " + hex.EncodeToString(sum[:])
		}
		entries = append(entries, entry)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("treeHash(%s) saw %d entries: hashing an empty tree proves nothing", root, len(entries))
	}
	sort.Strings(entries)
	sum := sha256.Sum256([]byte(strings.Join(entries, "\n")))
	return hex.EncodeToString(sum[:])
}

type checkOutput struct {
	Verdict string            `json:"verdict"`
	Reason  string            `json:"reason"`
	Axes    []checkOutputAxis `json:"axes"`
	Changed []struct {
		Field string `json:"field"`
	} `json:"changed"`
}

type checkOutputAxis struct {
	Axis    string `json:"axis"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
	// Report.Note is the observations report's note; no other axis's report
	// carries a "note" field.
	Report struct {
		Note string `json:"note"`
	} `json:"report"`
}

func (o checkOutput) find(t *testing.T, name string) checkOutputAxis {
	t.Helper()
	for _, a := range o.Axes {
		if a.Axis == name {
			return a
		}
	}
	t.Fatalf("no %q axis in the check output: %+v", name, o.Axes)
	return checkOutputAxis{}
}

func (o checkOutput) axis(t *testing.T, name string) string {
	t.Helper()
	return o.find(t, name).Verdict
}

func (o checkOutput) axisReason(t *testing.T, name string) string {
	t.Helper()
	return o.find(t, name).Reason
}

// changedFields joins the fields of the run's `changed` notes.
func (o checkOutput) changedFields() string {
	var fields []string
	for _, c := range o.Changed {
		fields = append(fields, c.Field)
	}
	return strings.Join(fields, ",")
}

func runCheckJSON(t *testing.T, f checkFixture) (int, checkOutput, string) {
	t.Helper()
	code, out, errs := runOf("record", "check", f.staging, "--repo-root", f.repoRoot, "--json")
	var parsed checkOutput
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("check --json did not print JSON (exit %d): %v\nstdout=%s\nstderr=%s", code, err, out, errs)
	}
	return code, parsed, errs
}

// wantAxes asserts every axis verdict at once, so a perturbation of one axis
// is also shown to leave the others as they were.
func wantAxes(t *testing.T, got checkOutput, want map[string]string) {
	t.Helper()
	for name, verdict := range want {
		if g := got.axis(t, name); g != verdict {
			t.Errorf("axis %s = %q, want %q (all axes: %+v)", name, g, verdict, got.Axes)
		}
	}
	if len(got.Axes) != len(want) {
		t.Errorf("check reported %d axes, want %d: %+v", len(got.Axes), len(want), got.Axes)
	}
}

// greenAxes is every axis verdict of the unperturbed fixture, with the
// overrides given as axis, verdict pairs.
func greenAxes(overrides ...string) map[string]string {
	axes := map[string]string{
		"state":           "pass",
		"observations":    "pass",
		"transcript":      "pass",
		"events":          "not_declared",
		"session_updates": "not_declared",
	}
	for i := 0; i+1 < len(overrides); i += 2 {
		axes[overrides[i]] = overrides[i+1]
	}
	return axes
}

// A staged run synthesised from a committed recording grades green on every
// declared axis, and the check writes nothing: neither the repo's replaydata/
// nor the staging directory changes.
func TestRecordCheckGradesStagedRunAndWritesNothing(t *testing.T) {
	f := newCheckFixture(t)
	repoBefore, stagingBefore := treeHash(t, f.repoRoot), treeHash(t, f.staging)

	code, got, errs := runCheckJSON(t, f)
	if code != exitOK {
		t.Fatalf("exit=%d, want 0; stderr=%s; output=%+v", code, errs, got)
	}
	if got.Verdict != "green" {
		t.Fatalf("verdict=%q, want green: %+v", got.Verdict, got)
	}
	wantAxes(t, got, greenAxes())

	// The text form too: it is what a person reads, and it must not write
	// anything either.
	code, out, errs := runOf("record", "check", f.staging, "--repo-root", f.repoRoot)
	if code != exitOK || !strings.Contains(out, "GREEN") {
		t.Fatalf("text check exit=%d, want 0 and GREEN; stdout=%s stderr=%s", code, out, errs)
	}

	if after := treeHash(t, f.repoRoot); after != repoBefore {
		t.Fatal("of record check changed the repo's replaydata/")
	}
	if after := treeHash(t, f.staging); after != stagingBefore {
		t.Fatal("of record check changed the staging directory")
	}
}

// Perturbing one lifecycle phase makes the run red, names the state axis, and
// leaves the other axes green.
func TestRecordCheckRedOnPerturbedPhase(t *testing.T) {
	f := newCheckFixture(t)
	// turn1_done expects the session to return to ready.
	perturb(t, filepath.Join(f.stagedCell(), "events.jsonl"), `"new_state":"ready"`, `"new_state":"working"`)

	code, got, _ := runCheckJSON(t, f)
	if code != exitFail || got.Verdict != "red" {
		t.Fatalf("exit=%d verdict=%q, want 1 and red: %+v", code, got.Verdict, got)
	}
	want := greenAxes("state", "fail")
	wantAxes(t, got, want)

	_, out, _ := runOf("record", "check", f.staging, "--repo-root", f.repoRoot)
	if !strings.Contains(out, "red axes: state") {
		t.Fatalf("text output must name the failing axis; got:\n%s", out)
	}
}

// Perturbing the staged replay report's model makes the observations axis
// red. tools/lib/record-check-mutations_test.sh removes the observations axis
// from `of record check` and requires THIS test to go red with the message
// below.
func TestRecordCheckRedOnPerturbedObservation(t *testing.T) {
	f := newCheckFixture(t)
	perturb(t, f.stagedReport(), `"model_name": "kolibri-1-4bit-b"`, `"model_name": "some-other-model"`)

	code, got, _ := runCheckJSON(t, f)
	if code != exitFail || got.Verdict != "red" {
		t.Fatalf("perturbed observation: exit=%d verdict=%q, want 1 and red: %+v", code, got.Verdict, got)
	}
	want := greenAxes("observations", "fail")
	wantAxes(t, got, want)
}

// Perturbing the staged transcript makes the transcript axis red: the
// assertion is graded against the staged transcript, not the committed one.
func TestRecordCheckRedOnPerturbedTranscript(t *testing.T) {
	f := newCheckFixture(t)
	perturb(t, filepath.Join(f.stagedCell(), "transcript.jsonl"), `"id":"kolibri-1-4bit-b"`, `"id":"some-other-model"`)

	code, got, _ := runCheckJSON(t, f)
	if code != exitFail || got.Verdict != "red" {
		t.Fatalf("exit=%d verdict=%q, want 1 and red: %+v", code, got.Verdict, got)
	}
	want := greenAxes("transcript", "fail")
	wantAxes(t, got, want)
}

// A metric that moved beyond tolerance against the newest committed recording
// is reported as a `changed` note and never turns the run red.
func TestRecordCheckSoftDiffIsChangedNotRed(t *testing.T) {
	f := newCheckFixture(t)
	perturb(t, f.stagedReport(), `"cum_input_tokens": 13057`, `"cum_input_tokens": 99999`)

	code, got, _ := runCheckJSON(t, f)
	if code != exitOK || got.Verdict != "green" {
		t.Fatalf("a soft drift must stay green: exit=%d verdict=%q: %+v", code, got.Verdict, got)
	}
	wantAxes(t, got, greenAxes())
	if fields := got.changedFields(); !strings.Contains(fields, "input_tokens") {
		t.Fatalf("changed notes = %v, want input_tokens", fields)
	}
}

// Event assertions are graded against the staged events. One of the two
// pid_discovered events is removed: the state axis still binds a pid, so only
// the events axis goes red.
func TestRecordCheckGradesEventAssertionsAgainstStagedEvents(t *testing.T) {
	f := newCheckFixture(t)
	expected := filepath.Join(f.committedCell(), "expected.jsonl")
	perturb(t, expected, `"transcript_assertions":`,
		`"event_assertions":[{"name":"the pid is discovered twice","where":{"kind":"pid_discovered"},"min_count":2}],"transcript_assertions":`)

	code, got, _ := runCheckJSON(t, f)
	want := greenAxes("events", "pass")
	if code != exitOK {
		t.Fatalf("declared event assertion on unperturbed events: exit=%d, want 0: %+v", code, got)
	}
	wantAxes(t, got, want)

	perturb(t, filepath.Join(f.stagedCell(), "events.jsonl"),
		`{"seq":105,"ts":"2026-11-08T11:02:27.456662+01:00","kind":"pid_discovered","session_id":"ses_e45640ddfffesBALpNnNZh9BY0","pid":12420}`+"\n", "")
	code, got, _ = runCheckJSON(t, f)
	want["events"] = "fail"
	if code != exitFail {
		t.Fatalf("event assertion broken on the staged events: exit=%d, want 1: %+v", code, got)
	}
	wantAxes(t, got, want)
}

// A declared assertion whose input the staging dir lacks is ungradable, never
// green: the session-update assertion below has no session_updates.jsonl to
// read.
func TestRecordCheckDeclaredButUnreadableAxisIsUngradable(t *testing.T) {
	f := newCheckFixture(t)
	perturb(t, filepath.Join(f.committedCell(), "expected.jsonl"), `"transcript_assertions":`,
		`"session_update_assertions":[{"name":"a frame arrives","where":{"type":"session_updated"},"min_count":1}],"transcript_assertions":`)

	code, got, _ := runCheckJSON(t, f)
	if code != exitUngradable || got.Verdict != "ungradable" {
		t.Fatalf("exit=%d verdict=%q, want 2 and ungradable: %+v", code, got.Verdict, got)
	}
	if v := got.axis(t, "session_updates"); v != "ungradable" {
		t.Fatalf("session_updates axis = %q, want ungradable", v)
	}
	if r := got.axisReason(t, "session_updates"); !strings.Contains(r, "session_updates.jsonl") {
		t.Fatalf("ungradable reason must name the missing file; got %q", r)
	}
}

// A staging directory without reports/staged.json cannot be graded on the
// observations axis: exit 2, never 0, and the reason names the file.
func TestRecordCheckMissingStagedReportIsUngradable(t *testing.T) {
	f := newCheckFixture(t)
	rm(t, f.stagedReport())

	code, got, _ := runCheckJSON(t, f)
	if code != exitUngradable || got.Verdict != "ungradable" {
		t.Fatalf("missing staged report: exit=%d verdict=%q, want 2 and ungradable: %+v", code, got.Verdict, got)
	}
	if v := got.axis(t, "observations"); v != "ungradable" {
		t.Fatalf("observations axis = %q, want ungradable", v)
	}
	if r := got.axisReason(t, "observations"); !strings.Contains(r, filepath.Join("reports", "staged.json")) {
		t.Fatalf("ungradable reason must name reports/staged.json; got %q", r)
	}
	// The axes that could be graded still are.
	if v := got.axis(t, "state"); v != "pass" {
		t.Fatalf("state axis = %q, want pass", v)
	}
}

// A replay report that parses but carries no summary would decode to a zero
// metric vector, which grades the model assertion red and an unasserted cell
// green, both from nothing read. It is ungradable instead.
func TestRecordCheckReportWithoutSummaryIsUngradable(t *testing.T) {
	f := newCheckFixture(t)
	write(t, f.stagedReport(), `{"schema_version": 1, "transitions": []}`+"\n")

	code, got, _ := runCheckJSON(t, f)
	if code != exitUngradable || got.axis(t, "observations") != "ungradable" {
		t.Fatalf("summary-less report: exit=%d, want 2 with observations ungradable: %+v", code, got)
	}
	if r := got.axisReason(t, "observations"); !strings.Contains(r, "summary") {
		t.Fatalf("ungradable reason must say the summary is missing; got %q", r)
	}
}

// Every way the run itself cannot be graded exits 2 with a named reason, and
// grades no axis.
func TestRecordCheckRunLevelRefusals(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(t *testing.T, f checkFixture)
		wantReason string
	}{
		{"no run manifest", func(t *testing.T, f checkFixture) {
			rm(t, filepath.Join(f.staging, "run-manifest.json"))
		}, "cannot read the run manifest"},
		{"run manifest does not parse", func(t *testing.T, f checkFixture) {
			write(t, filepath.Join(f.staging, "run-manifest.json"), "{not json\n")
		}, "run-manifest.json does not parse"},
		{"run did not stage", func(t *testing.T, f checkFixture) {
			f.writeRunManifest(t, map[string]any{"verdict": "ERROR", "error": "driver_tmux_session_survived"})
		}, `records verdict "ERROR"`},
		{"no execution profile", func(t *testing.T, f checkFixture) {
			f.writeRunManifest(t, map[string]any{"execution_profile": nil})
		}, "records no execution_profile"},
		{"unknown execution profile", func(t *testing.T, f checkFixture) {
			f.writeRunManifest(t, map[string]any{"execution_profile": "cloud"})
		}, `unknown execution profile "cloud"`},
		{"scenario escapes the cell", func(t *testing.T, f checkFixture) {
			f.writeRunManifest(t, map[string]any{"scenario": "../" + checkFolder})
		}, `field scenario="../5-2_model-identification" is not a plain directory name`},
		{"adapter escapes the agent", func(t *testing.T, f checkFixture) {
			f.writeRunManifest(t, map[string]any{"adapter": "../" + checkAgent})
		}, `field adapter="../opencode-v2" is not a plain directory name`},
		{"cell not committed", func(t *testing.T, f checkFixture) {
			f.writeRunManifest(t, map[string]any{"adapter": "no-such-agent"})
		}, "no committed cell"},
		{"no committed spec", func(t *testing.T, f checkFixture) {
			rm(t, filepath.Join(f.committedCell(), "expected.jsonl"))
		}, "the committed cell has no spec"},
		{"no staged fixture", func(t *testing.T, f checkFixture) {
			if err := os.RemoveAll(f.stagedCell()); err != nil {
				t.Fatal(err)
			}
		}, "no staged fixture at"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCheckFixture(t)
			tc.mutate(t, f)
			code, got, _ := runCheckJSON(t, f)
			if code != exitUngradable || got.Verdict != "ungradable" {
				t.Fatalf("exit=%d verdict=%q, want 2 and ungradable: %+v", code, got.Verdict, got)
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("reason=%q, want it to mention %q", got.Reason, tc.wantReason)
			}
			if len(got.Axes) != 0 {
				t.Fatalf("an ungradable run must grade no axis; got %+v", got.Axes)
			}
		})
	}
}

func TestRecordCheckUsage(t *testing.T) {
	code, _, errs := runOf("record", "check")
	requireUsageError(t, code, errs, "of record check <staging-dir>")
	code, _, errs = runOf("record", "check", "a", "b")
	requireUsageError(t, code, errs, "of record check <staging-dir>")
}

// verifyAxesOK runs `of record verify` on the fixture's committed recording
// and returns its per-axis verdicts. The parity tests below perturb the
// committed recording and the staged run identically, so both commands grade
// the same evidence against the same spec.
func verifyAxesOK(t *testing.T, f checkFixture) map[string]bool {
	t.Helper()
	code, out, errs := runOf("verify", "--agent", checkAgent, "--scenario", "model-identification",
		"--folder", checkFolder, "--repo-root", f.repoRoot, "--json")
	if code != exitOK && code != exitFail {
		t.Fatalf("of verify could not grade the fixture (exit %d): %s", code, errs)
	}
	var v struct {
		State          bool `json:"state_pass"`
		Observations   bool `json:"observations_pass"`
		Transcript     bool `json:"transcript_pass"`
		Events         bool `json:"events_pass"`
		SessionUpdates bool `json:"session_updates_pass"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("of verify --json did not print JSON: %v\n%s", err, out)
	}
	return map[string]bool{"state": v.State, "observations": v.Observations, "transcript": v.Transcript,
		"events": v.Events, "session_updates": v.SessionUpdates}
}

// perturbBoth applies one perturbation to a staged file and to the same file
// in the committed recording.
func perturbBoth(t *testing.T, f checkFixture, name, old, replacement string) {
	t.Helper()
	perturb(t, filepath.Join(f.stagedCell(), name), old, replacement)
	perturb(t, filepath.Join(f.committedCell(), "recordings", checkRecording, name), old, replacement)
}

// requireVerifyParity grades the fixture with both commands and requires every
// axis to agree: check's pass, known_failing and not_declared are verify's
// "ok". It also requires the check verdict and per-axis results the caller
// expects, so two commands that agree on a wrong answer still fail.
func requireVerifyParity(t *testing.T, f checkFixture, wantExit int, want map[string]string) {
	t.Helper()
	verify := verifyAxesOK(t, f)
	code, got, _ := runCheckJSON(t, f)
	for axis, ok := range verify {
		v := got.axis(t, axis)
		checkOK := v == "pass" || v == "known_failing" || v == "not_declared"
		if checkOK != ok {
			t.Errorf("axis %s: of record check says %q, of record verify says ok=%t", axis, v, ok)
		}
	}
	if code != wantExit {
		t.Errorf("check exit=%d, want %d: %+v", code, wantExit, got)
	}
	wantAxes(t, got, want)
}

// known_failing is graded per axis with `of record verify`'s rule, and each
// case runs verify on the same evidence. A known_failing cell's failing phase
// is accepted. An event assertion marked known_failing must fail, so one that
// passes is red. A transcript assertion takes no waiver: verify grades it by
// Pass alone (verify.go transcriptOK).
func TestRecordCheckKnownFailingMatchesVerify(t *testing.T) {
	spec := func(f checkFixture) string { return filepath.Join(f.committedCell(), "expected.jsonl") }
	eventWaiver := func(minCount int) string {
		return fmt.Sprintf(`"event_assertions":[{"name":"the pid is discovered","known_failing":true,"where":{"kind":"pid_discovered"},"min_count":%d}],"transcript_assertions":`, minCount)
	}

	t.Run("known_failing cell with a failing phase", func(t *testing.T) {
		f := newCheckFixture(t)
		perturb(t, spec(f), `"notes":`, `"known_failing":true,"notes":`)
		perturbBoth(t, f, "events.jsonl", `"new_state":"ready"`, `"new_state":"working"`)
		want := greenAxes("state", "known_failing")
		requireVerifyParity(t, f, exitOK, want)
	})
	t.Run("event waiver on a failing assertion", func(t *testing.T) {
		f := newCheckFixture(t)
		perturb(t, spec(f), `"transcript_assertions":`, eventWaiver(3))
		want := greenAxes("events", "known_failing")
		requireVerifyParity(t, f, exitOK, want)
	})
	t.Run("event waiver on a passing assertion", func(t *testing.T) {
		f := newCheckFixture(t)
		perturb(t, spec(f), `"transcript_assertions":`, eventWaiver(1))
		want := greenAxes("events", "fail")
		requireVerifyParity(t, f, exitFail, want)
	})
	t.Run("transcript waiver on a failing assertion", func(t *testing.T) {
		f := newCheckFixture(t)
		perturb(t, spec(f), `{"name":"the step ran on the launch model",`, `{"name":"the step ran on the launch model","known_failing":true,`)
		perturbBoth(t, f, "transcript.jsonl", `"id":"kolibri-1-4bit-b"`, `"id":"some-other-model"`)
		want := greenAxes("transcript", "fail")
		requireVerifyParity(t, f, exitFail, want)
	})
	t.Run("transcript waiver on a passing assertion", func(t *testing.T) {
		f := newCheckFixture(t)
		perturb(t, spec(f), `{"name":"the step ran on the launch model",`, `{"name":"the step ran on the launch model","known_failing":true,`)
		requireVerifyParity(t, f, exitOK, greenAxes())
	})
}

// A red axis is reported as red even when another axis could not be graded:
// a proven failure is not hidden behind "could not grade".
func TestRecordCheckRedOutranksUngradable(t *testing.T) {
	f := newCheckFixture(t)
	perturb(t, filepath.Join(f.stagedCell(), "events.jsonl"), `"new_state":"ready"`, `"new_state":"working"`)
	rm(t, f.stagedReport())

	code, got, _ := runCheckJSON(t, f)
	if code != exitFail || got.Verdict != "red" {
		t.Fatalf("a red axis beside an ungradable one: exit=%d verdict=%q, want 1 and red: %+v", code, got.Verdict, got)
	}
	want := greenAxes("state", "fail", "observations", "ungradable")
	wantAxes(t, got, want)
}

// A spec that declares nothing on any axis grades nothing, and that is exit 2,
// not a green run.
func TestRecordCheckSpecDeclaringNothingIsUngradable(t *testing.T) {
	f := newCheckFixture(t)
	write(t, filepath.Join(f.committedCell(), "expected.jsonl"),
		`{"schema_version":1,"scenario_id":"model-identification","source":"test"}`+"\n")

	code, got, _ := runCheckJSON(t, f)
	if code != exitUngradable || got.Verdict != "ungradable" {
		t.Fatalf("a spec that declares nothing: exit=%d verdict=%q, want 2 and ungradable: %+v", code, got.Verdict, got)
	}
	if !strings.Contains(got.Reason, "declares nothing to grade") {
		t.Fatalf("reason=%q, want it to say the spec declares nothing", got.Reason)
	}
}

// A staged events.jsonl line the phase validator cannot use would be skipped,
// and an absence invariant could then hold on the line it dropped. The state
// axis refuses it instead: both a line that does not decode and an event with
// no ts, which loadEvents also drops.
func TestRecordCheckUnreadableEventLineIsUngradable(t *testing.T) {
	for name, line := range map[string]string{
		"undecodable line": "this is not json {{{",
		"event with no ts": `{"seq":999,"kind":"pid_discovered","session_id":"ses_x","pid":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckFixture(t)
			events := filepath.Join(f.stagedCell(), "events.jsonl")
			b, err := os.ReadFile(events)
			if err != nil {
				t.Fatal(err)
			}
			write(t, events, string(b)+line+"\n")

			code, got, _ := runCheckJSON(t, f)
			if code != exitUngradable || got.axis(t, "state") != "ungradable" {
				t.Fatalf("an unreadable event line: exit=%d, want 2 with state ungradable: %+v", code, got)
			}
			if r := got.axisReason(t, "state"); !strings.Contains(r, "could not be read as events") {
				t.Fatalf("reason=%q, want it to say the line could not be read", r)
			}
		})
	}
}

// A metric that goes from zero in the committed recording to nonzero in the
// staged run is an infinite percentage delta (addNumDrift). encoding/json
// refuses +Inf, which made --json print nothing at all for such a run; found
// by grading claudecode/1-1_session-start's desktop-local recording.
func TestRecordCheckZeroToNonzeroDriftStillPrintsJSON(t *testing.T) {
	f := newCheckFixture(t)
	perturb(t, f.stagedReport(), `"cum_output_tokens": 111,`, `"estimated_cost_usd": 0.25, "cum_output_tokens": 111,`)

	code, got, _ := runCheckJSON(t, f)
	if code != exitOK || got.Verdict != "green" {
		t.Fatalf("a zero→nonzero drift must stay green: exit=%d verdict=%q: %+v", code, got.Verdict, got)
	}
	if fields := got.changedFields(); !strings.Contains(fields, "cost_usd") {
		t.Fatalf("changed notes = %v, want cost_usd", fields)
	}
}

// The soft-diff prior is the committed recording's TRANSCRIPT golden. A
// desktop-local recording also carries hooks.jsonl.replay.json.golden, whose
// summary is empty and which sorts first by name; taking the first golden
// reported every metric of an unchanged run as changed.
func TestRecordCheckPriorIsTheTranscriptGolden(t *testing.T) {
	f := newCheckFixture(t)
	write(t, filepath.Join(f.committedCell(), "recordings", checkRecording, "hooks.jsonl.replay.json.golden"),
		`{"schema_version": 1, "summary": {"total_events": 0}}`+"\n")

	code, got, _ := runCheckJSON(t, f)
	if code != exitOK || got.Verdict != "green" {
		t.Fatalf("exit=%d verdict=%q, want 0 and green: %+v", code, got.Verdict, got)
	}
	if len(got.Changed) != 0 {
		t.Fatalf("an unchanged run must report no changed notes; got %+v", got.Changed)
	}
}

// When the soft diff cannot run, check says so in its text output as well as
// in the JSON note, and says why. A committed transcript golden that is missing
// or unparsable used to leave the text byte-identical to a run that was diffed
// and found nothing, and the JSON note named the wrong cause for the corrupt
// one (foreman review of PR #2246, finding 2). The verdict does not change: the
// soft diff is never red.
func TestRecordCheckSaysWhenTheSoftDiffCouldNotRun(t *testing.T) {
	golden := func(f checkFixture) string {
		return filepath.Join(f.committedCell(), "recordings", checkRecording, "transcript.jsonl.replay.json.golden")
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, f checkFixture)
		cause string
	}{
		{"transcript golden missing", func(t *testing.T, f checkFixture) {
			if err := os.Remove(golden(f)); err != nil {
				t.Fatal(err)
			}
		}, "transcript golden is missing"},
		{"transcript golden unparsable", func(t *testing.T, f checkFixture) {
			write(t, golden(f), "{not json\n")
		}, "transcript golden is unparsable"},
		{"transcript golden unreadable", func(t *testing.T, f checkFixture) {
			// A directory in the golden's place: it exists, but reading it
			// fails, which is neither missing nor unparsable.
			if err := os.Remove(golden(f)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(golden(f), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "transcript golden could not be read"},
		{"no committed recording", func(t *testing.T, f checkFixture) {
			if err := os.RemoveAll(filepath.Join(f.committedCell(), "recordings")); err != nil {
				t.Fatal(err)
			}
		}, "no committed cli-local recording to diff against"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCheckFixture(t)
			tc.setup(t, f)
			assertSoftDiffNotRun(t, f, tc.cause)
		})
	}

	// The lock that keeps the line meaningful: a run that was diffed prints no
	// such line and carries no note.
	t.Run("a diffed run says nothing of the kind", func(t *testing.T) {
		f := newCheckFixture(t)
		_, got, _ := runCheckJSON(t, f)
		if note := got.find(t, "observations").Report.Note; note != "" {
			t.Errorf("JSON observations note = %q on a run that was diffed, want none", note)
		}
		_, text, _ := runOf("record", "check", f.staging, "--repo-root", f.repoRoot)
		if strings.Contains(text, "soft diff not run") {
			t.Errorf("text output says the soft diff did not run on a run that was diffed:\n%s", text)
		}
	})
}

// assertSoftDiffNotRun checks f's staged run and requires a green verdict whose
// JSON note and text output both say that the soft diff did not run, and why.
func assertSoftDiffNotRun(t *testing.T, f checkFixture, cause string) {
	t.Helper()
	code, got, _ := runCheckJSON(t, f)
	if code != exitOK || got.Verdict != "green" {
		t.Fatalf("exit=%d verdict=%q, want 0 and green (the soft diff is never red): %+v", code, got.Verdict, got)
	}
	note := got.find(t, "observations").Report.Note
	if !strings.Contains(note, "soft diff not run") || !strings.Contains(note, cause) {
		t.Errorf("JSON observations note = %q, want \"soft diff not run\" and %q", note, cause)
	}

	_, text, _ := runOf("record", "check", f.staging, "--repo-root", f.repoRoot)
	if !strings.Contains(text, "soft diff not run") || !strings.Contains(text, cause) {
		t.Errorf("text output does not say the soft diff did not run (%s):\n%s", cause, text)
	}
}
