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
// They differ from the committed-recording validators in one deliberate way:
// a missing spec, a missing input file the spec needs, an unparsable replay
// report, and an events.jsonl line that does not parse are ERRORS, never a
// skip. The committed path skips a cell with no recording or no golden because
// an unrecorded cell is normal, and loadEvents skips an unparsable line; a
// staged run with any of those is a run nobody fully graded, and the caller
// must be able to tell that apart from a pass.

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	// loadEvents (shared with `of record verify`) skips a line it cannot
	// parse, so a garbled line would vanish and an absence invariant could
	// hold on it. None of the 524 committed events.jsonl has such a line
	// (counted with a json.loads pass over every non-empty line), so refusing
	// one here costs no committed cell.
	if err := requireParsableJSONL(eventsPath); err != nil {
		return nil, err
	}
	report, err := ValidateExpectedAgainstForProfile(expectedPath, eventsPath, profile)
	if err == nil && report == nil {
		return nil, fmt.Errorf("the phase validator returned no report for %s", eventsPath)
	}
	return report, err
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
	var prior *replaySummary
	if len(recordings) > 0 {
		if p, ok := transcriptGoldenSummary(recordings[0].Dir); ok {
			prior = &p
		}
	}
	rep := gradeObservations(spec, cur, prior)
	if prior == nil {
		rep.Note = fmt.Sprintf("no committed %s recording with a replay golden to diff against", profile)
	}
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
	meta, err := loadStagedSpecMeta(specDir)
	if err != nil || meta == nil || len(meta.EventAssertions) == 0 {
		return nil, err
	}
	path := filepath.Join(stagedDir, "events.jsonl")
	if err := requireReadablePath(path); err != nil {
		return nil, err
	}
	return gradeRecordFile("event", meta.EventAssertions, path)
}

// ValidateStagedSessionUpdates checks stagedDir/session_updates.jsonl against
// specDir's session-update assertions. It returns nil when none are declared.
func ValidateStagedSessionUpdates(specDir, stagedDir string) (*RecordReport, error) {
	meta, err := loadStagedSpecMeta(specDir)
	if err != nil || meta == nil || len(meta.SessionUpdateAssertions) == 0 {
		return nil, err
	}
	path := filepath.Join(stagedDir, "session_updates.jsonl")
	if err := requireReadablePath(path); err != nil {
		return nil, err
	}
	return gradeRecordFile("session-update", meta.SessionUpdateAssertions, path)
}

// transcriptGoldenSummary reads the summary of the golden that belongs to
// recDir's transcript. readGoldenSummary takes the first *.replay.json.golden
// by name instead, and in the 21 desktop-local recordings that carry a
// hooks.jsonl.replay.json.golden that is the hooks file's, whose summary is
// empty (TestRecordCheckPriorIsTheTranscriptGolden was red on it).
func transcriptGoldenSummary(recDir string) (replaySummary, bool) {
	transcript := internalreplay.TranscriptPath(recDir)
	if transcript == "" {
		return replaySummary{}, false
	}
	summary, err := readReportSummary(transcript + ".replay.json.golden")
	return summary, err == nil
}

// loadStagedSpecMeta is loadExpectedMeta for the staged validators, except that
// a missing expected.jsonl is an error rather than "no spec" (nil, nil).
func loadStagedSpecMeta(specDir string) (*ExpectedMeta, error) {
	if err := requireReadablePath(filepath.Join(specDir, "expected.jsonl")); err != nil {
		return nil, err
	}
	return loadExpectedMeta(specDir)
}

// requireParsableJSONL refuses a JSONL file with a non-empty line that is not
// a JSON object, naming how many lines fail and the first one.
func requireParsableJSONL(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	bad, first := 0, 0
	for i, line := range splitLines(b) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var record map[string]json.RawMessage
		if json.Unmarshal(line, &record) != nil {
			if bad == 0 {
				first = i + 1
			}
			bad++
		}
	}
	if bad > 0 {
		return fmt.Errorf("%s: %d line(s) do not parse as JSON objects (first: line %d)", path, bad, first)
	}
	return nil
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
