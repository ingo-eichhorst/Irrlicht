package kirov3

import (
	"os"
	"path/filepath"
	"testing"

	"irrlicht/core/adapters/inbound/agents/kirov3test"
	"irrlicht/core/application/replayengine"
	"irrlicht/core/pkg/tailer"
)

var _ tailer.ReplayStoreStager = (*Parser)(nil)

// recording lays a real IDE session out the way promote-recording.sh does:
// transcript.jsonl, and session.json as transcript.json when withMeta is set.
func recording(t *testing.T, withMeta bool) string {
	t.Helper()
	session := filepath.Join(kirov3test.CopyHome(t), ideSessionRel)
	files := map[string]string{TranscriptFilename: "transcript.jsonl"}
	if withMeta {
		files[MetaFilename] = "transcript.json"
	}
	dir := t.TempDir()
	for from, to := range files {
		data, err := os.ReadFile(filepath.Join(session, from))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, to), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestReplay_ReadsTheRecordedSessionJSON: the replay engine finds the model in
// a recording that carries session.json, as the live parser does, and replays
// a recording without one with no model rather than failing.
func TestReplay_ReadsTheRecordedSessionJSON(t *testing.T) {
	for _, tc := range []struct {
		name     string
		withMeta bool
		want     string
	}{
		{"with session.json", true, "qwen3-coder-next"},
		{"without it", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := replayengine.ReplayTranscript(filepath.Join(recording(t, tc.withMeta), "transcript.jsonl"),
				replayengine.Options{Adapter: "kiro-ide", Parser: &Parser{}, DisableModelConfigFallback: true})
			if err != nil {
				t.Fatal(err)
			}
			if res.LastMetrics == nil || res.LastMetrics.ModelName != tc.want {
				t.Fatalf("LastMetrics = %+v, want ModelName %q", res.LastMetrics, tc.want)
			}
			if res.LastMetrics.ContextUtilization == 0 {
				t.Error("ContextUtilization = 0: the rows were not replayed")
			}
		})
	}
}

// TestStageReplayStore_UnreadableSidecar: a sidecar that is there and cannot be
// read is reported to the caller. The replay engine drops the error and replays
// without the sidecar, as ReplayStoreStager's contract says.
func TestStageReplayStore_UnreadableSidecar(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "transcript.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := (&Parser{}).StageReplayStore(t.TempDir(), dir); err == nil {
		t.Errorf("StageReplayStore = %q, nil; want an error", got)
	}
}
