package shape

import (
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"irrlicht/tools/onboarding-factory/internal/replay"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// tools/onboarding-factory/internal/shape/<file> → repo root is four up.
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "..")
}

// committedJSONL walks replaydata/agents/*/scenarios/*/recordings/* and
// returns the JSONL transcript of every recording, by agent. It fails rather
// than returning an empty walk, and it fails on an agent whose JSONL
// recordings the discriminator table does not describe: that agent would be
// reported unsupported by every nightly run.
func committedJSONL(t *testing.T) map[string][]string {
	t.Helper()
	root := repoRoot(t)
	dirs, err := filepath.Glob(filepath.Join(root, "replaydata", "agents", "*", "scenarios", "*", "recordings", "*"))
	if err != nil {
		t.Fatal(err)
	}
	byAgent := map[string][]string{}
	for _, dir := range dirs {
		if path := replay.TranscriptPath(dir); IsJSONLTranscript(path) {
			agent := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(dir)))))
			byAgent[agent] = append(byAgent[agent], path)
		}
	}
	if len(byAgent) == 0 {
		t.Fatalf("found no committed JSONL recording under %s: the walk did not look", root)
	}
	var missing []string
	for agent := range byAgent {
		if _, ok := Lookup(agent); !ok {
			missing = append(missing, agent)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("agents with committed JSONL recordings but no row in internal/shape/table.go: %v", missing)
	}
	for _, agent := range Agents() {
		if len(byAgent[agent]) == 0 {
			t.Errorf("table agent %q has no committed JSONL recording to check its row against", agent)
		}
	}
	return byAgent
}

// A key segment is data rather than a key name when it holds a path
// separator, whitespace or a colon (a file path, a URL), starts with a digit
// (the "5" of the model name "claude-haiku-4.5", split at its dot), holds a
// run of 12 or more hex digits (a UUID, a turn or effect id), or holds a run
// of 16 or more letters and digits that includes a digit (kiro-cli's
// tooluse_ ids).
var (
	separatorOrSpace = regexp.MustCompile(`[/\\\s:]`)
	leadingDigit     = regexp.MustCompile(`^[0-9]`)
	hexRun           = regexp.MustCompile(`[0-9a-f]{12}`)
	alnumRun         = regexp.MustCompile(`[A-Za-z0-9]{16,}`)
)

func isValueLike(seg string) bool {
	if separatorOrSpace.MatchString(seg) || leadingDigit.MatchString(seg) || hexRun.MatchString(seg) {
		return true
	}
	for _, run := range alnumRun.FindAllString(seg, -1) {
		if strings.ContainsAny(run, "0123456789") {
			return true
		}
	}
	return false
}

// TestCorpus_KeysAreFormatNotData is the guard on the DataPaths column. Each
// committed corpus is censused, and no key segment may look like a value: a
// home path, an id or a model name used as a JSON key. On origin/main
// b308a4684, without their DataPaths entries, claudecode's
// snapshot.trackedFileBackups was keyed by /Users/... paths, copilot's
// data.modelMetrics by model names and mistral-vibe-v3's
// payload.session_api.turn_outcomes by turn-<32 hex> ids. Such a key reads as
// a format change in every recording that touches a different file, and puts
// the path in the report. The check matches classes of value, not every
// value: a relative file name such as calc.py passes it.
//
// It also logs the measurement the PR quotes: per agent, how many committed
// recordings report "changed" against the union of the agent's OTHER
// recordings. That rate is what --corpus would report for a recording that
// is not yet committed. Reproduce with
//
//	go test ./tools/onboarding-factory/internal/shape -run TestCorpus_KeysAreFormatNotData -v
func TestCorpus_KeysAreFormatNotData(t *testing.T) {
	byAgent := committedJSONL(t)
	for _, agent := range Agents() {
		paths := byAgent[agent]
		censuses := make([]*Census, len(paths))
		corpus := NewCensus()
		for i, p := range paths {
			c, err := Take(p, agent)
			if err != nil {
				t.Fatalf("%v", err)
			}
			censuses[i] = c
			corpus.Merge(c)
		}
		for rt, keyPaths := range corpus.KeyPaths {
			for p := range keyPaths {
				for _, seg := range strings.Split(strings.ReplaceAll(p, "[]", ""), ".") {
					if isValueLike(seg) {
						t.Errorf("%s %s: key %q in %q looks like data, not a key name; add its parent to the agent's DataPaths",
							agent, rt, seg, p)
					}
				}
			}
		}
		changed := 0
		for i := range paths {
			rest := NewCensus()
			for j, c := range censuses {
				if j != i {
					rest.Merge(c)
				}
			}
			if Compare(censuses[i], rest, AgainstCorpus).Changed() {
				changed++
			}
		}
		t.Logf("leave-one-out: %-17s %3d of %3d recordings changed against the rest of the corpus", agent, changed, len(paths))
	}
}

// TestCorpus_EveryRecordingIsUnchangedAgainstItsAgentsCorpus is a lock: every
// committed recording compared with TakeCorpus for its agent reports no
// change. It holds only if TakeCorpus reads every recording the walk finds,
// the zstd-compressed deepseek-harness transcripts included.
func TestCorpus_EveryRecordingIsUnchangedAgainstItsAgentsCorpus(t *testing.T) {
	root := repoRoot(t)
	checked := 0
	byAgent := committedJSONL(t)
	for _, agent := range Agents() {
		paths := byAgent[agent]
		corpus, err := TakeCorpus(root, agent)
		if err != nil {
			t.Fatalf("%s: %v", agent, err)
		}
		if corpus.Transcripts != len(paths) {
			t.Errorf("%s: corpus read %d transcripts; the walk found %d", agent, corpus.Transcripts, len(paths))
		}
		for _, p := range paths {
			c, err := Take(p, agent)
			if err != nil {
				t.Fatalf("%v", err)
			}
			if d := Compare(c, corpus, AgainstCorpus); d.Changed() {
				t.Errorf("%s: %s reads as changed against its own corpus: %+v", agent, p, d)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("checked no recording")
	}
}
