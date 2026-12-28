package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What the scheduled night does for an agent tonight.
const (
	dueBlocked = "blocked" // the latest version could not be looked up, so nothing can be decided
	dueCore    = "core"    // the latest version has no concluded core night yet, or an unexplained red one
	dueCanary  = "canary"  // nothing new, but the last look is too old
	dueSkip    = "skip"    // nothing new, and a recent look to rest on
)

// canaryAfterDays is how old an agent's last concluded run may get before the
// canary cells run again, in calendar days (UTC). Days rather than hours: a
// schedule that starts a few seconds early must not push the canary to day eight.
const canaryAfterDays = 7

// maxCoreNights bounds how often an unexplained red has a version driven again.
// Every core night on the version counts, concluded or not.
const maxCoreNights = 3

// dueAnswer is one agent's line of `of nightly due`.
type dueAnswer struct {
	Agent    string `json:"agent"`
	Decision string `json:"decision"`
	Latest   string `json:"latest"`
	Verified string `json:"verified"`
	Reason   string `json:"reason"`
	// Held names the directory of the last scheduled night whose core cells all
	// held on Latest, while Latest is not the verified version: that record still
	// needs a pull request. Empty while the last core night on Latest, or the last
	// run of any cells on it, is red.
	Held string `json:"held,omitempty"`
}

// agentRun is one night's result for one agent.
type agentRun struct {
	agentOutcome
	Start time.Time
	// Scheduled is the directory of the scheduled night whose core run this is,
	// "" for any other run.
	Scheduled string
	Latest    bool // the night named the version it tested, and each run had to prove it
	Cells     []string
	Red       []string // the red cells, and what spoiled the night for this agent
	// Drift: a red cell is attributed to the version, because the spec held on
	// the control. Any other red (control red too, no usable control, or a night
	// that is red beside its cells) says nothing about the version.
	Drift bool
}

// verdict is the agent's own, but red also when the night was spoiled for it:
// green cells of such a night prove nothing, and must not read as "was green".
func (r agentRun) verdict() string {
	if len(r.Red) > 0 {
		return verdictRed
	}
	return r.Verdict
}

func (r agentRun) day() string { return r.Start.UTC().Format(time.DateOnly) }

// dueFacts is what the decision for one agent rests on.
type dueFacts struct {
	Agent, Latest, Verified string
	// Blocked is why the agent cannot be decided at all.
	Blocked string
	Core    []string
	Runs    []agentRun // any order
}

// dueHistory is what an agent's nights say about its latest version.
type dueHistory struct {
	core   *agentRun // the last concluded core night on it
	probe  *agentRun // the last concluded run of any cells on it
	last   *agentRun // the last concluded run of any kind
	open   *agentRun // the last core night on it that was not concluded
	held   string    // the last scheduled night whose core cells held on it
	nights int       // how many core nights it had, concluded or not
}

func (f dueFacts) history() dueHistory {
	var h dueHistory
	runs := slices.Clone(f.Runs)
	slices.SortFunc(runs, func(x, y agentRun) int { return x.Start.Compare(y.Start) })
	for i := range runs {
		r := &runs[i]
		onLatest := r.Latest && r.Version == f.Latest
		if onLatest && r.Concluded {
			h.probe = r
		}
		if onLatest && len(missingCells(f.Core, r.Cells)) == 0 {
			h.addCoreNight(r)
		}
		if r.Concluded {
			h.last = r
		}
	}
	return h
}

// addCoreNight takes in a core night on the latest version, the next one by
// start time.
func (h *dueHistory) addCoreNight(r *agentRun) {
	h.nights++
	if !r.Concluded {
		h.open = r
		return
	}
	h.core = r
	if r.verdict() != verdictRed {
		h.held = firstNonEmpty(r.Scheduled, h.held)
	}
}

// decideDue is the due table (docs/onboarding-nightly.md, "The scheduled night").
func decideDue(f dueFacts, now time.Time) dueAnswer {
	held := ""
	answer := func(decision, format string, args ...any) dueAnswer {
		return dueAnswer{Agent: f.Agent, Latest: f.Latest, Verified: f.Verified, Decision: decision, Reason: fmt.Sprintf(format, args...), Held: held}
	}
	if f.Blocked != "" {
		return answer(dueBlocked, "%s", f.Blocked)
	}
	h := f.history()
	if h.core != nil && h.core.verdict() != verdictRed && h.probe.verdict() != verdictRed && f.Latest != f.Verified {
		held = h.held
	}
	if h.core == nil && f.Latest != f.Verified {
		open := ""
		if h.open != nil {
			open = fmt.Sprintf(" (the one of %s was not concluded)", h.open.day())
		}
		return answer(dueCore, "no concluded core night on %s%s; the verified version is %s", f.Latest, open, orDash(f.Verified))
	}
	// A verified version needs no second look: somebody has settled its red.
	unexplained := h.core != nil && h.core.verdict() == verdictRed && !h.core.Drift && f.Latest != f.Verified
	if unexplained && h.nights < maxCoreNights {
		return answer(dueCore, "the core night of %s on %s was red (%s), which nothing attributes to the version; core night %d of at most %d",
			h.core.day(), h.core.Version, strings.Join(h.core.Red, ", "), h.nights+1, maxCoreNights)
	}
	if h.last == nil {
		return answer(dueCanary, "%s is the verified version, and no concluded run is on record", f.Latest)
	}
	if age := calendarDays(h.last.Start, now); age >= canaryAfterDays {
		return answer(dueCanary, "nothing new since %s, and the last concluded run is from %s, %d days ago", f.Latest, h.last.day(), age)
	}
	return answer(dueSkip, "%s", h.restsOn(f.Latest, unexplained))
}

// restsOn says why a skipped agent needs no run: its last concluded core night
// on latest (unexplained: a red one that nothing attributes to the version), or
// else that latest is the verified version, and the last concluded run when that
// is another one. h.last must be set.
func (h dueHistory) restsOn(latest string, unexplained bool) string {
	rests := fmt.Sprintf("%s is the verified version", latest)
	if h.core != nil {
		rests = fmt.Sprintf("the core night of %s on %s was %s", h.core.day(), h.core.Version, h.core.verdict())
		if unexplained {
			rests += fmt.Sprintf(", nothing attributes it to the version, and it has had %d core nights", h.nights)
		} else if h.core.Drift {
			rests += ", attributed to the version"
		}
	}
	if h.last != h.core {
		rests += fmt.Sprintf("; the last concluded run, on %s, was %s", h.last.day(), h.last.verdict())
	}
	return rests
}

// calendarDays counts the midnights (UTC) between two times.
func calendarDays(from, to time.Time) int {
	day := func(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }
	return int(day(to).Sub(day(from)) / (24 * time.Hour))
}

// scheduledNightSubdirs are the night dirs scripts/nightly-scheduled.sh makes
// inside its own directory.
var scheduledNightSubdirs = []string{dueCore, dueCanary}

// readRuns reads every night under root: the ones started by hand, and those
// inside a scheduled night's directory. A night that cannot be read is no
// evidence: it is named in notes and leaves its agents due. A root that does not
// exist yet holds no night.
func readRuns(root string, now time.Time) (runs map[string][]agentRun, notes []string, err error) {
	runs = map[string][]agentRun{}
	entries, err := os.ReadDir(root) // #nosec G703 -- the operator-named nights dir
	if errors.Is(err, os.ErrNotExist) {
		return runs, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, sub := range append([]string{""}, scheduledNightSubdirs...) {
			rel := filepath.Join(e.Name(), sub)
			dir := filepath.Join(root, rel)
			if _, err := os.Stat(filepath.Join(dir, nightMetaFile)); errors.Is(err, os.ErrNotExist) { // #nosec G703 -- under the operator-named nights dir
				continue
			}
			scheduled := ""
			if sub == dueCore {
				scheduled = e.Name()
			}
			if err := addRuns(runs, dir, scheduled, now); err != nil {
				notes = append(notes, fmt.Sprintf("%s is no evidence: %v", rel, err))
			}
		}
	}
	return runs, notes, nil
}

func addRuns(runs map[string][]agentRun, dir, scheduled string, now time.Time) error {
	nd, err := readNightDir(dir)
	if err != nil {
		return err
	}
	start, err := time.Parse(time.RFC3339, nd.meta.StartedAt)
	if err != nil {
		return fmt.Errorf("its start time does not parse: %w", err)
	}
	// A start in the future would hold the canary back until that day.
	if start.After(now) {
		return fmt.Errorf("it starts in the future (%s)", nd.meta.StartedAt)
	}
	rep := judgeNight(nd)
	for _, ag := range nd.meta.Agents {
		r := agentRun{
			agentOutcome: outcomeOf(nd, rep, ag), Start: start, Scheduled: scheduled,
			Latest: nd.meta.Versions == versionsLatest, Cells: ag.Cells,
		}
		for _, c := range cellsOf(rep, ag.Agent) {
			if c.Verdict == verdictRed {
				r.Red = append(r.Red, c.Cell)
				r.Drift = r.Drift || c.Attribution == attributionDrift
			}
		}
		if why := spoiledReason(nd.meta, ag); why != "" {
			r.Red = append(r.Red, why)
		}
		runs[ag.Agent] = append(runs[ag.Agent], r)
	}
	return nil
}

// versionFlag collects repeated --latest agent=version.
type versionFlag map[string]string

func (v versionFlag) String() string { return "" }
func (v versionFlag) Set(s string) error {
	agent, version, ok := strings.Cut(s, "=")
	if !ok || agent == "" || version == "" {
		return fmt.Errorf("%q is not agent=version", s)
	}
	v[agent] = version
	return nil
}

// runNightlyDue answers, per agent, what the scheduled night has to run. It
// keeps no state of its own: the nights already on disk are the evidence.
//
// Exit 0 when every agent got an answer, `blocked` included; 2 on usage, or when
// the nights cannot be listed.
func runNightlyDue(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("of nightly due")
	given := versionFlag{}
	fs.Var(given, "latest", "agent=version: take this as the latest release and ask no registry (repeatable; what-if and tests)")
	var (
		agents    = fs.String("agents", "", "comma-separated agent columns (required)")
		nightsDir = fs.String("nights-dir", "", "default $IRRLICHT_ONBOARD_NIGHTS_DIR, else ~/.local/state/irrlicht-onboard/nights")
		repoRoot  = fs.String("repo-root", ".", "repository root")
		asJSON    = fs.Bool("json", false, "emit JSON")
	)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	names := splitAgents(*agents)
	if len(names) == 0 || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: of nightly due --agents a,b [--json] [--nights-dir d] [--latest a=v]... [--repo-root .]")
		return exitUsage
	}
	now := time.Now()
	root := absRoot(*repoRoot)
	dir := firstNonEmpty(*nightsDir, os.Getenv("IRRLICHT_ONBOARD_NIGHTS_DIR"))
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(stderr, "of nightly due: %v\n", err)
			return exitUsage
		}
		dir = filepath.Join(home, ".local", "state", "irrlicht-onboard", "nights")
	}
	runs, notes, err := readRuns(dir, now)
	if err != nil {
		fmt.Fprintf(stderr, "of nightly due: cannot list the nights: %v\n", err)
		return exitUsage
	}
	for _, n := range notes {
		fmt.Fprintf(stderr, "of nightly due: %s\n", oneLine(n))
	}
	answers := make([]dueAnswer, 0, len(names))
	for _, name := range names {
		answers = append(answers, decideDue(gatherDue(root, name, given[name], runs[name]), now))
	}
	if *asJSON {
		if err := writeJSON(stdout, answers); err != nil {
			fmt.Fprintf(stderr, "of nightly due: encode: %v\n", err)
			return exitUsage
		}
		return exitOK
	}
	for _, a := range answers {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", a.Agent, a.Decision, orDash(a.Latest), oneLine(a.Reason))
	}
	return exitOK
}

// splitAgents splits a comma-separated list, dropping blanks and repeats.
func splitAgents(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// verifiedVersion returns agent's meta.verified_versions entry, "" when it has
// never been verified. An agent that is no matrix column is an error.
func verifiedVersion(repoRoot, agent string) (string, error) {
	if !agentColumnRegistered(repoRoot, agent) {
		return "", notAColumnError(agent)
	}
	cat, err := loadWriteCatalog(repoRoot)
	if err != nil {
		return "", err
	}
	var meta struct {
		Verified map[string]string `json:"verified_versions"`
	}
	if err := json.Unmarshal(cat.Meta, &meta); err != nil {
		return "", fmt.Errorf("meta.%s: %w", metaVerifiedVersions, err)
	}
	return meta.Verified[agent], nil
}

// gatherDue collects one agent's facts. Whatever cannot be read blocks the
// agent: "nothing to do" needs a positive answer to every question.
func gatherDue(repoRoot, agent, latest string, runs []agentRun) dueFacts {
	f := dueFacts{Agent: agent, Latest: latest, Runs: runs}
	verified, err := verifiedVersion(repoRoot, agent)
	if err != nil {
		f.Blocked = "the verified version could not be read: " + err.Error()
		return f
	}
	f.Verified = verified
	if f.Latest == "" {
		res, rc := latestRelease(repoRoot, agent)
		switch rc {
		case exitOK:
			f.Latest = res.Latest
		case exitNoSource:
			f.Blocked = "the agent has no release source, so there is no latest version to test"
			return f
		default:
			f.Blocked = "the latest version could not be looked up: " + res.Reason
			return f
		}
	}
	f.Core, err = selectNightlyCells(repoRoot, agent, "core")
	switch {
	case err != nil:
		f.Blocked = "the core cells could not be read: " + err.Error()
	case len(f.Core) == 0:
		f.Blocked = "the agent has no observed core cell"
	}
	return f
}
