package agents

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"irrlicht/core/adapters/inbound/agents/aider"
	"irrlicht/core/adapters/inbound/agents/hermes"
	"irrlicht/core/adapters/inbound/agents/opencode"
	"irrlicht/core/pkg/tailer"
)

// The daemon parses transcripts that a coding agent wrote, and the text in them
// comes from wherever the agent read it. A parser that panics on a line takes
// the whole daemon down. The seeds below run in every `go test`; the nightly
// workflow .github/workflows/fuzz.yml mutates them. To run one by hand, from
// core/:
//
//	go test ./adapters/inbound/agents -run '^$' -fuzz '^FuzzTranscript$' -fuzztime 60s
//
// A failing input is written to testdata/fuzz/ and belongs in the fix's commit.

// transcriptSeeds names, per parser, the recorded columns its seeds come from.
// The two without a recording are seeded from their own packages' fixtures.
// A parser missing here fails the test, so a new adapter is fuzzed from its
// first day.
var transcriptSeeds = map[string][]string{
	"aider":        {"replaydata/agents/aider"},
	"antigravity":  {"replaydata/agents/antigravity"},
	"claude-code":  {"replaydata/agents/claudecode"},
	"codex":        {"replaydata/agents/codex"},
	"copilot":      {"replaydata/agents/copilot"},
	"dsh":          {"replaydata/agents/deepseek-harness"},
	"gemini-cli":   {"replaydata/agents/gemini-cli"},
	"hermes":       {"replaydata/agents/hermes"},
	"junie":        {"core/adapters/inbound/agents/junie/testdata"},
	"kiro-cli":     {"replaydata/agents/kiro-cli"},
	"kiro-ide":     {"core/adapters/inbound/agents/kirov3/testdata"},
	"mistral-vibe": {"replaydata/agents/mistral-vibe", "replaydata/agents/mistral-vibe-v3"},
	"muse":         {"replaydata/agents/muse"},
	"opencode":     {"replaydata/agents/opencode", "replaydata/agents/opencode-v2"},
	"pi":           {"replaydata/agents/pi"},
}

// fuzzParsers is every transcript parser: the map the daemon uses, and the
// three it registers by hand (see Parsers).
func fuzzParsers() (map[string]ParserFactory, []string) {
	m := Parsers(All())
	m[aider.AdapterName] = func() tailer.TranscriptParser { return &aider.Parser{} }
	m[hermes.AdapterName] = func() tailer.TranscriptParser { return &hermes.Parser{} }
	m[opencode.AdapterName] = func() tailer.TranscriptParser { return &opencode.Parser{} }
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	return m, names
}

// FuzzTranscript feeds a transcript to one adapter's parser through the tailer,
// in two passes with the file growing in between, as the daemon reads a live
// session. It must not panic, and must not refuse the file: a line no parser
// can read is skipped, never an error.
func FuzzTranscript(f *testing.F) {
	parsers, names := fuzzParsers()
	for i, name := range names {
		if len(transcriptSeeds[name]) == 0 {
			f.Fatalf("parser %q has no seed in transcriptSeeds", name)
		}
		for _, root := range transcriptSeeds[name] {
			seeds := seedsFrom(f, filepath.Join("..", "..", "..", "..", filepath.FromSlash(root)))
			if len(seeds) == 0 {
				f.Fatalf("parser %q: no transcript under %s, so it would not be fuzzed", name, root)
			}
			for _, seed := range seeds {
				f.Add(uint8(i), uint16(len(seed)/2), seed)
			}
		}
	}

	f.Fuzz(func(t *testing.T, which uint8, cut uint16, data []byte) {
		name := names[int(which)%len(names)]
		path := filepath.Join(t.TempDir(), "transcript.jsonl")
		split := min(int(cut), len(data))
		tl := tailer.NewTranscriptTailer(path, parsers[name](), name)
		tl.DisableModelConfigFallback()
		for _, upTo := range []int{split, len(data)} {
			if err := os.WriteFile(path, data[:upTo], 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := tl.TailAndProcess(); err != nil {
				t.Fatalf("%s refused the transcript at %d of %d bytes: %v", name, upTo, len(data), err)
			}
		}
	})
}

// FuzzZstdTranscript feeds raw bytes to the reader for compressed transcripts
// (DeepSeek Harness). A broken frame may be an error, but never a panic.
func FuzzZstdTranscript(f *testing.F) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		f.Fatal(err)
	}
	defer enc.Close()
	frame := enc.EncodeAll([]byte(`{"type":"session_started"}`+"\n"), nil)
	f.Add(frame)
	f.Add(append(bytes.Clone(frame), frame...))
	f.Add(frame[:len(frame)/2])
	f.Add([]byte{0x50, 0x2a, 0x4d, 0x18, 0xff, 0xff, 0xff, 0xff})
	parsers, _ := fuzzParsers()

	f.Fuzz(func(t *testing.T, data []byte) {
		path := filepath.Join(t.TempDir(), "transcript.jsonl.zstd")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		tl := tailer.NewTranscriptTailer(path, parsers["dsh"](), "dsh")
		tl.DisableModelConfigFallback()
		_, _ = tl.TailAndProcess()
	})
}

const (
	maxSeedLine  = 8 << 10
	maxSeedWhole = 16 << 10
)

// seedsFrom returns the smallest transcript under root, when it is small, and
// one line for each shape of record in it. Small inputs are what a fuzzer
// mutates well.
func seedsFrom(f *testing.F, root string) [][]byte {
	f.Helper()
	var best string
	var size int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !isTranscript(root, path) {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > 0 && (best == "" || info.Size() < size) {
			best, size = path, info.Size()
		}
		return nil
	})
	if err != nil {
		f.Fatal(err)
	}
	if best == "" {
		return nil
	}
	data := readSeed(f, best)
	var seeds [][]byte
	if len(data) <= maxSeedWhole {
		seeds = append(seeds, data)
	}
	seen := map[string]bool{}
	for line := range bytes.Lines(data) {
		if shape := recordShape(line); shape != "" && len(line) <= maxSeedLine && !seen[shape] {
			seen[shape] = true
			seeds = append(seeds, line)
		}
	}
	return seeds
}

// isTranscript reports whether path is a recorded transcript, or any JSON-lines
// file in an adapter's testdata.
func isTranscript(root, path string) bool {
	name := filepath.Base(path)
	if filepath.Base(root) == "testdata" {
		return strings.HasSuffix(name, ".jsonl")
	}
	return strings.HasPrefix(name, "transcript.") && !strings.HasSuffix(name, ".golden")
}

func readSeed(f *testing.F, path string) []byte {
	f.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		f.Fatal(err)
	}
	if !strings.HasSuffix(path, ".zstd") {
		return data
	}
	dec, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		f.Fatal(err)
	}
	defer dec.Close()
	plain, err := io.ReadAll(dec)
	if err != nil {
		f.Fatal(err)
	}
	return plain
}

// recordShape names a JSON record by its keys, two levels deep, and by the
// values that say what kind of record it is. Empty for anything else.
func recordShape(line []byte) string {
	var rec map[string]any
	if json.Unmarshal(line, &rec) != nil {
		return ""
	}
	var parts []string
	var walk func(prefix string, m map[string]any, depth int)
	walk = func(prefix string, m map[string]any, depth int) {
		for k, v := range m {
			part := prefix + k
			if s, ok := v.(string); ok && (k == "type" || k == "kind" || k == "role") {
				part += "=" + s
			}
			parts = append(parts, part)
			if sub, ok := v.(map[string]any); ok && depth < 2 {
				walk(part+".", sub, depth+1)
			}
		}
	}
	walk("", rec, 1)
	slices.Sort(parts)
	return strings.Join(parts, ",")
}
