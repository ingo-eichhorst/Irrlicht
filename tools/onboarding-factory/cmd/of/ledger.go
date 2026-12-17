package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/shard"
)

// `of ledger <agent>` (#2227) is one agent's onboarding ledger, derived on
// every call and never kept by hand. It answers three questions that used to
// be answered only in PR prose:
//
//   - settled: per settled cell, how many live recordings are committed;
//   - runs: from the run bundles #2223 keeps outside the worktree, how many
//     runs and retries each cell took, and how each run ended;
//   - holds: which cells carry a hold record, grouped by reason, and how many
//     of them are not explained.
//
// The committed half (settled, holds) reads replaydata/. The runs half reads
// the bundle root, which is outside the repository and may be absent. When it
// is, the runs half says so — "no bundles at <dir>" — and carries no counts,
// so an absent root never reads as zero runs.

const ledgerUsage = "usage: of ledger <agent> [--json] [--profile cli-local|desktop-local] [--runs-dir d] [--repo-root .]"

// runsDirEnv is the bundle-root override run-bundle.sh (#2223) honours.
const runsDirEnv = "IRRLICHT_ONBOARD_RUNS_DIR"

type ledgerRequest struct {
	Agent, RepoRoot, RunsDir string
	Profile                  matrix.ExecutionProfile
	JSON                     bool
}

type ledgerView struct {
	Agent            string        `json:"agent"`
	ExecutionProfile string        `json:"execution_profile"`
	Settled          ledgerSettled `json:"settled"`
	Runs             ledgerRuns    `json:"runs"`
	Holds            ledgerHolds   `json:"holds"`
}

type ledgerSettled struct {
	Cells int `json:"cells"`
	// Observed and Structural split Cells: settled by a recording, or by the
	// dead state the capability model derives for the pair.
	Observed   int                 `json:"observed"`
	Structural int                 `json:"structural"`
	Recordings int                 `json:"recordings"`
	List       []ledgerSettledCell `json:"list"`
}

type ledgerSettledCell struct {
	Scenario string `json:"scenario"`
	// Folder is empty for a cell the capability model synthesizes, which has
	// no directory and so no recordings.
	Folder     string `json:"folder,omitempty"`
	State      string `json:"state"`
	Structural bool   `json:"structural,omitempty"`
	Recordings int    `json:"recordings"`
}

type ledgerHolds struct {
	Held         int                 `json:"held"`
	NotExplained int                 `json:"not_explained"`
	ByReason     []ledgerHoldGroup   `json:"by_reason"`
	List         []ledgerHeldCell    `json:"list"`
	Invalid      []ledgerInvalidHold `json:"invalid,omitempty"`
}

type ledgerHoldGroup struct {
	Reason       string   `json:"reason"`
	Cells        []string `json:"cells"`
	NotExplained int      `json:"not_explained"`
}

type ledgerHeldCell struct {
	Scenario  string `json:"scenario"`
	Folder    string `json:"folder"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	Explained bool   `json:"explained"`
	PR        int    `json:"pr,omitempty"`
}

// ledgerInvalidHold is a hold the schema rejects. `of validate` fails on it,
// so it should never reach main; the ledger names it rather than drop it.
type ledgerInvalidHold struct {
	Folder string `json:"folder"`
	Error  string `json:"error"`
}

func runLedger(args []string, stdout, stderr io.Writer) int {
	req, err := parseLedgerRequest(args)
	if err != nil {
		writeCommandError(stderr, "of ledger", err)
		fmt.Fprintln(stderr, ledgerUsage)
		return exitUsage
	}
	m, err := matrix.LoadRepoForProfile(req.RepoRoot, req.Profile)
	if err != nil {
		fmt.Fprintf(stderr, "of ledger: %v\n", err)
		return exitUsage
	}
	if !m.HasAgent(req.Agent) {
		fmt.Fprintf(stderr, "of ledger: %q is not an onboarded agent\n", req.Agent)
		return exitUsage
	}
	view, err := buildLedger(m, req)
	if err != nil {
		fmt.Fprintf(stderr, "of ledger: %v\n", err)
		return exitFail
	}
	if req.JSON {
		if err := writeJSON(stdout, view); err != nil {
			fmt.Fprintf(stderr, "of ledger: encode: %v\n", err)
			return exitUsage
		}
		return exitOK
	}
	printLedgerText(stdout, view)
	return exitOK
}

// parseLedgerRequest takes the agent as the one positional argument, before
// or after the flags. flag.Parse stops at the first positional, so `of ledger
// codex --json` would otherwise ignore --json.
func parseLedgerRequest(args []string) (ledgerRequest, error) {
	fs := newFlagSet("of ledger")
	var (
		asJSON   = fs.Bool("json", false, "emit JSON")
		profile  = fs.String("profile", string(matrix.ProfileCLILocal), "execution profile (cli-local or desktop-local)")
		runsDir  = fs.String("runs-dir", "", "run-bundle root (default $"+runsDirEnv+", else ~/.local/state/irrlicht-onboard/runs)")
		repoRoot = fs.String(repoRootFlagName, ".", repoRootFlagUsage)
	)
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return ledgerRequest{}, flagParseError{cause: err}
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 1 {
		return ledgerRequest{}, fmt.Errorf("want exactly one <agent>, got %d", len(positional))
	}
	p, err := matrix.ParseExecutionProfile(*profile)
	if err != nil {
		return ledgerRequest{}, err
	}
	return ledgerRequest{
		Agent: positional[0], RepoRoot: absRoot(*repoRoot), RunsDir: *runsDir,
		Profile: p, JSON: *asJSON,
	}, nil
}

// ledgerRunsRoot resolves the bundle root the way run-bundle.sh does: the
// override, else ~/.local/state/irrlicht-onboard/runs. XDG_STATE_HOME is not
// consulted, matching that script (opencode-v2's rig exports a sandbox's).
func ledgerRunsRoot(flagValue string) (string, error) {
	if flagValue != "" {
		return absRoot(flagValue), nil
	}
	if env := os.Getenv(runsDirEnv); env != "" {
		return absRoot(env), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot resolve the run-bundle root: %v", err)
	}
	return filepath.Join(home, ".local", "state", "irrlicht-onboard", "runs"), nil
}

func buildLedger(m *matrix.Matrix, req ledgerRequest) (ledgerView, error) {
	cells := shard.LoadAdapterCells(req.RepoRoot, req.Agent)
	rank := loadCatalogRank(req.RepoRoot)
	view := ledgerView{Agent: req.Agent, ExecutionProfile: string(req.Profile)}

	settled, err := ledgerSettledCells(m, req, cells, rank)
	if err != nil {
		return ledgerView{}, err
	}
	view.Settled = settled
	view.Holds = ledgerHoldsOf(m, req.Agent, cells, rank)

	root, err := ledgerRunsRoot(req.RunsDir)
	if err != nil {
		view.Runs = ledgerRuns{Missing: err.Error()}
		return view, nil
	}
	view.Runs, err = ledgerRunsOf(root, req, cells, rank)
	if err != nil {
		return ledgerView{}, err
	}
	return view, nil
}

// ledgerSettledCells lists every settled cell — matrix.SettledState, the
// predicate `of status --summary`'s core column uses — with its committed
// recordings for the selected profile.
func ledgerSettledCells(m *matrix.Matrix, req ledgerRequest, cells map[string]*shard.ShardAgent, rank catalogRank) (ledgerSettled, error) {
	out := ledgerSettled{List: []ledgerSettledCell{}}
	for _, cs := range m.ApplicableCells(req.Agent) {
		settled, structural := m.SettledState(req.Agent, cs.CoverageID, cs.DisplayState)
		if !settled {
			continue
		}
		row := ledgerSettledCell{Scenario: cs.CoverageID, State: cs.DisplayState, Structural: structural}
		if c := cells[cs.CoverageID]; c != nil && !cs.Derived {
			row.Folder = c.Folder
			recs, err := matrix.RecordingsForProfile(shard.AgentCellDir(req.RepoRoot, req.Agent, c.Folder), req.Profile)
			if err != nil {
				return ledgerSettled{}, err
			}
			row.Recordings = len(recs)
		}
		out.Cells++
		if structural {
			out.Structural++
		} else {
			out.Observed++
		}
		out.Recordings += row.Recordings
		out.List = append(out.List, row)
	}
	sort.Slice(out.List, func(i, j int) bool { return rank.less(out.List[i].Scenario, out.List[j].Scenario) })
	return out, nil
}

// catalogRank is each scenario's position in the catalog, which LoadAll sorts
// by numeric section.index (shard.lessShardID) — so 2-13 follows 2-2. A
// bytewise sort of folder names puts it first: 2-12, 2-13, 2-1, 2-2 (checked
// with `printf '%s\n' 2-2_b 2-1_a 2-13_c 2-12_d | LC_ALL=C sort`).
type catalogRank map[string]int

func loadCatalogRank(repoRoot string) catalogRank {
	rank := catalogRank{}
	for i, s := range shard.LoadAll(repoRoot) {
		rank[s.Name] = i
	}
	return rank
}

// less orders two coverage ids by catalog position; a name outside the
// catalog sorts after every catalog row, by name.
func (r catalogRank) less(a, b string) bool {
	ra, okA := r[a]
	rb, okB := r[b]
	switch {
	case okA && okB:
		return ra < rb
	case okA != okB:
		return okA
	default:
		return a < b
	}
}

// sortedCells returns the cells' coverage ids in catalog order.
func (r catalogRank) sortedCells(cells map[string]*shard.ShardAgent) []string {
	ids := make([]string, 0, len(cells))
	for cid := range cells {
		ids = append(ids, cid)
	}
	sort.Slice(ids, func(i, j int) bool { return r.less(ids[i], ids[j]) })
	return ids
}

func ledgerHoldsOf(m *matrix.Matrix, agent string, cells map[string]*shard.ShardAgent, rank catalogRank) ledgerHolds {
	out := ledgerHolds{ByReason: []ledgerHoldGroup{}, List: []ledgerHeldCell{}}
	groups := map[string]*ledgerHoldGroup{}
	for _, cid := range rank.sortedCells(cells) {
		c := cells[cid]
		if len(c.Hold) == 0 {
			continue
		}
		h, violations := shard.ParseHold(c.Hold)
		if len(violations) > 0 {
			out.Invalid = append(out.Invalid, ledgerInvalidHold{Folder: c.Folder, Error: strings.Join(violations, "; ")})
			continue
		}
		state := ""
		if cs, ok := m.Cell(agent, cid); ok {
			state = cs.DisplayState
		}
		out.Held++
		out.List = append(out.List, ledgerHeldCell{
			Scenario: cid, Folder: c.Folder, State: state,
			Reason: h.Reason, Explained: h.Explained, PR: h.PR,
		})
		g := groups[h.Reason]
		if g == nil {
			g = &ledgerHoldGroup{Reason: h.Reason}
			groups[h.Reason] = g
		}
		g.Cells = append(g.Cells, c.Folder)
		if !h.Explained {
			out.NotExplained++
			g.NotExplained++
		}
	}
	for _, g := range groups {
		out.ByReason = append(out.ByReason, *g)
	}
	sort.Slice(out.ByReason, func(i, j int) bool { return out.ByReason[i].Reason < out.ByReason[j].Reason })
	return out
}

func printLedgerText(w io.Writer, v ledgerView) {
	fmt.Fprintf(w, "onboarding ledger — %s (profile %s)\n\n", v.Agent, v.ExecutionProfile)

	fmt.Fprintf(w, "settled cells: %d (%d observed, %d dead by the capability model), committed live recordings: %d\n",
		v.Settled.Cells, v.Settled.Observed, v.Settled.Structural, v.Settled.Recordings)
	for _, c := range v.Settled.List {
		name := c.Folder
		if name == "" {
			name = c.Scenario + " (modelled)"
		}
		fmt.Fprintf(w, "  %-44s %-16s %d\n", name, c.State, c.Recordings)
	}
	fmt.Fprintln(w)
	printLedgerRunsText(w, v.Runs)
	fmt.Fprintln(w)
	printLedgerHoldsText(w, v.Holds)

	fmt.Fprintln(w)
	fmt.Fprintln(w, "note: settled = observed, or the dead state the capability model derives (the")
	fmt.Fprintln(w, "predicate behind `of status --summary`'s core column). A run is promoted when a")
	fmt.Fprintln(w, "committed recording of its cell started inside it. A retry is any run of a cell")
	fmt.Fprintln(w, "after the first since that cell's newest committed recording. Bundles older than")
	fmt.Fprintln(w, "IRRLICHT_ONBOARD_RUNS_KEEP_DAYS (default 30) are pruned, so runs are a window.")
}

func printLedgerRunsText(w io.Writer, r ledgerRuns) {
	if r.Missing != "" {
		fmt.Fprintf(w, "runs: %s\n", r.Missing)
		return
	}
	fmt.Fprintf(w, "runs: %d, retries: %d (bundles under %s", intOr0(r.Total), intOr0(r.Retries), r.Root)
	if r.OldestStartedAt != "" {
		fmt.Fprintf(w, "; oldest %s", r.OldestStartedAt)
	}
	fmt.Fprintln(w, ")")
	if len(r.Outcomes) > 0 {
		fmt.Fprintf(w, "  outcomes: %s\n", outcomeList(r.Outcomes))
	}
	for _, c := range r.Cells {
		fmt.Fprintf(w, "  %-44s runs %d, retries %d: %s\n", c.Folder, c.Runs, c.Retries, outcomeList(c.Outcomes))
		if c.UndatedRecordings > 0 {
			fmt.Fprintf(w, "    %d committed recording(s) carry no readable recording_started_at, so they join no run\n", c.UndatedRecordings)
		}
	}
	if r.Unmatched > 0 {
		fmt.Fprintf(w, "  %d run(s) name a scenario this agent has no cell for; counted, joined to no cell\n", r.Unmatched)
	}
	if r.OtherProfile > 0 {
		fmt.Fprintf(w, "  %d run(s) of another execution profile not counted (use --profile)\n", r.OtherProfile)
	}
	for _, u := range r.Unreadable {
		fmt.Fprintf(w, "  UNREADABLE bundle %s: %s\n", u.Bundle, u.Error)
	}
}

func printLedgerHoldsText(w io.Writer, h ledgerHolds) {
	fmt.Fprintf(w, "held cells: %d, not explained: %d\n", h.Held, h.NotExplained)
	for _, g := range h.ByReason {
		fmt.Fprintf(w, "  %s — %s, %d not explained: %s\n",
			g.Reason, plural(len(g.Cells), "cell"), g.NotExplained, strings.Join(g.Cells, ", "))
	}
	for _, bad := range h.Invalid {
		fmt.Fprintf(w, "  INVALID hold in %s: %s (`of validate` rejects it)\n", bad.Folder, bad.Error)
	}
}

// outcomeList renders an outcome→count map in a stable order.
func outcomeList(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, counts[k])
	}
	return strings.Join(parts, ", ")
}

func intOr0(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
