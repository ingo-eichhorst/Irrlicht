package shape

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"irrlicht/core/application/replayengine"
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
		assertNoValueLikeKeys(t, agent, corpus)
		t.Logf("leave-one-out: %-17s %3d of %3d recordings changed against the rest of the corpus", agent, changedAgainstTheRest(censuses), len(paths))
	}
}

// assertNoValueLikeKeys checks every segment of every key path the agent's
// census holds.
func assertNoValueLikeKeys(t *testing.T, agent string, corpus *Census) {
	t.Helper()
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
}

// changedAgainstTheRest counts the censuses that report "changed" against the
// union of all the others.
func changedAgainstTheRest(censuses []*Census) int {
	changed := 0
	for i := range censuses {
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
	return changed
}

// TestCorpus_TakeCorpusReadsEveryCommittedRecording is a lock: TakeCorpus
// reads every recording the walk finds, and leaves out exactly one when it is
// given that one's path, as `of shape --corpus` does for a transcript already
// in the corpus. The exclusion runs over deepseek-harness alone, whose
// transcripts are zstd-compressed, and for paths[0] only: the excluded == 1
// check below fails if another recording with paths[0]'s content appears, and
// says nothing about a twin of any other deepseek-harness transcript. (pi has
// such twins, the "-2" copies in 1-5_session-reset and
// 2-10_mid-turn-message-queued, which `of shape --corpus` leaves out together
// with the original.) Its semantics are pinned at the verb by
// TestShape_CorpusExcludesTheTranscriptItselfAndCountsOnlyAdditions and
// TestShape_CorpusExcludesCopiesOfTheTranscriptByContent.
func TestCorpus_TakeCorpusReadsEveryCommittedRecording(t *testing.T) {
	root := repoRoot(t)
	byAgent := committedJSONL(t)
	for _, agent := range Agents() {
		all, excluded, err := TakeCorpus(root, agent, "")
		if err != nil {
			t.Fatalf("%s: %v", agent, err)
		}
		if all.Transcripts != len(byAgent[agent]) || excluded != 0 {
			t.Errorf("%s: corpus read %d transcripts and left out %d; the walk found %d, and nothing was to be left out",
				agent, all.Transcripts, excluded, len(byAgent[agent]))
		}
	}
	const agent = "deepseek-harness"
	paths := byAgent[agent]
	if !strings.HasSuffix(paths[0], ".zstd") {
		t.Fatalf("%s: %s is not zstd-compressed; pick another agent to cover the compressed read", agent, paths[0])
	}
	others, excluded, err := TakeCorpus(root, agent, paths[0])
	if err != nil {
		t.Fatalf("%s: %v", agent, err)
	}
	if others.Transcripts != len(paths)-1 || excluded != 1 {
		t.Errorf("%s: excluding %s read %d transcripts and left out %d; want %d and 1",
			agent, paths[0], others.Transcripts, excluded, len(paths)-1)
	}
}

// TestCorpus_EveryTableEntryMatchesItsAgentsRecordings is the guard on the
// table's paths (review finding 2 on PR #2250). Every TypeKeys entry must
// name a record type, every ToolPaths entry must reach a tool name, and every
// DataPaths entry must be a key, in at least one committed recording of its
// agent. A mistyped or stale path otherwise empties a whole axis of the census
// in silence: codex's ToolPaths spelled "payload.tool_name" would let a codex
// tool rename exit 0.
func TestCorpus_EveryTableEntryMatchesItsAgentsRecordings(t *testing.T) {
	byAgent := committedJSONL(t)
	for _, agent := range Agents() {
		d, _ := Lookup(agent)
		hits, err := scanTableHits(d, byAgent[agent])
		if err != nil {
			t.Fatalf("%s: %v", agent, err)
		}
		assertTypeKeysHit(t, agent, d.TypeKeys, hits)
		for _, p := range d.ToolPaths {
			if !hits.tools[p] {
				t.Errorf("%s: ToolPaths entry %q yields no tool name in any committed recording", agent, p)
			}
		}
		for _, p := range d.DataPaths {
			if _, ok := hits.keyPaths[p]; !ok {
				t.Errorf("%s: DataPaths entry %q is not a key in any committed recording", agent, p)
			}
		}
	}
}

func assertTypeKeysHit(t *testing.T, agent string, typeKeys []string, hits tableHits) {
	t.Helper()
	for _, k := range typeKeys {
		if strings.Contains(k, "[]") {
			t.Errorf("%s: TypeKeys entry %q crosses an array; a record has one type", agent, k)
		}
		if !hits.types[k] {
			t.Errorf("%s: TypeKeys entry %q yields no record type in any committed recording", agent, k)
		}
	}
}

// tableHits records which of one discriminator's entries matched anything:
// a TypeKeys entry that named a record type, a ToolPaths entry that reached a
// tool name, and every key path the census saw (for DataPaths).
type tableHits struct {
	types, tools map[string]bool
	keyPaths     set
}

// scanTableHits reads each transcript once, censusing it and marking hits.
// A line it cannot parse is an error, as in Take: a guard that cannot read a
// line must check more, never less, and a skipped line would hide the very
// record a table entry was meant to match (review finding 4 on PR #2250).
func scanTableHits(d Discriminator, paths []string) (tableHits, error) {
	h := tableHits{types: map[string]bool{}, tools: map[string]bool{}, keyPaths: set{}}
	c := NewCensus()
	for _, path := range paths {
		line := 0
		err := replayengine.ScanTranscriptLines(path, func(raw []byte) error {
			line++
			rec, err := parseRecord(raw, line)
			if err != nil {
				return err
			}
			if rec != nil {
				c.add(rec, d)
				h.mark(rec, d)
			}
			return nil
		})
		if err != nil {
			return h, fmt.Errorf("%s: %w", path, err)
		}
	}
	for _, paths := range c.KeyPaths {
		h.keyPaths.addAll(paths)
	}
	return h, nil
}

// TestCorpus_TableScanFailsOnAnUnparsableLine: the table guard's scan stops
// at a line that is not a JSON object rather than skipping it, and still
// skips a blank line as Take does. It is the guard on scanTableHits itself;
// tools/lib/of-shape-mutations_test.sh restores the skip and requires this
// test to go red.
func TestCorpus_TableScanFailsOnAnUnparsableLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	content := `{"type":"session_meta","payload":{"id":"x"}}` + "\n\n" + "not json at all\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	d, _ := Lookup("codex")
	hits, err := scanTableHits(d, []string{path})
	if err == nil || !strings.Contains(err.Error(), "line 3 is not a JSON object") {
		t.Fatalf("scanTableHits returned err=%v hits=%+v; want line 3 is not a JSON object", err, hits)
	}
}

func (h tableHits) mark(rec map[string]any, d Discriminator) {
	for _, k := range d.TypeKeys {
		if recordType(rec, []string{k}) != Untyped {
			h.types[k] = true
		}
	}
	for _, p := range d.ToolPaths {
		names := set{}
		collectStrings(rec, strings.Split(p, "."), names)
		if len(names) > 0 {
			h.tools[p] = true
		}
	}
}
