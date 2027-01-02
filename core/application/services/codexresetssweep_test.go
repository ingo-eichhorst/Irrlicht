package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// Issue #2380: the open limit resets of a Codex subscription.

// resetsSweep drives a CodexResetsSweeper by hand, on a clock of its own. Its
// sessions are in homes that are logged in as logins says.
type resetsSweep struct {
	*CodexResetsSweeper
	t        *testing.T
	sessions staticSessions
	logins   homeLogins
	log      *sweepLogger
	granted  atomic.Bool
	grants   int64
	clock    time.Time

	mu   sync.Mutex
	runs []string // "<home> <account>", one for each run of codex
	// answer is what codex says, by account. n counts the runs.
	answer func(ctx context.Context, account string, n int) (string, error)
}

// homeLogins is the account each home is logged in to, by the first folder of the
// transcript path.
type homeLogins map[string]string

func (l homeLogins) ReadHomeAccount(st *session.SessionState) (outbound.HomeAccountObservation, bool) {
	home := strings.Split(st.TranscriptPath, "/")[1]
	ref, ok := l[home]
	return outbound.HomeAccountObservation{Home: "/" + home + "/auth.json", Ref: ref}, ok
}
func (homeLogins) TranscriptStart(*session.SessionState) int64 { return 0 }
func (homeLogins) Provider() string                            { return session.ProviderOpenAI }

func newResetsSweep(t *testing.T, sessions ...*session.SessionState) *resetsSweep {
	t.Helper()
	s := &resetsSweep{t: t, sessions: sessions, logins: homeLogins{"home": "one", "other": "two"}, log: &sweepLogger{},
		grants: 1, clock: time.Unix(1_900_000_000, 0)}
	s.answer = func(context.Context, string, int) (string, error) { return resetsBody(2), nil }
	s.granted.Store(true)
	now := func() time.Time { return s.clock }
	poller := NewAccountPoller()
	poller.now = now
	resets := NewAccountLimitResets(s.granted.Load)
	resets.now = now
	s.CodexResetsSweeper = NewCodexResetsSweeper(CodexResetsSweeperDeps{
		Sessions: s.sessions, Writer: s, Poller: poller, Logins: s.logins, Program: s.program, Resets: resets,
		Granted: s.granted.Load, Grants: func() int64 { return s.grants }, Adapter: "codex", Log: s.log, Interval: time.Minute,
	})
	return s
}

// RefreshLimitResets is the detector's, on the session itself.
func (s *resetsSweep) RefreshLimitResets(id string) bool {
	for _, st := range s.sessions {
		if st.SessionID == id {
			return s.deps.Resets.Stamp(st)
		}
	}
	s.t.Errorf("the sweep refreshed %s, which is not listed", id)
	return false
}

func (s *resetsSweep) program(home, account string) outbound.AccountQuotaTransport {
	return transportFunc(func(ctx context.Context) (outbound.AccountQuotaResponse, error) {
		s.mu.Lock()
		s.runs = append(s.runs, home+" "+account)
		n := len(s.runs)
		s.mu.Unlock()
		body, err := s.answer(ctx, account, n)
		if err != nil {
			return outbound.AccountQuotaResponse{}, err
		}
		return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(body)}, nil
	})
}

type transportFunc func(context.Context) (outbound.AccountQuotaResponse, error)

func (f transportFunc) Fetch(ctx context.Context, _ outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	return f(ctx)
}

func (s *resetsSweep) tick() { s.RunOnce(context.Background()) }

// wait lets d pass, with a tick at the end of each minute.
func (s *resetsSweep) wait(d time.Duration) {
	for end := s.clock.Add(d); s.clock.Before(end); {
		s.clock = s.clock.Add(time.Minute)
		s.tick()
	}
}

// expect compares the runs so far and what each session shows: its count, and the
// number of resets it lists, or "-" when nothing is known.
func (s *resetsSweep) expect(when string, runs int, shown ...string) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.runs) != runs {
		s.t.Errorf("%s: codex ran %d times, want %d: %q", when, len(s.runs), runs, s.runs)
	}
	for i, st := range s.sessions {
		got := "-"
		if r := st.Metrics.RateLimit.Resets; r != nil {
			got = fmt.Sprintf("%d/%d", r.Available, len(r.List))
		}
		if i < len(shown) && got != shown[i] {
			s.t.Errorf("%s: %s shows %s, want %s", when, st.SessionID, got, shown[i])
		}
	}
}

// resetsBody is a kept answer with count resets open, whose listed ones expire at the
// given times.
func resetsBody(count int, expires ...int64) string {
	list := "null"
	if len(expires) > 0 {
		var entries []string
		for _, at := range expires {
			entries = append(entries, fmt.Sprintf(`{"status":"available","title":"Full reset","expiresAt":%d}`, at))
		}
		list = "[" + strings.Join(entries, ",") + "]"
	}
	return fmt.Sprintf(`{"rateLimitResetCredits":{"availableCount":%d,"credits":%s}}`, count, list)
}

// codexSession is a Codex session in home whose reading is confirmed for account.
func codexSession(id, home, account string) *session.SessionState {
	return &session.SessionState{SessionID: id, Adapter: "codex", TranscriptPath: "/" + home + "/sessions/" + id + ".jsonl",
		Metrics: &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{Provider: session.ProviderOpenAI, ConfirmedAccountRef: account,
			Windows: []session.RateLimitWindow{{UsedPercent: 42}}}}}
}

func TestCodexResetsSweep_NothingRunsWithoutTheGrant(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.granted.Store(false)
	s.wait(24 * time.Hour)
	s.expect("a day without the grant", 0, "-")
	s.granted.Store(true)
	s.tick()
	s.expect("granted", 1, "2/0")
}

// TestCodexResetsSweep_HowOftenCodexRuns: once at the start, at most once an hour while
// the account is in use, and otherwise every 12 hours.
func TestCodexResetsSweep_HowOftenCodexRuns(t *testing.T) {
	idle, used := codexSession("idle", "home", "one"), codexSession("used", "home", "one")
	s := newResetsSweep(t, idle, used)
	s.tick()
	s.expect("the first tick: one run for two sessions of an account", 1, "2/0", "2/0")
	s.wait(12*time.Hour - time.Minute)
	s.expect("a minute less than 12 idle hours", 1, "2/0")
	s.wait(time.Minute)
	s.expect("12 idle hours", 2)

	for range 5 {
		use(used)
		s.wait(time.Minute)
	}
	s.expect("use within an hour of the last run", 2)
	s.wait(time.Hour)
	s.expect("use that ended 50 minutes before the hour was over", 2)
	use(used)
	s.wait(time.Minute)
	s.expect("use more than an hour after the last run", 3)
	for range 120 {
		use(used)
		s.wait(time.Minute)
	}
	s.expect("two hours of use", 5)
}

// TestCodexResetsSweep_AFailureIsNoReasonToRunMoreOften, and is logged once.
func TestCodexResetsSweep_AFailureIsNoReasonToRunMoreOften(t *testing.T) {
	st := codexSession("a", "home", "one")
	s := newResetsSweep(t, st)
	s.answer = func(context.Context, string, int) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureTimeout}
	}
	s.tick()
	for range 59 {
		use(st)
		s.wait(time.Minute)
	}
	s.expect("59 minutes of use after a failure", 1, "-")
	use(st)
	s.wait(time.Minute)
	s.expect("an hour after it", 2, "-")
	if len(s.log.info) != 1 || !strings.Contains(s.log.info[0], "no current limit resets for a Codex account") || strings.Contains(s.log.info[0], "one") {
		t.Errorf("log = %q, want the failure once and without the account", s.log.info)
	}
	s.grants++
	s.tick()
	if len(s.log.info) != 2 {
		t.Errorf("log after another grant = %q, want the failure again", s.log.info)
	}
}

// TestCodexResetsSweep_AGoodAnswerLastsADay: failures after it do not take it away
// before, and never show a 0.
func TestCodexResetsSweep_AGoodAnswerLastsADay(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.answer = func(_ context.Context, _ string, n int) (string, error) {
		if n > 1 {
			return "", &outbound.QuotaError{Reason: outbound.QuotaFailureProvider}
		}
		return resetsBody(2), nil
	}
	s.tick()
	s.wait(24*time.Hour - time.Minute)
	s.expect("a minute less than a day of failures", 2, "2/0")
	s.wait(time.Minute)
	s.expect("a day of failures", 3, "-")
}

// TestCodexResetsSweep_AnExpiredResetGoesWithoutAnAnswer.
func TestCodexResetsSweep_AnExpiredResetGoesWithoutAnAnswer(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.answer = func(context.Context, string, int) (string, error) {
		return resetsBody(3, s.clock.Add(time.Hour).Unix(), s.clock.Add(48*time.Hour).Unix()), nil
	}
	s.tick()
	s.wait(59 * time.Minute)
	s.expect("a minute before the first expires", 1, "3/2")
	s.wait(time.Minute)
	s.expect("when it expires", 1, "2/1")
}

// TestCodexResetsSweep_AccountsNeverMix: each is asked for in its own home, and every
// session shows its own account's.
func TestCodexResetsSweep_AccountsNeverMix(t *testing.T) {
	unconfirmed, child, wrapper, other := codexSession("unconfirmed", "home", ""), codexSession("child", "home", "one"), codexSession("wrapper", "pi", "two"), codexSession("other provider", "home", "one")
	child.ParentSessionID, wrapper.Adapter, other.Metrics.RateLimit.Provider = "a", "pi", session.ProviderAnthropic
	s := newResetsSweep(t, codexSession("a", "home", "one"), codexSession("b", "other", "two"), unconfirmed, child, wrapper, other)
	s.answer = func(_ context.Context, account string, _ int) (string, error) {
		return resetsBody(map[string]int{"one": 1, "two": 2}[account]), nil
	}
	s.tick()
	s.expect("two accounts", 2, "1/0", "2/0", "-", "1/0", "2/0", "-")
	for _, run := range s.runs {
		if run != "/home/auth.json one" && run != "/other/auth.json two" {
			t.Errorf("codex was asked about the wrong account: %s", run)
		}
	}
}

// TestCodexResetsSweep_AHomeWithAnotherLoginIsNotAsked: a home that was switched
// cannot answer for the old account, and one that is not signed in with ChatGPT must
// not see codex at all. What is known of the old account stays for its day.
func TestCodexResetsSweep_AHomeWithAnotherLoginIsNotAsked(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.tick()
	for login, wait := range map[string]time.Duration{"three": 12 * time.Hour, "": 11 * time.Hour} {
		s.logins["home"] = login
		s.wait(wait)
		s.expect("logged in as "+login, 1, "2/0")
	}
	delete(s.logins, "home")
	s.wait(time.Hour)
	s.expect("a day later, with no readable login", 1, "-")
}

// TestCodexResetsSweep_OnlyACodexSessionStartsCodex: a wrapper's home has no login of
// Codex's, and a session without a reading names no account.
func TestCodexResetsSweep_OnlyACodexSessionStartsCodex(t *testing.T) {
	pi, fresh := codexSession("pi", "home", "one"), codexSession("fresh", "home", "one")
	pi.Adapter, fresh.Metrics.RateLimit = "pi", nil
	s := newResetsSweep(t, pi)
	s.deps.Sessions = staticSessions{pi, fresh, nil, {SessionID: "no metrics", Adapter: "codex"}}
	s.tick()
	s.expect("no Codex session with a reading", 0, "-")
}

func TestCodexResetsSweep_RevokeRemovesAndForgets(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.tick()
	s.expect("granted", 1, "2/0")
	s.granted.Store(false)
	s.deps.Poller.Revoke(session.ProviderOpenAI)
	s.tick()
	s.expect("revoked", 1, "-")
	// Even the answer that was known is asked for anew.
	s.granted.Store(true)
	s.answer = func(context.Context, string, int) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureProvider}
	}
	s.tick()
	s.expect("granted again", 2, "-")
}

// TestCodexResetsSweep_ANewGrantStartsAnew, also when no tick saw the revoke before it.
func TestCodexResetsSweep_ANewGrantStartsAnew(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.tick()
	s.expect("granted", 1, "2/0")
	s.deps.Poller.Revoke(session.ProviderOpenAI)
	s.grants++
	s.answer = func(context.Context, string, int) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureProvider}
	}
	s.tick()
	s.expect("revoked and granted within a minute", 2, "-")
}

// TestCodexResetsSweep_RevokeDuringTheRun ends it and shows nothing of it.
func TestCodexResetsSweep_RevokeDuringTheRun(t *testing.T) {
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	started := make(chan struct{})
	s.answer = func(ctx context.Context, _ string, _ int) (string, error) {
		close(started)
		<-ctx.Done()
		return resetsBody(2), nil // a run that had its answer when it was ended
	}
	done := make(chan struct{})
	go func() { s.tick(); close(done) }()
	<-started
	s.granted.Store(false)
	s.deps.Poller.Revoke(session.ProviderOpenAI)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep still waited for codex 30s after the revoke")
	}
	s.expect("revoked during the run", 1, "-")
	if len(s.log.info) != 0 {
		t.Errorf("a revoke was logged as a failure: %q", s.log.info)
	}
}

// TestCodexResetsSweep_RunStopsWithItsContext: the first tick is immediate, and a
// daemon that stops during a run changes no session and logs no failure.
func TestCodexResetsSweep_RunStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newResetsSweep(t, codexSession("a", "home", "one"))
	s.answer = func(context.Context, string, int) (string, error) { cancel(); return "", context.Canceled }
	s.deps.Interval = time.Hour
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not stop within 30s of its context")
	}
	s.expect("stopped", 1, "-")
	if len(s.log.info) != 1 || s.log.info[0] != CodexResetsSweepStartedMessage {
		t.Errorf("log = %q, want the start alone", s.log.info)
	}
}

func TestCodexResetsSweep_ListFailureIsLoggedOnce(t *testing.T) {
	s := newResetsSweep(t)
	s.deps.Sessions = listerFunc(func() ([]*session.SessionState, error) { return nil, errors.New("disk on fire") })
	s.tick()
	s.tick()
	if len(s.log.errs) != 1 || !strings.Contains(s.log.errs[0], "disk on fire") {
		t.Errorf("errors = %q, want one", s.log.errs)
	}
}

// TestAccountLimitResets_SurviveEveryTranscriptPass: each builds the reading anew, from
// a transcript that does not know the resets, and the account's are put back on a copy.
func TestAccountLimitResets_SurviveEveryTranscriptPass(t *testing.T) {
	built := &session.RateLimitSnapshot{Provider: session.ProviderOpenAI, ConfirmedAccountRef: "one"}
	e := newMetadataEnricher(&enricherGit{rootAnswered: true}, sameReading{snap: built})
	e.resets = NewAccountLimitResets(func() bool { return true })
	e.resets.Learn(AccountKey{Provider: session.ProviderOpenAI, AccountID: "one"}, session.LimitResets{Available: 2, SampledAt: time.Now().Unix()})
	for name, pass := range map[string]func(*session.SessionState){
		"EnrichNewSession": func(st *session.SessionState) {
			e.EnrichNewSession(st, agent.Event{SessionID: st.SessionID, TranscriptPath: "/t.jsonl"})
		},
		"RefreshOnActivity": func(st *session.SessionState) { e.RefreshOnActivity(st, "/t.jsonl") },
		"RefreshMetrics":    e.RefreshMetrics,
	} {
		st := &session.SessionState{SessionID: "s1", Adapter: "codex", TranscriptPath: "/t.jsonl"}
		pass(st)
		if st.Metrics == nil || st.Metrics.RateLimit == nil || st.Metrics.RateLimit.Resets == nil || st.Metrics.RateLimit.Resets.Available != 2 {
			t.Errorf("after %s: %+v, want 2 resets", name, st.Metrics)
		}
		if built.Resets != nil {
			t.Fatalf("%s wrote into the collector's own reading", name)
		}
	}
}

type sameReading struct {
	outbound.MetricsCollector
	snap *session.RateLimitSnapshot
}

func (m sameReading) ComputeMetrics(_, _ string) (*session.SessionMetrics, error) {
	return &session.SessionMetrics{RateLimit: m.snap}, nil
}

// TestAccountLimitResets_NilIsNone: a detector without the store shows none, and
// neither does one that nobody granted.
func TestAccountLimitResets_NilIsNone(t *testing.T) {
	st := codexSession("a", "home", "one")
	var none *AccountLimitResets
	if none.Stamp(st) {
		t.Error("a nil store changed a reading")
	}
	never := NewAccountLimitResets(nil)
	never.Learn(AccountKey{Provider: session.ProviderOpenAI, AccountID: "one"}, session.LimitResets{Available: 2, SampledAt: time.Now().Unix()})
	if never.Stamp(st) || st.Metrics.RateLimit.Resets != nil {
		t.Error("resets are shown without a grant")
	}
}
