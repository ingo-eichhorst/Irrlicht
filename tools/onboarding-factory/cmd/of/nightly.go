package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/righome"
)

// runNightly dispatches the nightly verbs (#2231):
//
//	of nightly due --agents a,b [--json]   (what the scheduled night has to run)
//	of nightly report <night-dir> [--json]
//	of nightly outcome <night-dir> [--body a]
//	                                       (per agent: verdict, concluded, verified)
//	of nightly select --agent a [--cells core|canary|all|<name,name>] [--repo-root .]
//	of nightly grade                       (one cells.jsonl line on stdin)
//	of nightly control --tested v --verified v [--version-only]
//	                                       (one cell's attempt lines on stdin)
//	of nightly unisolatable                (the columns --shared-host must not drive)
//
// scripts/nightly.sh DRIVES a night and only records facts into a night dir;
// `report` is the JUDGE: it reads those facts and decides every verdict, so the
// rules live in one place and are unit-tested. Nothing here calls an LLM.
//
// `grade` gives the driver that same judge for the one decision it must take
// mid-night, whether an attempt is red and so to be retried, so the rule is not
// retyped in bash. It prints "<outcome><TAB><reason>".
func runNightly(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "due":
			return runNightlyDue(args[1:], stdout, stderr)
		case "report":
			return runNightlyReport(args[1:], stdout, stderr)
		case "outcome":
			return runNightlyOutcome(args[1:], stdout, stderr)
		case "select":
			return runNightlySelect(args[1:], stdout, stderr)
		case "unisolatable":
			return runNightlyUnisolatable(stdout)
		case "grade":
			return runNightlyGrade(stdin, stdout, stderr)
		case "control":
			return runNightlyControl(args[1:], stdin, stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "usage: of nightly due --agents a,b [--json] | of nightly report <night-dir> [--json] | of nightly outcome <night-dir> [--body a] | of nightly select --agent a [--cells core|canary|all|<names>] [--repo-root .] | of nightly grade | of nightly control --tested v --verified v [--version-only] | of nightly unisolatable")
	return exitUsage
}

// File names inside a night dir. nightly.sh writes the first two and, last,
// the marker; the judge writes the last two.
const (
	nightMetaFile   = "night.json"
	nightCellsFile  = "cells.jsonl"
	nightCompleteFn = "complete"
	nightReportMD   = "report.md"
	nightReportJSON = "report.json"
)

// The verdicts. A cell attempt is green, yellow, red or not_run; a night is
// green, yellow or red.
const (
	verdictGreen  = "green"
	verdictYellow = "yellow"
	verdictRed    = "red"
	verdictNotRun = "not_run"
)

const agentStatusNotRun = "not_run"

// nightMeta is night.json: what the night ran against and what each agent's
// detection and preflight said.
type nightMeta struct {
	Schema     int    `json:"schema"`
	Night      string `json:"night"`
	Host       string `json:"host"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at"`
	Ref        string `json:"ref"`
	RefEnd     string `json:"ref_end"`
	SharedHost bool   `json:"shared_host"`
	// Versions is which versions the night tested: "installed" (or absent, an
	// N1 night) or "latest".
	Versions string       `json:"versions"`
	Agents   []nightAgent `json:"agents"`
	// ReplaydataChanged is whether replaydata/ differed from the ref at the
	// end of the night. A pointer: nil means the driver never recorded it,
	// which is not the same answer as "no change".
	ReplaydataChanged *bool `json:"replaydata_changed"`
	// Halted is why the night stopped all live driving, or empty. The scheduled
	// night reads it before it starts another night on the same host.
	Halted string `json:"halted,omitempty"`
}

// nightAgent is one agent's detection and preflight. Status is "ready" or
// "not_run"; Cells lists the cells selected for a ready agent.
type nightAgent struct {
	Agent       string   `json:"agent"`
	Installed   string   `json:"installed"`
	Verified    string   `json:"verified"`
	Latest      string   `json:"latest"`
	LatestError string   `json:"latest_error"`
	Status      string   `json:"status"`
	Reason      string   `json:"reason"`
	Cells       []string `json:"cells"`
	// Tested is the version under test of a latest-versions night; empty when
	// the night tests whatever is installed.
	Tested string `json:"tested,omitempty"`
	// Login is set when the agent ran in a home of its own: "unchecked" until the
	// end of the night, then "ok" or what was wrong with it (loginReasons).
	Login string `json:"login,omitempty"`
}

// cellAttempt is one line of cells.jsonl: the raw facts of one run-cell
// attempt. It carries no verdict; gradeAttempt derives it. The pointer fields
// are nil when that step did not run.
type cellAttempt struct {
	Agent           string   `json:"agent"`
	Cell            string   `json:"cell"`
	Attempt         int      `json:"attempt"`
	RunRC           *int     `json:"run_rc"`
	ManifestVerdict string   `json:"manifest_verdict"`
	Error           string   `json:"error"`
	FailureCode     string   `json:"failure_code"`
	Stderr          string   `json:"stderr"`
	CheckExit       *int     `json:"check_exit"`
	CheckAxes       []string `json:"check_axes"`
	CheckReason     string   `json:"check_reason"`
	ShapeExit       *int     `json:"shape_exit"`
	ShapeReason     string   `json:"shape_reason"`
	Bundle          string   `json:"bundle"`
	// Halted is set on a line the driver writes for a cell it never drove
	// because an earlier cell left the host unsafe (a failed config restore, a
	// leaked session, a timeout); it carries the reason. Such a line has no
	// run facts.
	Halted string `json:"halted"`
	// Role is empty for an attempt on the version under test and "control" for
	// the cell's control run on the verified version.
	Role string `json:"role"`
	// NotRun is set on a control line whose run was never started (no recipe, a
	// failed install, a preflight that was not ready); it carries the reason.
	NotRun string `json:"not_run"`
	// VersionRequested is the version the driver put on PATH, empty on an
	// installed-versions night. VersionStart and VersionEnd are the run
	// manifest's agent_cli_version_start and _end.
	VersionRequested string `json:"version_requested"`
	VersionStart     string `json:"version_start"`
	VersionEnd       string `json:"version_end"`
	// SessionVersions is which agent versions wrote the run's sessions, read from
	// the transcript, "unknown" for one that could not be read. Absent for an
	// agent whose transcript is not read for it, and for a run with no transcript.
	SessionVersions []string `json:"session_versions"`
	// facts is not in the line: readNightDir reads it from the kept check result.
	facts checkFacts
}

// preStagingRCs are run-cell.sh's refusals before anything is staged: 1 (bad
// arguments, a failed precheck, an unknown cell), 2 (a not-applicable or
// cross-adapter cell), 3 (a step type the driver lacks), 4 (a semantic gap) and
// 5 (a runtime block it cannot honour). They leave no run manifest, and with no
// manifest they are NOT RUN. Read from run-cell.sh's exit calls; any other
// code with no manifest (75, a timeout's 124) is red.
var preStagingRCs = []int{1, 2, 3, 4, 5}

type attemptVerdict struct {
	Outcome string
	Reason  string
}

func intOf(p *int) string {
	if p == nil {
		return "not run"
	}
	return fmt.Sprint(*p)
}

// gradeAttempt turns one attempt's facts into its verdict, holding it to the
// version it was asked for.
func gradeAttempt(a cellAttempt) attemptVerdict {
	return gradeAttemptAs(a, a.VersionRequested)
}

// gradeFacts grades an attempt without looking at its version.
func gradeFacts(a cellAttempt) attemptVerdict {
	if a.Halted != "" {
		return attemptVerdict{verdictNotRun, a.Halted}
	}
	if a.NotRun != "" {
		return attemptVerdict{verdictNotRun, a.NotRun}
	}
	switch a.ManifestVerdict {
	case "":
		if a.RunRC != nil && slices.Contains(preStagingRCs, *a.RunRC) {
			return attemptVerdict{verdictNotRun, firstNonEmpty(a.Stderr, fmt.Sprintf("run-cell exited %d before staging", *a.RunRC))}
		}
		return attemptVerdict{verdictRed, fmt.Sprintf("run-cell exited %s and left no run manifest", intOf(a.RunRC))}
	case "ERROR":
		return attemptVerdict{verdictRed, errorReason(a)}
	case "STAGED":
		return gradeStaged(a)
	}
	return attemptVerdict{verdictRed, fmt.Sprintf("run manifest records the unknown verdict %q", a.ManifestVerdict)}
}

func errorReason(a cellAttempt) string {
	r := "run ended in ERROR: " + firstNonEmpty(a.Error, "no error code")
	if a.FailureCode != "" {
		r += " (classified " + a.FailureCode + ")"
	}
	return r
}

func gradeStaged(a cellAttempt) attemptVerdict {
	if a.CheckExit == nil {
		return attemptVerdict{verdictRed, "the run staged but `of record check` never ran"}
	}
	switch *a.CheckExit {
	case 0:
	case 1:
		return attemptVerdict{verdictRed, "the spec broke on axis " + firstNonEmpty(strings.Join(a.CheckAxes, ", "), "(none named)")}
	default:
		// 2, and any other code: the run could not be graded. Never green.
		return attemptVerdict{verdictRed, "ungradable: " + firstNonEmpty(a.CheckReason, fmt.Sprintf("`of record check` exited %d", *a.CheckExit))}
	}
	if a.ShapeExit == nil {
		return attemptVerdict{verdictYellow, "format diff did not run"}
	}
	switch *a.ShapeExit {
	case 0:
		return attemptVerdict{verdictGreen, ""}
	case 1:
		return attemptVerdict{verdictYellow, "transcript format changed: " + firstNonEmpty(a.ShapeReason, "see of shape")}
	}
	return attemptVerdict{verdictYellow, "format diff could not run: " + firstNonEmpty(a.ShapeReason, fmt.Sprintf("`of shape` exited %d", *a.ShapeExit))}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// cellVerdict is a cell's final verdict across its attempts.
type cellVerdict struct {
	Agent       string `json:"agent"`
	Cell        string `json:"cell"`
	Verdict     string `json:"verdict"`
	Reason      string `json:"reason,omitempty"`
	Flaky       bool   `json:"flaky,omitempty"`
	Attribution string `json:"attribution,omitempty"`
	Attempts    int    `json:"attempts"`
	Halted      bool   `json:"halted,omitempty"`
	Bundle      string `json:"bundle,omitempty"`
	checkFacts
	// The rest is set on a latest-versions night only (attributeCell).
	Tested            string          `json:"tested,omitempty"`
	AttributionReason string          `json:"attribution_reason,omitempty"`
	Control           *controlVerdict `json:"control,omitempty"`
}

// checkFacts is what the kept check result of an attempt that passed says beyond
// its exit code. A cell takes them from the attempt that decided it.
type checkFacts struct {
	// KnownFailing is set when `of record check` accepted the run only because
	// its spec is marked known_failing. It says what passed ("0/5 phases passed").
	// Such a run is not red, and it is no evidence that the version works.
	KnownFailing string `json:"known_failing,omitempty"`
	// CheckUnread is why that is not known.
	CheckUnread string `json:"check_unread,omitempty"`
}

// readCheckFacts reads the check result nightly.sh kept of a, under the name its
// run_attempt gives it. It asks nothing of an attempt that did not pass.
func readCheckFacts(dir string, a cellAttempt) checkFacts {
	if a.CheckExit == nil || *a.CheckExit != exitOK {
		return checkFacts{}
	}
	name := fmt.Sprintf("logs/%s-%s-%s.check.json", a.Agent, a.Cell, firstNonEmpty(a.Role, strconv.Itoa(a.Attempt)))
	var res checkResult
	b, err := fs.ReadFile(os.DirFS(dir), name)
	if err == nil {
		err = json.Unmarshal(b, &res)
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err // name is said below, and the night dir is the reader's
	}
	if err != nil {
		return checkFacts{CheckUnread: fmt.Sprintf("%s: %v", name, err)}
	}
	if res.Verdict != checkGreen || len(res.Axes) == 0 {
		return checkFacts{CheckUnread: name + " holds no graded green result"}
	}
	var known []string
	for _, axis := range res.Axes {
		if axis.Verdict == axisKnownFailing {
			known = append(known, firstNonEmpty(axis.Summary, axis.Axis))
		}
	}
	return checkFacts{KnownFailing: strings.Join(known, ", ")}
}

// gradeCell decides a cell from its attempts, in order. A red first attempt is
// retried once by the driver: green on the retry is a flaky green, red again
// stays red. A cell that is not red the first time is final. tested is the version
// under test, empty on an installed-versions night.
func gradeCell(agent, cell, tested string, attempts []cellAttempt) cellVerdict {
	grade := func(a cellAttempt) attemptVerdict {
		return gradeAttemptAs(a, firstNonEmpty(tested, a.VersionRequested))
	}
	cv := cellVerdict{Agent: agent, Cell: cell, Attempts: len(attempts)}
	if len(attempts) == 0 {
		cv.Verdict, cv.Reason = verdictRed, "selected but no attempt was recorded"
		return cv
	}
	first := grade(attempts[0])
	cv.Verdict, cv.Reason, cv.Bundle = first.Outcome, first.Reason, attempts[0].Bundle
	cv.Halted = attempts[0].Halted != ""
	if first.Outcome != verdictRed {
		cv.checkFacts = attempts[0].facts
		return cv
	}
	if len(attempts) < 2 {
		cv.Reason += "; no retry was recorded"
		cv.Attribution = attributionUnattributed
		return cv
	}
	second := grade(attempts[1])
	cv.Bundle = attempts[1].Bundle
	if second.Outcome == verdictGreen || second.Outcome == verdictYellow {
		cv.Verdict, cv.Flaky, cv.checkFacts = second.Outcome, true, attempts[1].facts
		cv.Reason = "flaky: attempt 1 was red (" + first.Reason + ")"
		if second.Reason != "" {
			cv.Reason += "; attempt 2: " + second.Reason
		}
		return cv
	}
	cv.Reason = first.Reason + "; retry: " + firstNonEmpty(second.Reason, second.Outcome)
	cv.Attribution = attributionUnattributed
	return cv
}

// nightReport is report.json.
type nightReport struct {
	Night   string        `json:"night"`
	Host    string        `json:"host"`
	Ref     string        `json:"ref"`
	Verdict string        `json:"verdict"`
	Reasons []string      `json:"reasons,omitempty"`
	Agents  []agentReport `json:"agents"`
	Cells   []cellVerdict `json:"cells"`
	// Versions is "latest" on a latest-versions night, absent otherwise.
	Versions string `json:"versions,omitempty"`
}

type agentReport struct {
	nightAgent
	Green, Yellow, Red, NotRun int
}

// nightDir is a night dir read in full.
type nightDir struct {
	meta     nightMeta
	attempts []cellAttempt
	complete bool
}

// readNightDir reads night.json and cells.jsonl strictly: an unknown field, a
// line that does not parse, or a missing file is an error, never a smaller
// night. The dir's `complete` marker is only looked for, not read.
func readNightDir(dir string) (nightDir, error) {
	var nd nightDir
	b, err := os.ReadFile(filepath.Join(dir, nightMetaFile)) // #nosec G703 -- the operator-named night dir
	if err != nil {
		return nd, fmt.Errorf("cannot read %s: %w", nightMetaFile, err)
	}
	if err := decodeStrict(b, &nd.meta); err != nil {
		return nd, fmt.Errorf("%s does not parse: %w", nightMetaFile, err)
	}
	if nd.meta.Ref == "" {
		return nd, fmt.Errorf("%s records no ref", nightMetaFile)
	}
	if err := checkNightVersions(nd.meta); err != nil {
		return nd, err
	}
	f, err := os.Open(filepath.Join(dir, nightCellsFile)) // #nosec G703 -- the operator-named night dir
	if err != nil {
		return nd, fmt.Errorf("cannot read %s: %w", nightCellsFile, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var a cellAttempt
		if err := decodeStrict(line, &a); err != nil {
			return nd, fmt.Errorf("%s line %d does not parse: %w", nightCellsFile, n, err)
		}
		if a.Agent == "" || a.Cell == "" || a.Attempt < 1 {
			return nd, fmt.Errorf("%s line %d names no agent, cell or attempt number", nightCellsFile, n)
		}
		if a.Role != "" && a.Role != roleControl {
			return nd, fmt.Errorf("%s line %d has the unknown role %q", nightCellsFile, n, a.Role)
		}
		a.facts = readCheckFacts(dir, a)
		nd.attempts = append(nd.attempts, a)
	}
	if err := sc.Err(); err != nil {
		return nd, fmt.Errorf("cannot read %s: %w", nightCellsFile, err)
	}
	_, err = os.Stat(filepath.Join(dir, nightCompleteFn)) // #nosec G703 -- the operator-named night dir
	nd.complete = err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nd, fmt.Errorf("cannot look for the %s marker: %w", nightCompleteFn, err)
	}
	return nd, nil
}

func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

// splitAttempts separates the control runs from the attempts on the version
// under test, both keyed by agent and cell, the attempts in order.
func splitAttempts(attempts []cellAttempt) (byCell, controls map[[2]string][]cellAttempt) {
	byCell, controls = map[[2]string][]cellAttempt{}, map[[2]string][]cellAttempt{}
	for _, a := range attempts {
		k := [2]string{a.Agent, a.Cell}
		if a.Role == roleControl {
			controls[k] = append(controls[k], a)
			if _, ok := byCell[k]; !ok {
				byCell[k] = nil // a cell with only a control line is still graded
			}
			continue
		}
		byCell[k] = append(byCell[k], a)
	}
	for k := range byCell {
		slices.SortStableFunc(byCell[k], func(x, y cellAttempt) int { return x.Attempt - y.Attempt })
	}
	return byCell, controls
}

// judgeNight decides every verdict of a night.
func judgeNight(nd nightDir) nightReport {
	rep := nightReport{Night: nd.meta.Night, Host: nd.meta.Host, Ref: nd.meta.Ref}
	if nd.meta.Versions == versionsLatest {
		rep.Versions = versionsLatest
	}
	byCell, controls := splitAttempts(nd.attempts)
	judge := func(ag nightAgent, k [2]string) cellVerdict {
		cv := gradeCell(k[0], k[1], ag.Tested, byCell[k])
		if nd.meta.Versions == versionsLatest {
			attributeCell(&cv, ag, byCell[k], controls[k])
		}
		return cv
	}
	seen := map[[2]string]bool{}
	for _, ag := range nd.meta.Agents {
		ar := agentReport{nightAgent: ag}
		for _, cell := range ag.Cells {
			k := [2]string{ag.Agent, cell}
			seen[k] = true
			cv := judge(ag, k)
			ar.count(cv.Verdict)
			rep.Cells = append(rep.Cells, cv)
		}
		rep.Agents = append(rep.Agents, ar)
	}
	// An attempt for a cell no agent entry selected is evidence the driver and
	// night.json disagree; it is graded rather than dropped.
	keys := make([][2]string, 0, len(byCell))
	for k := range byCell {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(x, y [2]string) int { return strings.Compare(x[0]+"/"+x[1], y[0]+"/"+y[1]) })
	for _, k := range keys {
		cv := judge(nightAgent{}, k)
		cv.Reason = "attempt recorded for a cell night.json did not select; " + cv.Reason
		cv.Verdict = verdictRed
		rep.Cells = append(rep.Cells, cv)
	}
	rep.Verdict, rep.Reasons = nightVerdict(nd, rep.Cells)
	return rep
}

func (ar *agentReport) count(verdict string) {
	switch verdict {
	case verdictGreen:
		ar.Green++
	case verdictYellow:
		ar.Yellow++
	case verdictRed:
		ar.Red++
	default:
		ar.NotRun++
	}
}

// nightVerdict is the night's verdict and, when it is red, every reason. The
// night is red when any cell is red, zero cells ran, the complete marker is
// missing, the ref or replaydata/ changed under it, or an agent's login did. Yellow when a cell is
// yellow or flaky and nothing is red.
func nightVerdict(nd nightDir, cells []cellVerdict) (string, []string) {
	var reasons []string
	ran, yellow := 0, false
	var halted []string
	for _, c := range cells {
		switch c.Verdict {
		case verdictRed:
			reasons = append(reasons, redCellReason(c))
			ran++
		case verdictNotRun:
			// A cell the night selected and could not run: a refusal before
			// staging (a coexist bind failure, a home isolation failure) is
			// not a finding, and must not vanish inside a green night.
			yellow = true
			if c.Halted {
				halted = append(halted, c.Reason)
			}
		case verdictYellow:
			yellow = true
			ran++
		case verdictGreen:
			yellow = yellow || c.Flaky
			ran++
		}
	}
	if len(halted) > 0 {
		reasons = append(reasons, fmt.Sprintf("the night halted all live driving (%s); %d cell(s) were never driven", halted[0], len(halted)))
	}
	if ran == 0 {
		reasons = append(reasons, "zero cells ran: a night that checked nothing is not green")
	}
	if !nd.complete {
		reasons = append(reasons, "the complete marker is missing: the night did not finish")
	}
	reasons = append(reasons, driftReasons(nd.meta)...)
	reasons = append(reasons, loginReasons(nd.meta)...)
	if len(reasons) > 0 {
		return verdictRed, reasons
	}
	if yellow {
		return verdictYellow, nil
	}
	return verdictGreen, nil
}

// redCellReason names a red cell and, on a latest-versions night, its attribution.
func redCellReason(c cellVerdict) string {
	r := fmt.Sprintf("%s/%s is red", c.Agent, c.Cell)
	if c.AttributionReason != "" {
		r += " on " + firstNonEmpty(c.Tested, "an unrecorded version") + " (" + c.Attribution + ")"
	}
	return r
}

// driftReasons: the night is one frozen ref, and replaydata/ is never edited by
// it. Evidence of either moving, or no evidence either way once the night
// completed, is red.
func driftReasons(m nightMeta) []string {
	var r []string
	switch {
	case m.RefEnd == "":
		r = append(r, "the end-of-night ref was not recorded, so the ref cannot be confirmed unchanged")
	case m.RefEnd != m.Ref:
		r = append(r, fmt.Sprintf("the ref moved during the night: %s -> %s", short(m.Ref), short(m.RefEnd)))
	}
	switch {
	case m.ReplaydataChanged == nil:
		r = append(r, "the end-of-night replaydata/ check was not recorded")
	case *m.ReplaydataChanged:
		r = append(r, "replaydata/ changed during the night")
	}
	return r
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func runNightlyReport(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of nightly report")
	asJSON := fs.Bool("json", false, "print report.json instead of the markdown")
	positional, err := parseAroundPositionals(fs, args)
	if err != nil {
		writeCommandError(stderr, "of nightly report", err)
		return exitUsage
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "usage: of nightly report <night-dir> [--json]")
		return exitUsage
	}
	dir := absRoot(positional[0])
	nd, err := readNightDir(dir)
	if err != nil {
		fmt.Fprintf(stderr, "of nightly report: %v\n", err)
		return exitUsage
	}
	rep := judgeNight(nd)
	md := renderNightMarkdown(rep)
	js, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "of nightly report: encode: %v\n", err)
		return exitUsage
	}
	for name, body := range map[string][]byte{nightReportMD: []byte(md), nightReportJSON: append(js, '\n')} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil { // #nosec G306 G703 -- a report meant to be read, in the operator-named night dir
			fmt.Fprintf(stderr, "of nightly report: cannot write %s: %v\n", name, err)
			return exitUsage
		}
	}
	if *asJSON {
		fmt.Fprintf(stdout, "%s\n", js)
	} else {
		fmt.Fprint(stdout, md)
	}
	if rep.Verdict == verdictRed {
		return exitFail
	}
	return exitOK
}

func renderNightMarkdown(rep nightReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Nightly re-verification %s: %s\n\n", rep.Night, strings.ToUpper(rep.Verdict))
	fmt.Fprintf(&b, "host `%s`, ref `%s`\n\n", rep.Host, short(rep.Ref))
	if len(rep.Reasons) > 0 {
		b.WriteString("**Why red:**\n")
		for _, r := range rep.Reasons {
			fmt.Fprintf(&b, "- %s\n", r)
		}
		b.WriteString("\n")
	}
	writeAgentsTable(&b, rep)
	b.WriteString("\n## Cells\n\n| agent | cell | verdict | detail |\n|---|---|---|---|\n")
	for _, c := range rep.Cells {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", c.Agent, c.Cell, cellVerdictText(c), cellDetail(c))
	}
	if reds := redCells(rep.Cells); len(reds) > 0 {
		b.WriteString("\n## Red cells\n\n")
		for _, c := range reds {
			fmt.Fprintf(&b, "- **%s/%s** (%s): %s", c.Agent, c.Cell, firstNonEmpty(c.Attribution, attributionUnattributed), c.Reason)
			if c.Bundle != "" {
				fmt.Fprintf(&b, ". Evidence bundle: `%s` (under the night dir)", c.Bundle)
			}
			b.WriteString("\n")
			writeAttribution(&b, c)
		}
	}
	return b.String()
}

// writeAgentsTable renders the agents. A latest-versions night has two more
// columns: the version under test and the version a control run would use.
func writeAgentsTable(b *strings.Builder, rep nightReport) {
	latest := rep.Versions == versionsLatest
	b.WriteString("## Agents\n\n")
	if latest {
		b.WriteString("| agent | under test | control | installed | verified | latest | cells | status |\n|---|---|---|---|---|---|---|---|\n")
	} else {
		b.WriteString("| agent | installed | verified | latest | cells | status |\n|---|---|---|---|---|---|\n")
	}
	for _, a := range rep.Agents {
		versions := ""
		if latest {
			versions = fmt.Sprintf(" %s | %s |", orDash(a.Tested), orDash(controlVersion(a.Tested, a.Verified).Version))
		}
		fmt.Fprintf(b, "| %s |%s %s | %s | %s | %s | %s |\n", a.Agent, versions, orDash(a.Installed), orDash(a.Verified), latestText(a.nightAgent), cellCounts(a), agentStatus(a))
	}
}

// writeAttribution renders a red cell's attribution and its control run. An
// installed-versions night has neither.
func writeAttribution(b *strings.Builder, c cellVerdict) {
	if c.AttributionReason != "" {
		fmt.Fprintf(b, "  - Attribution: %s\n", oneLine(c.AttributionReason))
	}
	if c.Control != nil {
		fmt.Fprintf(b, "  - Control on %s: %s", c.Control.Version, strings.ToUpper(strings.ReplaceAll(c.Control.Verdict, "_", " ")))
		if c.Control.Bundle != "" {
			fmt.Fprintf(b, ". Control bundle: `%s` (under the night dir)", c.Control.Bundle)
		}
		b.WriteString("\n")
	}
}

func redCells(cells []cellVerdict) []cellVerdict {
	var out []cellVerdict
	for _, c := range cells {
		if c.Verdict == verdictRed {
			out = append(out, c)
		}
	}
	return out
}

func orDash(s string) string { return firstNonEmpty(s, "-") }

func latestText(a nightAgent) string {
	if a.Latest != "" {
		return a.Latest
	}
	if a.LatestError != "" {
		return "unknown (" + oneLine(a.LatestError) + ")"
	}
	return "-"
}

func cellCounts(a agentReport) string {
	return fmt.Sprintf("%d green, %d yellow, %d red, %d not run", a.Green, a.Yellow, a.Red, a.NotRun)
}

func agentStatus(a agentReport) string {
	if a.Status == agentStatusNotRun {
		return "NOT RUN: " + oneLine(firstNonEmpty(a.Reason, "no reason recorded"))
	}
	return "ran"
}

func cellVerdictText(c cellVerdict) string {
	t := strings.ToUpper(strings.ReplaceAll(c.Verdict, "_", " "))
	if c.Flaky {
		t += " (flaky)"
	}
	return t
}

func cellDetail(c cellVerdict) string {
	var d []string
	if c.KnownFailing != "" {
		d = append(d, "known failing, no evidence for this version ("+c.KnownFailing+")")
	}
	if c.CheckUnread != "" {
		d = append(d, "cannot tell whether its spec is known failing: "+c.CheckUnread)
	}
	if c.Reason != "" {
		d = append(d, c.Reason)
	}
	return oneLine(strings.Join(d, "; "))
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", "/")
}

// runNightlySelect prints the cells a night re-drives for one agent, one name
// per line: the cells observed for it in the cli-local profile, narrowed by
// --cells.
func runNightlySelect(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of nightly select")
	var (
		agent    = fs.String("agent", "", "agent column")
		cells    = fs.String("cells", "core", "core (the core twelve), canary (canaryScenarios), all, or a comma-separated list of scenario names")
		repoRoot = fs.String("repo-root", ".", "repository root")
	)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *agent == "" {
		fmt.Fprintln(stderr, "of nightly select: --agent is required")
		return exitUsage
	}
	names, err := selectNightlyCells(absRoot(*repoRoot), *agent, *cells)
	if err != nil {
		fmt.Fprintf(stderr, "of nightly select: %v\n", err)
		return exitUsage
	}
	for _, n := range names {
		fmt.Fprintln(stdout, n)
	}
	return exitOK
}

// canaryScenarios are the two cells the scheduled night re-drives when there is
// no new release: one plain turn, and one with a tool call.
var canaryScenarios = []string{"basic-turn", "auto-executed-tool-call"}

func keepCells(names []string, keep func(string) bool) []string {
	var out []string
	for _, n := range names {
		if keep(n) {
			out = append(out, n)
		}
	}
	return out
}

func selectNightlyCells(repoRoot, agent, spec string) ([]string, error) {
	req := statusRequest{Agent: agent, RepoRoot: repoRoot, Profile: matrix.ProfileCLILocal}
	_, view, err := statusViewForRequest(req)
	if err != nil {
		return nil, err
	}
	var observed []string
	for _, sv := range view.Scenarios {
		if c, ok := sv.Cells[agent]; ok && c.DisplayState == matrix.StateObserved {
			observed = append(observed, sv.Name)
		}
	}
	switch spec {
	case "all":
		return observed, nil
	case "core":
		return keepCells(observed, matrix.IsCoreScenario), nil
	case "canary":
		return keepCells(observed, func(n string) bool { return slices.Contains(canaryScenarios, n) }), nil
	}
	var out []string
	for _, n := range strings.Split(spec, ",") {
		n = strings.TrimSpace(n)
		if slices.Contains(out, n) {
			continue // a repeated name is one cell: two runs would share one run-bundle root
		}
		if !slices.Contains(observed, n) {
			return nil, fmt.Errorf("%q is not an observed cli-local cell of %s", n, agent)
		}
		out = append(out, n)
	}
	return out, nil
}

// runNightlyGrade reads one cells.jsonl line and prints its attempt verdict.
func runNightlyGrade(stdin io.Reader, stdout, stderr io.Writer) int {
	b, err := io.ReadAll(io.LimitReader(stdin, 16<<20))
	if err != nil {
		fmt.Fprintf(stderr, "of nightly grade: %v\n", err)
		return exitUsage
	}
	var a cellAttempt
	if err := decodeStrict(bytes.TrimSpace(b), &a); err != nil {
		fmt.Fprintf(stderr, "of nightly grade: the line does not parse: %v\n", err)
		return exitUsage
	}
	v := gradeAttempt(a)
	fmt.Fprintf(stdout, "%s\t%s\n", v.Outcome, oneLine(v.Reason))
	return exitOK
}

// runNightlyUnisolatable prints, one per line and sorted, the columns whose
// hook or plugin config cannot leave the real home: righome.Unisolatable's keys,
// read from where they are declared. `--shared-host` makes each of them NOT RUN.
// A column here is named by its slug: the opencode-v2 column has a rig-home row
// and is not listed, though it shares the opencode adapter.
func runNightlyUnisolatable(stdout io.Writer) int {
	for _, k := range slices.Sorted(maps.Keys(righome.Unisolatable)) {
		fmt.Fprintln(stdout, k)
	}
	return exitOK
}
