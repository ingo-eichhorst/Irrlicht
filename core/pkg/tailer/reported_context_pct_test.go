package tailer

import (
	"math"
	"testing"
)

// pctParser reports each line's "pct" as ContextUtilizationPct and its
// "tokens" as a token snapshot, the two ways an adapter can describe context
// fill, and its "window" as the context window.
type pctParser struct{}

func (pctParser) ParseLine(raw map[string]interface{}) *ParsedEvent {
	ev := &ParsedEvent{Timestamp: ParseTimestamp(raw), EventType: "assistant_message", ModelName: "claude-sonnet-4-5"}
	if pct, ok := raw["pct"].(float64); ok {
		ev.ContextUtilizationPct = pct
	}
	if window, ok := raw["window"].(float64); ok {
		ev.ContextWindow = int64(window)
	}
	if tok, ok := raw["tokens"].(float64); ok {
		ev.Tokens = &TokenSnapshot{Total: int64(tok)}
		ev.ContextWindow = 1000
	}
	return ev
}

// TestReportedContextPct_IsTheUtilization: an agent that reports its fill
// only as a percentage (Kiro V3, #513) gets that percentage and its pressure
// level, with no token count or window invented alongside it.
func TestReportedContextPct_IsTheUtilization(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"timestamp": ts(0), "pct": 12.5},
		{"timestamp": ts(1), "pct": 83.0},
	})
	m, err := NewTranscriptTailer(path, pctParser{}, "test").TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(m.ContextUtilization-83.0) > 1e-9 || m.PressureLevel != "warning" {
		t.Fatalf("ContextUtilization=%v PressureLevel=%q, want the latest report 83 / warning",
			m.ContextUtilization, m.PressureLevel)
	}
	if m.TotalTokens != 0 || m.ContextWindow != 0 {
		t.Fatalf("TotalTokens=%d ContextWindow=%d, want neither invented", m.TotalTokens, m.ContextWindow)
	}
}

// TestReportedContextPct_KeepsTheReportedWindow: a window the agent reports
// beside the percentage is passed on, and the percentage stays the agent's.
func TestReportedContextPct_KeepsTheReportedWindow(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"timestamp": ts(0), "pct": 12.5, "window": 256000.0},
	})
	m, err := NewTranscriptTailer(path, pctParser{}, "test").TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	if m.ContextWindow != 256000 || math.Abs(m.ContextUtilization-12.5) > 1e-9 || m.TotalTokens != 0 {
		t.Fatalf("ContextWindow=%d ContextUtilization=%v TotalTokens=%d, want 256000 / 12.5 / 0",
			m.ContextWindow, m.ContextUtilization, m.TotalTokens)
	}
}

// TestReportedContextPct_TokensWin is a lock: a session that has a token
// snapshot keeps the tokens/window computation even when a percentage was
// also reported, so no adapter that reports tokens changes behaviour.
func TestReportedContextPct_TokensWin(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"timestamp": ts(0), "pct": 12.5},
		{"timestamp": ts(1), "tokens": 500.0},
	})
	m, err := NewTranscriptTailer(path, pctParser{}, "test").TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(m.ContextUtilization-50.0) > 1e-9 {
		t.Fatalf("ContextUtilization = %v, want 500/1000 = 50 from the tokens", m.ContextUtilization)
	}
}

func TestPressureLevelFor(t *testing.T) {
	for pct, want := range map[float64]string{0: "safe", 59.9: "safe", 60: "caution", 80: "warning", 90: "critical"} {
		if got := pressureLevelFor(pct); got != want {
			t.Errorf("pressureLevelFor(%v) = %q, want %q", pct, got, want)
		}
	}
}
