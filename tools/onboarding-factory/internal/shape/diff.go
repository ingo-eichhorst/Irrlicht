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
	var c Change
	for v := range got {
		if _, ok := base[v]; !ok {
			c.Added = append(c.Added, v)
		}
	}
	for v := range base {
		if _, ok := got[v]; !ok {
			c.Removed = append(c.Removed, v)
		}
	}
	sort.Strings(c.Added)
	sort.Strings(c.Removed)
	return c
}

// RecordingTranscript returns the JSONL transcript of one recording
// directory. A recording with no transcript, or with only a non-JSONL one
// (aider's transcript.md), is an *Error: the caller cannot look.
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
	if !IsJSONLTranscript(path) {
		return "", unsupported("%s is not a JSONL transcript (.jsonl or .jsonl.zstd)", path)
	}
	return path, nil
}

// CorpusTranscripts lists the JSONL transcript of every committed recording
// of agent: replaydata/agents/<agent>/scenarios/*/recordings/*. Recordings
// whose transcript is not JSONL are skipped; they cannot be censused.
func CorpusTranscripts(repoRoot, agent string) ([]string, error) {
	dirs, err := filepath.Glob(filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios", "*", "recordings", "*"))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, dir := range dirs {
		if path := replay.TranscriptPath(dir); IsJSONLTranscript(path) {
			out = append(out, path)
		}
	}
	return out, nil
}

// TakeCorpus returns the union census of every committed JSONL recording of
// agent. An agent with no such recording is an *Error: an empty corpus would
// report every transcript as unchanged against nothing.
func TakeCorpus(repoRoot, agent string) (*Census, error) {
	if _, ok := Lookup(agent); !ok {
		return nil, unsupported("agent %q is not in the shape discriminator table", agent)
	}
	paths, err := CorpusTranscripts(repoRoot, agent)
	if err != nil {
		return nil, unreadable("%v", err)
	}
	if len(paths) == 0 {
		return nil, unreadable("no committed JSONL recording of %q under %s",
			agent, filepath.Join(repoRoot, "replaydata", "agents", agent, "scenarios"))
	}
	corpus := NewCensus()
	for _, p := range paths {
		c, err := Take(p, agent)
		if err != nil {
			return nil, err
		}
		corpus.Merge(c)
	}
	return corpus, nil
}
