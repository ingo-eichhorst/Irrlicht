package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/shard"
	"irrlicht/tools/onboarding-factory/internal/validate"
)

// runRecordCheck grades a staged run against the committed spec and writes
// nothing (#2229):
//
//	of record check <staging-dir> [--json] [--repo-root .]
//
// <staging-dir> is what run-cell.sh leaves behind when it ends at verdict
// "STAGED": run-manifest.json, the curated fixture under
// replaydata/agents/<agent>/scenarios/<folder>/, and reports/staged.json. The
// adapter, folder and execution profile come from run-manifest.json; every
// path is derived from <staging-dir>, never from the manifest's absolute paths,
// which name wherever the run happened to execute.
//
// It grades the same five axes `of record verify` grades for a committed
// recording against the committed cell's expected.jsonl: the lifecycle phases
// (state), the observations block (against reports/staged.json's summary), and
// the transcript, event and session-update assertions. Each axis is accepted by
// verify's rule for it (verify.go: stateOK … sessionUpdatesOK). It departs from
// verify on purpose in three places:
//
//   - what it will grade from: a missing or unreadable input, a summary-less
//     report, or a staged events.jsonl line the phase validator would drop
//     makes the axis ungradable, where verify skips or tolerates it
//     (internal/validate/staged.go);
//   - the soft diff's prior: the newest committed recording's transcript
//     golden, where verify diffs the newest recording against the one before
//     it through the first *.replay.json.golden by name (staged.go);
//   - a spec that declares nothing on any axis: check exits 2, where verify
//     passes it with 0 (gradeStagedRun, below).
//
// A metric that moved against that prior is a `changed` note, never red, as
// in verify. When there is no prior to diff against, the observations axis
// says why instead of printing nothing.
//
// Exit codes:
//
//	0 — every axis the spec declares held (known_failing as declared counts);
//	    a spec that declares nothing at all is 2, not 0;
//	1 — a declared assertion broke; the red axes are named;
//	2 — the run could not be graded: no run manifest, a run that did not stage,
//	    no committed cell or spec, or an axis whose input is missing or
//	    unreadable. A definite red on another axis still exits 1.
//
// Nothing here writes: no file under replaydata/ or the staging directory is
// created or changed (TestRecordCheckGradesStagedRunAndWritesNothing hashes
// both trees around a run).
func runRecordCheck(args []string, stdout, stderr io.Writer) int {
	request, err := parseCheckRequest(args)
	if err != nil {
		writeCommandError(stderr, "of record check", err)
		return exitUsage
	}
	result := gradeStagedRun(request.Staging, request.RepoRoot)
	if request.JSON {
		if err := writeJSON(stdout, result); err != nil {
			fmt.Fprintf(stderr, "of record check: encode: %v\n", err)
			return exitUsage
		}
	} else {
		printCheckText(stdout, result)
	}
	return result.exitCode()
}

const checkUsage = "usage: of record check <staging-dir> [--json] [--repo-root .]"

type checkRequest struct {
	Staging, RepoRoot string
	JSON              bool
}

// parseCheckRequest accepts the flags before or after <staging-dir>; the flag
// package alone stops at the first positional argument.
func parseCheckRequest(args []string) (checkRequest, error) {
	fs := newFlagSet("of record check")
	var (
		asJSON   = fs.Bool("json", false, "emit the per-axis verdicts as JSON")
		repoRoot = fs.String("repo-root", ".", "repository root holding the committed spec")
	)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return checkRequest{}, flagParseError{cause: err}
		}
		args = fs.Args()
		if len(args) == 0 {
			break
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
	if len(positional) != 1 {
		return checkRequest{}, errors.New(checkUsage)
	}
	return checkRequest{Staging: absRoot(positional[0]), RepoRoot: absRoot(*repoRoot), JSON: *asJSON}, nil
}

// The run-level verdicts, and the exit code each maps to.
const (
	checkGreen      = "green"
	checkRed        = "red"
	checkUngradable = "ungradable"
)

// The per-axis verdicts.
const (
	axisPass         = "pass"
	axisFail         = "fail"
	axisKnownFailing = "known_failing"
	axisNotDeclared  = "not_declared"
	axisUngradable   = "ungradable"
)

type checkAxis struct {
	Axis    string `json:"axis"`
	Verdict string `json:"verdict"`
	// Summary is the graded result; Reason says why an axis was not graded.
	Summary string `json:"summary,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Report  any    `json:"report,omitempty"`
}

type checkResult struct {
	Staging  string `json:"staging"`
	Adapter  string `json:"adapter,omitempty"`
	Scenario string `json:"scenario,omitempty"`
	Profile  string `json:"profile,omitempty"`
	Verdict  string `json:"verdict"`
	// Reason is set when the run as a whole could not be graded. Axes is then
	// empty, unless the spec declared nothing and every axis is not_declared.
	Reason  string              `json:"reason,omitempty"`
	Axes    []checkAxis         `json:"axes,omitempty"`
	Changed []validate.ObsDrift `json:"changed,omitempty"`
}

// exitUngradable is check's exit code for a run it could not grade. It is the
// same 2 as exitUsage: anything but a full grade is not a pass.
const exitUngradable = exitUsage

func (r checkResult) exitCode() int {
	switch r.Verdict {
	case checkGreen:
		return exitOK
	case checkRed:
		return exitFail
	default:
		return exitUngradable
	}
}

func (r checkResult) axesWith(verdict string) []string {
	var names []string
	for _, axis := range r.Axes {
		if axis.Verdict == verdict {
			names = append(names, axis.Axis)
		}
	}
	return names
}

// stagedRun is a staging directory resolved against the repository: where the
// committed spec lives and where the staged evidence lives.
type stagedRun struct {
	adapter, scenario string
	profile           matrix.ExecutionProfile
	specDir           string // committed cell: expected.jsonl + recordings/
	stagedDir         string // <staging>/replaydata/agents/<adapter>/scenarios/<folder>
	reportPath        string // <staging>/reports/staged.json
}

func gradeStagedRun(staging, repoRoot string) checkResult {
	result := checkResult{Staging: staging}
	run, err := loadStagedRun(staging, repoRoot)
	if err != nil {
		result.Verdict, result.Reason = checkUngradable, err.Error()
		return result
	}
	result.Adapter, result.Scenario, result.Profile = run.adapter, run.scenario, string(run.profile)
	result.Axes, result.Changed = gradeStagedAxes(run)
	switch {
	case len(result.axesWith(axisFail)) > 0:
		result.Verdict = checkRed
	case len(result.axesWith(axisUngradable)) > 0:
		result.Verdict = checkUngradable
	case len(result.axesWith(axisNotDeclared)) == len(result.Axes):
		// A spec that declares nothing grades nothing; that is not a pass.
		result.Verdict = checkUngradable
		result.Reason = fmt.Sprintf("%s declares nothing to grade", filepath.Join(run.specDir, "expected.jsonl"))
	default:
		result.Verdict = checkGreen
	}
	return result
}

type runManifest struct {
	Adapter          string `json:"adapter"`
	Scenario         string `json:"scenario"`
	Verdict          string `json:"verdict"`
	Error            string `json:"error"`
	ExecutionProfile string `json:"execution_profile"`
}

func loadStagedRun(staging, repoRoot string) (stagedRun, error) {
	manifestPath := filepath.Join(staging, "run-manifest.json")
	b, err := os.ReadFile(manifestPath)
	if err != nil {
		return stagedRun{}, fmt.Errorf("cannot read the run manifest: %w", err)
	}
	var m runManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return stagedRun{}, fmt.Errorf("%s does not parse: %w", manifestPath, err)
	}
	if m.Verdict != "STAGED" {
		return stagedRun{}, fmt.Errorf("the run did not stage: %s records verdict %q (error %q)", manifestPath, m.Verdict, m.Error)
	}
	for _, field := range []struct{ name, value string }{{"adapter", m.Adapter}, {"scenario", m.Scenario}} {
		if !isPlainName(field.value) {
			return stagedRun{}, fmt.Errorf("%s field %s=%q is not a plain directory name", manifestPath, field.name, field.value)
		}
	}
	if m.ExecutionProfile == "" {
		return stagedRun{}, fmt.Errorf("%s records no execution_profile", manifestPath)
	}
	profile, err := matrix.ParseExecutionProfile(m.ExecutionProfile)
	if err != nil {
		return stagedRun{}, fmt.Errorf("%s: %w", manifestPath, err)
	}
	run := stagedRun{
		adapter: m.Adapter, scenario: m.Scenario, profile: profile,
		specDir:    shard.AgentCellDir(repoRoot, m.Adapter, m.Scenario),
		stagedDir:  filepath.Join(staging, "replaydata", "agents", m.Adapter, "scenarios", m.Scenario),
		reportPath: filepath.Join(staging, "reports", "staged.json"),
	}
	if !isDir(run.specDir) {
		return stagedRun{}, fmt.Errorf("no committed cell %s/%s at %s (wrong --repo-root, or an unknown cell)", m.Adapter, m.Scenario, run.specDir)
	}
	if spec := filepath.Join(run.specDir, "expected.jsonl"); !fileExists(spec) {
		return stagedRun{}, fmt.Errorf("the committed cell has no spec: %s is missing", spec)
	}
	if !isDir(run.stagedDir) {
		return stagedRun{}, fmt.Errorf("no staged fixture at %s", run.stagedDir)
	}
	return run, nil
}

// isPlainName refuses an empty name and any name that is not a single path
// element, so a manifest field can never point a read outside its cell.
func isPlainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// gradeStagedAxes grades every axis, in `of record verify`'s order, and
// returns the observation drifts as the run's `changed` notes.
func gradeStagedAxes(run stagedRun) ([]checkAxis, []validate.ObsDrift) {
	state, err := validate.ValidateStagedState(run.specDir, run.stagedDir, run.profile)
	axes := []checkAxis{stateAxis(state, err)}

	obs, err := validate.ValidateStagedObservations(run.specDir, run.reportPath, run.profile)
	axes = append(axes, observationsAxis(obs, err))

	transcript, err := validate.ValidateStagedTranscript(run.specDir, run.stagedDir)
	axes = append(axes, recordAxis("transcript", "transcript", transcript, err, false))
	events, err := validate.ValidateStagedEvents(run.specDir, run.stagedDir)
	axes = append(axes, recordAxis("events", "event", events, err, true))
	updates, err := validate.ValidateStagedSessionUpdates(run.specDir, run.stagedDir)
	axes = append(axes, recordAxis("session_updates", "session-update", updates, err, true))

	var changed []validate.ObsDrift
	if obs != nil {
		changed = obs.Drifts
	}
	return axes, changed
}

func ungradableAxis(name string, err error) checkAxis {
	return checkAxis{Axis: name, Verdict: axisUngradable, Reason: err.Error()}
}

// stateAxis mirrors `of record verify`: a failing cell whose spec declares
// known_failing is accepted, and reported as such rather than as a pass.
func stateAxis(report *validate.ExpectedReport, err error) checkAxis {
	if err != nil {
		return ungradableAxis("state", err)
	}
	axis := checkAxis{Axis: "state", Summary: report.Summary, Report: report}
	switch {
	case len(report.Phases) == 0:
		axis.Verdict, axis.Reason = axisNotDeclared, "expected.jsonl declares no lifecycle phases"
	case report.Pass:
		axis.Verdict = axisPass
	case report.Meta.KnownFailing:
		axis.Verdict = axisKnownFailing
	default:
		axis.Verdict = axisFail
	}
	return axis
}

func observationsAxis(report *validate.ObservationReport, err error) checkAxis {
	if err != nil {
		return ungradableAxis("observations", err)
	}
	axis := checkAxis{Axis: "observations", Report: report,
		Summary: heldSummary(report.Asserts, func(a validate.ObsAssert) bool { return a.OK })}
	switch {
	case len(report.Asserts) == 0:
		axis.Verdict, axis.Reason = axisNotDeclared, "expected.jsonl declares no observation assertions"
	case report.Pass:
		axis.Verdict = axisPass
	default:
		axis.Verdict = axisFail
	}
	return axis
}

// recordAxis grades a record-assertion report with the rule `of record verify`
// applies to that axis (verify.go: transcriptOK, eventsOK, sessionUpdatesOK).
// With honorsWaivers, the axis is graded by RecordReport.ExpectedPass: an
// assertion marked known_failing must fail, so one that now passes is red too.
// Without it, as for transcript assertions, the report's Pass alone decides
// and known_failing waives nothing.
func recordAxis(name, kind string, report *validate.RecordReport, err error, honorsWaivers bool) checkAxis {
	if err != nil {
		return ungradableAxis(name, err)
	}
	if report == nil {
		return checkAxis{Axis: name, Verdict: axisNotDeclared,
			Reason: fmt.Sprintf("expected.jsonl declares no %s assertions", kind)}
	}
	axis := checkAxis{Axis: name, Report: report,
		Summary: heldSummary(report.Asserts, func(a validate.RecordAssertResult) bool { return a.OK })}
	accepted := report.Pass
	if honorsWaivers {
		accepted = report.ExpectedPass()
	}
	switch {
	case !accepted:
		axis.Verdict = axisFail
	case report.Pass:
		axis.Verdict = axisPass
	default:
		axis.Verdict = axisKnownFailing
	}
	return axis
}

func heldSummary[A any](asserts []A, ok func(A) bool) string {
	held := 0
	for _, a := range asserts {
		if ok(a) {
			held++
		}
	}
	return fmt.Sprintf("%d/%d assertion(s) held", held, len(asserts))
}

func printCheckText(stdout io.Writer, r checkResult) {
	if r.Reason != "" {
		fmt.Fprintf(stdout, "check %s: UNGRADABLE — %s\n", r.Staging, r.Reason)
		return
	}
	fmt.Fprintf(stdout, "check %s / %s (%s): %s\n", r.Adapter, r.Scenario, r.Profile, strings.ToUpper(r.Verdict))
	for _, axis := range r.Axes {
		printCheckAxis(stdout, axis)
	}
	if len(r.Changed) > 0 {
		fmt.Fprintln(stdout, "  changed vs the newest committed recording (notes, never red):")
		for _, d := range r.Changed {
			fmt.Fprintf(stdout, "    ~ %s: %s → %s\n", d.Field, d.Prior, d.Current)
		}
	}
	if red := r.axesWith(axisFail); len(red) > 0 {
		fmt.Fprintf(stdout, "red axes: %s\n", strings.Join(red, ", "))
	}
	if ungradable := r.axesWith(axisUngradable); len(ungradable) > 0 {
		fmt.Fprintf(stdout, "ungradable axes: %s\n", strings.Join(ungradable, ", "))
	}
}

func printCheckAxis(stdout io.Writer, axis checkAxis) {
	detail := axis.Summary
	if axis.Reason != "" {
		detail = axis.Reason
	}
	fmt.Fprintf(stdout, "  %-16s %s — %s\n", axis.Axis+":", axis.Verdict, detail)
	switch report := axis.Report.(type) {
	case *validate.ExpectedReport:
		for _, phase := range report.Phases {
			if !phase.Pass {
				fmt.Fprintf(stdout, "    ✗ %s: %s\n", phase.Phase, phase.Reason)
			}
		}
	case *validate.ObservationReport:
		printObservationAsserts(stdout, report.Asserts)
		// The note says why the soft diff did not run; without it, a run
		// that could not be diffed prints what an unchanged one prints.
		if report.Note != "" {
			fmt.Fprintf(stdout, "    ! %s\n", report.Note)
		}
	case *validate.RecordReport:
		printRecordAsserts(stdout, report.Asserts)
	}
}
