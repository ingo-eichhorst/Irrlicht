package claudecode

import (
	"encoding/json"
	"testing"

	"irrlicht/core/pkg/tailer"
)

// Lines copied verbatim from committed recordings (issue #2210):
//   - custom-title: replaydata/agents/claudecode/scenarios/5-8_task-estimate-marker/
//     recordings/2026-09-06-16-28-18_irrlichd-0.6.2+7a9e813/transcript.jsonl:15
//   - ai-title: replaydata/agents/claudecode/regressions/multi-turn-conversation/
//     recordings/2026-05-01-13-11-31_irrlichd-unknown/transcript.jsonl:7
const (
	recordedCustomTitleLine = `{"type":"custom-title","customTitle":"Five-phase writing task","sessionId":"5dff0215-3cfc-4f4e-b600-2eb15fddf0de"}`
	recordedAITitleLine     = `{"type":"ai-title","aiTitle":"Turn-one","sessionId":"8f4d493a-14e9-4f80-b905-a5af06d253c2"}`
)

func parseJSONLine(t *testing.T, line string) *tailer.ParsedEvent {
	t.Helper()
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatal(err)
	}
	return (&Parser{}).ParseLine(raw)
}

func TestParser_SessionTitle(t *testing.T) {
	cases := []struct {
		name string
		line string
		want *tailer.SessionTitle
	}{
		{"custom-title", recordedCustomTitleLine, &tailer.SessionTitle{Text: "Five-phase writing task", Custom: true}},
		{"ai-title", recordedAITitleLine, &tailer.SessionTitle{Text: "Turn-one"}},
		{"empty custom-title", `{"type":"custom-title","customTitle":"","sessionId":"s"}`, nil},
		{"custom-title without its key", `{"type":"custom-title","sessionId":"s"}`, nil},
		{"empty ai-title", `{"type":"ai-title","aiTitle":"","sessionId":"s"}`, nil},
		{"ai-title without its key", `{"type":"ai-title","sessionId":"s"}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := parseJSONLine(t, tc.line)
			if ev == nil || !ev.Skip {
				t.Fatalf("event = %+v, want a skipped event — a title record is never turn activity", ev)
			}
			switch {
			case tc.want == nil && ev.SessionTitle != nil:
				t.Errorf("SessionTitle = %+v, want nil", *ev.SessionTitle)
			case tc.want != nil && ev.SessionTitle == nil:
				t.Errorf("SessionTitle = nil, want %+v", *tc.want)
			case tc.want != nil && *ev.SessionTitle != *tc.want:
				t.Errorf("SessionTitle = %+v, want %+v", *ev.SessionTitle, *tc.want)
			}
		})
	}
}

// End to end through the real parser and tailer: a custom title outranks a
// later generated one, and a real user prompt in between does not reset it.
func TestTailer_SessionTitle_CustomSurvivesUserPromptAndLaterAITitle(t *testing.T) {
	path := writeBgTranscript(t, []map[string]interface{}{
		{"type": "user", "timestamp": compactionTS(0), "message": map[string]interface{}{
			"role": "user", "content": "write a haiku",
		}},
		{"type": "ai-title", "aiTitle": "Lanterns in fog haiku", "sessionId": "s"},
		{"type": "custom-title", "customTitle": "my-custom-name", "sessionId": "s"},
		{"type": "user", "timestamp": compactionTS(10), "message": map[string]interface{}{
			"role": "user", "content": "another one",
		}},
		{"type": "ai-title", "aiTitle": "Rivers at dawn haiku", "sessionId": "s"},
	})
	m, err := tailer.NewTranscriptTailer(path, &Parser{}, "claude-code").TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	if m.UserTurns != 2 {
		t.Fatalf("UserTurns = %d, want 2 — both prompts must register for this test to cover the reset", m.UserTurns)
	}
	if m.SessionTitle != "my-custom-name" {
		t.Errorf("SessionTitle = %q, want the custom title", m.SessionTitle)
	}
}
