package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// Issue #2410: the weekly limits that a Claude plan has for single models.

const (
	fableID = "claude-fable-5-2"
	opusID  = "claude-opus-5-6"
)

// homeLogins says which account each session's folder is signed in to. The folder of
// account A is called /home/A.
type homeLogins map[string]string // session id -> account

func (l homeLogins) ReadHomeAccount(s *session.SessionState) (outbound.HomeAccountObservation, bool) {
	account, ok := l[s.SessionID]
	return outbound.HomeAccountObservation{Home: "/home/" + account, Ref: account}, ok
}
func (homeLogins) TranscriptStart(*session.SessionState) int64 { return 0 }
func (homeLogins) Provider() string                            { return session.ProviderAnthropic }

// keptSessions holds the sessions and takes the sweep's writes as the detector does.
type keptSessions struct {
	all    []*session.SessionState
	writes int
	err    error
	now    func() time.Time
}

func (k *keptSessions) ListAll() ([]*session.SessionState, error) { return k.all, k.err }

func (k *keptSessions) SetModelLimits(id string, limits []session.ModelLimit) bool {
	for _, st := range k.all {
		if st != nil && st.SessionID == id {
			k.writes++
			st.Metrics.ModelLimits = session.ModelLimitsOf(limits, st.Metrics.ModelName, k.now())
		}
	}
	return true
}

// claudeSweep drives a ClaudeModelLimitsSweeper by hand, on a clock of its own.
type claudeSweep struct {
	*ClaudeModelLimitsSweeper
	sessions *keptSessions
	logins   homeLogins
	log      *sweepLogger
	granted  bool
	grants   int64
	clock    time.Time
	runs     []string // the identity file of each run of claude
	answer   func(home string) (string, error)
}

func newClaudeSweep(t *testing.T, sessions ...*session.SessionState) *claudeSweep {
	t.Helper()
	s := &claudeSweep{sessions: &keptSessions{all: sessions}, logins: homeLogins{}, log: &sweepLogger{},
		granted: true, grants: 1, clock: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)}
	now := func() time.Time { return s.clock }
	s.sessions.now = now
	for _, st := range sessions {
		if r := st.Metrics.RateLimit; r != nil && r.ConfirmedAccountRef != "" {
			s.logins[st.SessionID] = r.ConfirmedAccountRef
		}
	}
	s.answer = func(string) (string, error) { return limitsAnswer(s.clock, "Fable", 7), nil }
	poller := NewAccountPoller()
	poller.now = now
	s.ClaudeModelLimitsSweeper = NewClaudeModelLimitsSweeper(ClaudeModelLimitsSweeperDeps{
		Sessions: s.sessions, Writer: s.sessions, Poller: poller, Logins: s.logins,
		Program: func(home string) outbound.AccountQuotaTransport {
			return &fakeTransport{fn: func(_ int, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
				if !req.Credential.IsZero() {
					t.Error("the run of claude got a credential")
				}
				s.runs = append(s.runs, home)
				body, err := s.answer(home)
				if err != nil {
					return outbound.AccountQuotaResponse{}, err
				}
				return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(body)}, nil
			}}
		},
		Granted: func() bool { return s.granted }, Grants: func() int64 { return s.grants },
		Adapter: "claude-code", Log: s.log, Interval: time.Minute,
	})
	return s
}

// limitsAnswer is what the reader keeps of an answer: one model's limit, which is
// reset five days after now.
func limitsAnswer(now time.Time, model string, percent float64) string {
	return fmt.Sprintf(`{"limits":[{"name":%q,"percent":%v,"resets_at":%q}]}`, model, percent, now.Add(5*24*time.Hour).Format(time.RFC3339))
}

// claudeSession is a live session of account on model. The status line gave it a
// reading of the plan and the binder the account, unless account is "".
func claudeSession(id, model, account string) *session.SessionState {
	return &session.SessionState{SessionID: id, Adapter: "claude-code", EventCount: 1, Metrics: &session.SessionMetrics{
		ModelName: model, RateLimit: &session.RateLimitSnapshot{Provider: session.ProviderAnthropic,
			AttributionQuality: session.AttributionQualityConfirmed, ConfirmedAccountRef: account},
	}}
}

func (s *claudeSweep) tick() { s.RunOnce(context.Background()) }

// wait lets minutes pass, with the sweep's tick at the end of each, also after a run
// that took a while.
func (s *claudeSweep) wait(minutes int) {
	for range minutes {
		s.clock = s.clock.Truncate(time.Minute).Add(time.Minute)
		s.tick()
	}
}

// turn is a turn in each of sessions, and the tick after it.
func (s *claudeSweep) turn(sessions ...*session.SessionState) {
	for _, st := range sessions {
		use(st)
	}
	s.wait(1)
}

func (s *claudeSweep) expectRuns(t *testing.T, when string, want int) {
	t.Helper()
	if len(s.runs) != want {
		t.Fatalf("after %s claude ran %d times, want %d", when, len(s.runs), want)
	}
}

// shows is what st shows, such as "Fable 7%".
func shows(st *session.SessionState) string {
	var all []string
	for _, l := range st.Metrics.ModelLimits {
		all = append(all, fmt.Sprintf("%s %v%%", l.Name, l.UsedPercent))
	}
	return strings.Join(all, ", ")
}

func expectShown(t *testing.T, when string, want map[*session.SessionState]string) {
	t.Helper()
	for st, limits := range want {
		if got := shows(st); got != limits {
			t.Errorf("%s: session %s shows %q, want %q", when, st.SessionID, got, limits)
		}
	}
}

// TestClaudeModelLimits_ALimitIsOnTheSessionsOfItsModel, and the general limits stay
// what the status line gave.
func TestClaudeModelLimits_ALimitIsOnTheSessionsOfItsModel(t *testing.T) {
	fable, opus := claudeSession("fable", fableID, "A"), claudeSession("opus", opusID, "A")
	windows := []session.RateLimitWindow{{UsedPercent: 31, WindowMinutes: 300}, {UsedPercent: 20, WindowMinutes: 10080}}
	fable.Metrics.RateLimit.Windows = slices.Clone(windows)
	s := newClaudeSweep(t, fable, opus)
	s.tick()
	s.turn(opus)
	s.expectRuns(t, "a turn of one session of the account", 1)
	expectShown(t, "after it", map[*session.SessionState]string{fable: "Fable 7%", opus: ""})
	if l := fable.Metrics.ModelLimits[0]; l.WindowMinutes != 10080 || l.SampledAt != s.clock.Unix() || l.ResetsAt != s.clock.Add(5*24*time.Hour).Unix() {
		t.Errorf("limit = %+v", l)
	}
	if !slices.Equal(fable.Metrics.RateLimit.Windows, windows) {
		t.Errorf("the plan's windows became %+v", fable.Metrics.RateLimit.Windows)
	}
	writes := s.sessions.writes
	s.wait(3)
	if s.sessions.writes != writes {
		t.Error("the sweep wrote a session that already shows its limit")
	}

	fable.Metrics.ModelName, opus.Metrics.ModelName = opusID, fableID
	s.wait(1)
	expectShown(t, "after both changed the model", map[*session.SessionState]string{fable: "", opus: "Fable 7%"})
}

// TestClaudeModelLimits_TheSameAnswerIsNoChange: a write goes to every client, so the
// same figures are not written again after each run. They still do not get too old.
func TestClaudeModelLimits_TheSameAnswerIsNoChange(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	same := limitsAnswer(s.clock, "Fable", 7)
	s.answer = func(string) (string, error) { return same, nil }
	s.tick()
	for range 56 {
		s.turn(st)
	}
	s.expectRuns(t, "56 minutes of turns", 12)
	if s.sessions.writes != 1 {
		t.Errorf("12 equal answers were written %d times, want once", s.sessions.writes)
	}
	for range 30 * 60 {
		s.turn(st)
	}
	expectShown(t, "a day and 6 hours of the same answer", map[*session.SessionState]string{st: "Fable 7%"})
}

// TestClaudeModelLimits_EachAccountHasItsOwn: two accounts in two folders.
func TestClaudeModelLimits_EachAccountHasItsOwn(t *testing.T) {
	a, b := claudeSession("a", fableID, "A"), claudeSession("b", fableID, "B")
	s := newClaudeSweep(t, a, b)
	s.answer = func(home string) (string, error) {
		return limitsAnswer(s.clock, "Fable", map[string]float64{"/home/A": 10, "/home/B": 80}[home]), nil
	}
	s.tick()
	s.turn(a, b)
	expectShown(t, "two accounts", map[*session.SessionState]string{a: "Fable 10%", b: "Fable 80%"})
	slices.Sort(s.runs)
	if !slices.Equal(s.runs, []string{"/home/A", "/home/B"}) {
		t.Errorf("claude ran with the logins of %q, want each account's own once", s.runs)
	}
}

// TestClaudeModelLimits_NothingWithoutAnAccountThatPays: sessions that no subscription
// is known to pay for, and another agent's that runs on one.
func TestClaudeModelLimits_NothingWithoutAnAccountThatPays(t *testing.T) {
	unconfirmed := claudeSession("unconfirmed", fableID, "")
	noReading := claudeSession("no status line", fableID, "")
	noReading.Metrics.RateLimit = nil
	inferred := claudeSession("inferred", fableID, "A")
	inferred.Metrics.RateLimit.AttributionQuality = "inferred"
	other := claudeSession("another agent", fableID, "A")
	other.Adapter = "pi"
	// Resumed with an API key: the reading is from before that.
	byok := claudeSession("an API key now", fableID, "A")
	byok.Metrics.BillingArrangement = session.BillingArrangementBYOK
	s := newClaudeSweep(t, unconfirmed, noReading, inferred, other, byok)
	s.sessions.all = append(s.sessions.all, &session.SessionState{SessionID: "no metrics", Adapter: "claude-code"}, nil)
	s.tick()
	for range 10 {
		s.turn(unconfirmed, noReading, inferred, other, byok)
	}
	s.expectRuns(t, "ten turns of each", 0)
	expectShown(t, "ten turns", map[*session.SessionState]string{unconfirmed: "", noReading: "", inferred: "", other: "", byok: ""})
}

// TestClaudeModelLimits_AReadingIsNewerThanTheAPIKey: that a session was on an API key is
// never taken back (claudecode/billing.go), so a reading that came since counts.
func TestClaudeModelLimits_AReadingIsNewerThanTheAPIKey(t *testing.T) {
	st := claudeSession("resumed on the plan", fableID, "A")
	st.Metrics.BillingArrangement = session.BillingArrangementBYOK
	s := newClaudeSweep(t, st)
	s.tick()
	st.Metrics.RateLimit.SampledAt = s.clock.Unix()
	s.turn(st)
	expectShown(t, "a turn with a reading", map[*session.SessionState]string{st: "Fable 7%"})
	s.wait(10)
	expectShown(t, "10 minutes without one", map[*session.SessionState]string{st: ""})
}

// TestClaudeModelLimits_NothingWithoutThePermission, and a revoke takes it back.
func TestClaudeModelLimits_NothingWithoutThePermission(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.granted = false
	s.tick()
	s.turn(st)
	s.expectRuns(t, "a turn without the permission", 0)

	s.granted = true
	s.turn(st)
	expectShown(t, "with the permission", map[*session.SessionState]string{st: "Fable 7%"})

	s.granted = false
	s.turn(st)
	s.expectRuns(t, "a turn after the revoke", 1)
	expectShown(t, "after the revoke", map[*session.SessionState]string{st: ""})
}

// TestClaudeModelLimits_ClaudeRunsOnlyWhileASessionIsInUse, and at most every 5
// minutes.
func TestClaudeModelLimits_ClaudeRunsOnlyWhileASessionIsInUse(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.tick()
	s.wait(60)
	s.expectRuns(t, "an hour with an idle session", 0)
	s.turn(st)
	s.expectRuns(t, "a turn", 1)
	for range 4 {
		s.turn(st)
	}
	s.expectRuns(t, "4 minutes of turns", 1)
	s.turn(st)
	s.expectRuns(t, "the fifth minute", 2)
	s.wait(60)
	s.expectRuns(t, "an hour later, with one more run inside the 10 minutes", 3)
	expectShown(t, "an hour later", map[*session.SessionState]string{st: "Fable 7%"})
}

// TestClaudeModelLimits_TheIntervalHoldsAfterAFailureAndAGrant: claude is not started
// sooner because it failed, nor because the permission was turned off and on.
func TestClaudeModelLimits_TheIntervalHoldsAfterAFailureAndAGrant(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.answer = func(string) (string, error) { return failedRun(0) }
	s.tick()
	for range 5 {
		s.turn(st)
	}
	s.expectRuns(t, "5 minutes of turns with a claude that fails", 1)
	s.grants++
	s.deps.Poller.Revoke(session.ProviderAnthropic)
	s.turn(st)
	s.expectRuns(t, "a new grant and the sixth minute", 2)
	s.grants++
	s.deps.Poller.Revoke(session.ProviderAnthropic)
	s.turn(st)
	s.expectRuns(t, "another new grant a minute later", 2)
}

// TestClaudeModelLimits_ALongRunDoesNotDelayTheNext: the interval starts where the
// poller's does, at the end of a run. Measured from its start, every second try would
// be answered from the poller's cache, and claude would run every 10 minutes.
func TestClaudeModelLimits_ALongRunDoesNotDelayTheNext(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.answer = func(string) (string, error) {
		s.clock = s.clock.Add(time.Second)
		return limitsAnswer(s.clock, "Fable", 7), nil
	}
	s.tick()
	for range 21 {
		s.turn(st)
	}
	s.expectRuns(t, "21 minutes of turns", 4)
}

// TestClaudeModelLimits_ASubagentUsesItsParentsPlan.
func TestClaudeModelLimits_ASubagentUsesItsParentsPlan(t *testing.T) {
	parent, child := claudeSession("parent", opusID, "A"), claudeSession("child", fableID, "")
	child.ParentSessionID, child.Metrics.RateLimit = "parent", nil
	s := newClaudeSweep(t, parent, child)
	s.tick()
	s.turn(child)
	s.expectRuns(t, "a turn of the subagent", 1)
}

// TestClaudeModelLimits_AFolderWithAnotherLogin: the answer does not say whose it is,
// so it counts only when the folder was the account's before and after the run.
func TestClaudeModelLimits_AFolderWithAnotherLogin(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.logins["fable"] = "B"
	s.tick()
	s.turn(st)
	s.expectRuns(t, "a turn while the folder is another account's", 0)
	delete(s.logins, "fable")
	s.turn(st)
	s.expectRuns(t, "a turn while the folder cannot be read", 0)

	s.logins["fable"] = "A"
	s.answer = func(string) (string, error) {
		s.logins["fable"] = "B"
		return limitsAnswer(s.clock, "Fable", 99), nil
	}
	s.turn(st)
	s.expectRuns(t, "a turn of the right account", 1)
	expectShown(t, "a switch of the account during the run", map[*session.SessionState]string{st: ""})
	s.expectLog(t, "another account during the run")
	if kept := s.deps.Poller.cache[ClaudeModelLimitsKey("A")]; kept == nil || kept.obs.HasValue {
		t.Errorf("the poller holds %+v, want no answer for A", kept)
	}
}

func (s *claudeSweep) expectLog(t *testing.T, want ...string) {
	t.Helper()
	if len(s.log.errs) != 0 || len(s.log.info) != len(want) {
		t.Fatalf("log = %q %q, want one line for each of %q", s.log.info, s.log.errs, want)
	}
	for i, line := range s.log.info {
		if !strings.Contains(line, want[i]) {
			t.Errorf("log line %q does not say %q", line, want[i])
		}
	}
}

// TestClaudeModelLimits_AFailureShowsNothingNew, and is logged once for each reason,
// without the account.
func TestClaudeModelLimits_AFailureShowsNothingNew(t *testing.T) {
	st := claudeSession("fable", fableID, "account-of-somebody")
	s := newClaudeSweep(t, st)
	s.tick()
	s.turn(st)
	good := s.answer
	fail := func(detail string) func(string) (string, error) {
		return func(string) (string, error) {
			return "", &outbound.QuotaError{Reason: outbound.QuotaFailureProvider, Detail: detail}
		}
	}
	hour := func() {
		for range 60 {
			s.turn(st)
		}
	}
	s.answer = fail("no login")
	hour()
	expectShown(t, "an hour of failures", map[*session.SessionState]string{st: "Fable 7%"})
	s.answer = fail("too old")
	hour()
	s.answer = func(string) (string, error) { return `{"limits":null}`, nil }
	hour()
	s.answer = good
	hour()
	s.answer = fail("no login")
	hour()
	s.expectLog(t, "no login", "too old", "expected shape", "no login")
	if log := strings.Join(s.log.info, "\n"); strings.Contains(log, "account-of-somebody") {
		t.Errorf("the log names the account: %s", log)
	}
	for range 23 {
		hour()
	}
	expectShown(t, "a day of failures", map[*session.SessionState]string{st: ""})
}

// TestClaudeModelLimits_ALimitOutlivesTheDaemon: a daemon that starts knows nothing but
// what its sessions show, and runs claude for none that is idle.
func TestClaudeModelLimits_ALimitOutlivesTheDaemon(t *testing.T) {
	st, other := claudeSession("fable", fableID, "A"), claudeSession("another account", fableID, "B")
	before := newClaudeSweep(t, st)
	before.tick()
	before.turn(st)

	s := newClaudeSweep(t, st, other)
	s.clock = before.clock
	s.answer = func(string) (string, error) { return failedRun(0) }
	s.tick()
	s.wait(60)
	s.expectRuns(t, "an idle hour", 0)
	expectShown(t, "an idle hour", map[*session.SessionState]string{st: "Fable 7%", other: ""})
	s.turn(st)
	s.expectRuns(t, "a turn", 1)
	expectShown(t, "a failed run", map[*session.SessionState]string{st: "Fable 7%"})
	s.wait(24 * 60)
	expectShown(t, "a day", map[*session.SessionState]string{st: ""})

	st.Metrics.ModelLimits = []session.ModelLimit{{Name: "Fable", UsedPercent: 7, ResetsAt: s.clock.Add(time.Hour).Unix(), SampledAt: s.clock.Unix()}}
	revoked := newClaudeSweep(t, st)
	revoked.clock, revoked.granted = s.clock, false
	revoked.tick()
	expectShown(t, "a start without the permission", map[*session.SessionState]string{st: ""})
}

// TestClaudeModelLimits_AnAnswerThatIsHalfUnderstood shows that half, keeps the earlier
// figure for the other, and says so once.
func TestClaudeModelLimits_AnAnswerThatIsHalfUnderstood(t *testing.T) {
	fable, opus := claudeSession("fable", fableID, "A"), claudeSession("opus", opusID, "A")
	s := newClaudeSweep(t, fable, opus)
	s.answer = func(string) (string, error) {
		return strings.Replace(limitsAnswer(s.clock, "Fable", 7), "]}", ","+strings.TrimPrefix(limitsAnswer(s.clock, "Opus", 50), `{"limits":[`), 1), nil
	}
	s.tick()
	s.turn(fable)
	expectShown(t, "the first answer", map[*session.SessionState]string{fable: "Fable 7%", opus: "Opus 50%"})
	s.answer = func(string) (string, error) {
		return strings.Replace(limitsAnswer(s.clock, "Fable", 9), "]}", `],"not_understood":true}`, 1), nil
	}
	for range 11 {
		s.turn(fable)
	}
	s.expectRuns(t, "11 minutes of turns", 3)
	expectShown(t, "an answer without Opus", map[*session.SessionState]string{fable: "Fable 9%", opus: "Opus 50%"})
	s.expectLog(t, "a form Irrlicht does not know")
}

// TestClaudeModelLimits_ALimitThatIsGoneIsTakenAway: an answer without it is an answer.
func TestClaudeModelLimits_ALimitThatIsGoneIsTakenAway(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.tick()
	s.turn(st)
	expectShown(t, "the first answer", map[*session.SessionState]string{st: "Fable 7%"})
	s.answer = func(string) (string, error) { return `{"limits":[]}`, nil }
	s.wait(4)
	s.turn(st)
	expectShown(t, "an answer without a limit", map[*session.SessionState]string{st: ""})
	s.expectLog(t)
}

// TestClaudeModelLimits_ARevokeOrAStopDuringTheRun keeps nothing and is no failure.
func TestClaudeModelLimits_ARevokeOrAStopDuringTheRun(t *testing.T) {
	for name, during := range map[string]func(s *claudeSweep, stop func()){
		"a revoke":              func(s *claudeSweep, _ func()) { s.granted = false },
		"a revoke and a grant":  func(s *claudeSweep, _ func()) { s.grants++ },
		"a daemon that is done": func(_ *claudeSweep, stop func()) { stop() },
	} {
		st := claudeSession("fable", fableID, "A")
		s := newClaudeSweep(t, st)
		ctx, cancel := context.WithCancel(context.Background())
		s.answer = func(string) (string, error) {
			during(s, cancel)
			return limitsAnswer(s.clock, "Fable", 7), nil
		}
		s.tick()
		use(st)
		s.clock = s.clock.Add(time.Minute)
		s.RunOnce(ctx)
		cancel()
		s.expectRuns(t, name, 1)
		expectShown(t, name, map[*session.SessionState]string{st: ""})
		s.expectLog(t)
	}
}

// TestClaudeModelLimits_AFailedListingChangesNothing and is logged once.
func TestClaudeModelLimits_AFailedListingChangesNothing(t *testing.T) {
	st := claudeSession("fable", fableID, "A")
	s := newClaudeSweep(t, st)
	s.tick()
	s.turn(st)
	s.sessions.err = errors.New("disk")
	s.wait(3)
	expectShown(t, "a failed listing", map[*session.SessionState]string{st: "Fable 7%"})
	if len(s.log.errs) != 1 {
		t.Errorf("logged %q, want one line", s.log.errs)
	}
}
