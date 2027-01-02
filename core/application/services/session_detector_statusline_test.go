package services_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/adapters/outbound/metrics"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
	"irrlicht/core/ports/outbound"
)

// What a statusline that arrives between two transcript passes (#2382) has to do
// for the code that decides from the same reading: the evidence of who pays
// (#2369), the quota log (#2378) and Claude's weekly limits per model (#2410).

const (
	firstAnswer = `{"type":"user","timestamp":"2027-01-01T10:00:00Z","message":{"role":"user","content":"hi"}}
{"type":"assistant","timestamp":"2027-01-01T10:00:02Z","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":10,"output_tokens":5}}}
`
	secondAnswer = `{"type":"assistant","timestamp":"2027-01-01T10:01:02Z","requestId":"req_2","message":{"id":"msg_2","role":"assistant","model":"claude-opus-4-6","stop_reason":"end_turn","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":10,"output_tokens":5}}}
`
)

// statuslineRig is the detector on the real metrics adapter and Claude Code parser,
// with session "s", which carries the reading stored.
type statuslineRig struct {
	*services.SessionDetector
	t       *testing.T
	repo    *mockRepo
	bc      *mockBroadcaster
	metrics *metrics.Adapter
	path    string
}

func newStatuslineRig(t *testing.T, stored *session.RateLimitSnapshot) *statuslineRig {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	r := &statuslineRig{t: t, repo: newMockRepo(), bc: &mockBroadcaster{}, path: filepath.Join(t.TempDir(), "s.jsonl")}
	r.metrics = metrics.New(metrics.Registry{Parsers: map[string]agents.ParserFactory{
		claudecode.AdapterName: func() tailer.TranscriptParser { return &claudecode.Parser{} },
	}})
	deps := defaultSessionDetectorDeps(nil, r.repo, nil)
	deps.Broadcaster, deps.Metrics = r.bc, r.metrics
	r.SessionDetector = services.NewSessionDetector(nil, deps)
	r.write(firstAnswer)
	r.compute()
	r.save(&session.SessionState{SessionID: "s", Adapter: claudecode.AdapterName, TranscriptPath: r.path,
		State: session.StateReady, EventCount: 3, UpdatedAt: 123,
		Metrics: &session.SessionMetrics{ModelName: "claude-opus-4-6", RateLimit: stored}})
	return r
}

func (r *statuslineRig) write(transcript string) {
	r.t.Helper()
	if err := os.WriteFile(r.path, []byte(transcript), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *statuslineRig) save(st *session.SessionState) {
	r.t.Helper()
	if err := r.repo.Save(st); err != nil {
		r.t.Fatal(err)
	}
}

// compute is what the next transcript pass gets from the metrics adapter.
func (r *statuslineRig) compute() *session.SessionMetrics {
	r.t.Helper()
	m, err := r.metrics.ComputeMetrics(r.path, claudecode.AdapterName)
	if err != nil || m == nil {
		r.t.Fatalf("ComputeMetrics = %v, %v", m, err)
	}
	return m
}

// tick is a statusline with the reading snap, nil for one without rate_limits.
func (r *statuslineRig) tick(snap *session.RateLimitSnapshot) bool {
	return r.ReceiveClaudeStatusline("s", r.path, snap)
}

// claudeReading is a reading of Claude's 5-hour window, as the status line gives it.
func claudeReading(used float64, at time.Time) *session.RateLimitSnapshot {
	return &session.RateLimitSnapshot{
		Provider: session.ProviderAnthropic, AttributionQuality: session.AttributionQualityConfirmed, SampledAt: at.Unix(),
		Windows: []session.RateLimitWindow{{UsedPercent: used, WindowMinutes: 300, ResetsAt: at.Add(4 * time.Hour).Unix()}},
	}
}

// hourLater is the same reading of the same window, seen an hour after s.
func hourLater(s *session.RateLimitSnapshot) *session.RateLimitSnapshot {
	later := *s
	later.SampledAt += 60 * 60
	return &later
}

// A statusline without rate_limits after another answer shows that no subscription
// pays (claudecode/billing.go), whatever reading the session has.
func TestStatuslineWithoutQuota_ReachesTheEvidenceOfWhoPays(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		stored *session.RateLimitSnapshot
		marked bool // the stored reading becomes the last known one
	}{
		"with a reading":               {claudeReading(40, now), true},
		"without a reading":            {nil, false},
		"with one of another provider": {metaSnap(4), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStatuslineRig(t, tc.stored)
			r.tick(nil)
			r.write(firstAnswer + secondAnswer)
			if got := r.compute().BillingArrangement; got != "" {
				t.Fatalf("billing arrangement %q before the second statusline, so the check below shows nothing", got)
			}
			r.tick(nil)
			if got := r.compute().BillingArrangement; got != session.BillingArrangementBYOK {
				t.Errorf("billing arrangement = %q, want %q", got, session.BillingArrangementBYOK)
			}

			got, saves := rateLimitOf(t, r.repo, "s"), 1
			switch {
			case tc.stored == nil:
				if got != nil {
					t.Errorf("a session without a reading got %+v", got)
				}
			case got == nil || got.Windows[0].UsedPercent != tc.stored.Windows[0].UsedPercent || (got.RetrievalFailure != "") != tc.marked:
				t.Errorf("reading = %+v, want the one before, marked as last known: %v", got, tc.marked)
			}
			if tc.marked {
				saves++ // the mark, once for both
			}
			if r.repo.savesCount() != saves || updatedBroadcasts(r.bc) != saves-1 {
				t.Errorf("%d saves and %d broadcasts, want %d and %d", r.repo.savesCount(), updatedBroadcasts(r.bc), saves, saves-1)
			}
		})
	}
}

// A reading that arrives while the session is idle is stored for the History tab.
// The last known one is no new reading.
func TestStatuslineReading_IsStoredInTheQuotaLog(t *testing.T) {
	// In the middle of an hour, because the log stores a value once in each.
	now := time.Now().Truncate(time.Hour).Add(30 * time.Minute)
	log, err := filesystem.OpenQuotaLog(t.TempDir(), 30, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	r := newStatuslineRig(t, nil)
	r.SetQuotaRecorder(func(s *session.RateLimitSnapshot) {
		if err := log.Record(s); err != nil {
			t.Error(err)
		}
	})
	for _, step := range []struct {
		name string
		snap *session.RateLimitSnapshot
		want []float64
	}{
		{"a statusline without a quota", nil, nil},
		{"the first reading", claudeReading(10, now), []float64{10}},
		{"none, so the first is the last known", nil, []float64{10}},
		{"the same reading again", claudeReading(10, now), []float64{10}},
		{"a higher one", claudeReading(20, now), []float64{10, 20}},
		{"the same value an hour later", hourLater(claudeReading(20, now)), []float64{10, 20, 20}},
		{"none in that hour", nil, []float64{10, 20, 20}},
	} {
		r.tick(step.snap)
		rows, err := log.Readings()
		if err != nil {
			t.Fatal(err)
		}
		var got []float64
		for _, row := range rows {
			got = append(got, row.Windows[0].UsedPercent)
		}
		if len(got) != len(step.want) || (len(got) > 0 && got[len(got)-1] != step.want[len(got)-1]) {
			t.Fatalf("after %s the log has %v, want %v", step.name, got, step.want)
		}
	}
}

// An unchanged reading is not saved again, but the next transcript pass has to get
// its time: the quota log stores an unchanged value once an hour by it, and a
// session that was on an API key shows its limits only while the reading is fresh
// (ClaudeModelLimitsSweeper.accountOf).
func TestStatuslineReading_UnchangedKeepsItsOwnTime(t *testing.T) {
	first := claudeReading(40, time.Now().Add(-2*time.Hour))
	again := hourLater(first)
	r := newStatuslineRig(t, nil)
	r.tick(first)
	saves := r.repo.savesCount()
	if !r.tick(again) || r.repo.savesCount() != saves || updatedBroadcasts(r.bc) != 1 {
		t.Errorf("the same reading again: %d saves and %d broadcasts, want %d and 1", r.repo.savesCount(), updatedBroadcasts(r.bc), saves)
	}
	if got := r.compute().RateLimit; got == nil || got.SampledAt != again.SampledAt {
		t.Errorf("the next pass gets %+v, want the reading of %d", got, again.SampledAt)
	}

	// When the status line then has none, that one is the last known.
	r.tick(nil)
	for where, got := range map[string]*session.RateLimitSnapshot{"the session": rateLimitOf(t, r.repo, "s"), "the next pass": r.compute().RateLimit} {
		if got == nil || got.RetrievalFailure == "" || got.SampledAt != again.SampledAt || got.LastSuccessAt != again.SampledAt {
			t.Errorf("%s has %+v, want the reading of %d as the last known", where, got, again.SampledAt)
		}
	}

	// A session that begins again under the same id does not get that time.
	st, err := r.repo.Load("s")
	if err != nil {
		t.Fatal(err)
	}
	r.HandleProcessExit(1, "s", "ended")
	st.Metrics.RateLimit = first
	r.save(st)
	r.tick(nil)
	if got := rateLimitOf(t, r.repo, "s"); got.RetrievalFailure == "" || got.SampledAt != first.SampledAt {
		t.Errorf("begun again, the session has %+v, want its own reading of %d as the last known", got, first.SampledAt)
	}
}

// statuslineLogins is a folder signed in to account A.
type statuslineLogins struct{}

func (statuslineLogins) Provider() string                            { return session.ProviderAnthropic }
func (statuslineLogins) TranscriptStart(*session.SessionState) int64 { return 1 }
func (statuslineLogins) ReadHomeAccount(*session.SessionState) (outbound.HomeAccountObservation, bool) {
	return outbound.HomeAccountObservation{Home: "home", Ref: "A"}, true
}

// claudeRuns counts the runs of claude.
type claudeRuns int

func (n *claudeRuns) Fetch(context.Context, outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	*n++
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(`{"limits":[]}`)}, nil
}

// The sweep for Claude's weekly limits per model runs claude for the account of a
// reading, and only while a session is in use. A statusline alone is no use, and the
// last known reading must not look like a new one of the account.
func TestStatusline_RunsNoClaudeForTheLimitsPerModel(t *testing.T) {
	old := time.Now().Add(-20 * time.Minute)
	last := claudeReading(40, old)
	last.ConfirmedAccountRef = "A"
	r := newStatuslineRig(t, last)
	r.SetAccountBinder(services.NewAccountBinder(map[string]outbound.SessionAccountReader{claudecode.AdapterName: statuslineLogins{}}, nil, &mockLogger{}, nil))
	var runs claudeRuns
	newSweep := func() *services.ClaudeModelLimitsSweeper {
		return services.NewClaudeModelLimitsSweeper(services.ClaudeModelLimitsSweeperDeps{
			Sessions: r.repo, Writer: r, Poller: services.NewAccountPoller(), Logins: statuslineLogins{},
			Program: func(string) outbound.AccountQuotaTransport { return &runs },
			Granted: func() bool { return true }, Grants: func() int64 { return 1 },
			Adapter: claudecode.AdapterName, Log: &mockLogger{}, Interval: time.Minute,
		})
	}
	sweep := newSweep()
	change := func(f func(*session.SessionState)) {
		t.Helper()
		st, err := r.repo.Load("s")
		if err != nil {
			t.Fatal(err)
		}
		f(st)
		r.save(st)
	}
	expect := func(when string, want claudeRuns) {
		t.Helper()
		sweep.RunOnce(context.Background())
		if runs != want {
			t.Fatalf("after %s claude ran %d times, want %d", when, runs, want)
		}
	}
	change(func(st *session.SessionState) {
		st.AccountBinding = &session.AccountBinding{Decided: true, Ref: "A", ConfirmedAt: 1}
		st.Metrics.BillingArrangement = session.BillingArrangementBYOK
	})
	expect("the first sweep", 0)

	r.tick(nil)
	got := rateLimitOf(t, r.repo, "s")
	if got.RetrievalFailure == "" || got.LastAttemptAt <= got.LastSuccessAt {
		t.Fatalf("reading = %+v, want it marked as last known", got)
	}
	if got.SampledAt != old.Unix() || got.LastSuccessAt != old.Unix() || got.ConfirmedAccountRef != "A" || got.AttributionQuality != last.AttributionQuality {
		t.Errorf("the last known reading has another time or account: %+v", got)
	}
	change(func(st *session.SessionState) { st.EventCount++ })
	expect("a turn on an API key, with a last known reading from before it", 0)

	// The sweep counts a turn for 10 minutes, so a new one begins without it.
	sweep = newSweep()
	expect("the first sweep of a new daemon", 0)
	r.tick(claudeReading(50, time.Now()))
	if got := rateLimitOf(t, r.repo, "s"); got.Windows[0].UsedPercent != 50 || got.ConfirmedAccountRef != "A" {
		t.Fatalf("the idle reading did not arrive: %+v", got)
	}
	expect("a reading while the session is idle", 0)
	change(func(st *session.SessionState) { st.EventCount++ })
	expect("a turn, so the rig sees a run", 1)
}
