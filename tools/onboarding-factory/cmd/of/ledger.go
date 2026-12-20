package main

import (
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	Agent            string `json:"agent"`
	ExecutionProfile string `json:"execution_profile"`
	// UnreadableCells are the agent's cell folders whose metadata.json exists
	// but cannot be read or decoded. Their hold cannot be read, so none counts
	// as held. One whose scenario can be told is kept out of the settled count
	// too; one with an empty scenario cannot be, so if the capability model
	// declares its pair dead, the model's stand-in still counts as settled.
	UnreadableCells []ledgerUnreadableCell `json:"unreadable_cells,omitempty"`
	Settled         ledgerSettled          `json:"settled"`
	Runs            ledgerRuns             `json:"runs"`
	Holds           ledgerHolds            `json:"holds"`
}

type ledgerUnreadableCell struct {
	Folder string `json:"folder"`
	// Scenario is the coverage id the folder belongs to, when the file's own
	// scenario_id still decodes or the folder has a catalog row's canonical
	// name; empty when neither tells.
	Scenario string `json:"scenario,omitempty"`
	Error    string `json:"error"`
	// decodeErr: the file was read and Error is the error decoding it, which
	// validateCell meets too, decoding the same bytes into the same type.
	decodeErr bool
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
	Held         int `json:"held"`
	NotExplained int `json:"not_explained"`
	// Unreadable counts the cells whose hold cannot be known because their
	// metadata.json cannot be read or decoded (the view's unreadable_cells).
	Unreadable int                 `json:"unreadable,omitempty"`
	ByReason   []ledgerHoldGroup   `json:"by_reason"`
	List       []ledgerHeldCell    `json:"list"`
	Invalid    []ledgerInvalidHold `json:"invalid,omitempty"`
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
	read, err := shard.ReadAdapterCells(req.RepoRoot, req.Agent)
	if err != nil && !errors.Is(err, iofs.ErrNotExist) {
		return ledgerView{}, fmt.Errorf("cannot read %s's cells: %v", req.Agent, err)
	}
	cells := read.Cells
	shards := shard.LoadAll(req.RepoRoot)
	rank := catalogRankOf(shards)
	view := ledgerView{Agent: req.Agent, ExecutionProfile: string(req.Profile)}
	view.UnreadableCells = unreadableCellsOf(read.Unreadable, shards)

	settled, err := ledgerSettledCells(m, req, cells, view.UnreadableCells, rank)
	if err != nil {
		return ledgerView{}, err
	}
	view.Settled = settled
	view.Holds = ledgerHoldsOf(m, req.Agent, read, rank)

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

// unreadableCellsOf names the cells shard.ReadAdapterCells could not decode,
// each with the scenario it belongs to when that can still be told.
func unreadableCellsOf(bad []shard.UnreadableCell, shards []shard.Shard) []ledgerUnreadableCell {
	var out []ledgerUnreadableCell
	for _, u := range bad {
		row := ledgerUnreadableCell{Folder: u.Folder, Scenario: u.ScenarioID, Error: u.Err.Error(), decodeErr: u.ReadOK}
		for _, sh := range shards {
			if row.Scenario != "" {
				break
			}
			if u.Folder == sh.Name || u.Folder == strings.ReplaceAll(sh.ID, ".", "-")+"_"+sh.Name {
				row.Scenario = sh.Name
			}
		}
		out = append(out, row)
	}
	return out
}

// ledgerSettledCells lists every settled cell — matrix.SettledState, the
// predicate `of status --summary`'s core column uses — with its committed
// recordings for the selected profile.
//
// A cell whose metadata.json cannot be read or decoded is left out when its
// scenario can be told. The matrix loader skips such a file, and for a pair
// the capability model declares dead it then synthesizes the cell in its
// place, which would count it as settled by the model
// (TestLedgerNamesAnUnreadableCell). `of status` keeps that reading; the
// ledger names the cell instead. When the scenario cannot be told there is no
// pair to leave out, so the stand-in still counts, and the UNREADABLE line
// says so (TestLedgerUnreadableLineClaimsOnlyWhatHolds).
func ledgerSettledCells(m *matrix.Matrix, req ledgerRequest, cells map[string]*shard.ShardAgent, unreadable []ledgerUnreadableCell, rank catalogRank) (ledgerSettled, error) {
	out := ledgerSettled{List: []ledgerSettledCell{}}
	unread := map[string]bool{}
	for _, u := range unreadable {
		if u.Scenario != "" {
			unread[u.Scenario] = true
		}
	}
	for _, cs := range m.ApplicableCells(req.Agent) {
		if unread[cs.CoverageID] {
			continue
		}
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
		if structural {
			out.Structural++
		}
		out.Recordings += row.Recordings
		out.List = append(out.List, row)
	}
	out.Cells = len(out.List)
	out.Observed = out.Cells - out.Structural
	sort.Slice(out.List, func(i, j int) bool { return rank.less(out.List[i].Scenario, out.List[j].Scenario) })
	return out, nil
}

// catalogRank is each scenario's position in the catalog, which LoadAll sorts
// by numeric section.index (shard.lessShardID) — so 2-13 follows 2-2. A
// bytewise sort of folder names puts it first: 2-12, 2-13, 2-1, 2-2 (checked
// with `printf '%s\n' 2-2_b 2-1_a 2-13_c 2-12_d | LC_ALL=C sort`).
type catalogRank map[string]int

func catalogRankOf(shards []shard.Shard) catalogRank {
	rank := catalogRank{}
	for i, s := range shards {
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

// ledgerHoldsOf reads each cell's hold from its metadata.json bytes with
// shard.ParseCellHold, the check `of validate` runs, so the ledger counts as
// held exactly the cells validate would accept and names the rest.
func ledgerHoldsOf(m *matrix.Matrix, agent string, read shard.AdapterCells, rank catalogRank) ledgerHolds {
	out := ledgerHolds{ByReason: []ledgerHoldGroup{}, List: []ledgerHeldCell{}, Unreadable: len(read.Unreadable)}
	groups := map[string]*ledgerHoldGroup{}
	for _, cid := range rank.sortedCells(read.Cells) {
		c := read.Cells[cid]
		h, violations := shard.ParseCellHold(read.Raw[cid])
		if h == nil && len(violations) == 0 {
			continue // no hold
		}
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
	for _, u := range v.UnreadableCells {
		fmt.Fprintf(w, "  UNREADABLE cell %s: %s (%s)\n", u.Folder, u.Error, unreadableCellNote(u))
	}
	fmt.Fprintln(w)
	printLedgerRunsText(w, v.Runs)
	fmt.Fprintln(w)
	printLedgerHoldsText(w, v.Holds)

	fmt.Fprintln(w)
	fmt.Fprintln(w, "note: settled = observed, or the dead state the capability model derives (the")
	fmt.Fprintln(w, "predicate behind `of status --summary`'s core column). A run is promoted when a")
	fmt.Fprintln(w, "committed recording of its cell started inside it; a recording inside several")
	fmt.Fprintln(w, "runs promotes only the one that started latest. A retry is any run of a cell")
	fmt.Fprintln(w, "after the first since that cell's newest committed recording. Bundles older than")
	fmt.Fprintln(w, "IRRLICHT_ONBOARD_RUNS_KEEP_DAYS (default 30) are pruned, so runs are a window.")
}

// unreadableCellNote says what the ledger did with an unreadable cell, and
// claims only what holds for that cell: it is kept out of settled only when
// its scenario can be told (ledgerSettledCells), and `of validate` rejects it
// only when the file was read and does not decode. A file that cannot be read
// is not one validateCell flags (TestLedgerUnreadableLineClaimsOnlyWhatHolds).
func unreadableCellNote(u ledgerUnreadableCell) string {
	note := "counted neither as settled nor as held"
	if u.Scenario == "" {
		note = "not counted as held; its scenario cannot be told, so it may still count as settled through the capability model's stand-in"
	}
	if u.decodeErr {
		note += "; `of validate` rejects it"
	}
	return note
}

func printLedgerRunsText(w io.Writer, r ledgerRuns) {
	if r.Missing != "" {
		fmt.Fprintf(w, "runs: %s\n", r.Missing)
		return
	}
	fmt.Fprintf(w, "runs: %d, retries: %d (bundles under %s", *r.Total, *r.Retries, r.Root)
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
			fmt.Fprintf(w, "    %s\n", undatedNote(c))
		}
	}
	if len(r.InProgress) > 0 {
		fmt.Fprintf(w, "  %d run(s) in progress, not counted (no stamped run-manifest.json yet; a run killed before it finished reads the same):\n", len(r.InProgress))
		for _, p := range r.InProgress {
			fmt.Fprintf(w, "    IN PROGRESS %s\n", inProgressNote(p))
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

// inProgressNote renders what a run in progress tells for the text view.
func inProgressNote(p ledgerInProgress) string {
	cell := p.Folder
	if cell == "" {
		cell = p.Scenario
	}
	parts := []string{}
	if cell != "" {
		parts = append(parts, cell)
	}
	if p.Multi && p.Verdict == "" {
		parts = append(parts, "a multi-adapter run that names no adapter yet")
	}
	if p.StagedAt != "" {
		parts = append(parts, "staged "+p.StagedAt)
	}
	if p.Verdict != "" {
		parts = append(parts, "verdict "+p.Verdict+" written, not yet stamped")
	}
	parts = append(parts, "bundle "+p.Bundle)
	return strings.Join(parts, ", ")
}

func printLedgerHoldsText(w io.Writer, h ledgerHolds) {
	fmt.Fprintf(w, "held cells: %d, not explained: %d", h.Held, h.NotExplained)
	if h.Unreadable > 0 {
		fmt.Fprintf(w, " (%s unreadable: any hold there is not counted)", plural(h.Unreadable, "cell"))
	}
	fmt.Fprintln(w)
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
	keys := slices.Sorted(maps.Keys(counts))
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, counts[k])
	}
	return strings.Join(parts, ", ")
}
