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
	dir := kirov3test.CopyApproval(t, kirov3test.ApprovalAccept)
	if err := os.Rename(filepath.Join(dir, TranscriptFilename), filepath.Join(dir, "transcript.jsonl")); err != nil {
		t.Fatal(err)
	}
	if withMeta {
		if err := os.Rename(filepath.Join(dir, MetaFilename), filepath.Join(dir, "transcript.json")); err != nil {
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
