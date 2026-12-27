package services

import (
	"testing"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// eventlessMetrics reads every transcript as one that holds no event yet.
type eventlessMetrics struct{ outbound.MetricsCollector }

func (eventlessMetrics) ComputeMetrics(_, _ string) (*session.SessionMetrics, error) {
	return &session.SessionMetrics{}, nil
}

// #2334: a transcript that reads as empty keeps the finished turn only for an
// adapter whose transcript rolls into segments. For every other adapter, whose
// one reader follows the session, "empty" is the answer (a lock).
func TestEnricher_KeepsAFinishedTurnOnlyAcrossSegments(t *testing.T) {
	for adapter, want := range map[string]string{"rolls": "Which file?", "single file": ""} {
		e := newMetadataEnricher(&enricherGit{rootAnswered: true}, eventlessMetrics{})
		e.rollsSegments = func(a string) bool { return a == "rolls" }
		for name, refresh := range map[string]func(*session.SessionState){
			"activity": func(st *session.SessionState) { e.RefreshOnActivity(st, st.TranscriptPath) },
			"re-read":  e.RefreshMetrics,
		} {
			st := &session.SessionState{SessionID: "s", Adapter: adapter, TranscriptPath: "/t.jsonl",
				Metrics: &session.SessionMetrics{LastEventType: "turn_done", LastAssistantText: "Which file?"}}
			refresh(st)
			if got := st.Metrics.LastAssistantText; got != want {
				t.Errorf("%s, %s: text = %q, want %q", adapter, name, got, want)
			}
		}
	}
}
