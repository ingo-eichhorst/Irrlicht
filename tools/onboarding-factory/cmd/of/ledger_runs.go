package main

import (
	"encoding/json"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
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
	InProgress      []ledgerInProgress `json:"in_progress,omitempty"`
	Unreadable      []ledgerUnreadable `json:"unreadable,omitempty"`
	Cells           []ledgerRunCell    `json:"cells,omitempty"`
	List            []ledgerRun        `json:"list,omitempty"`
}

// ledgerInProgress is a bundle whose run has not finished. run-bundle.sh
// creates the bundle dir when a run starts and copies the run in when it ends,
// the runner's own run-manifest.json first and the stamped one over it
// (run_bundle_arm and run_bundle_finalize, read at 4ec1fbdf2). So a bundle
// with no run-manifest.json, or with the runner's own (a verdict, and none of
// the stamped fields), is a run in progress. A run killed before its EXIT handler ran
// leaves the same shape, and the ledger cannot tell the two apart.
//
// It is listed, not counted: it has no times to join or order it by. What it
// carries is what the bundle tells: the cell and the time from the bundle's
// name, and the verdict when the runner's manifest is already there.
type ledgerInProgress struct {
	Bundle   string `json:"bundle"`
	Scenario string `json:"scenario,omitempty"`
	Folder   string `json:"folder,omitempty"`
	// StagedAt is the time in the bundle's name, which the runner takes as it
	// creates its staging dir, just before the run starts.
	StagedAt string `json:"staged_at,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Multi    bool   `json:"multi,omitempty"`
}

// bundleNameRE splits a bundle dir's name as the runners make it: run-cell.sh
// names it <folder>-<YYYYmmddTHHMMSS> and run-cell-multi.sh
// <scenario>-<YYYYmmddTHHMMSS>-<pid>, both from `date -u` (their TS=, read at
// 4ec1fbdf2). A trailing Z is accepted too.
var bundleNameRE = regexp.MustCompile(`^(.+)-([0-9]{8}T[0-9]{6})Z?(?:-[0-9]+)?$`)

// stampFields are the fields run_bundle_finalize adds to the runner's
// manifest in one jq call. A manifest with any of them was stamped.
var stampFields = []string{"run_id", "started_at", "ended_at", "bundle_dir"}

// ledgerUnreadable is a bundle the ledger could not count: a run manifest
// that exists but cannot be read, one that does not parse, or one missing or
// misstating a field the ledger needs (readLedgerBundle's errors); a symlink
// that leads to no readable directory (bundleEntry's); or a directory of
// bundles that cannot be listed (readLedgerBundles). A bundle with no run
// manifest yet is a run in progress (ledgerInProgress), not this. It is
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
	// UndatedNames names the undated recordings, newest first.
	UndatedNames []string `json:"undated_recording_names,omitempty"`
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

// ledgerRunManifest is the part of a bundle's run-manifest.json the ledger reads.
// run-cell.sh writes scenario as the cell's folder. run-cell-multi.sh names
// its adapters in cross_adapter, and writes scenario as the coverage id on a
// STAGED run but as the operator's argument (a coverage id or a recording
// folder) on its envelope and ERROR manifests (#2242 at 4182c5811, lines
// 258, 283 and 664). cellKeys resolves either spelling for this agent's own
// folders; a partner's variant folder name would land in unmatched.
type ledgerRunManifest struct {
	RunID            string   `json:"run_id"`
	Scenario         string   `json:"scenario"`
	Verdict          string   `json:"verdict"`
	ExecutionProfile string   `json:"execution_profile"`
	StartedAt        string   `json:"started_at"`
	EndedAt          string   `json:"ended_at"`
	CrossAdapter     []string `json:"cross_adapter"`
}

// committedRecording is one committed recording and its manifest.json's
// recording_started_at, as datedRecordings reads it.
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
	for i := range out.InProgress {
		p := &out.InProgress[i]
		if cid, ok := byKey[p.Scenario]; ok {
			p.Scenario, p.Folder = cid, cells[cid].Folder
		}
	}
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
	// byCell's pointers are spent, so the runs can be reordered now.
	sort.Slice(runs, func(i, j int) bool { return runs[i].start.Before(runs[j].start) })
	for _, r := range runs {
		out.Outcomes[r.Outcome]++
	}
	if len(runs) > 0 {
		out.OldestStartedAt = runs[0].start.UTC().Format(time.RFC3339)
	}
	sort.Slice(out.Cells, func(i, j int) bool { return rank.less(out.Cells[i].Scenario, out.Cells[j].Scenario) })
	sort.Slice(out.Unreadable, func(i, j int) bool { return out.Unreadable[i].Bundle < out.Unreadable[j].Bundle })
	sort.Slice(out.InProgress, func(i, j int) bool { return out.InProgress[i].Bundle < out.InProgress[j].Bundle })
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
// out.OtherProfile; a run in progress in out.InProgress.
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
			bundleDir := filepath.Join(dir, e.Name())
			isBundle, err := bundleEntry(bundleDir, e)
			if err != nil {
				out.Unreadable = append(out.Unreadable, ledgerUnreadable{Bundle: bundleDir, Error: err.Error()})
				continue
			}
			if !isBundle {
				continue
			}
			r, keep, err := readLedgerBundle(bundleDir, sub == multiBundleDir, req)
			switch {
			case err != nil:
				out.Unreadable = append(out.Unreadable, ledgerUnreadable{Bundle: bundleDir, Error: err.Error()})
			case keep == keepOtherProfile:
				out.OtherProfile++
			case keep == keepInProgress:
				out.InProgress = append(out.InProgress, inProgressOf(r, e.Name()))
			case keep == keepRun:
				runs = append(runs, r)
			}
		}
	}
	return runs
}

// bundleEntry says whether an entry of a bundle dir is a bundle: a directory,
// or a symlink that leads to one. run-bundle.sh only ever mkdirs a bundle, so a
// symlink is an operator's own arrangement. It is followed, and named when it
// leads to no directory; a plain file is not a bundle.
func bundleEntry(path string, e os.DirEntry) (bool, error) {
	if e.IsDir() {
		return true, nil
	}
	if e.Type()&iofs.ModeSymlink == 0 {
		return false, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("a symlink that leads to no readable bundle: %v", err)
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("a symlink to a file, not to a bundle directory")
	}
	return true, nil
}

// inProgressOf is what a run in progress tells: its cell and staging time from
// the bundle's name, and whatever its manifest, when there is one, already
// says.
func inProgressOf(r ledgerRun, name string) ledgerInProgress {
	p := ledgerInProgress{Bundle: r.Bundle, Scenario: r.Scenario, Verdict: r.Verdict, Multi: r.Multi}
	if m := bundleNameRE.FindStringSubmatch(name); m != nil {
		if p.Scenario == "" {
			p.Scenario = m[1]
		}
		if t, err := time.Parse("20060102T150405", m[2]); err == nil {
			p.StagedAt = t.UTC().Format(time.RFC3339)
		}
	}
	return p
}

type bundleKeep int

const (
	keepSkip         bundleKeep = iota // a multi run that does not name this agent
	keepOtherProfile                   // a run of another execution profile
	keepInProgress                     // a run that has not finished (ledgerInProgress)
	keepRun
)

func readLedgerBundle(bundleDir string, multi bool, req ledgerRequest) (ledgerRun, bundleKeep, error) {
	b, err := os.ReadFile(filepath.Join(bundleDir, "run-manifest.json")) // #nosec G304 -- a bundle under the run-bundle root the operator names (--runs-dir or its default)
	if errors.Is(err, iofs.ErrNotExist) {
		// Not written yet. A multi run cannot say whose it is, so, like one
		// with no cross_adapter, it is reported to every agent.
		return ledgerRun{Multi: multi, Bundle: bundleDir}, keepInProgress, nil
	}
	if err != nil {
		return ledgerRun{}, keepSkip, fmt.Errorf("no readable run-manifest.json: %v", err)
	}
	var m ledgerRunManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json does not parse: %v", err)
	}
	if multi && len(m.CrossAdapter) == 0 {
		// It cannot say whose run it is, so it is reported to every agent
		// rather than dropped by all of them.
		return ledgerRun{}, keepSkip, fmt.Errorf("multi-adapter run-manifest.json names no adapter in cross_adapter")
	}
	if multi && !slices.Contains(m.CrossAdapter, req.Agent) {
		return ledgerRun{}, keepSkip, nil
	}
	profile := matrix.ProfileCLILocal
	if m.ExecutionProfile != "" {
		// A profile the ledger does not know is not "another profile": no
		// --profile value would show the run.
		if profile, err = matrix.ParseExecutionProfile(m.ExecutionProfile); err != nil {
			return ledgerRun{}, keepSkip, fmt.Errorf("run-manifest.json: %v", err)
		}
	}
	if profile != req.Profile {
		return ledgerRun{}, keepOtherProfile, nil
	}
	r := ledgerRun{
		RunID: m.RunID, Scenario: m.Scenario, StartedAt: m.StartedAt, EndedAt: m.EndedAt,
		Verdict: m.Verdict, Outcome: m.Verdict, Multi: multi, Bundle: bundleDir,
	}
	// An unstamped manifest is the runner's own, copied in before finalize
	// lays the stamped copy over it. finalize keeps the runner's manifest when
	// _run_bundle_has_verdict holds, and that checks only that the manifest is
	// a non-empty JSON object, not that it has a verdict. So an unstamped
	// manifest without a verdict is not told apart as in progress here: it
	// reaches the checks below and is listed unreadable.
	if !stamped(b) && m.Verdict != "" {
		return r, keepInProgress, nil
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

// stamped says whether a run manifest carries any field run_bundle_finalize
// stamps. One that is not a JSON object counts as stamped, so the checks that
// follow name what is wrong with it.
func stamped(manifest []byte) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(manifest, &fields) != nil || fields == nil {
		return true
	}
	for _, k := range stampFields {
		if _, ok := fields[k]; ok {
			return true
		}
	}
	return false
}

// joinCellRuns joins one cell's runs to its committed recordings and counts
// its retries.
//
// A run is promoted when a committed recording's recording_started_at falls
// inside the run, at the bundle's one-second resolution: run-bundle.sh writes
// started_at and ended_at to the second. No committed manifest carries the
// run_id (#2223 does not change promote-recording.sh), so time is the only key
// the two share.
//
// promote-recording.sh stamps recording_started_at with the ts of the staged
// run's first event. When no staged event carries a ts it falls back to the
// promote time, written as `date -u +%Y-%m-%dT%H-%M-%SZ` (its NEW_TS, read at
// 4ec1fbdf2). That value's clock is hyphenated, so it is not RFC 3339, and it
// is not when the run happened. datedRecordings counts it as undated, so such
// a recording joins no run and is named instead
// (TestLedgerRecordingStartedAtShapes). No committed recording has that form:
// all 532 values match RFC 3339 (`find replaydata/agents -path
// '*/recordings/*/manifest.json' -print0 | xargs -0 jq -r .recording_started_at`
// against the RFC 3339 pattern, at 4ec1fbdf2).
//
// A retry is any run of the cell after the first since the cell's newest
// committed recording; with no dated recording, after the first run at all.
func joinCellRuns(req ledgerRequest, c *shard.ShardAgent, runs []*ledgerRun) (ledgerRunCell, error) {
	row := ledgerRunCell{Folder: c.Folder, Outcomes: map[string]int{}}
	recs, undated, err := datedRecordings(shard.AgentCellDir(req.RepoRoot, req.Agent, c.Folder), req.Profile)
	if err != nil {
		return ledgerRunCell{}, err
	}
	row.UndatedRecordings, row.UndatedNames = len(undated), undated

	var since time.Time
	for _, rec := range recs {
		if rec.at.After(since) {
			since = rec.at
		}
	}
	if !since.IsZero() {
		row.Since = since.UTC().Format(time.RFC3339Nano)
	}

	sort.Slice(runs, func(i, j int) bool { return runBefore(runs[i], runs[j]) })
	promoteRuns(recs, runs)
	afterSince := 0
	for _, r := range runs {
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

// runBefore orders a cell's runs by start, and two that started in the same
// second by bundle path, so the order is the same on every call.
func runBefore(a, b *ledgerRun) bool {
	if !a.start.Equal(b.start) {
		return a.start.Before(b.start)
	}
	return a.Bundle < b.Bundle
}

// promoteRuns marks the run each committed recording came from. A recording
// promotes one run: of the runs it started inside, the one that started
// latest, which is the closest start before its first event. So promoted never
// exceeds the cell's committed recordings, however its runs overlap. A run
// that two recordings both pick keeps the first, newest-first as
// RecordingsForProfile lists them. runs must be in runBefore order.
func promoteRuns(recs []committedRecording, runs []*ledgerRun) {
	for _, rec := range recs {
		at := rec.at.Truncate(time.Second)
		var from *ledgerRun
		for _, r := range runs {
			if !at.Before(r.start) && !at.After(r.end) {
				from = r // runs are in start order, so the last match started latest
			}
		}
		if from != nil && from.Outcome != outcomePromoted {
			from.Outcome, from.Recording = outcomePromoted, rec.name
		}
	}
}

// datedRecordings reads recording_started_at from every committed recording
// of the cell for the profile. It reads manifest.json itself rather than
// through matrix.RecordingManifest: that loader is shared with `of status` and
// `of validate`, and a value it could not decode there would stop the whole
// matrix (the #2251 delta review's finding 2). A recording without a readable
// RFC 3339 value is undated: it is named in undated, newest first, and is
// never treated as old.
func datedRecordings(cellDir string, profile matrix.ExecutionProfile) (recs []committedRecording, undated []string, err error) {
	all, err := matrix.RecordingsForProfile(cellDir, profile)
	if err != nil {
		return nil, nil, err
	}
	for _, rec := range all {
		var m struct {
			RecordingStartedAt string `json:"recording_started_at"`
		}
		b, readErr := os.ReadFile(filepath.Join(rec.Dir, "manifest.json")) // #nosec G304 -- a committed recording under the operator's repo root
		if readErr != nil || json.Unmarshal(b, &m) != nil {
			undated = append(undated, rec.Name)
			continue
		}
		at, parseErr := time.Parse(time.RFC3339Nano, m.RecordingStartedAt)
		if parseErr != nil {
			undated = append(undated, rec.Name)
			continue
		}
		recs = append(recs, committedRecording{name: rec.Name, at: at})
	}
	return recs, undated, nil
}

// undatedNote renders a cell's undated recordings for the text view.
func undatedNote(c ledgerRunCell) string {
	return fmt.Sprintf("%d committed recording(s) carry no readable recording_started_at, so they join no run: %s",
		c.UndatedRecordings, strings.Join(c.UndatedNames, ", "))
}
