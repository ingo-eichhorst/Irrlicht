package validate

// Staged-run grading (#2229). run-cell.sh ends at verdict "STAGED" with the
// curated fixture under <staging>/replaydata/agents/<agent>/scenarios/<folder>/
// and a replay report at <staging>/reports/staged.json. That fixture sits
// outside recordings/ and has no manifest.json and no golden, so the
// committed-recording validators, which resolve through
// matrix.RecordingsForProfile, find nothing to grade. The variants below take
// the staged files by path and grade them against the committed cell's
// expected.jsonl, through the same cores `of record verify` uses
// (ValidateExpectedAgainstForProfile, gradeObservations, gradeRecordFile).
//
// They differ from the committed-recording validators in two deliberate ways:
//
//  1. A missing spec, a missing input file the spec needs, an unparsable replay
//     report, and an events.jsonl line the phase validator cannot use are
//     ERRORS, never a skip. The committed path skips a cell with no recording
//     or no golden because an unrecorded cell is normal, and loadEvents skips a
//     line it cannot use; a staged run with any of those is a run nobody fully
//     graded, and the caller must be able to tell that apart from a pass.
//  2. The soft diff's prior. The committed path diffs the newest recording's
//     golden against the recording before it (recordings[1]), read by
//     readGoldenSummary, which takes the first *.replay.json.golden by name.
//     Here the staged report is the run under test, so the prior is the newest
//     committed recording (recordings[0]), through the golden that belongs to
//     its transcript (stagedSoftDiffPrior). When there is no usable prior, the
//     report's note says why.
//
// The observations axis grades reports/staged.json, not a committed golden.
// run-cell.sh prices that report from the snapshot the replay goldens are
// generated under, so the two are priced alike, and a model the snapshot does
// not have from the host's own list (scripts/lib/replay-prices.sh, #2233).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	internalreplay "irrlicht/tools/onboarding-factory/internal/replay"
)

// ValidateStagedState grades the staged events.jsonl in stagedDir against the
// lifecycle phases of specDir's expected.jsonl, resolving per-profile phase
// overrides against profile. Unlike ValidateExpectedAgainstForProfile it never
// returns a nil report without an error: a missing spec or events file is an
// error naming the file.
func ValidateStagedState(specDir, stagedDir string, profile matrix.ExecutionProfile) (*ExpectedReport, error) {
	expectedPath := filepath.Join(specDir, "expected.jsonl")
	eventsPath := filepath.Join(stagedDir, "events.jsonl")
	for _, path := range []string{expectedPath, eventsPath} {
		if err := requireReadablePath(path); err != nil {
			return nil, err
		}
	}
	report, err := ValidateExpectedAgainstForProfile(expectedPath, eventsPath, profile)
	if err != nil {
		return nil, err
	}
	if report == nil {
		return nil, fmt.Errorf("the phase validator returned no report for %s", eventsPath)
	}
	// loadEvents skips a line it cannot use, so an absence invariant could
	// hold on the line it dropped. `of record verify` tolerates that; a staged
	// run is refused. Grading the newest committed recording of every cell ×
	// profile (459 pairs) through `of record check` left none ungradable, so
	// the refusal costs no committed cell (sweep run for #2229's PR).
	if report.skippedEventLines > 0 {
		return nil, fmt.Errorf("%s: %d line(s) could not be read as events (undecodable, or no ts)",
			eventsPath, report.skippedEventLines)
	}
	return report, nil
}

// ValidateStagedObservations grades the replay report at reportPath against
// specDir's observations block and soft-diffs it against the golden of the
// newest committed recording of profile in specDir. It never skips: a report
// that is missing, does not parse, or carries no summary object is an error,
// because a zero metric vector would grade from nothing read.
func ValidateStagedObservations(specDir, reportPath string, profile matrix.ExecutionProfile) (*ObservationReport, error) {
	if err := requireReadablePath(reportPath); err != nil {
		return nil, err
	}
	cur, err := readReportSummary(reportPath)
	if err != nil {
		return nil, err
	}
	meta, err := loadStagedSpecMeta(specDir)
	if err != nil {
		return nil, err
	}
	var spec *ObservationSpec
	if meta != nil {
		spec = meta.Observations
	}
	recordings, err := matrix.RecordingsForProfile(specDir, profile)
	if err != nil {
		return nil, err
	}
	prior, notRun := stagedSoftDiffPrior(recordings, profile)
	rep := gradeObservations(spec, cur, prior)
	rep.Note = notRun
	return rep, nil
}

// ValidateStagedTranscript checks the staged transcript in stagedDir against
// specDir's transcript assertions. It returns nil when none are declared, and
// an error when they are but the staged fixture has no JSONL transcript.
func ValidateStagedTranscript(specDir, stagedDir string) (*RecordReport, error) {
	meta, err := loadStagedSpecMeta(specDir)
	if err != nil || meta == nil || len(meta.TranscriptAssertions) == 0 {
		return nil, err
	}
	path := internalreplay.TranscriptPath(stagedDir)
	if !isJSONLTranscript(path) {
		return nil, fmt.Errorf("transcript assertions configured but the staged fixture %s has no JSONL transcript", stagedDir)
	}
	return gradeRecordFile("transcript", meta.TranscriptAssertions, path)
}

// ValidateStagedEvents checks stagedDir/events.jsonl against specDir's event
// assertions. It returns nil when none are declared.
func ValidateStagedEvents(specDir, stagedDir string) (*RecordReport, error) {
	return validateStagedRecords(specDir, filepath.Join(stagedDir, "events.jsonl"), "event",
		func(meta *ExpectedMeta) []RecordAssertion { return meta.EventAssertions })
}

// ValidateStagedSessionUpdates checks stagedDir/session_updates.jsonl against
// specDir's session-update assertions. It returns nil when none are declared.
func ValidateStagedSessionUpdates(specDir, stagedDir string) (*RecordReport, error) {
	return validateStagedRecords(specDir, filepath.Join(stagedDir, "session_updates.jsonl"), "session-update",
		func(meta *ExpectedMeta) []RecordAssertion { return meta.SessionUpdateAssertions })
}

// validateStagedRecords grades the JSONL file at path against the assertions
// pick selects from specDir's meta; nil when none are declared.
func validateStagedRecords(specDir, path, kind string, pick func(*ExpectedMeta) []RecordAssertion) (*RecordReport, error) {
	meta, err := loadStagedSpecMeta(specDir)
	if err != nil || meta == nil || len(pick(meta)) == 0 {
		return nil, err
	}
	if err := requireReadablePath(path); err != nil {
		return nil, err
	}
	return gradeRecordFile(kind, pick(meta), path)
}

// stagedSoftDiffPrior returns the summary of the golden that belongs to the
// transcript of the newest committed recording, the soft diff's prior. When
// there is none it returns nil and a note saying why the soft diff did not
// run: no committed recording of profile, no transcript in it, or a golden
// that is missing, unreadable or unparsable. Each cause is its own note, which
// check prints, so a run it could not diff never reads like one it diffed and
// found unchanged (TestRecordCheckSaysWhenTheSoftDiffCouldNotRun was red on
// both: the text said nothing, and the note named the wrong cause).
//
// readGoldenSummary takes the first *.replay.json.golden by name instead, and
// in the 21 desktop-local recordings that carry a
// hooks.jsonl.replay.json.golden that is the hooks file's, whose summary is
// empty (TestRecordCheckPriorIsTheTranscriptGolden was red on it).
func stagedSoftDiffPrior(recordings []matrix.Recording, profile matrix.ExecutionProfile) (*replaySummary, string) {
	const notRun = "soft diff not run: "
	if len(recordings) == 0 {
		return nil, fmt.Sprintf(notRun+"no committed %s recording to diff against", profile)
	}
	newest := recordings[0].Dir
	transcript := internalreplay.TranscriptPath(newest)
	if transcript == "" {
		return nil, fmt.Sprintf(notRun+"the newest committed %s recording has no transcript: %s", profile, newest)
	}
	golden := transcript + ".replay.json.golden"
	summary, err := readReportSummary(golden)
	var pathErr *fs.PathError
	switch {
	case err == nil:
		return &summary, ""
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Sprintf(notRun+"the newest committed %s recording's transcript golden is missing: %s", profile, golden)
	case errors.As(err, &pathErr):
		return nil, fmt.Sprintf(notRun+"the newest committed %s recording's transcript golden could not be read: %v", profile, err)
	default:
		return nil, fmt.Sprintf(notRun+"the newest committed %s recording's transcript golden is unparsable: %v", profile, err)
	}
}

// loadStagedSpecMeta is loadExpectedMeta for the staged validators, except that
// a missing expected.jsonl is an error rather than "no spec" (nil, nil).
func loadStagedSpecMeta(specDir string) (*ExpectedMeta, error) {
	if err := requireReadablePath(filepath.Join(specDir, "expected.jsonl")); err != nil {
		return nil, err
	}
	return loadExpectedMeta(specDir)
}

// requireReadablePath refuses a path containing ".." (the package's taint
// barrier, which elsewhere answers with an empty result) and a path that does
// not exist, each as an error naming the path.
func requireReadablePath(path string) error {
	if hasParentTraversal(path) {
		return fmt.Errorf("refusing a path containing ..: %s", path)
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	return nil
}

// readReportSummary reads the summary block of a replay report: a golden, or
// the reports/staged.json run-cell.sh writes with the same replay binary.
// The summary key must be present and an object.
func readReportSummary(path string) (replaySummary, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return replaySummary{}, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		return replaySummary{}, fmt.Errorf("parse replay report %s: %w", path, err)
	}
	raw, ok := doc["summary"]
	if !ok || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return replaySummary{}, fmt.Errorf("replay report %s has no summary object", path)
	}
	var summary replaySummary
	if err := json.Unmarshal(raw, &summary); err != nil {
		return replaySummary{}, fmt.Errorf("parse replay report %s summary: %w", path, err)
	}
	return summary, nil
}
