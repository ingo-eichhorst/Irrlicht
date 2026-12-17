package main

import (
	"encoding/json"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/shard"
)

// The runs half of `of ledger`: it reads the run bundles #2223's
// run-bundle.sh leaves under the bundle root, one per run, laid out as
//
//	<root>/<adapter>/<folder>-<ts>/run-manifest.json         run-cell.sh
//	<root>/_multi/<scenario>-<ts>-<pid>/run-manifest.json    run-cell-multi.sh
//
// and joins each run to the committed recordings of its cell.

// multiBundleDir is the bundle subdirectory run-cell-multi.sh writes under.
const multiBundleDir = "_multi"

// outcomePromoted is the outcome of a run a committed recording came from.
// Every other outcome is the run manifest's own verdict (STAGED or ERROR).
const outcomePromoted = "promoted"

type ledgerRuns struct {
	Root string `json:"root"`
	// Missing says why there are no runs to count — "no bundles at <dir>"
	// when the root does not exist. When it is set every count below is
	// absent, never zero: an absent root is not a measurement of zero runs.
	Missing         string             `json:"missing,omitempty"`
	Total           *int               `json:"total,omitempty"`
	Retries         *int               `json:"retries,omitempty"`
	Outcomes        map[string]int     `json:"outcomes,omitempty"`
	OldestStartedAt string             `json:"oldest_started_at,omitempty"`
	Unmatched       int                `json:"unmatched,omitempty"`
	OtherProfile    int                `json:"other_profile,omitempty"`
	Unreadable      []ledgerUnreadable `json:"unreadable,omitempty"`
	Cells           []ledgerRunCell    `json:"cells,omitempty"`
	List            []ledgerRun        `json:"list,omitempty"`
}

// ledgerUnreadable is a bundle the ledger could not count: no run manifest,
// one that does not parse, or one missing a field the ledger needs. It is
// listed rather than dropped, so a broken bundle cannot shrink the counts in
// silence.
type ledgerUnreadable struct {
	Bundle string `json:"bundle"`
	Error  string `json:"error"`
}

type ledgerRunCell struct {
	Scenario string         `json:"scenario"`
	Folder   string         `json:"folder"`
	Runs     int            `json:"runs"`
	Retries  int            `json:"retries"`
	Outcomes map[string]int `json:"outcomes"`
	// Since is the newest committed recording's start — the boundary retries
	// are counted from. Empty when the cell has no dated recording.
	Since             string `json:"since,omitempty"`
	UndatedRecordings int    `json:"undated_recordings,omitempty"`
}

type ledgerRun struct {
	RunID     string `json:"run_id"`
	Scenario  string `json:"scenario"`
	Folder    string `json:"folder,omitempty"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at"`
	Verdict   string `json:"verdict"`
	Outcome   string `json:"outcome"`
	// Recording names the committed recording a promoted run became.
	Recording string `json:"recording,omitempty"`
	Retry     bool   `json:"retry"`
	Multi     bool   `json:"multi,omitempty"`
	Bundle    string `json:"bundle"`

	start, end time.Time
}

// runManifest is the part of a bundle's run-manifest.json the ledger reads.
// run-cell.sh writes scenario as the cell's folder. run-cell-multi.sh names
// its adapters in cross_adapter, and writes scenario as the coverage id on a
// STAGED run but as the operator's argument (a coverage id or a recording
// folder) on its envelope and ERROR manifests (#2242 at 4182c5811, lines
// 258, 283 and 664). cellKeys resolves either spelling for this agent's own
// folders; a partner's variant folder name would land in unmatched.
type runManifest struct {
	RunID            string   `json:"run_id"`
	Scenario         string   `json:"scenario"`
	Verdict          string   `json:"verdict"`
	ExecutionProfile string   `json:"execution_profile"`
	StartedAt        string   `json:"started_at"`
	EndedAt          string   `json:"ended_at"`
	CrossAdapter     []string `json:"cross_adapter"`
}

// committedRecording is one committed recording and the time its first event was
// recorded (manifest.json's recording_started_at, from promote-recording.sh).
type committedRecording struct {
	name string
	at   time.Time
}

func ledgerRunsOf(root string, req ledgerRequest, cells map[string]*shard.ShardAgent, rank catalogRank) (ledgerRuns, error) {
	out := ledgerRuns{Root: root}
	fi, err := os.Stat(root)
	switch {
	case errors.Is(err, iofs.ErrNotExist):
		out.Missing = "no bundles at " + root
		return out, nil
	case err != nil:
		out.Missing = fmt.Sprintf("cannot read bundles at %s: %v", root, err)
		return out, nil
	case !fi.IsDir():
		out.Missing = fmt.Sprintf("cannot read bundles at %s: not a directory", root)
		return out, nil
	}

	runs := readLedgerBundles(root, req, &out)
	byKey := cellKeys(cells)
	byCell := map[string][]*ledgerRun{}
	out.Outcomes = map[string]int{}
	for i := range runs {
		r := &runs[i]
		if cid, ok := byKey[r.Scenario]; ok {
			r.Scenario, r.Folder = cid, cells[cid].Folder
			byCell[cid] = append(byCell[cid], r)
		} else {
			out.Unmatched++
		}
	}

	retries := 0
	for cid, cellRuns := range byCell {
		row, err := joinCellRuns(req, cells[cid], cellRuns)
		if err != nil {
			return ledgerRuns{}, err
		}
		row.Scenario = cid
		retries += row.Retries
		out.Cells = append(out.Cells, row)
	}
	var oldest time.Time
	for i := range runs {
		r := &runs[i]
		if r.Outcome == "" {
			r.Outcome = r.Verdict
		}
		out.Outcomes[r.Outcome]++
		if oldest.IsZero() || r.start.Before(oldest) {
			oldest = r.start
		}
	}
	if !oldest.IsZero() {
		out.OldestStartedAt = oldest.UTC().Format(time.RFC3339)
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].start.Before(runs[j].start) })
	sort.Slice(out.Cells, func(i, j int) bool { return rank.less(out.Cells[i].Scenario, out.Cells[j].Scenario) })
	sort.Slice(out.Unreadable, func(i, j int) bool { return out.Unreadable[i].Bundle < out.Unreadable[j].Bundle })
	total := len(runs)
	out.Total, out.Retries, out.List = &total, &retries, runs
	return out, nil
}

// cellKeys maps every name a run manifest may give a cell — its folder, or
// its coverage id — to the coverage id.
func cellKeys(cells map[string]*shard.ShardAgent) map[string]string {
	keys := make(map[string]string, 2*len(cells))
	for cid, c := range cells {
		keys[cid] = cid
		keys[c.Folder] = cid
	}
	return keys
}

// readLedgerBundles reads every bundle of req.Agent's runs: its own directory
// and the multi-adapter runs that name it. A bundle that cannot be read is
// recorded in out.Unreadable; one of another execution profile in
// out.OtherProfile.
func readLedgerBundles(root string, req ledgerRequest, out *ledgerRuns) []ledgerRun {
	var runs []ledgerRun
	for _, sub := range []string{req.Agent, multiBundleDir} {
		dir := filepath.Join(root, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, iofs.ErrNotExist) {
				out.Unreadable = append(out.Unreadable, ledgerUnreadable{Bundle: dir, Error: err.Error()})
			}
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			bundleDir := filepath.Join(dir, e.Name())
			r, keep, err := readLedgerBundle(bundleDir, sub == multiBundleDir, req)
			switch {
			case err != nil:
				out.Unreadable = append(out.Unreadable, ledgerUnreadable{Bundle: bundleDir, Error: err.Error()})
			case keep == keepOtherProfile:
				out.OtherProfile++
			case keep == keepRun:
				runs = append(runs, r)
			}
		}
	}
	return runs
}

type bundleKeep int

const (
	keepSkip         bundleKeep = iota // a multi run that does not name this agent
	keepOtherProfile                   // a run of another execution profile
	keepRun
)

func readLedgerBundle(bundleDir string, multi bool, req ledgerRequest) (ledgerRun, bundleKeep, error) {
	b, err := os.ReadFile(filepath.Join(bundleDir, "run-manifest.json")) // #nosec G304 -- a bundle under the run-bundle root the operator names (--runs-dir or its default)
	if err != nil {
		return ledgerRun{}, keepSkip, fmt.Errorf("no readable run-manifest.json: %v", err)
	}
	var m runManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json does not parse: %v", err)
	}
	if multi && len(m.CrossAdapter) == 0 {
		// It cannot say whose run it is, so it is reported to every agent
		// rather than dropped by all of them.
		return ledgerRun{}, keepSkip, fmt.Errorf("multi-adapter run-manifest.json names no adapter in cross_adapter")
	}
	if multi && !containsString(m.CrossAdapter, req.Agent) {
		return ledgerRun{}, keepSkip, nil
	}
	profile := matrix.ProfileCLILocal
	if m.ExecutionProfile != "" {
		profile = matrix.ExecutionProfile(m.ExecutionProfile)
	}
	if profile != req.Profile {
		return ledgerRun{}, keepOtherProfile, nil
	}
	r := ledgerRun{
		RunID: m.RunID, Scenario: m.Scenario, StartedAt: m.StartedAt, EndedAt: m.EndedAt,
		Verdict: m.Verdict, Multi: multi, Bundle: bundleDir,
	}
	if m.Scenario == "" {
		return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json has no scenario")
	}
	if m.Verdict == "" {
		return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json has no verdict")
	}
	if r.start, err = time.Parse(time.RFC3339, m.StartedAt); err != nil {
		return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json started_at %q is not an RFC 3339 time", m.StartedAt)
	}
	if r.end, err = time.Parse(time.RFC3339, m.EndedAt); err != nil {
		return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json ended_at %q is not an RFC 3339 time", m.EndedAt)
	}
	return r, keepRun, nil
}

// joinCellRuns joins one cell's runs to its committed recordings and counts
// its retries.
//
// A run is promoted when a committed recording's recording_started_at falls
// inside the run, at the bundle's one-second resolution: run-bundle.sh writes
// started_at and ended_at to the second, and promote-recording.sh stamps
// recording_started_at from the staged run's first event. No committed
// manifest carries the run_id (#2223 does not change promote-recording.sh), so
// time is the only key the two share.
//
// A retry is any run of the cell after the first since the cell's newest
// committed recording; with no dated recording, after the first run at all.
func joinCellRuns(req ledgerRequest, c *shard.ShardAgent, runs []*ledgerRun) (ledgerRunCell, error) {
	row := ledgerRunCell{Folder: c.Folder, Outcomes: map[string]int{}}
	recs, undated, err := datedRecordings(shard.AgentCellDir(req.RepoRoot, req.Agent, c.Folder), req.Profile)
	if err != nil {
		return ledgerRunCell{}, err
	}
	row.UndatedRecordings = undated

	var since time.Time
	for _, rec := range recs {
		if rec.at.After(since) {
			since = rec.at
		}
	}
	if !since.IsZero() {
		row.Since = since.UTC().Format(time.RFC3339Nano)
	}

	sort.Slice(runs, func(i, j int) bool { return runs[i].start.Before(runs[j].start) })
	afterSince := 0
	for _, r := range runs {
		for _, rec := range recs {
			at := rec.at.Truncate(time.Second)
			if !at.Before(r.start) && !at.After(r.end) {
				r.Outcome, r.Recording = outcomePromoted, rec.name
				break
			}
		}
		if r.Outcome == "" {
			r.Outcome = r.Verdict
		}
		if since.IsZero() || r.start.After(since.Truncate(time.Second)) {
			if afterSince > 0 {
				r.Retry = true
				row.Retries++
			}
			afterSince++
		}
		row.Runs++
		row.Outcomes[r.Outcome]++
	}
	return row, nil
}

// datedRecordings reads recording_started_at from every committed recording
// of the cell for the profile. A recording without a readable one is counted
// in undated, never treated as old.
func datedRecordings(cellDir string, profile matrix.ExecutionProfile) (recs []committedRecording, undated int, err error) {
	all, err := matrix.RecordingsForProfile(cellDir, profile)
	if err != nil {
		return nil, 0, err
	}
	for _, rec := range all {
		var m struct {
			RecordingStartedAt string `json:"recording_started_at"`
		}
		b, readErr := os.ReadFile(filepath.Join(rec.Dir, "manifest.json")) // #nosec G304 -- a committed recording under the operator's repo root
		if readErr != nil || json.Unmarshal(b, &m) != nil {
			undated++
			continue
		}
		at, parseErr := time.Parse(time.RFC3339Nano, m.RecordingStartedAt)
		if parseErr != nil {
			undated++
			continue
		}
		recs = append(recs, committedRecording{name: rec.Name, at: at})
	}
	return recs, undated, nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
