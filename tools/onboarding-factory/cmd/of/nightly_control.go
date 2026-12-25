package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

// The version check and the control run (#2231, phase N2). A night started with
// `nightly.sh --versions latest` tests one named version per agent. Two rules
// follow from that, and both live here:
//
//   - an attempt counts only when the run manifest shows that version at the
//     start and at the end, and the sessions it recorded were written by it
//     (versionProblem);
//   - a cell that is red on both attempts is run once on the newest verified
//     version, and that control run attributes the red (planControl,
//     attributeCell). It never changes the cell's verdict.

// The values of night.json's `versions`. An N1 night has none, which reads as
// installed.
const (
	versionsInstalled = "installed"
	versionsLatest    = "latest"
)

// roleControl marks a cells.jsonl line as the cell's control run. A line without
// a role is an attempt on the version under test.
const roleControl = "control"

// versionUnknown is what run-bundle.sh stamps for a version it could not read.
const versionUnknown = "unknown"

// timeoutRC is the run_rc nightly.sh records for a run it stopped at the limit.
const timeoutRC = 124

// The attributions of a red cell.
const (
	attributionUnattributed    = "unattributed"
	attributionDrift           = "drift"
	attributionNotAttributable = "not_attributable"
)

// controlVerdict is the graded control run of a cell.
type controlVerdict struct {
	Version string `json:"version"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
	Bundle  string `json:"bundle,omitempty"`
}

// versionProblem says why an attempt is no evidence about version want, or "".
// An empty want is an installed-versions night, where no version was asked for.
func versionProblem(a cellAttempt, want string) string {
	if want == "" {
		return ""
	}
	if a.VersionRequested != want {
		return fmt.Sprintf("version mismatch: the run was asked for %s, not %s", firstNonEmpty(a.VersionRequested, "no version"), want)
	}
	unreadable := func(v string) bool { return v == "" || v == versionUnknown }
	if unreadable(a.VersionStart) || unreadable(a.VersionEnd) {
		return fmt.Sprintf("version unreadable: requested %s, the run recorded %s at the start and %s at the end",
			want, firstNonEmpty(a.VersionStart, "nothing"), firstNonEmpty(a.VersionEnd, "nothing"))
	}
	if a.VersionStart != want || a.VersionEnd != want {
		return fmt.Sprintf("version mismatch: requested %s, the run started on %s and ended on %s", want, a.VersionStart, a.VersionEnd)
	}
	for _, v := range a.SessionVersions {
		if unreadable(v) {
			return fmt.Sprintf("version unreadable: requested %s, the transcript does not say which version wrote its session", want)
		}
		if v != want {
			return fmt.Sprintf("version mismatch: requested %s, but a session was written by %s", want, v)
		}
	}
	return ""
}

// gradeAttemptAs grades an attempt that had to run on version want. A run that
// did not prove its version is red whatever its spec check said. An attempt that
// never ran stays NOT RUN: it has no version to prove.
func gradeAttemptAs(a cellAttempt, want string) attemptVerdict {
	v := gradeFacts(a)
	if v.Outcome == verdictNotRun {
		return v
	}
	p := versionProblem(a, want)
	if p == "" {
		return v
	}
	if v.Outcome == verdictRed {
		p += "; " + v.Reason
	}
	return attemptVerdict{verdictRed, p}
}

// controlDecision is the version to run a control on, or why there is none.
type controlDecision struct {
	Version string
	WhyNot  string
}

// controlVersion picks an agent's control: its entry in meta.verified_versions.
func controlVersion(tested, verified string) controlDecision {
	switch {
	case tested == "":
		return controlDecision{WhyNot: "no version under test was selected"}
	case verified == "":
		return controlDecision{WhyNot: "the agent has no verified version"}
	case verified == tested:
		return controlDecision{WhyNot: fmt.Sprintf("the version under test, %s, is itself the newest verified version", tested)}
	}
	return controlDecision{Version: verified}
}

// planControl decides whether a cell's attempts earn a control run: both must be
// red, and both must have run on the version under test. A run that ended in
// ERROR earns one, because a changed TUI or transcript path surfaces as ERROR;
// an attempt off the requested version does not, because it says nothing about
// that version.
func planControl(attempts []cellAttempt, tested, verified string) controlDecision {
	d := controlVersion(tested, verified)
	if d.WhyNot != "" {
		return d
	}
	if len(attempts) < 2 {
		return controlDecision{WhyNot: "the cell was not retried, so its red is not confirmed"}
	}
	for i, a := range attempts[:2] {
		if v := gradeAttemptAs(a, tested); v.Outcome != verdictRed {
			return controlDecision{WhyNot: fmt.Sprintf("attempt %d was %s, not red", i+1, v.Outcome)}
		}
		if p := versionProblem(a, tested); p != "" {
			return controlDecision{WhyNot: fmt.Sprintf("attempt %d is no evidence about %s (%s)", i+1, tested, p)}
		}
	}
	return d
}

// attributeCell attributes a red cell of a latest-versions night from its
// control run. It writes only the attribution and the control's own result: the
// cell's verdict is gradeCell's.
func attributeCell(cv *cellVerdict, ag nightAgent, attempts, controls []cellAttempt) {
	cv.Tested = ag.Tested
	if cv.Verdict != verdictRed {
		return
	}
	cv.Attribution = attributionUnattributed
	d := planControl(attempts, ag.Tested, ag.Verified)
	if d.WhyNot != "" {
		cv.AttributionReason = "no control run: " + d.WhyNot
		return
	}
	if len(controls) != 1 {
		cv.AttributionReason = fmt.Sprintf("a control run on %s was due and %d were recorded", d.Version, len(controls))
		return
	}
	c := controls[0]
	g := gradeAttemptAs(c, d.Version)
	cv.Control = &controlVerdict{Version: d.Version, Verdict: g.Outcome, Reason: g.Reason, Bundle: c.Bundle}
	cv.Attribution, cv.AttributionReason = readControl(c, g, ag.Tested, d.Version)
}

// readControl reads what a graded control run says about the red it controls.
func readControl(c cellAttempt, g attemptVerdict, tested, control string) (attribution, reason string) {
	if g.Outcome == verdictNotRun {
		return attributionUnattributed, fmt.Sprintf("the control on %s did not run: %s", control, g.Reason)
	}
	if c.RunRC != nil && *c.RunRC == timeoutRC {
		return attributionUnattributed, fmt.Sprintf("the control on %s was stopped at the time limit, so it shows nothing about that version", control)
	}
	if p := versionProblem(c, control); p != "" {
		return attributionUnattributed, fmt.Sprintf("the control is no evidence about %s (%s)", control, p)
	}
	if g.Outcome == verdictRed {
		return attributionNotAttributable, fmt.Sprintf("red on %s and also red on the control %s (%s): a flake, a server-side change or the daemon, not the agent version", tested, control, g.Reason)
	}
	passed := "the spec held on the control " + control
	if c.facts.KnownFailing != "" {
		passed = fmt.Sprintf("the control %s was accepted as known failing (%s)", control, c.facts.KnownFailing)
	} else if c.facts.CheckUnread != "" {
		passed = fmt.Sprintf("the control %s was accepted, perhaps only as known failing (%s)", control, c.facts.CheckUnread)
	}
	return attributionDrift, fmt.Sprintf("red on %s, and %s: attributed to the agent version", tested, passed)
}

// checkNightVersions refuses the version fields a night dir cannot be judged
// with. nightSchema is the newest layout this judge reads.
const nightSchema = 3

func checkNightVersions(m nightMeta) error {
	if m.Schema > nightSchema {
		return fmt.Errorf("%s has schema %d, newer than the %d this judge reads", nightMetaFile, m.Schema, nightSchema)
	}
	switch m.Versions {
	case "", versionsInstalled:
		return nil
	case versionsLatest:
	default:
		return fmt.Errorf("%s records the unknown versions mode %q", nightMetaFile, m.Versions)
	}
	for _, ag := range m.Agents {
		if ag.Status != agentStatusNotRun && ag.Tested == "" {
			return fmt.Errorf("%s records no version under test for %s", nightMetaFile, ag.Agent)
		}
	}
	return nil
}

// runNightlyControl tells the driver whether a cell is due a control run, so the
// rule is not retyped in bash. The cell's attempt lines come on stdin; it prints
// "run<TAB><version>" or "none<TAB><reason>". --version-only reads no attempts
// and answers which version a control would use (the dry-run census).
func runNightlyControl(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("of nightly control")
	var (
		tested      = fs.String("tested", "", "the version under test")
		verified    = fs.String("verified", "", "the agent's newest verified version")
		versionOnly = fs.Bool("version-only", false, "answer from the versions alone; read no attempts")
	)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	d := controlVersion(*tested, *verified)
	if !*versionOnly {
		attempts, err := readOneCellAttempts(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "of nightly control: %v\n", err)
			return exitUsage
		}
		d = planControl(attempts, *tested, *verified)
	}
	if d.WhyNot != "" {
		fmt.Fprintf(stdout, "none\t%s\n", oneLine(d.WhyNot))
		return exitOK
	}
	fmt.Fprintf(stdout, "run\t%s\n", d.Version)
	return exitOK
}

// readOneCellAttempts reads the attempt lines of one cell. No line, a line that
// does not parse, a control line or a second cell is an error: the answer would
// be about something the driver did not ask.
func readOneCellAttempts(r io.Reader) ([]cellAttempt, error) {
	b, err := io.ReadAll(io.LimitReader(r, 16<<20))
	if err != nil {
		return nil, err
	}
	var out []cellAttempt
	for _, line := range bytes.Split(b, []byte("\n")) {
		if line = bytes.TrimSpace(line); len(line) == 0 {
			continue
		}
		var a cellAttempt
		if err := decodeStrict(line, &a); err != nil {
			return nil, fmt.Errorf("an attempt line does not parse: %w", err)
		}
		if a.Role != "" {
			return nil, fmt.Errorf("a %q line is not an attempt on the version under test", a.Role)
		}
		if len(out) > 0 && (a.Agent != out[0].Agent || a.Cell != out[0].Cell) {
			return nil, errors.New("the attempt lines name more than one cell")
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, errors.New("no attempt line on stdin")
	}
	return out, nil
}
