package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// Issue #2366: the Antigravity plan, on the sessions of the agy CLI.

// antigravitySweep drives an AntigravityUsageSweeper by hand, on a clock that
// starts a moment before the first reset of the paid plan's answer.
type antigravitySweep struct {
	*AntigravityUsageSweeper
	writer  *fakeRateLimitWriter
	agy     *fakeTransport
	log     *sweepLogger
	granted atomic.Bool
	grants  int64
	clock   time.Time
}

func newAntigravitySweep(t *testing.T, answer func(n int) (string, error), sessions ...*session.SessionState) *antigravitySweep {
	t.Helper()
	s := &antigravitySweep{writer: &fakeRateLimitWriter{}, log: &sweepLogger{}, grants: 1,
		clock: time.Date(2026, 10, 6, 22, 8, 15, 0, time.UTC)}
	s.agy = &fakeTransport{fn: func(n int, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
		if !req.Credential.IsZero() {
			t.Error("the run of agy got a credential")
		}
		body, err := answer(n)
		if err != nil {
			return outbound.AccountQuotaResponse{}, err
		}
		return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(body)}, nil
	}}
	s.granted.Store(true)
	poller := NewAccountPoller()
	poller.now = func() time.Time { return s.clock }
	s.AntigravityUsageSweeper = NewAntigravityUsageSweeper(AntigravityUsageSweeperDeps{
		Sessions: staticSessions(sessions), Writer: s.writer, Poller: poller, Transport: s.agy,
		Granted: s.granted.Load, Grants: func() int64 { return s.grants }, Adapter: "antigravity",
		IsCLI: func(path string) bool { return strings.HasPrefix(path, "/cli/") }, Log: s.log, Interval: time.Minute,
	})
	return s
}

func (s *antigravitySweep) tick() { s.RunOnce(context.Background()) }

// wait lets minutes pass, with the sweep's tick at the end of each.
func (s *antigravitySweep) wait(minutes int) {
	for range minutes {
		s.clock = s.clock.Add(time.Minute)
		s.tick()
	}
}

// use is what a turn leaves on the session: its transcript grew.
func use(st *session.SessionState) { st.EventCount++ }

// failedRun is the answer of an agy that cannot say anything.
func failedRun(int) (string, error) {
	return "", &outbound.QuotaError{Reason: outbound.QuotaFailureTimeout}
}

// withOwnReading is st with a reading of its own model's pool on it already.
func withOwnReading(st *session.SessionState) *session.SessionState {
	pool := antigravityusage.PoolOf(st.Metrics.ModelName)
	st.Metrics.RateLimit = &session.RateLimitSnapshot{Provider: session.ProviderGoogle, QuotaScope: session.QuotaScopeModelGroup,
		QuotaID: string(pool), AttributionQuality: session.AttributionQualityConfirmed, Windows: []session.RateLimitWindow{{UsedPercent: 42}}}
	return st
}

// TestAntigravityUsageSweep_AnIdleConversationDoesNotRunAgy: a limit changes when it
// is used. One run shows something after the grant or the daemon's start; then agy
// runs while there are turns and for 10 minutes more, and not again until the next.
func TestAntigravityUsageSweep_AnIdleConversationDoesNotRunAgy(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	s := newAntigravitySweep(t, always(paidPlan(t)), st)
	s.tick()
	s.expectRuns(t, "the first tick, although the conversation is idle", 1)
	s.wait(60)
	s.expectRuns(t, "an hour of an open, idle conversation", 1)

	use(st)
	s.wait(1)
	s.expectRuns(t, "a turn", 2)
	s.wait(4)
	use(st)
	s.wait(1)
	s.expectRuns(t, "a turn 5 minutes after the last run", 3)
	use(st)
	s.wait(1)
	s.expectRuns(t, "the last turn, a minute after that run", 3)
	s.wait(4)
	s.expectRuns(t, "5 minutes after that run: what the last turn used is read", 4)
	s.wait(60)
	s.expectRuns(t, "an hour later, with one more run inside the 10 minutes", 5)
}

// TestAntigravityUsageSweep_AnotherConversationIsUse: one that appears later was
// just opened or begun, whatever its transcript holds.
func TestAntigravityUsageSweep_AnotherConversationIsUse(t *testing.T) {
	first, second := agySession("first", "gemini-4-helium"), agySession("second", "claude-opus-5-5")
	s := newAntigravitySweep(t, always(paidPlan(t)), first)
	s.tick()
	s.wait(30)
	s.deps.Sessions = staticSessions{first, second}
	s.writes(t)
	s.wait(1)
	s.expectRuns(t, "a second conversation", 2)
	if got, want := s.writes(t), []string{"first" + geminiWindows, "second" + thirdPartyWindows}; !slices.Equal(got, want) {
		t.Errorf("the sweep wrote %q, want %q", got, want)
	}
}

// TestAntigravityUsageSweep_UseThatCannotShowAReadingDoesNotCount: a turn in the
// desktop app, in a closed conversation, or on a model of no pool.
func TestAntigravityUsageSweep_UseThatCannotShowAReadingDoesNotCount(t *testing.T) {
	desktop, closed, other := agySession("desktop-app", "gemini-4-helium"), agySession("closed", "gemini-4-helium"), agySession("other", "llama-5")
	desktop.TranscriptPath, closed.PID = "/ide/x", 0
	s := newAntigravitySweep(t, always(paidPlan(t)), agySession("idle", "gemini-4-helium"), desktop, closed, other)
	s.tick()
	for range 20 {
		use(desktop)
		use(closed)
		use(other)
		s.wait(1)
	}
	s.expectRuns(t, "20 minutes of other conversations", 1)
}

// TestAntigravityUsageSweep_AFirstRunThatFailsWaitsForUse, and a new grant is a new
// first run, also when it comes between two ticks.
func TestAntigravityUsageSweep_AFirstRunThatFailsWaitsForUse(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	s := newAntigravitySweep(t, failedRun, st)
	s.tick()
	s.wait(60)
	s.expectRuns(t, "an hour after the failed first run", 1)
	use(st)
	s.wait(1)
	s.expectRuns(t, "a turn", 2)
	s.wait(60)
	before := s.agy.callCount()
	s.wait(60)
	s.expectRuns(t, "an hour later", before)
	s.deps.Poller.Revoke(session.ProviderGoogle)
	s.grants++
	s.wait(60)
	s.expectRuns(t, "off and on again", before+1)
}

// TestAntigravityUsageSweep_AnIdleConversationKeepsItsReading: nothing ran, so there
// is nothing to say about it. Not when its window resets, not when the run after a
// daemon start fails, and not when a run for another conversation fails.
func TestAntigravityUsageSweep_AnIdleConversationKeepsItsReading(t *testing.T) {
	idle := agySession("idle", "gemini-4-helium")
	s := newAntigravitySweep(t, always(paidPlan(t)), idle)
	s.tick()
	first := s.writer.snapshot()
	if len(first) != 1 || first[0].snap == nil {
		t.Fatalf("writes = %+v, want one reading", first)
	}
	idle.Metrics.RateLimit = first[0].snap
	s.writes(t)
	s.wait(8 * 60)
	if resets := time.Unix(first[0].snap.Windows[1].ResetsAt, 0); s.clock.Before(resets) {
		t.Fatalf("vacuity: it is %s and the 5-hour window resets at %s", s.clock, resets)
	}
	if got := s.writes(t); len(got) != 0 {
		t.Errorf("8 idle hours: the sweep wrote %q", got)
	}

	idle, busy := withOwnReading(agySession("idle", "gemini-4-helium")), withOwnReading(agySession("busy", "gemini-4-helium"))
	s = newAntigravitySweep(t, failedRun, idle, busy)
	s.tick()
	if got := s.writes(t); len(got) != 0 {
		t.Errorf("a failed run after the daemon's start: the sweep wrote %q", got)
	}
	use(busy)
	s.wait(1)
	s.expectRuns(t, "a turn in the other conversation", 2)
	if got, want := s.writes(t), []string{"busy cleared"}; !slices.Equal(got, want) {
		t.Errorf("a failed run for the other conversation: the sweep wrote %q, want %q", got, want)
	}
}

// TestAntigravityUsageSweep_IdleOnesFollowTheModelAndTheGrant: without a run, an idle
// conversation gets the reading of the pool its model is in now, and a lost one back.
func TestAntigravityUsageSweep_IdleOnesFollowTheModelAndTheGrant(t *testing.T) {
	st := agySession("st", "gemini-4-helium")
	s := newAntigravitySweep(t, always(paidPlan(t)), st)
	s.tick()
	s.wait(30)
	s.writes(t)
	for _, step := range []struct {
		when, want string
		do         func()
	}{
		{"turned to Claude", "st" + thirdPartyWindows, func() { withOwnReading(st).Metrics.ModelName = "claude-opus-5-5" }},
		{"a pass that saved over the reading", "st" + thirdPartyWindows, func() { st.Metrics.RateLimit = nil }},
		{"a model of no pool", "st cleared", func() { withOwnReading(st).Metrics.ModelName = "llama-5" }},
		{"revoked", "st cleared", func() { st.Metrics.ModelName = "gemini-4-helium"; withOwnReading(st); s.granted.Store(false) }},
	} {
		step.do()
		s.wait(1)
		if got := s.writes(t); !slices.Equal(got, []string{step.want}) {
			t.Errorf("%s: the sweep wrote %q, want %q", step.when, got, step.want)
		}
	}
	s.expectRuns(t, "all of it", 1)
}

// expectRuns requires that agy has run this many times since the sweep was built.
func (s *antigravitySweep) expectRuns(t *testing.T, when string, runs int) {
	t.Helper()
	if n := s.agy.callCount(); n != runs {
		t.Errorf("%s: agy ran %d times, want %d", when, n, runs)
	}
}

// writes is what the sweep did since the last call, sorted: "<session> cleared",
// or "<session>" with each window's length in minutes and used percentage.
func (s *antigravitySweep) writes(t *testing.T) []string {
	t.Helper()
	all := s.writer.snapshot()
	s.writer.mu.Lock()
	s.writer.writes = nil
	s.writer.mu.Unlock()
	got := []string{}
	for _, w := range all {
		if w.provider != session.ProviderGoogle {
			t.Errorf("the sweep wrote as provider %q", w.provider)
		}
		line := w.sessionID + " cleared"
		if w.snap != nil {
			line = w.sessionID
			for _, win := range w.snap.Windows {
				line += fmt.Sprintf(" %d:%.0f%%", win.WindowMinutes, win.UsedPercent)
			}
		}
		got = append(got, line)
	}
	slices.Sort(got)
	return got
}

// paidPlan is the typed answer of a paid plan, with a quarter of Gemini's 5-hour
// limit and half of the other models' used, so that the two can be told apart.
func paidPlan(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "replaydata", "providers", "google", "fixtures", "usage-paid.typed.json"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for id, left := range map[string]string{"gemini-5h": "0.75", "3p-5h": "0.5"} {
		before, after, found := strings.Cut(body, `"id": "`+id+`"`)
		if !found || !strings.Contains(after, `"remaining_fraction": 1,`) {
			t.Fatalf("the fixture has no full bucket %s", id)
		}
		body = before + `"id": "` + id + `"` + strings.Replace(after, `"remaining_fraction": 1,`, `"remaining_fraction": `+left+`,`, 1)
	}
	return body
}

// geminiOnly is the answer of a plan that names no limit for Claude and GPT models.
const geminiOnly = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[
	{"id":"gemini-weekly","remaining_fraction":0.9,"reset_time":"2026-10-08T00:00:00Z"}]}]}}}`

// agySession is a conversation that is open in an agy process, on model.
func agySession(id, model string) *session.SessionState {
	return &session.SessionState{SessionID: id, Adapter: "antigravity", PID: 4711, TranscriptPath: "/cli/" + id,
		Metrics: &session.SessionMetrics{ModelName: model}}
}

// withPlan is st with an Antigravity reading on it already.
func withPlan(st *session.SessionState) *session.SessionState {
	st.Metrics.RateLimit = &session.RateLimitSnapshot{Provider: session.ProviderGoogle, Product: "Antigravity",
		AttributionQuality: session.AttributionQualityConfirmed, Windows: []session.RateLimitWindow{{UsedPercent: 42}}}
	return st
}

const (
	geminiWindows     = " 10080:0% 300:25%"
	thirdPartyWindows = " 10080:0% 300:50%"
)

// TestAntigravityUsageSweep_BindsByModel: one run of agy for the daemon, and each
// session gets the windows of its own model's pool. No other session gets any, and
// one that carries a reading loses it.
func TestAntigravityUsageSweep_BindsByModel(t *testing.T) {
	change := func(st *session.SessionState, to func(*session.SessionState)) *session.SessionState {
		to(st)
		return st
	}
	s := newAntigravitySweep(t, always(paidPlan(t)),
		agySession("gemini", "gemini-3.5-flash-lite"), agySession("gemini-too", "gemini-4-helium"),
		agySession("claude", "claude-opus-5-5"), agySession("gpt", "gpt-oss-120b"),
		withPlan(agySession("display-name", "Gemini 3.5 Flash")), withPlan(agySession("unknown", "llama-5")),
		withPlan(agySession("no-model", "")),
		withPlan(change(agySession("desktop-app", "gemini-4-helium"), func(st *session.SessionState) { st.TranscriptPath = "/ide/x" })),
		withPlan(change(agySession("closed", "gemini-4-helium"), func(st *session.SessionState) { st.PID = 0 })),
		change(agySession("subagent", "gemini-4-helium"), func(st *session.SessionState) { st.ParentSessionID = "gemini" }),
		change(agySession("other-agent", "gemini-4-helium"), func(st *session.SessionState) { st.Adapter = "gemini-cli" }),
		&session.SessionState{SessionID: "no-metrics", Adapter: "antigravity", PID: 4711, TranscriptPath: "/cli/x"}, nil)
	s.tick()
	want := []string{"claude" + thirdPartyWindows, "closed cleared", "desktop-app cleared", "display-name cleared",
		"gemini" + geminiWindows, "gemini-too" + geminiWindows, "gpt" + thirdPartyWindows, "no-model cleared", "unknown cleared"}
	if got := s.writes(t); !slices.Equal(got, want) {
		t.Errorf("the sweep wrote\n%q, want\n%q", got, want)
	}
	s.tick()
	s.expectRuns(t, "two ticks for four sessions", 1)
	if len(s.log.info) != 0 {
		t.Errorf("logged %q", s.log.info)
	}
}

// TestAntigravityUsageSweep_WithoutASessionAgyDoesNotRun: not for a closed
// conversation, one of the desktop app, or one whose model has no pool.
func TestAntigravityUsageSweep_WithoutASessionAgyDoesNotRun(t *testing.T) {
	closed, desktop := agySession("closed", "gemini-4-helium"), agySession("desktop-app", "gemini-4-helium")
	closed.PID, desktop.TranscriptPath = 0, "/ide/x"
	s := newAntigravitySweep(t, always(paidPlan(t)), closed, desktop, agySession("new", ""))
	s.tick()
	s.expectRuns(t, "no session that can show it", 0)
	if got := s.writes(t); len(got) != 0 {
		t.Errorf("the sweep wrote %q", got)
	}
}

// TestAntigravityUsageSweep_ReopeningDoesNotRunAgyAgain: the consent text says at
// most every 5 minutes, also when one conversation ends and another begins.
func TestAntigravityUsageSweep_ReopeningDoesNotRunAgyAgain(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	s := newAntigravitySweep(t, always(paidPlan(t)), st)
	s.tick()
	st.PID = 0
	s.clock = s.clock.Add(time.Minute)
	s.tick()
	st.PID = 4712
	s.clock = s.clock.Add(time.Minute)
	s.tick()
	s.expectRuns(t, "two minutes after the first run", 1)
	use(st)
	s.clock = s.clock.Add(pollFreshWindow)
	s.tick()
	s.expectRuns(t, "after the fresh window", 2)
}

// TestAntigravityUsageSweep_RevokeStopsAndClears: without the grant agy does not
// run, every session loses the reading, and the cached one is gone.
func TestAntigravityUsageSweep_RevokeStopsAndClears(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	s := newAntigravitySweep(t, always(paidPlan(t)), st)
	s.granted.Store(false)
	s.tick()
	s.expectRuns(t, "before the grant", 0)

	s.granted.Store(true)
	s.tick()
	if !s.deps.Poller.hasEntry(AntigravityUsageKey()) {
		t.Fatal("vacuity: the granted tick cached no reading")
	}
	s.writes(t)
	withPlan(st)
	s.granted.Store(false)
	s.tick()
	if got, want := s.writes(t), []string{"gemini cleared"}; !slices.Equal(got, want) {
		t.Errorf("after the revoke the sweep wrote %q, want %q", got, want)
	}
	if s.deps.Poller.hasEntry(AntigravityUsageKey()) {
		t.Error("the reading outlived the grant")
	}
	s.expectRuns(t, "after the revoke", 1)
}

// TestAntigravityUsageSweep_RevokeDuringTheRunShowsNothing, although the poller
// held an earlier reading to fall back on.
func TestAntigravityUsageSweep_RevokeDuringTheRunShowsNothing(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	var s *antigravitySweep
	s = newAntigravitySweep(t, func(n int) (string, error) {
		if n == 2 {
			s.granted.Store(false)
		}
		return paidPlan(t), nil
	}, st)
	s.tick()
	s.writes(t)
	use(st)
	s.clock = s.clock.Add(pollFreshWindow + time.Second)
	s.tick()
	s.expectRuns(t, "the second tick", 2)
	if got := s.writes(t); len(got) != 0 {
		t.Errorf("a reading was written after the revoke: %q", got)
	}
}

// TestAntigravityUsageSweep_AFailureIsNeverAReading: a run that fails and an answer
// without a window for the model show nothing, take an older reading away, and are
// logged once.
func TestAntigravityUsageSweep_AFailureIsNeverAReading(t *testing.T) {
	failed := func(int) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureProvider, Detail: "not signed in"}
	}
	for name, c := range map[string]struct {
		answer func(int) (string, error)
		logged string
	}{
		"a failed run":              {failed, "not signed in"},
		"no limit for these models": {always(geminiOnly), "Claude and GPT models: services: parsing"},
		"not even a shape":          {always("<html>"), "expected shape"},
	} {
		s := newAntigravitySweep(t, c.answer, agySession("new", "claude-opus-5-5"), withPlan(agySession("old", "claude-opus-5-5")))
		for range 3 {
			s.tick()
			if got, want := s.writes(t), []string{"old cleared"}; !slices.Equal(got, want) {
				t.Errorf("%s: the sweep wrote %q, want %q", name, got, want)
			}
		}
		if len(s.log.info) != 1 || !strings.Contains(s.log.info[0], c.logged) {
			t.Errorf("%s: logged %q, want one line with %q", name, s.log.info, c.logged)
		}
	}
}

// TestAntigravityUsageSweep_OnePoolsFailureLeavesTheOtherAlone: a plan without a
// limit for Claude still shows Gemini's, and says once what is missing. A new grant
// says it again.
func TestAntigravityUsageSweep_OnePoolsFailureLeavesTheOtherAlone(t *testing.T) {
	s := newAntigravitySweep(t, always(geminiOnly), agySession("claude", "claude-opus-5-5"), agySession("gemini", "gemini-4-helium"))
	for range 3 {
		s.tick()
	}
	if got, want := s.writes(t), []string{"gemini 10080:10%", "gemini 10080:10%", "gemini 10080:10%"}; !slices.Equal(got, want) {
		t.Errorf("the sweep wrote %q, want %q", got, want)
	}
	if len(s.log.info) != 1 {
		t.Errorf("logged %q, want one line", s.log.info)
	}
	s.grants++
	s.tick()
	s.tick()
	if len(s.log.info) != 2 {
		t.Errorf("after a new grant logged %q, want a second line", s.log.info)
	}
	s.expectRuns(t, "five ticks for two pools", 1)
}

// TestAntigravityUsageSweep_AStaleReadingSaysSo: after a success, a failed run keeps
// the reading at its own time, marked with the failure.
func TestAntigravityUsageSweep_AStaleReadingSaysSo(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	s := newAntigravitySweep(t, func(n int) (string, error) {
		if n > 1 {
			return "", &outbound.QuotaError{Reason: outbound.QuotaFailureTimeout}
		}
		return paidPlan(t), nil
	}, st)
	first := s.clock
	s.tick()
	use(st)
	s.clock = s.clock.Add(pollFreshWindow + time.Second)
	s.tick()
	writes := s.writer.snapshot()
	if len(writes) != 2 || writes[1].snap == nil {
		t.Fatalf("writes = %+v, want the reading twice", writes)
	}
	got := writes[1].snap
	if got.SampledAt != first.Unix() || got.RetrievalFailure != "timeout" || got.LastAttemptAt != s.clock.Unix() {
		t.Errorf("stale reading: sampled %d, failure %q, last attempt %d; want %d, timeout, %d",
			got.SampledAt, got.RetrievalFailure, got.LastAttemptAt, first.Unix(), s.clock.Unix())
	}
}

func TestAntigravityUsageSweep_ListFailureIsLoggedOnce(t *testing.T) {
	s := newAntigravitySweep(t, always(geminiOnly))
	s.deps.Sessions = listerFunc(func() ([]*session.SessionState, error) { return nil, errors.New("disk gone") })
	s.tick()
	s.tick()
	if len(s.log.errs) != 1 || !strings.Contains(s.log.errs[0], "disk gone") {
		t.Errorf("errors logged = %q, want the listing failure once", s.log.errs)
	}
}

// TestAntigravityUsageSweep_AnUnchangedReadingIsNotRewritten: a tick served from the
// cache costs no session write.
func TestAntigravityUsageSweep_AnUnchangedReadingIsNotRewritten(t *testing.T) {
	st := agySession("gemini", "gemini-4-helium")
	s := newAntigravitySweep(t, always(paidPlan(t)), st)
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

// TestAntigravityUsageSweep_RunStopsWithItsContext: the first tick is immediate, and
// a context that ends during a run of agy changes no session.
func TestAntigravityUsageSweep_RunStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newAntigravitySweep(t, func(int) (string, error) { cancel(); return "", context.Canceled },
		withPlan(agySession("gemini", "gemini-4-helium")))
	s.deps.Interval = time.Hour
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not stop within 30s of its context")
	}
	s.expectRuns(t, "the first tick", 1)
	if got := s.writes(t); len(got) != 0 {
		t.Errorf("a stopping daemon wrote %q", got)
	}
}
