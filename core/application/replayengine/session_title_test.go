package replayengine_test

import (
	"os"
	"path/filepath"
	"testing"

	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/application/replayengine"
)

// Replays committed Claude Code recordings and checks the session title
// (issue #2210) on both sides of the shared converter, so live and replay
// agree. The recordings are named exactly: 5-8_task-estimate-marker holds two,
// and only the 2026-09-06 one carries a custom-title record.
func TestReplayTranscript_SessionTitleFromRecordedTitleRecords(t *testing.T) {
	cases := []struct {
		name      string
		recording string
		want      string
	}{
		{
			name:      "custom-title",
			recording: "replaydata/agents/claudecode/scenarios/5-8_task-estimate-marker/recordings/2026-09-06-16-28-18_irrlichd-0.6.2+7a9e813",
			want:      "Five-phase writing task",
		},
		{
			name:      "ai-title",
			recording: "replaydata/agents/claudecode/regressions/multi-turn-conversation/recordings/2026-05-01-13-11-31_irrlichd-unknown",
			want:      "Turn-one",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(repoRoot(t), tc.recording, "transcript.jsonl")
			if _, err := os.Stat(src); err != nil {
				t.Fatalf("recording missing — this test would observe nothing: %v", err)
			}
			res, err := replayengine.ReplayTranscript(src, replayengine.Options{
				Adapter:                    claudecode.AdapterName,
				Parser:                     &claudecode.Parser{},
				DisableModelConfigFallback: true,
			})
			if err != nil {
				t.Fatalf("ReplayTranscript: %v", err)
			}
			if res == nil || res.LastMetrics == nil {
				t.Fatal("replay produced no metrics")
			}
			if got := res.LastMetrics.SessionTitle; got != tc.want {
				t.Errorf("tailer SessionTitle = %q, want %q", got, tc.want)
			}
			if got := replayengine.TailerToDomain(res.LastMetrics).SessionTitle; got != tc.want {
				t.Errorf("converted SessionTitle = %q, want %q — MetricsConverter.Convert drops the field", got, tc.want)
			}
		})
	}
}
