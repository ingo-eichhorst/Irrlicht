package shape

import (
	"os"
	"path/filepath"
	"sort"

	"irrlicht/tools/onboarding-factory/internal/matrix"
	"irrlicht/tools/onboarding-factory/internal/replay"
)

// Change lists what one side has and the other does not, sorted.
type Change struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func (c Change) empty() bool { return len(c.Added) == 0 && len(c.Removed) == 0 }

// Diff is the format difference between a transcript and its baseline. A
// value change is never in it: only record types, key paths and tool names.
type Diff struct {
	RecordTypes Change `json:"record_types"`
	// KeyPaths entries read "<record type>: <key path>". They are compared
	// only for record types both sides have: a record type that is new or
	// gone is reported once, under RecordTypes, rather than once per key.
	KeyPaths  Change `json:"key_paths"`
	ToolNames Change `json:"tool_names"`
}

// Changed reports whether the diff found any format change.
func (d Diff) Changed() bool {
	return !d.RecordTypes.empty() || !d.KeyPaths.empty() || !d.ToolNames.empty()
}

// Mode says what the baseline is.
type Mode int

const (
	// AgainstRecording compares with one recording of the same cell. Both
	// directions count: the same scenario should exercise the same format.
	AgainstRecording Mode = iota
	// AgainstCorpus compares with the union of every committed recording of
	// the agent. Only additions count, because one transcript never covers
	// the whole corpus: a session-start transcript calls no tools, so every
	// tool name in the corpus would read as removed.
	AgainstCorpus
)

// Compare returns the format difference of got against base.
func Compare(got, base *Census, mode Mode) Diff {
	d := Diff{
		RecordTypes: compareSets(got.RecordTypes, base.RecordTypes),
		ToolNames:   compareSets(got.ToolNames, base.ToolNames),
	}
	for rt := range got.RecordTypes {
		basePaths, ok := base.KeyPaths[rt]
		if !ok {
			continue
		}
		c := compareSets(got.KeyPaths[rt], basePaths)
		for _, p := range c.Added {
			d.KeyPaths.Added = append(d.KeyPaths.Added, rt+": "+p)
		}
		for _, p := range c.Removed {
			d.KeyPaths.Removed = append(d.KeyPaths.Removed, rt+": "+p)
		}
	}
	sort.Strings(d.KeyPaths.Added)
	sort.Strings(d.KeyPaths.Removed)
	if mode == AgainstCorpus {
		d.RecordTypes.Removed = nil
		d.KeyPaths.Removed = nil
		d.ToolNames.Removed = nil
	}
	return d
}

func compareSets(got, base set) Change {
	return Change{Added: missing(got, base), Removed: missing(base, got)}
}

// missing returns the members of a that b lacks, sorted.
func missing(a, b set) []string {
	var out []string
	for v := range a {
		if _, ok := b[v]; !ok {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// RecordingTranscript returns the transcript of one recording directory, or
// path itself when it names a file. A recording with no transcript is an
// *Error: the caller cannot look. Whether the transcript is JSONL is Take's
// check.
func RecordingTranscript(dir string) (string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return "", unreadable("%v", err)
	}
	if !info.IsDir() {
		return dir, nil
	}
	path := replay.TranscriptPath(dir)
	if path == "" {
		return "", unreadable("%s holds no transcript (looked for %v)", dir, replay.TranscriptNames)
	}
	return path, nil
}

// CorpusTranscripts lists the JSONL transcript of every committed recording
// of agent: replaydata/agents/<agent>/scenarios/*/recordings/*, enumerated
// per scenario by matrix.RecordingDirs. Recordings whose transcript is not
// JSONL are skipped; they cannot be censused.
func CorpusTranscripts(repoRoot, agent string) ([]string, error) {
	scenarios, err := filepath.Glob(filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios", "*"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, scenario := range scenarios {
		for _, dir := range matrix.RecordingDirs(scenario) {
			if path := replay.TranscriptPath(dir); IsJSONLTranscript(path) {
				out = append(out, path)
			}
		}
	}
	return out, nil
}

// TakeCorpus returns the union census of every committed JSONL recording of
// agent, leaving out the file exclude (the transcript under test, when it
// already sits in the corpus: a union containing it could never show it an
// addition). An agent with no other such recording is an *Error: an empty
// corpus would report every transcript as unchanged against nothing.
func TakeCorpus(repoRoot, agent, exclude string) (*Census, error) {
	if _, ok := Lookup(agent); !ok {
		return nil, unsupported("agent %q is not in the shape discriminator table", agent)
	}
	paths, err := CorpusTranscripts(repoRoot, agent)
	if err != nil {
		return nil, unreadable("%v", err)
	}
	corpus := NewCensus()
	for _, p := range paths {
		if sameFile(p, exclude) {
			continue
		}
		c, err := Take(p, agent)
		if err != nil {
			return nil, err
		}
		corpus.Merge(c)
	}
	if corpus.Transcripts == 0 {
		return nil, unreadable("no committed JSONL recording of %q under %s, besides the transcript itself",
			agent, filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios"))
	}
	return corpus, nil
}

func sameFile(a, b string) bool {
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}
