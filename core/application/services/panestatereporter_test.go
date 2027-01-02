package services_test

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"

	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const stateSocket = "/cfg/herdr/herdr.sock"

// stateRig is a reporter with a clock of its own. What it writes is kept per
// pane; a socket in refusing answers with an error.
type stateRig struct {
	t        *testing.T
	repo     *mockRepo
	finished finishedSubagentList
	log      *mockLogger
	push     outbound.PushBroadcaster
	reporter *services.PaneStateReporter
	now      time.Time

	mu       sync.Mutex
	granted  bool
	refusing map[string]bool
	reports  []stateReport
}

type stateReport struct {
	socket, pane string
	tokens       map[string]string
	ttl          time.Duration
}

type finishedSubagentList []session.FinishedSubagent

func (l finishedSubagentList) Retain(session.FinishedSubagent) error { return nil }
func (l finishedSubagentList) PruneOrphans(func(string) bool) error  { return nil }
func (l finishedSubagentList) List() []session.FinishedSubagent      { return l }

func newStateRig(t *testing.T) *stateRig {
	r := &stateRig{t: t, repo: newMockRepo(), log: &mockLogger{}, push: services.NewPushService(), granted: true,
		now: time.Unix(1_800_000_000, 0), refusing: map[string]bool{}}
	r.build()
	return r
}

func (r *stateRig) build() {
	r.reporter = services.NewPaneStateReporter(services.PaneStateReporterDeps{
		Sessions: r.repo, FinishedSubagents: r.finished, Push: r.push, Log: r.log,
		Now:     func() time.Time { return r.now },
		Granted: func() bool { r.mu.Lock(); defer r.mu.Unlock(); return r.granted },
		Write: func(_ context.Context, socket, pane string, tokens map[string]string, ttl time.Duration) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.reports = append(r.reports, stateReport{socket, pane, tokens, ttl})
			if r.refusing[socket] {
				return errors.New("refused: internal_error")
			}
			return nil
		},
	})
}

func (r *stateRig) add(id, socket, pane string, change func(*session.SessionState)) {
	st := &session.SessionState{SessionID: id, Adapter: "claude-code", State: session.StateWorking, UpdatedAt: 7,
		Launcher: &session.Launcher{HerdrPaneID: pane, HerdrSocketPath: socket}}
	if change != nil {
		change(st)
	}
	r.repo.mu.Lock()
	defer r.repo.mu.Unlock()
	r.repo.states[id] = st
}

// look moves the clock on and returns the reports of one look. touched says that
// a session may have changed.
func (r *stateRig) look(after time.Duration, touched bool) []stateReport {
	r.now = r.now.Add(after)
	if touched {
		r.reporter.ObserveTransition("any", "", "", r.now)
	}
	r.mu.Lock()
	r.reports = nil
	r.mu.Unlock()
	r.reporter.RunOnce(context.Background())
	return r.reports
}

// only returns the tokens of the one report, without the removed ones.
func (r *stateRig) only(when string, reports []stateReport) map[string]string {
	r.t.Helper()
	if len(reports) != 1 {
		r.t.Fatalf("%s there are %d reports, want one: %v", when, len(reports), reports)
	}
	set := maps.Clone(reports[0].tokens)
	maps.DeleteFunc(set, func(_, value string) bool { return value == "" })
	return set
}

func (r *stateRig) wantTokens(when string, want map[string]string) {
	r.t.Helper()
	if got := r.only(when, r.look(time.Second, true)); !maps.Equal(got, want) {
		r.t.Errorf("%s the pane gets %v, want %v", when, got, want)
	}
}

// fullyCounted are metrics whose cost and tokens `usage` would print.
func fullyCounted() *session.SessionMetrics {
	return &session.SessionMetrics{
		CumInputTokens: 1000, CumOutputTokens: 200, CumCacheReadTokens: 30, CumCacheCreationTokens: 4,
		EstimatedCostUSD: 1.23456, PricingSource: "litellm",
		UsageCoverage: &session.UsageCoverage{TokenTypes: session.TokenTypes()},
	}
}

func TestPaneStateSaysOnlyWhatIsKnown(t *testing.T) {
	const from = 1_800_000_000 // the rig's clock
	window := func(used float64, resets int64, kind string) session.RateLimitWindow {
		return session.RateLimitWindow{UsedPercent: used, ResetsAt: resets, LimitKind: kind}
	}
	quota := func(windows ...session.RateLimitWindow) func(*session.SessionState) {
		return func(st *session.SessionState) {
			st.Metrics = &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{Windows: windows}}
		}
	}
	waitingSince := int64(from - 60)
	for name, tc := range map[string]struct {
		change func(*session.SessionState)
		want   map[string]string
	}{
		"no metrics": {nil, map[string]string{}},
		"everything counted": {func(st *session.SessionState) { st.Metrics = fullyCounted() },
			map[string]string{"irr_cost_usd": "1.2346", "irr_tokens": "1234"}},
		"a model without a price": {func(st *session.SessionState) {
			st.Metrics = fullyCounted()
			st.Metrics.UnpricedModels = []string{"new"}
		}, map[string]string{"irr_tokens": "1234"}},
		"one token type not counted": {func(st *session.SessionState) {
			st.Metrics = fullyCounted()
			st.Metrics.UsageCoverage.TokenTypes = session.TokenTypes()[:3]
		}, map[string]string{}},
		"a cost of unknown origin": {func(st *session.SessionState) {
			st.Metrics = &session.SessionMetrics{EstimatedCostUSD: 3}
		}, map[string]string{}},
		"nothing counted yet": {func(st *session.SessionState) {
			st.Metrics = &session.SessionMetrics{UsageCoverage: &session.UsageCoverage{TokenTypes: session.TokenTypes()}}
		}, map[string]string{"irr_cost_usd": "0", "irr_tokens": "0"}},
		"the window used the most": {quota(window(40, from+300, ""), window(81.26, from+900, session.LimitKindAllowance)),
			map[string]string{"irr_quota": "81.3", "irr_quota_reset": "2027-01-15T08:15:00Z"}},
		"a window that started over": {quota(window(40, 0, ""), window(95, from, "")), map[string]string{"irr_quota": "40"}},
		"a limit that is no plan":    {quota(window(95, from+300, session.LimitKindThroughput)), map[string]string{}},
		"waiting since before the start of the daemon": {func(st *session.SessionState) {
			st.State, st.WaitingStartTime = session.StateWaiting, &waitingSince
		}, map[string]string{"irr_state": "waiting", "irr_since": "2027-01-15T07:59:00Z"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStateRig(t)
			r.add("s", stateSocket, "w1:p1", tc.change)
			if tc.want["irr_state"] == "" {
				tc.want["irr_state"] = "working"
			}
			reports := r.look(0, true)
			if got := r.only("at first", reports); !maps.Equal(got, tc.want) {
				t.Errorf("the pane gets %v, want %v", got, tc.want)
			}
			if len(reports[0].tokens) != 7 || reports[0].ttl != services.PaneStateTTL {
				t.Errorf("the report is %v, want all seven tokens for %s", reports[0], services.PaneStateTTL)
			}
		})
	}
}

// TestPaneStateCountsNoSubagentTwice: a parent whose adapter has not said that
// its counts exclude its subagents shows neither cost nor tokens, as `usage`
// does, whether the subagent still runs or not.
func TestPaneStateCountsNoSubagentTwice(t *testing.T) {
	bare := map[string]string{"irr_state": "working"}
	full := map[string]string{"irr_state": "working", "irr_cost_usd": "1.2346", "irr_tokens": "1234"}
	counted := func(excludes bool) func(*session.SessionState) {
		return func(st *session.SessionState) {
			st.Metrics = fullyCounted()
			st.Metrics.UsageCoverage.ExcludesSubagents = excludes
		}
	}
	child := func(st *session.SessionState) { st.ParentSessionID, st.UpdatedAt = "parent", 9 }

	r := newStateRig(t)
	r.add("parent", stateSocket, "w1:p1", counted(false))
	r.wantTokens("without a subagent", full)
	r.add("child", stateSocket, "w1:p1", child)
	r.wantTokens("with a subagent", bare)
	r.add("parent", stateSocket, "w1:p1", counted(true))
	r.wantTokens("with a subagent that is not in its counts", full)

	r = newStateRig(t)
	r.finished = finishedSubagentList{{ParentSessionID: "parent"}}
	r.build()
	r.add("parent", stateSocket, "w1:p1", counted(false))
	r.wantTokens("with a subagent that is gone", bare)
}

// TestPaneStateReasonIsFromAList: a class an adapter takes from the agent is free
// text, so it is never passed on.
func TestPaneStateReasonIsFromAList(t *testing.T) {
	r := newStateRig(t)
	at := time.Unix(1_799_999_990, 0)
	const since = "2027-01-15T07:59:50Z"
	waiting := func(rule string) map[string]string {
		r.add("s", stateSocket, "w1:p1", func(st *session.SessionState) { st.State = session.StateWaiting })
		r.reporter.ObserveTransition("s", session.StateWaiting, rule, at)
		return r.only(rule, r.look(time.Hour, true))
	}
	for rule, reason := range map[string]string{
		"permission_prompt": "permission_prompt", "transcript_permission_prompt": "permission_prompt",
		"user_blocking_tool": "user_blocking_tool", "open_tool_stalled": "open_tool_stalled",
		"idle_prompt": "question", "agent_done": "question",
	} {
		if got := waiting(rule); !maps.Equal(got, map[string]string{"irr_state": "waiting", "irr_since": since, "irr_reason": reason}) {
			t.Errorf("rule %s: the pane gets %v, want the reason %s", rule, got, reason)
		}
	}
	if got := waiting("a rule of tomorrow"); got["irr_reason"] != "" {
		t.Errorf("an unknown rule gives the reason %q", got["irr_reason"])
	}
	for class, reason := range map[string]string{
		"provider": "provider", "rate_limit": "rate_limit", "": "other", "xyzzy of the agent": "other",
		// Claude Code's own words for what other adapters already name.
		"rate_limit_error": "rate_limit", "authentication_failed": "auth", "server_error": "provider",
		"terminal_failed": "terminal_failed", "unsupported_transcript_version": "unsupported_transcript_version",
		"malformed_retry_record": "malformed_retry_record",
	} {
		r.add("s", stateSocket, "w1:p1", func(st *session.SessionState) {
			st.State, st.Metrics = session.StateError, &session.SessionMetrics{SessionError: &session.SessionError{Class: class, Message: "xyzzy"}}
		})
		if got := r.only(class, r.look(time.Hour, true)); !maps.Equal(got, map[string]string{"irr_state": "error", "irr_reason": reason}) {
			t.Errorf("class %q: the pane gets %v, want the reason %s and no time of another state", class, got, reason)
		}
	}
}

// TestPaneStateIsRenewedInTime: a token must not end while its session goes on,
// and a pane whose tokens did not change is left alone in between.
func TestPaneStateIsRenewedInTime(t *testing.T) {
	r := newStateRig(t)
	r.add("s", stateSocket, "w1:p1", nil)
	r.add("other", "/cfg/herdr/sessions/two/herdr.sock", "w1:p1", nil)
	r.add("no pane", "", "", nil)
	if got := len(r.look(0, true)); got != 2 {
		t.Fatalf("%d reports at first, want one for each pane", got)
	}
	var sent []time.Duration
	for at := time.Second; at <= 2*services.PaneStateTTL; at += time.Second {
		if len(r.look(time.Second, true)) > 0 {
			sent = append(sent, at)
		}
	}
	last := time.Duration(0)
	for _, at := range append(sent, 2*services.PaneStateTTL) {
		if at-last > services.PaneStateTTL/2 {
			t.Errorf("nothing was sent between %s and %s, so one lost report ends a token after %s", last, at, services.PaneStateTTL)
		}
		last = at
	}
	if len(sent) > 6 {
		t.Errorf("unchanged tokens were sent %d times in two minutes: %v", len(sent), sent)
	}
}

// TestPaneStateIsOfTheSessionUsagePutsFirst, and goes when the last one does.
func TestPaneStateIsOfTheSessionUsagePutsFirst(t *testing.T) {
	r := newStateRig(t)
	r.add("old", stateSocket, "w1:p1", func(st *session.SessionState) { st.State, st.UpdatedAt = session.StateReady, 8 })
	r.add("new", stateSocket, "w1:p1", func(st *session.SessionState) { st.State, st.UpdatedAt = session.StateError, 9 })
	r.add("newest is a subagent", stateSocket, "w1:p1", func(st *session.SessionState) { st.ParentSessionID, st.UpdatedAt = "new", 10 })
	r.wantTokens("with three sessions", map[string]string{"irr_state": "error", "irr_reason": "other"})

	_ = r.repo.Delete("new")
	_ = r.repo.Delete("newest is a subagent")
	r.wantTokens("with one left", map[string]string{"irr_state": "ready"})
	_ = r.repo.Delete("old")
	r.wantTokens("with none left", map[string]string{})
	if got := r.look(time.Hour, true); len(got) != 0 {
		t.Errorf("an empty pane gets %v", got)
	}
}

// TestPaneStateLeavesAPaneThatRefusesAlone until the next renewal, and says so
// once. The other server is not held up.
func TestPaneStateLeavesAPaneThatRefusesAlone(t *testing.T) {
	r := newStateRig(t)
	r.refusing[stateSocket] = true
	r.add("s", stateSocket, "w1:p1", nil)
	flip := func() {
		r.repo.mu.Lock()
		defer r.repo.mu.Unlock()
		st := r.repo.states["s"]
		st.State = map[string]string{session.StateWorking: session.StateReady, session.StateReady: session.StateWorking}[st.State]
	}
	asked := 0
	for range 60 {
		asked += len(r.look(time.Second, true))
		flip()
	}
	if asked != 3 {
		t.Errorf("a pane that refuses was asked %d times in a minute, want one in 20 s", asked)
	}
	if n := len(r.log.errors); n != 1 {
		t.Errorf("the log has %d lines about it, want one", n)
	}
	delete(r.refusing, stateSocket)
	if got := r.only("once it accepts", r.look(20*time.Second, true)); got["irr_state"] == "" {
		t.Errorf("the pane gets %v", got)
	}
}

// TestPaneStateNeedsThePermission: no report before it, one that removes all
// tokens when it ends, and none after that.
func TestPaneStateNeedsThePermission(t *testing.T) {
	r := newStateRig(t)
	r.granted = false
	r.add("s", stateSocket, "w1:p1", nil)
	if got := r.look(0, true); len(got) != 0 {
		t.Fatalf("without the permission herdr gets %v", got)
	}
	r.granted = true
	if got := r.only("with it", r.look(time.Second, false)); got["irr_state"] != "working" {
		t.Errorf("the pane gets %v", got)
	}
	r.granted = false
	if got := r.only("when it ends", r.look(time.Second, false)); len(got) != 0 {
		t.Errorf("the pane keeps %v", got)
	}
	if got := r.look(time.Hour, true); len(got) != 0 {
		t.Errorf("after that herdr gets %v", got)
	}
}

// TestPaneStateRunFollowsPushesAndStops: a pushed change is enough for a report,
// and a stop removes the tokens, in a bounded time even if a server is silent.
func TestPaneStateRunFollowsPushesAndStops(t *testing.T) {
	repo, push := newMockRepo(), services.NewPushService()
	var mu sync.Mutex
	onPane := map[string]string{} // socket -> state
	silent := false
	reporter := services.NewPaneStateReporter(services.PaneStateReporterDeps{
		Sessions: repo, Push: push, Log: &mockLogger{}, Now: time.Now, Granted: func() bool { return true },
		Write: func(ctx context.Context, socket, _ string, tokens map[string]string, _ time.Duration) error {
			mu.Lock()
			hang := ctx.Err() != nil || silent && socket == "/silent"
			if !hang {
				onPane[socket] = tokens["irr_state"]
			}
			mu.Unlock()
			if hang {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
	})
	set := func(state string) {
		for _, socket := range []string{"/silent", "/one"} {
			st := &session.SessionState{SessionID: socket, State: state,
				Launcher: &session.Launcher{HerdrPaneID: "w1:p1", HerdrSocketPath: socket}}
			_ = repo.Save(st)
			push.Broadcast(outbound.PushMessage{Type: outbound.PushTypeUpdated, Session: st})
		}
	}
	wait := func(state string) {
		t.Helper()
		if !pollUntil(5*time.Second, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return onPane["/one"] == state && onPane["/silent"] == state
		}) {
			t.Fatalf("the panes do not show %s", state)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { reporter.Run(ctx); close(done) }()
	set(session.StateWorking)
	wait(session.StateWorking)
	set(session.StateReady)
	wait(session.StateReady)

	mu.Lock()
	silent = true
	mu.Unlock()
	began := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reporter did not stop")
	}
	t.Logf("stopped after %s", time.Since(began))
	if mu.Lock(); onPane["/one"] != "" {
		t.Errorf("after the stop the pane of the other server shows %q", onPane["/one"])
	}
	mu.Unlock()
}
