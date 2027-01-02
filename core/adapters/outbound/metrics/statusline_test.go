package metrics

import (
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

func TestStatuslineFailureSurvivesMetricsRefresh(t *testing.T) {
	a := newClaudeCodeAdapter(t)
	path := writeJSONL(t, []map[string]any{ccText(time.Now(), "done")})
	read := func() *session.RateLimitSnapshot {
		t.Helper()
		m, err := a.ComputeMetrics(path, "claude-code")
		if err != nil || m == nil {
			t.Fatalf("compute metrics: %v, %v", m, err)
		}
		return m.RateLimit
	}
	if read() != nil {
		t.Fatal("unexpected initial quota")
	}
	snap := &session.RateLimitSnapshot{
		Provider: session.ProviderAnthropic, SampledAt: 100, LastSuccessAt: 100, LastAttemptAt: 110,
		RetrievalFailure: "missing_rate_limits",
		Windows:          []session.RateLimitWindow{{WindowMinutes: 300, UsedPercent: 100}, {WindowMinutes: 10080, UsedPercent: 80}},
	}
	a.IngestRateLimit(path, snap)
	if got := read(); got == nil || got.RetrievalFailure != snap.RetrievalFailure || got.LastSuccessAt != 100 || got.LastAttemptAt != 110 || got.SampledAt != 100 {
		t.Fatalf("metrics refresh lost the last-known marker: %+v", got)
	}
}
