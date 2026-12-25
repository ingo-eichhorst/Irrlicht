package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// Issue #2011: the Copilot plan, on the sessions Copilot charged.

// copilotSweep drives a CopilotAccountSweeper by hand, on a clock that starts
// at the time of the recorded answer it serves.
type copilotSweep struct {
	*CopilotAccountSweeper
	writer    *fakeRateLimitWriter
	transport *fakeTransport
	logins    *countingResolver
	log       *sweepLogger
	granted   atomic.Bool
	clock     time.Time
}

func newCopilotSweep(t *testing.T, answer func(n int) (string, error), sessions ...*session.SessionState) *copilotSweep {
	t.Helper()
	s := &copilotSweep{writer: &fakeRateLimitWriter{}, logins: &countingResolver{}, log: &sweepLogger{},
		clock: time.Date(2026, 12, 25, 11, 38, 0, 0, time.UTC)}
	s.transport = &fakeTransport{fn: func(n int, _ outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
		body, err := answer(n)
		if err != nil {
			return outbound.AccountQuotaResponse{}, err
		}
		return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(body)}, nil
	}}
	s.granted.Store(true)
	poller := NewAccountPoller()
	poller.now = func() time.Time { return s.clock }
	s.CopilotAccountSweeper = NewCopilotAccountSweeper(CopilotAccountSweeperDeps{
		Sessions: staticSessions(sessions), Writer: s.writer, Poller: poller, Resolver: s.logins,
		Transport: s.transport, Granted: s.granted.Load, Grants: func() int64 { return 1 }, Adapter: "copilot", Log: s.log, Interval: time.Minute,
	})
	return s
}

func (s *copilotSweep) tick() { s.RunOnce(context.Background()) }

// expect requires that the sweep has read the login and sent a request this
// many times since it was built.
func (s *copilotSweep) expect(t *testing.T, when string, logins, requests int) {
	t.Helper()
	if l, r := s.logins.count(), s.transport.callCount(); l != logins || r != requests {
		t.Errorf("%s: %d login reads and %d requests, want %d and %d", when, l, r, logins, requests)
	}
}

// writes is what the sweep did since the last call: "<session> <used>%" for a
// reading and "<session> cleared" for a clear, sorted.
func (s *copilotSweep) writes(t *testing.T) []string {
	t.Helper()
	s.writer.mu.Lock()
	all := s.writer.writes
	s.writer.writes = nil
	s.writer.mu.Unlock()
	var got []string
	for _, w := range all {
		switch {
		case w.provider != session.ProviderGitHubCopilot:
			t.Errorf("the sweep wrote as provider %q", w.provider)
		case w.snap == nil:
			got = append(got, w.sessionID+" cleared")
		default:
			got = append(got, w.sessionID+" "+w.snap.Product)
		}
	}
	slices.Sort(got)
	return got
}

// freePlan is the recorded Copilot Free answer.
func freePlan(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "replaydata", "providers", "github-copilot", "fixtures", "user-copilot-free.redacted.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func always(body string) func(int) (string, error) {
	return func(int) (string, error) { return body, nil }
}

// copilotSession is a session whose transcript established arrangement.
func copilotSession(id, arrangement string) *session.SessionState {
	return &session.SessionState{SessionID: id, Adapter: "copilot", Metrics: &session.SessionMetrics{BillingArrangement: arrangement}}
}

// showing is st with a Copilot reading on it already.
func showing(st *session.SessionState) *session.SessionState {
	st.Metrics.RateLimit = &session.RateLimitSnapshot{Provider: session.ProviderGitHubCopilot, Product: "Copilot Pro",
		AttributionQuality: session.AttributionQualityConfirmed, Windows: []session.RateLimitWindow{{UsedPercent: 42}}}
	return st
}

// TestCopilotAccountSweep_ShowsThePlanOnChargedSessionsOnly: one poll for the
// daemon, and the reading goes to every session Copilot charged and to no
// other. A reading on a session that lost its evidence is taken away.
func TestCopilotAccountSweep_ShowsThePlanOnChargedSessionsOnly(t *testing.T) {
	plan := session.BillingArrangementPlanAllowance
	subagent := copilotSession("subagent", plan)
	subagent.ParentSessionID = "charged"
	other := copilotSession("other-agent", plan)
	other.Adapter = "claude-code"
	s := newCopilotSweep(t, always(freePlan(t)),
		copilotSession("charged", plan), copilotSession("charged-too", plan),
		copilotSession("own-key", session.BillingArrangementBYOK), copilotSession("no-evidence", ""),
		showing(copilotSession("now-own-key", session.BillingArrangementBYOK)), showing(copilotSession("now-no-evidence", "")),
		&session.SessionState{SessionID: "no-metrics", Adapter: "copilot"}, subagent, other, nil)
	s.tick()
	want := []string{"charged Copilot Free", "charged-too Copilot Free", "now-no-evidence cleared", "now-own-key cleared"}
	if got := s.writes(t); !slices.Equal(got, want) {
		t.Errorf("the sweep wrote %q, want %q", got, want)
	}
	s.tick()
	s.expect(t, "two ticks for two charged sessions", 1, 1)
}

// TestCopilotAccountSweep_WithoutAChargedSessionNothingIsRead: the login is not
// read, and nothing is sent, for a session Copilot has not charged.
func TestCopilotAccountSweep_WithoutAChargedSessionNothingIsRead(t *testing.T) {
	s := newCopilotSweep(t, always(freePlan(t)), showing(copilotSession("own-key", session.BillingArrangementBYOK)), copilotSession("new", ""))
	s.tick()
	s.expect(t, "no charged session", 0, 0)
	if got, want := s.writes(t), []string{"own-key cleared"}; !slices.Equal(got, want) {
		t.Errorf("the sweep wrote %q, want %q", got, want)
	}
}

// TestCopilotAccountSweep_RevokeStopsAndClears: without the grant nothing is
// read or sent, every session loses the reading, and the cached one is gone.
func TestCopilotAccountSweep_RevokeStopsAndClears(t *testing.T) {
	st := copilotSession("charged", session.BillingArrangementPlanAllowance)
	s := newCopilotSweep(t, always(freePlan(t)), st)
	s.granted.Store(false)
	s.tick()
	s.expect(t, "before the grant", 0, 0)

	s.granted.Store(true)
	s.tick()
	if !s.deps.Poller.hasEntry(CopilotAccountQuotaKey()) {
		t.Fatal("vacuity: the granted tick cached no reading")
	}
	s.writes(t)
	showing(st)
	s.granted.Store(false)
	s.tick()
	if got, want := s.writes(t), []string{"charged cleared"}; !slices.Equal(got, want) {
		t.Errorf("after the revoke the sweep wrote %q, want %q", got, want)
	}
	if s.deps.Poller.hasEntry(CopilotAccountQuotaKey()) {
		t.Error("the reading outlived the grant")
	}
	s.expect(t, "after the revoke", 1, 1)
}

// TestCopilotAccountSweep_RevokeDuringTheFetchShowsNothing, although the
// poller held an earlier reading to fall back on.
func TestCopilotAccountSweep_RevokeDuringTheFetchShowsNothing(t *testing.T) {
	var s *copilotSweep
	s = newCopilotSweep(t, func(n int) (string, error) {
		if n == 2 {
			s.granted.Store(false)
		}
		return freePlan(t), nil
	}, copilotSession("charged", session.BillingArrangementPlanAllowance))
	s.tick()
	s.writes(t)
	s.clock = s.clock.Add(pollFreshWindow + time.Second)
	s.tick()
	s.expect(t, "the second tick", 2, 2)
	if got := s.writes(t); len(got) != 0 {
		t.Errorf("a reading was written after the revoke: %q", got)
	}
}

// TestCopilotAccountSweep_AFailureIsNeverAReading: a login that cannot be read,
// a request that fails and an answer that is refused all show nothing, and take
// an older reading away.
func TestCopilotAccountSweep_AFailureIsNeverAReading(t *testing.T) {
	business := strings.Replace(freePlan(t), `"copilot_plan": "individual"`, `"copilot_plan": "business"`, 1)
	if business == freePlan(t) {
		t.Fatal("the fixture has no copilot_plan to replace")
	}
	for name, c := range map[string]struct {
		login  error
		answer func(int) (string, error)
		logged string
	}{
		"no login":         {errors.New("credential unavailable: no gh"), always(freePlan(t)), "credential"},
		"a refused login":  {nil, func(int) (string, error) { return "", authRejected() }, "auth_rejected"},
		"somebody's plan":  {nil, always(business), "organization or enterprise pays"},
		"not a plan":       {nil, always(`{"message":"Not Found"}`), "not a plan Irrlicht knows"},
		"not even a shape": {nil, always("<html>"), "expected shape"},
	} {
		s := newCopilotSweep(t, c.answer, copilotSession("charged", session.BillingArrangementPlanAllowance),
			showing(copilotSession("showing", session.BillingArrangementPlanAllowance)))
		s.logins.err = c.login
		for range 3 {
			s.tick()
			if got, want := s.writes(t), []string{"showing cleared"}; !slices.Equal(got, want) {
				t.Errorf("%s: the sweep wrote %q, want %q", name, got, want)
			}
		}
		if len(s.log.info) != 1 || !strings.Contains(s.log.info[0], c.logged) {
			t.Errorf("%s: logged %q, want one line with %q", name, s.log.info, c.logged)
		}
	}
}

// TestCopilotAccountSweep_AStaleReadingSaysSo: after a success, a failed fetch
// keeps the reading at its own time, marked with the failure.
func TestCopilotAccountSweep_AStaleReadingSaysSo(t *testing.T) {
	s := newCopilotSweep(t, func(n int) (string, error) {
		if n > 1 {
			return "", authRejected()
		}
		return freePlan(t), nil
	}, copilotSession("charged", session.BillingArrangementPlanAllowance))
	first := s.clock
	s.tick()
	s.clock = s.clock.Add(pollFreshWindow + time.Second)
	s.tick()
	writes := s.writer.snapshot()
	if len(writes) != 2 || writes[1].snap == nil {
		t.Fatalf("writes = %+v, want the reading twice", writes)
	}
	got := writes[1].snap
	if got.SampledAt != first.Unix() || got.RetrievalFailure != string(outbound.QuotaFailureAuthRejected) || got.LastAttemptAt != s.clock.Unix() {
		t.Errorf("stale reading: sampled %d, failure %q, last attempt %d; want %d, auth_rejected, %d",
			got.SampledAt, got.RetrievalFailure, got.LastAttemptAt, first.Unix(), s.clock.Unix())
	}
}

// TestCopilotAccountSweep_LogsAStreakOnceAndARefusalInIt: a network failure
// first does not hide that the plan is then refused.
func TestCopilotAccountSweep_LogsAStreakOnceAndARefusalInIt(t *testing.T) {
	s := newCopilotSweep(t, func(n int) (string, error) {
		if n <= 2 {
			return "", &outbound.QuotaError{Reason: outbound.QuotaFailureNetwork, Detail: "no route"}
		}
		return `{"access_type_sku":"new_sku","copilot_plan":"individual"}`, nil
	}, copilotSession("charged", session.BillingArrangementPlanAllowance))
	for range 6 {
		s.tick()
		s.clock = s.clock.Add(pollFailureBackoffCeiling + time.Second)
	}
	if len(s.log.info) != 2 || !strings.Contains(s.log.info[0], "network") || !strings.Contains(s.log.info[1], `"new_sku"`) {
		t.Errorf("logged %q, want the network failure once and then the refused plan once", s.log.info)
	}
}

func TestCopilotAccountSweep_ListFailureIsLoggedOnce(t *testing.T) {
	s := newCopilotSweep(t, always(freePlan(t)))
	s.deps.Sessions = listerFunc(func() ([]*session.SessionState, error) { return nil, errors.New("disk gone") })
	s.tick()
	s.tick()
	if len(s.log.errs) != 1 || !strings.Contains(s.log.errs[0], "disk gone") {
		t.Errorf("errors logged = %q, want the listing failure once", s.log.errs)
	}
}

// TestCopilotAccountSweep_AnUnchangedReadingIsNotRewritten: a tick served from
// the cache costs no session write.
func TestCopilotAccountSweep_AnUnchangedReadingIsNotRewritten(t *testing.T) {
	st := copilotSession("charged", session.BillingArrangementPlanAllowance)
	s := newCopilotSweep(t, always(freePlan(t)), st)
	s.tick()
	first := s.writer.snapshot()
	if len(first) != 1 || first[0].snap == nil {
		t.Fatalf("writes = %+v, want one reading", first)
	}
	st.Metrics.RateLimit = first[0].snap
	s.tick()
	if n := len(s.writer.snapshot()); n != 1 {
		t.Errorf("%d writes after a tick with the same reading, want still 1", n)
	}
}

// TestCopilotAccountSweep_RunStopsWithItsContext: the first tick is immediate.
func TestCopilotAccountSweep_RunStopsWithItsContext(t *testing.T) {
	ticked := make(chan struct{})
	s := newCopilotSweep(t, always(freePlan(t)))
	s.deps.Interval = time.Hour
	s.deps.Sessions = listerFunc(func() ([]*session.SessionState, error) { close(ticked); return nil, nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	for _, step := range []struct {
		what string
		ch   chan struct{}
	}{{"tick", ticked}, {"stop", done}} {
		select {
		case <-step.ch:
			cancel()
		case <-time.After(30 * time.Second):
			t.Fatalf("Run did not %s within 30s", step.what)
		}
	}
}
