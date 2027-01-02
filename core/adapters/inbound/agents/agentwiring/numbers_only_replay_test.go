package agentwiring

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/replayengine"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
)

// recordedFor maps a folder of replaydata/agents to the adapter that reads it.
// aider's transcripts are Markdown, which has no point per turn to compare.
var recordedFor = map[string]string{
	"antigravity": "antigravity", "claudecode": "claude-code", "codex": "codex", "copilot": "copilot",
	"deepseek-harness": "dsh", "gemini-cli": "gemini-cli", "hermes": "hermes", "junie": "junie",
	"kiro-cli": "kiro-cli", "kiro-ide": "kiro-ide", "mistral-vibe": "mistral-vibe", "mistral-vibe-v3": "mistral-vibe",
	"muse": "muse", "opencode": "opencode", "opencode-v2": "opencode", "pi": "pi", "aider": "",
}

// eachRecording runs check for every committed transcript, side by side.
func eachRecording(t *testing.T, check func(t *testing.T, name, path, adapter string)) {
	root := filepath.Join("..", "..", "..", "..", "..", "replaydata", "agents")
	t.Run("recorded", func(t *testing.T) {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !isRecordedTranscript(d.Name()) {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			folder, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			adapter, known := recordedFor[folder]
			if !known {
				t.Errorf("%s is from an agent this test does not know: add %q to recordedFor", rel, folder)
			}
			if adapter != "" {
				t.Run(rel, func(t *testing.T) {
					t.Parallel()
					check(t, rel, path, adapter)
				})
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	})
}

// TestDropText_ChangesNoVerdictOnRecordedSessions drops the text at every turn
// of every committed transcript and compares what Irrlicht reads off the
// session with and without it (#2372): the state from every state it could be
// in, and every number.
func TestDropText_ChangesNoVerdictOnRecordedSessions(t *testing.T) {
	factories := ParserFactories(agents.All())
	var points, asking atomic.Int64
	eachRecording(t, func(t *testing.T, name, path, adapter string) {
		res, err := replayengine.ReplayTranscript(path, replayengine.Options{
			Adapter: adapter, Parser: factories[adapter](), DisableModelConfigFallback: true, EmitMetricsTimeline: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range res.MetricsTimeline {
			points.Add(1)
			if p.Metrics.LastAssistantText != "" && !p.Metrics.PendingWaitingCue && p.Metrics.IsWaitingForUserInput() {
				asking.Add(1)
			}
			without := *p.Metrics
			without.DropText()
			requireSameStates(t, name, i, p.Metrics, &without)
			requireSameNumbers(t, name, i, p.Metrics, &without)
		}
	})
	t.Logf("%d points, %d of them waiting on nothing but the last message's text", points.Load(), asking.Load())
	if points.Load() < 1000 || asking.Load() == 0 {
		t.Errorf("%d points, %d waiting on the text alone: too few to show anything", points.Load(), asking.Load())
	}
}

func isRecordedTranscript(name string) bool {
	return name == "transcript.jsonl" || name == "transcript.jsonl.zstd"
}

// requireSameStates compares the verdict that follows from two metrics, from
// every state the session could be in: the state, and the rule behind it, which
// is the reason a herdr pane shows (#2373).
func requireSameStates(t *testing.T, name string, point int, with, without *session.SessionMetrics) {
	t.Helper()
	for _, state := range session.CanonicalStates() {
		if a, b := services.ClassifyStateTiered(state, with), services.ClassifyStateTiered(state, without); a != b {
			t.Errorf("%s point %d, from %s: %+v with the text, %+v without", name, point, state, a, b)
		}
	}
}

func requireSameNumbers(t *testing.T, name string, point int, with, without *session.SessionMetrics) {
	t.Helper()
	a, b := reflect.ValueOf(*with), reflect.ValueOf(*without)
	for i := range a.NumField() {
		switch a.Field(i).Kind() {
		case reflect.Int, reflect.Int64, reflect.Float64, reflect.Bool:
			if !a.Field(i).Equal(b.Field(i)) {
				t.Errorf("%s point %d: %s = %v with the text, %v without", name, point, a.Type().Field(i).Name, a.Field(i), b.Field(i))
			}
		}
	}
}

// TestLedgerWithoutText_ChangesNoVerdictAcrossRestarts reads every committed
// transcript line by line with a daemon restart after each one, so that all it
// knows of the lines before comes from the ledger (#2372). The ledger of a
// numbers-only session has no text. It must lead to the same states and numbers
// as one that has.
func TestLedgerWithoutText_ChangesNoVerdictAcrossRestarts(t *testing.T) {
	metrics.SetLedgerDir(t.TempDir())
	t.Cleanup(func() { metrics.SetLedgerDir("") })
	var restarts, waiting atomic.Int64
	eachRecording(t, func(t *testing.T, name, path, adapter string) {
		if filepath.Ext(path) != ".jsonl" {
			t.Skip("compressed, and a reader of the daemon reads plain files")
		}
		n, w := requireSameAcrossRestarts(t, name, path, adapter)
		restarts.Add(n)
		waiting.Add(w)
	})
	t.Logf("%d restarts, %d of them in a session that waits for the user", restarts.Load(), waiting.Load())
	if restarts.Load() < 1000 || waiting.Load() == 0 {
		t.Errorf("%d restarts, %d while waiting: too few to show anything", restarts.Load(), waiting.Load())
	}
}

func requireSameAcrossRestarts(t *testing.T, name, recorded, adapter string) (restarts, waiting int64) {
	t.Helper()
	data, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	type reader struct {
		file        *os.File
		withoutText bool
	}
	readers := []reader{{}, {withoutText: true}}
	for i := range readers {
		// Each has a transcript of its own, because the ledger is named after it.
		sub := filepath.Join(dir, []string{"with", "without"}[i], filepath.Base(filepath.Dir(recorded)))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if readers[i].file, err = os.Create(filepath.Join(sub, "transcript.jsonl")); err != nil {
			t.Fatal(err)
		}
		defer readers[i].file.Close()
	}
	parsers := ParserFactories(agents.All())
	for line := range bytes.Lines(data) {
		var got [2]*session.SessionMetrics
		for i, r := range readers {
			if _, err := r.file.Write(line); err != nil {
				t.Fatal(err)
			}
			a := metrics.New(metrics.Registry{Parsers: parsers, FallbackName: adapter, LedgersWithoutText: r.withoutText})
			if got[i], err = a.ComputeMetrics(r.file.Name(), adapter); err != nil {
				t.Fatal(err)
			}
			if !r.withoutText {
				a.KeepLedgerText(r.file.Name(), true)
			}
		}
		if got[0] == nil || got[1] == nil {
			if got[0] != got[1] {
				t.Errorf("%s: read with the text: %v, without: %v", name, got[0] != nil, got[1] != nil)
			}
			continue
		}
		restarts++
		if got[0].IsWaitingForUserInput() {
			waiting++
		}
		got[1].DropText()
		requireSameStates(t, name, int(restarts), got[0], got[1])
		// In a ledger without text this flag also says what the text asked, and
		// the states have just shown that it is right.
		got[1].PendingWaitingCue = got[0].PendingWaitingCue
		requireSameNumbers(t, name, int(restarts), got[0], got[1])
	}
	return restarts, waiting
}
