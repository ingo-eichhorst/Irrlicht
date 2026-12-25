package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The login states nightly.sh records in night.json for an agent that ran in a
// home of its own (lib/agent-night-home.sh). Any other text is what was wrong
// with the login at the end of the night.
const (
	loginOK        = "ok"
	loginUnchecked = "unchecked"
)

// loginReasons: a night home holds a link to the agent's real login. A link that
// was replaced, or a login that no longer parses, turns the night red, and so
// does a check nobody recorded.
func loginReasons(m nightMeta) []string {
	var r []string
	for _, ag := range m.Agents {
		switch ag.Login {
		case "", loginOK:
		case loginUnchecked:
			r = append(r, fmt.Sprintf("the end-of-night check of %s's login was not recorded", ag.Agent))
		default:
			r = append(r, fmt.Sprintf("%s's login: %s", ag.Agent, ag.Login))
		}
	}
	return r
}

// agentOutcome is what one night says about one agent, for the scheduled night
// (scripts/nightly-scheduled.sh) and for `of nightly due`.
type agentOutcome struct {
	Agent    string `json:"agent"`
	Version  string `json:"version"`  // the version under test; installed on an installed-versions night
	Verified string `json:"verified"` // the agent's verified version when the night started
	Verdict  string `json:"verdict"`
	// Concluded: the night finished and every selected cell was driven. A cell
	// that is NOT RUN, halted or without an attempt leaves the question open.
	Concluded bool `json:"concluded"`
	// Record: this night verified Version, and it is not recorded yet. WhyNot
	// says what is missing otherwise.
	Record bool   `json:"record"`
	WhyNot string `json:"why_not,omitempty"`
}

// cellsOf returns agent's graded cells.
func cellsOf(rep nightReport, agent string) []cellVerdict {
	var out []cellVerdict
	for _, c := range rep.Cells {
		if c.Agent == agent {
			out = append(out, c)
		}
	}
	return out
}

// outcomeOf sums up one agent of a judged night. It does not decide Record.
func outcomeOf(nd nightDir, rep nightReport, ag nightAgent) agentOutcome {
	o := agentOutcome{Agent: ag.Agent, Version: firstNonEmpty(ag.Tested, ag.Installed), Verified: ag.Verified, Verdict: verdictNotRun}
	cells := cellsOf(rep, ag.Agent)
	o.Concluded = nd.complete && len(cells) > 0
	ranks := []string{verdictNotRun, verdictGreen, verdictYellow, verdictRed}
	open := false
	for _, c := range cells {
		open = open || c.Verdict == verdictNotRun || c.Attempts == 0
		v := c.Verdict
		if c.Flaky {
			v = verdictYellow
		}
		if slices.Index(ranks, v) > slices.Index(ranks, o.Verdict) {
			o.Verdict = v
		}
	}
	if open {
		o.Concluded = false
		// As in nightVerdict: a cell that could not run is not a green one.
		if o.Verdict == verdictGreen {
			o.Verdict = verdictYellow
		}
	}
	return o
}

// whyNotRecorded says why a night does not verify the version it tested on an
// agent, or "" when it does: the night itself is sound, it covered every core
// cell, and every cell held its spec. Yellow holds: the spec was met and only the
// format moved, or the first of two attempts was red.
func whyNotRecorded(nd nightDir, rep nightReport, o agentOutcome, core []string) string {
	if nd.meta.Versions != versionsLatest || o.Version == "" {
		return "the night tested no named version"
	}
	if r := append(driftReasons(nd.meta), loginReasons(nd.meta)...); len(r) > 0 {
		return "the night itself is red: " + r[0]
	}
	if !o.Concluded {
		return "its run was not concluded"
	}
	if o.Verdict == verdictRed {
		return "a cell is red"
	}
	if missing := missingCells(core, cellNames(cellsOf(rep, o.Agent))); len(core) == 0 || len(missing) > 0 {
		return "the night did not cover the core cells: " + firstNonEmpty(strings.Join(missing, ", "), "the agent has none")
	}
	if o.Version == o.Verified {
		return o.Version + " is already the verified version"
	}
	return ""
}

func cellNames(cells []cellVerdict) []string {
	out := make([]string, 0, len(cells))
	for _, c := range cells {
		out = append(out, c.Cell)
	}
	return out
}

// missingCells returns the members of want that have does not hold.
func missingCells(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			out = append(out, w)
		}
	}
	return out
}

// runNightlyOutcome prints what a night says about each of its agents, as JSON,
// or with --body the text of the pull request that records one agent's version.
func runNightlyOutcome(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of nightly outcome")
	var (
		repoRoot = fs.String("repo-root", ".", "repository root")
		body     = fs.String("body", "", "print the pull request text for this agent instead")
	)
	fail := func(err error) int {
		fmt.Fprintf(stderr, "of nightly outcome: %v\n", err)
		return exitUsage
	}
	positional, err := parseAroundPositionals(fs, args)
	if err != nil {
		writeCommandError(stderr, "of nightly outcome", err)
		return exitUsage
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "usage: of nightly outcome <night-dir> [--body <agent>] [--repo-root .]")
		return exitUsage
	}
	nd, err := readNightDir(absRoot(positional[0]))
	if err != nil {
		return fail(err)
	}
	rep := judgeNight(nd)
	out := make([]agentOutcome, 0, len(nd.meta.Agents))
	for _, ag := range nd.meta.Agents {
		o := outcomeOf(nd, rep, ag)
		if len(ag.Cells) > 0 {
			core, err := selectNightlyCells(absRoot(*repoRoot), ag.Agent, "core")
			if err != nil {
				return fail(err)
			}
			o.WhyNot = whyNotRecorded(nd, rep, o, core)
			o.Record = o.WhyNot == ""
		} else {
			o.WhyNot = "it did not run"
		}
		out = append(out, o)
	}
	if *body == "" {
		if err := writeJSON(stdout, out); err != nil {
			return fail(err)
		}
		return exitOK
	}
	i := slices.IndexFunc(out, func(o agentOutcome) bool { return o.Agent == *body })
	if i < 0 {
		return fail(fmt.Errorf("the night has no agent %q", *body))
	}
	if !out[i].Record {
		return fail(fmt.Errorf("the night does not verify %s: %s", *body, out[i].WhyNot))
	}
	fmt.Fprint(stdout, verifiedBody(nd.meta, out[i], cellsOf(rep, *body)))
	return exitOK
}

// verifiedBody is the pull request text. It is public, so it names cells,
// verdicts and format differences, each in a code span and with the home folder
// replaced, and never a path on the host.
func verifiedBody(m nightMeta, o agentOutcome, cells []cellVerdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The nightly re-verification drove all %d core cells of `%s` on %s, and every one held its committed spec. This records %s as the verified version (before: %s).\n\n",
		len(cells), o.Agent, o.Version, o.Version, orDash(o.Verified))
	fmt.Fprintf(&b, "- host: %s\n- ref: `%s`\n- night: %s, started %s\n", code(m.Host), m.Ref, code(m.Night), code(m.StartedAt))
	list := func(title string, keep func(cellVerdict) bool) {
		fmt.Fprintf(&b, "\n**%s**\n\n", title)
		n := 0
		for _, c := range cells {
			if keep(c) {
				fmt.Fprintf(&b, "- `%s`: %s\n", c.Cell, code(redactHome(c.Reason)))
				n++
			}
		}
		if n == 0 {
			b.WriteString("none\n")
		}
	}
	list("Format changes, and cells whose format could not be compared", func(c cellVerdict) bool { return c.Verdict == verdictYellow })
	list("Flaky cells (red, then green on the retry)", func(c cellVerdict) bool { return c.Flaky })
	b.WriteString("\nOpened as a draft by `nightly-scheduled.sh`: a person reads the list above and decides. See `docs/onboarding-nightly.md`.\n")
	return b.String()
}

// code puts s in a code span: one line, and no backtick that would end it early.
func code(s string) string {
	return "`" + strings.ReplaceAll(oneLine(s), "`", "'") + "`"
}

// redactHome replaces the home folder, and the form agents derive folder names
// from it (-Users-name), with ~.
func redactHome(s string) string {
	home, err := os.UserHomeDir()
	if err != nil || filepath.Clean(home) == "/" {
		return s
	}
	home = filepath.Clean(home)
	s = strings.ReplaceAll(s, home, "~")
	return strings.ReplaceAll(s, strings.ReplaceAll(home, "/", "-"), "~")
}
