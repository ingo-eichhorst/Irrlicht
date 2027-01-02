package services_test

import (
	"slices"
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

func TestReceiveClaudeStatuslineUpdatesEveryState(t *testing.T) {
	for _, state := range session.CanonicalStates() {
		t.Run(state, func(t *testing.T) {
			det, repo, bc := newRateLimitDetector(t)
			old := &session.RateLimitSnapshot{Provider: session.ProviderAnthropic, Windows: []session.RateLimitWindow{{UsedPercent: 15, WindowMinutes: 300}}, SampledAt: 10}
			path := "/tmp/claude/s.jsonl"
			eta := int64(20)
			_ = repo.Save(&session.SessionState{SessionID: "s", Adapter: "claude-code", TranscriptPath: path,
				State: state, UpdatedAt: 123, Metrics: &session.SessionMetrics{RateLimit: old, RateLimitForecastEta: &eta}})
			next := &session.RateLimitSnapshot{Provider: session.ProviderAnthropic, Windows: []session.RateLimitWindow{{UsedPercent: 100, WindowMinutes: 300}}, SampledAt: 11}
			if !det.ReceiveClaudeStatusline("s", path, next) {
				t.Fatal("statusline reading was discarded")
			}
			got, err := repo.Load("s")
			if err != nil {
				t.Fatal(err)
			}
			if got.State != state || got.UpdatedAt != 123 {
				t.Fatalf("statusline changed session activity: %+v", got)
			}
			if got.Metrics.RateLimit.Windows[0].UsedPercent != 100 {
				t.Fatalf("stored quota = %+v", got.Metrics.RateLimit)
			}
			if got.Metrics.RateLimitForecastEta != nil {
				t.Fatalf("stale forecast retained: %v", got.Metrics.RateLimitForecastEta)
			}
			if updatedBroadcasts(bc) != 1 {
				t.Fatalf("broadcasts = %d", updatedBroadcasts(bc))
			}
			if !det.ReceiveClaudeStatusline("s", path, next) {
				t.Fatal("duplicate reading was not accepted into the metrics cache")
			}
			if updatedBroadcasts(bc) != 1 {
				t.Fatalf("duplicate reading broadcasts = %d", updatedBroadcasts(bc))
			}
		})
	}
}

type statuslineAccountReader struct {
	t   *testing.T
	ref string
}

func (r *statuslineAccountReader) Provider() string { return session.ProviderAnthropic }
func (r *statuslineAccountReader) ReadHomeAccount(*session.SessionState) (outbound.HomeAccountObservation, bool) {
	return outbound.HomeAccountObservation{Home: "home", Ref: r.ref, Product: "team", ModTime: 1}, true
}
func (r *statuslineAccountReader) TranscriptStart(*session.SessionState) int64 {
	r.t.Fatal("statusline attempted a transcript read")
	return 0
}

func TestStatuslineAccountBinding(t *testing.T) {
	det, repo, bc := newRateLimitDetector(t)
	reader := &statuslineAccountReader{t: t, ref: "A"}
	det.SetAccountBinder(services.NewAccountBinder(map[string]outbound.SessionAccountReader{"claude-code": reader}, nil, &mockLogger{}, nil))
	const path = "/p/s.jsonl"
	st := &session.SessionState{SessionID: "s", Adapter: "claude-code", TranscriptPath: path}
	snap := &session.RateLimitSnapshot{Provider: session.ProviderAnthropic, SampledAt: 10, Windows: []session.RateLimitWindow{{WindowMinutes: 300, UsedPercent: 100}}}
	_ = repo.Save(st)
	if !det.ReceiveClaudeStatusline("s", path, snap) || rateLimitOf(t, repo, "s").ConfirmedAccountRef != "" {
		t.Fatal("undecided account was attributed")
	}
	st.AccountBinding = &session.AccountBinding{Decided: true, Ref: "A", ConfirmedAt: 9}
	_ = repo.Save(st)
	if !det.ReceiveClaudeStatusline("s", path, snap) || rateLimitOf(t, repo, "s").ConfirmedAccountRef != "A" {
		t.Fatal("missing account A")
	}
	det.ReceiveClaudeStatusline("s", path, snap)
	if updatedBroadcasts(bc) != 2 {
		t.Errorf("duplicate for confirmed account triggered another broadcast")
	}
	reader.ref = "B"
	snap.SampledAt = 1 << 40
	if !det.ReceiveClaudeStatusline("s", path, snap) || rateLimitOf(t, repo, "s").ConfirmedAccountRef != "" {
		t.Fatal("continued to attribute new readings after account switch")
	}
}

func TestStatuslineRejectsUnrelatedSessions(t *testing.T) {
	det, repo, bc := newRateLimitDetector(t)
	const path = "/p/s.jsonl"
	snap := &session.RateLimitSnapshot{Provider: session.ProviderAnthropic, Windows: []session.RateLimitWindow{{UsedPercent: 9}}}
	if det.ReceiveClaudeStatusline("s", path, snap) {
		t.Fatal("created unknown session")
	}
	for _, st := range []*session.SessionState{
		{SessionID: "s", Adapter: "other", TranscriptPath: path},
		{SessionID: "s", Adapter: "claude-code", TranscriptPath: "/other/s.jsonl"},
		{SessionID: "s", Adapter: "claude-code", TranscriptPath: path, Metrics: &session.SessionMetrics{RateLimit: metaSnap(4)}},
	} {
		_ = repo.Save(st)
		saves := repo.savesCount()
		if det.ReceiveClaudeStatusline("s", path, snap) || det.ReceiveClaudeStatusline("s", path, nil) || repo.savesCount() != saves || updatedBroadcasts(bc) != 0 {
			t.Fatalf("unrelated session updated: %+v", st)
		}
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

// A sweep decides on a session it listed before its request. By the time the
// answer is there, the transcript may name another provider.
func TestSetProviderRateLimit_RefusesAReadingOfAProviderTheSessionLeft(t *testing.T) {
	det, repo, _ := newRateLimitDetector(t)
	reading := &session.RateLimitSnapshot{Provider: session.ProviderZai, AttributionQuality: session.AttributionQualityConfirmed,
		Windows: []session.RateLimitWindow{{UsedPercent: 25}}}
	for id, provider := range map[string]string{"left": session.ProviderOther, "stayed": session.ProviderZai} {
		_ = repo.Save(&session.SessionState{SessionID: id, Adapter: "pi", Metrics: &session.SessionMetrics{TranscriptProvider: provider}})
	}
	if det.SetProviderRateLimit("left", session.ProviderZai, reading) || rateLimitOf(t, repo, "left") != nil {
		t.Error("the reading was written to a session that has left the provider")
	}
	if !det.SetProviderRateLimit("stayed", session.ProviderZai, reading) {
		t.Error("the reading was refused on a session that is on the provider")
	}
}

// Issue #2410: SetModelLimits is how the sweep for Claude's weekly limits per model
// puts them on a session.

func modelLimit(name string, percent float64) session.ModelLimit {
	return session.ModelLimit{Name: name, UsedPercent: percent, WindowMinutes: 10080,
		ResetsAt: time.Now().Add(time.Hour).Unix(), SampledAt: time.Now().Unix()}
}

func modelLimitsOf(t *testing.T, repo *mockRepo, id string) []session.ModelLimit {
	t.Helper()
	s, err := repo.Load(id)
	if err != nil || s == nil || s.Metrics == nil {
		t.Fatalf("load %s: %+v, %v", id, s, err)
	}
	return s.Metrics.ModelLimits
}

// TestSetModelLimits_WritesTheSessionsOwnOnce: of the account's limits only the one for
// the model the session has now, and no second write for the same.
func TestSetModelLimits_WritesTheSessionsOwnOnce(t *testing.T) {
	det, repo, bc := newRateLimitDetector(t)
	_ = repo.Save(&session.SessionState{SessionID: "s1", Adapter: "claude-code", UpdatedAt: 7,
		Metrics: &session.SessionMetrics{ModelName: "claude-fable-5-2", RateLimit: metaSnap(4)}})
	fable, opus := modelLimit("Fable", 9), modelLimit("Opus", 50)
	for range 2 {
		det.SetModelLimits("s1", []session.ModelLimit{opus, fable})
	}
	if got := modelLimitsOf(t, repo, "s1"); !slices.Equal(got, []session.ModelLimit{fable}) {
		t.Errorf("limits = %+v, want %+v", got, fable)
	}
	if updatedBroadcasts(bc) != 1 {
		t.Errorf("updated broadcasts = %d, want 1", updatedBroadcasts(bc))
	}
	if r := rateLimitOf(t, repo, "s1"); r == nil || len(r.Windows) != 1 || r.Windows[0].UsedPercent != 4 {
		t.Errorf("the plan's own reading became %+v", r)
	}
	if s, _ := repo.Load("s1"); s.UpdatedAt != 7 {
		t.Errorf("UpdatedAt = %d: a limit is no activity of the session", s.UpdatedAt)
	}
	if !det.SetModelLimits("s1", nil) || modelLimitsOf(t, repo, "s1") != nil {
		t.Error("the limits are still there after they were taken away")
	}
	if det.SetModelLimits("s1", nil) || det.SetModelLimits("gone", []session.ModelLimit{fable}) {
		t.Error("a change was reported where there was none")
	}
}
