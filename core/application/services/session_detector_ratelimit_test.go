package services_test

import (
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// Issue #2057: SetProviderRateLimit is how an account-API sweep (Muse's
// Meta quota) puts a snapshot on a session outside the transcript pipeline.

func newRateLimitDetector(t *testing.T) (*services.SessionDetector, *mockRepo, *mockBroadcaster) {
	t.Helper()
	repo := newMockRepo()
	bc := &mockBroadcaster{}
	deps := defaultSessionDetectorDeps(nil, repo, nil)
	deps.Broadcaster = bc
	return services.NewSessionDetector(nil, deps), repo, bc
}

func metaSnap(used float64) *session.RateLimitSnapshot {
	return &session.RateLimitSnapshot{
		Windows:            []session.RateLimitWindow{{UsedPercent: used, WindowMinutes: 300}},
		Provider:           session.ProviderMeta,
		AttributionQuality: session.AttributionQualityConfirmed,
		SampledAt:          100,
	}
}

func rateLimitOf(t *testing.T, repo *mockRepo, id string) *session.RateLimitSnapshot {
	t.Helper()
	s, err := repo.Load(id)
	if err != nil || s == nil {
		t.Fatalf("load %s: %v", id, err)
	}
	if s.Metrics == nil {
		return nil
	}
	return s.Metrics.RateLimit
}

func updatedBroadcasts(bc *mockBroadcaster) int {
	n := 0
	for _, m := range bc.messages() {
		if m.Type == outbound.PushTypeUpdated {
			n++
		}
	}
	return n
}

func TestSetProviderRateLimit_WritesAndBroadcasts(t *testing.T) {
	det, repo, bc := newRateLimitDetector(t)
	_ = repo.Save(&session.SessionState{SessionID: "s1", Adapter: "muse", State: session.StateWorking})

	if !det.SetProviderRateLimit("s1", session.ProviderMeta, metaSnap(4)) {
		t.Fatal("SetProviderRateLimit reported no change for a session with no snapshot")
	}
	got := rateLimitOf(t, repo, "s1")
	if got == nil || got.Provider != session.ProviderMeta || got.Windows[0].UsedPercent != 4 {
		t.Fatalf("persisted rate limit = %+v, want the meta snapshot", got)
	}
	if updatedBroadcasts(bc) != 1 {
		t.Fatalf("updated broadcasts = %d, want 1", updatedBroadcasts(bc))
	}
}

// Lock: re-applying the same reading (only timestamps differ) neither saves
// nor broadcasts, so a sweep tick with a cached poll result is silent.
func TestSetProviderRateLimit_SameReadingIsNoOp(t *testing.T) {
	det, repo, bc := newRateLimitDetector(t)
	_ = repo.Save(&session.SessionState{SessionID: "s1", Adapter: "muse"})
	det.SetProviderRateLimit("s1", session.ProviderMeta, metaSnap(4))
	later := metaSnap(4)
	later.SampledAt, later.LastSuccessAt, later.LastAttemptAt = 999, 999, 999
	if det.SetProviderRateLimit("s1", session.ProviderMeta, later) {
		t.Fatal("an identical reading reported a change")
	}
	if got := rateLimitOf(t, repo, "s1"); got == nil || got.SampledAt != 100 {
		t.Fatalf("snapshot = %+v, want the first observation (SampledAt 100) kept", got)
	}
	if updatedBroadcasts(bc) != 1 {
		t.Fatalf("updated broadcasts = %d, want 1", updatedBroadcasts(bc))
	}
}

func TestSetProviderRateLimit_NilClearsOnlyThatProvider(t *testing.T) {
	det, repo, _ := newRateLimitDetector(t)
	_ = repo.Save(&session.SessionState{SessionID: "meta", Adapter: "muse"})
	_ = repo.Save(&session.SessionState{SessionID: "claude", Adapter: "claude-code", Metrics: &session.SessionMetrics{
		RateLimit: &session.RateLimitSnapshot{Provider: session.ProviderAnthropic, Windows: []session.RateLimitWindow{{UsedPercent: 9}}},
	}})
	det.SetProviderRateLimit("meta", session.ProviderMeta, metaSnap(4))

	if !det.SetProviderRateLimit("meta", session.ProviderMeta, nil) {
		t.Fatal("clearing an existing meta snapshot reported no change")
	}
	if got := rateLimitOf(t, repo, "meta"); got != nil {
		t.Fatalf("meta snapshot not cleared: %+v", got)
	}
	if det.SetProviderRateLimit("claude", session.ProviderMeta, nil) {
		t.Fatal("clearing meta touched an anthropic snapshot")
	}
	if got := rateLimitOf(t, repo, "claude"); got == nil || got.Provider != session.ProviderAnthropic {
		t.Fatalf("anthropic snapshot = %+v, want it untouched", got)
	}
}

// Lock: a write never replaces another provider's snapshot, and an unknown
// session is not created.
func TestSetProviderRateLimit_NeverClobbersOtherProviderOrCreatesSession(t *testing.T) {
	det, repo, _ := newRateLimitDetector(t)
	_ = repo.Save(&session.SessionState{SessionID: "claude", Metrics: &session.SessionMetrics{
		RateLimit: &session.RateLimitSnapshot{Provider: session.ProviderAnthropic},
	}})
	if det.SetProviderRateLimit("claude", session.ProviderMeta, metaSnap(4)) {
		t.Fatal("a meta write replaced an anthropic snapshot")
	}
	if det.SetProviderRateLimit("missing", session.ProviderMeta, metaSnap(4)) {
		t.Fatal("a write to an unknown session reported a change")
	}
	if s, _ := repo.Load("missing"); s != nil {
		t.Fatal("a write created a session that did not exist")
	}
}

// Issue #2011: the Copilot sweep decides on a session it listed before its
// request. A session that moved to the user's own model while the request ran
// must not get the plan after all.
func TestSetProviderRateLimit_CopilotNeedsTheStoredSessionsEvidence(t *testing.T) {
	det, repo, _ := newRateLimitDetector(t)
	plan := &session.RateLimitSnapshot{Provider: session.ProviderGitHubCopilot, AttributionQuality: session.AttributionQualityConfirmed,
		Windows: []session.RateLimitWindow{{UsedPercent: 25, Measure: session.MeasureAICredits}}}
	for id, arrangement := range map[string]string{"switched": "", "charged": session.BillingArrangementPlanAllowance} {
		_ = repo.Save(&session.SessionState{SessionID: id, Adapter: "copilot", Metrics: &session.SessionMetrics{BillingArrangement: arrangement}})
	}
	_ = repo.Save(&session.SessionState{SessionID: "no-metrics", Adapter: "copilot"})
	for _, id := range []string{"switched", "no-metrics"} {
		if det.SetProviderRateLimit(id, session.ProviderGitHubCopilot, plan) || rateLimitOf(t, repo, id) != nil {
			t.Errorf("%s: the plan was written to a session without evidence", id)
		}
	}
	if !det.SetProviderRateLimit("charged", session.ProviderGitHubCopilot, plan) {
		t.Error("the plan was refused on a session Copilot charged")
	}
}

// Issue #2380: RefreshLimitResets brings a stored session up to date that has no
// transcript pass of its own, and is not session activity.
func TestRefreshLimitResets_SavesAndBroadcastsOnlyAChange(t *testing.T) {
	det, repo, bc := newRateLimitDetector(t)
	granted := true
	resets := services.NewAccountLimitResets(func() bool { return granted })
	det.SetAccountLimitResets(resets)
	reading := &session.RateLimitSnapshot{Provider: session.ProviderOpenAI, ConfirmedAccountRef: "one"}
	_ = repo.Save(&session.SessionState{SessionID: "s1", Adapter: "codex", State: session.StateReady, UpdatedAt: 7,
		Metrics: &session.SessionMetrics{RateLimit: reading}})

	resets.Learn(services.AccountKey{Provider: session.ProviderOpenAI, AccountID: "one"}, session.LimitResets{Available: 2, SampledAt: time.Now().Unix()})
	for _, step := range []struct {
		when       string
		do         func()
		broadcasts int
		shown      bool
	}{
		{"a first answer", func() {}, 1, true},
		{"nothing new", func() {}, 1, true},
		{"revoked", func() { granted = false }, 2, false},
	} {
		step.do()
		before := updatedBroadcasts(bc)
		changed := det.RefreshLimitResets("s1")
		got := rateLimitOf(t, repo, "s1").Resets
		if (got != nil) != step.shown || (got != nil && got.Available != 2) {
			t.Errorf("%s: stored resets = %+v", step.when, got)
		}
		if n := updatedBroadcasts(bc); n != step.broadcasts || changed != (n > before) {
			t.Errorf("%s: %d broadcasts, changed = %v, want %d", step.when, n, changed, step.broadcasts)
		}
	}
	if s, _ := repo.Load("s1"); s.UpdatedAt != 7 {
		t.Errorf("UpdatedAt = %d, want 7: this is not session activity", s.UpdatedAt)
	}
	if det.RefreshLimitResets("missing") {
		t.Error("a session that does not exist was changed")
	}
}
