package shape

import (
	"os"
	"path/filepath"
	"sort"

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
	// AgainstCorpus compares with the union of every recording of the agent.
	// Only additions count, because one transcript never covers the whole
	// corpus: a session-start transcript calls no tools, so every tool name in
	// the corpus would read as removed.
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

// CorpusTranscripts lists the JSONL transcript of every recording of agent
// in the working tree under repoRoot, committed or not:
// replaydata/agents/<agent>/scenarios/*/recordings/*. A recording directory
// that is a symlink is followed, and one whose link leads nowhere is an error
// naming it. These entries are skipped, and nothing in the report names them:
//
//   - an entry that is not a directory;
//   - a directory where none of replay.TranscriptNames stats, because it
//     holds none of them or each one it holds is a link that leads nowhere;
//   - a directory whose path contains "..", which replay.TranscriptPath
//     refuses;
//   - a directory whose transcript (the first of replay.TranscriptNames that
//     stats) is not JSONL. It cannot be censused, and Take refuses it by name
//     when it is the transcript under test. A transcript.jsonl link that
//     leads nowhere beside a transcript.md ends up here too.
func CorpusTranscripts(repoRoot, agent string) ([]string, error) {
	dirs, err := filepath.Glob(filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios", "*", "recordings", "*"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			continue
		}
		if path := replay.TranscriptPath(dir); IsJSONLTranscript(path) {
			out = append(out, path)
		}
	}
	return out, nil
}

// TakeCorpus returns the union census of every JSONL recording of agent under
// repoRoot, and how many it left out as the transcript under test: every one
// whose content equals the content of the file exclude (a just-promoted copy
// of it, plain or zstd, a link to it, or the file itself). A union holding
// the transcript could never show it an addition. An empty exclude leaves
// nothing out. Nothing to compare with is an *Error, whose reason tells a
// corpus with no recording at all (a wrong repoRoot, most often) from one
// whose every recording was left out. That second refusal still returns how
// many were left out, the same number its reason states.
func TakeCorpus(repoRoot, agent, exclude string) (*Census, int, error) {
	d, ok := Lookup(agent)
	if !ok {
		return nil, 0, unsupported("agent %q is not in the shape discriminator table", agent)
	}
	scenarios := filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios")
	paths, err := CorpusTranscripts(repoRoot, agent)
	if err != nil {
		return nil, 0, unreadable("%v", err)
	}
	if len(paths) == 0 {
		return nil, 0, unreadable("no JSONL recording of %q under %s: either %s is not the repository root (--repo-root) or the agent has no recording yet",
			agent, scenarios, repoRoot)
	}
	var self digest
	if exclude != "" {
		_, sum, err := takeWithDigest(exclude, d)
		if err != nil {
			return nil, 0, err
		}
		self = sum
	}
	corpus := NewCensus()
	excluded := 0
	for _, p := range paths {
		c, sum, err := takeWithDigest(p, d)
		if err != nil {
			return nil, 0, err
		}
		if exclude != "" && sum == self {
			excluded++
			continue
		}
		corpus.Merge(c)
	}
	if corpus.Transcripts == 0 {
		return nil, excluded, unreadable("every JSONL recording of %q under %s (%d) has the content of the transcript under test, so nothing is left to compare it with",
			agent, scenarios, excluded)
	}
	return corpus, excluded, nil
}
