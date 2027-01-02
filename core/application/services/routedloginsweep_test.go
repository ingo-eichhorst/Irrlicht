package services

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const zaiRoute = "https://api.z.ai/api/anthropic"

// loginRig is a Z.ai sweep that also knows Pi's login: the production key reader
// over settings and logins held in memory.
type loginRig struct {
	*regionRig
	logins       map[string]string // transcript -> login
	loginReads   []string
	loginGranted func() bool
}

func newLoginRig(t *testing.T) *loginRig {
	t.Helper()
	l := &loginRig{logins: map[string]string{}, loginGranted: alwaysGranted}
	l.regionRig = newRegionRig(t, zaiaccountapi.KeyProvider, func(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
		reader := deps.Credentials.(*routedkey.Reader)
		deps.Logins = []RoutedLogin{{
			Adapter: "pi",
			Granted: func() bool { return l.loginGranted() },
			Read: func(transcript string) (routedkey.Credential, error) {
				l.loginReads = append(l.loginReads, transcript)
				return reader.ReadLogin(func(path, _ string) (string, []string, error) {
					if login, ok := l.logins[path]; ok {
						return login, nil, nil
					}
					return "", nil, errors.New("no-login")
				}, transcript)
			},
		}}
		return NewZaiAccountSweeper(deps)
	})
	l.answer = func(string) (string, error) { return zaiQuota(l.clock), nil }
	return l
}

func zaiQuota(now time.Time) string {
	return fmt.Sprintf(`{"code":200,"success":true,"data":{"level":"lite","limits":[{"type":"CREDIT_LIMIT","unit":3,"number":5,"usage":2000,"currentValue":200,"remaining":1800,"percentage":10,"nextResetTime":%d}]}}`,
		now.Add(time.Hour).UnixMilli())
}

// addPi stores a Pi session whose transcript names provider, with login as Pi's
// stored one.
func (l *loginRig) addPi(id, provider, login string) *session.SessionState {
	transcript := "/" + id + ".jsonl"
	l.logins[transcript] = login
	st := &session.SessionState{SessionID: id, Adapter: "pi", TranscriptPath: transcript, Metrics: &session.SessionMetrics{TranscriptProvider: provider}}
	l.save(st)
	return st
}

// showsAnEarlierReading puts a Z.ai reading on st, as an earlier sweep left it.
func (l *loginRig) showsAnEarlierReading(st *session.SessionState) {
	st.Metrics.RateLimit = &session.RateLimitSnapshot{Provider: session.ProviderZai, AttributionQuality: session.AttributionQualityConfirmed,
		Windows: []session.RateLimitWindow{{UsedPercent: 99, WindowMinutes: 300}}}
	l.save(st)
}

// Target of P1 in tools/lib/pi-plan-quota-mutations_test.sh: the transcript's
// provider binds a Pi session, never its adapter.
func TestRoutedLogin_BindsByTheProviderTheTranscriptNames(t *testing.T) {
	l := newLoginRig(t)
	l.addPi("a-zai", session.ProviderZai, "key-zai")
	others := map[string]string{"b-kimi": session.ProviderKimi, "c-openai": session.ProviderOpenAI, "d-other": session.ProviderOther, "e-unknown": ""}
	for id, provider := range others {
		l.addPi(id, provider, "key-"+id)
	}
	child := l.addPi("f-child", session.ProviderZai, "key-child")
	child.ParentSessionID = "a-zai"
	l.save(child)

	l.tick(0)

	if want := []string{"zai-account-api key-zai"}; !slices.Equal(l.sent, want) {
		t.Errorf("requests = %q, want %q", l.sent, want)
	}
	if want := []string{"/a-zai.jsonl"}; !slices.Equal(l.loginReads, want) {
		t.Errorf("logins read for %q, want %q: another provider's session needs no key", l.loginReads, want)
	}
	if got := l.used("a-zai"); got != "10" {
		t.Errorf("the session on zai shows %s, want 10", got)
	}
	for id := range others {
		if got := l.used(id); got != "nothing" {
			t.Errorf("%s shows %s, want nothing", id, got)
		}
	}
}

// A route says nothing about a Pi session: Pi does not read ANTHROPIC_BASE_URL
// for these providers, and the settings file is Claude Code's.
func TestRoutedLogin_ARouteDoesNotBindASessionWithALoginOfItsOwn(t *testing.T) {
	l := newLoginRig(t)
	l.addRoute("a", zaiRoute, zaiRoute, "key-of-claude-code")
	st := l.load("a")
	st.Adapter, st.Metrics = "pi", &session.SessionMetrics{TranscriptProvider: session.ProviderOther}
	l.save(st)
	l.tick(0)
	if len(l.sent) != 0 || l.used("a") != "nothing" {
		t.Errorf("requests = %q, the session shows %s; want neither", l.sent, l.used("a"))
	}
}

// Target of P2: each source has its own permission, in both directions.
func TestRoutedLogin_EachSourceNeedsItsOwnPermission(t *testing.T) {
	for name, tc := range map[string]struct {
		settings, login bool
		want            []string
	}{
		"neither":      {false, false, nil},
		"settings key": {true, false, []string{"zai-account-api key-settings"}},
		"Pi's login":   {false, true, []string{"zai-account-api key-pi"}},
		"both":         {true, true, []string{"zai-account-api key-settings", "zai-account-api key-pi"}},
	} {
		l := newLoginRig(t)
		l.granted, l.loginGranted = func() bool { return tc.settings }, func() bool { return tc.login }
		l.addRoute("a-claude", zaiRoute, zaiRoute, "key-settings")
		l.showsAnEarlierReading(l.addPi("b-pi", session.ProviderZai, "key-pi"))

		l.tick(0)

		if !slices.Equal(l.sent, tc.want) {
			t.Errorf("%s granted: requests = %q, want %q", name, l.sent, tc.want)
		}
		if read := len(l.loginReads) != 0; read != tc.login {
			t.Errorf("%s granted: Pi's login was read = %v, want %v", name, read, tc.login)
		}
		want := map[bool]string{true: "10", false: "nothing"}
		if claude, pi := l.used("a-claude"), l.used("b-pi"); claude != want[tc.settings] || pi != want[tc.login] {
			t.Errorf("%s granted: Claude Code shows %s and Pi %s, want %s and %s", name, claude, pi, want[tc.settings], want[tc.login])
		}
	}
}

// One key in both places is one account: one request, and both sessions show it.
func TestRoutedLogin_TheSameKeyInBothPlacesIsOnePoll(t *testing.T) {
	l := newLoginRig(t)
	l.addRoute("a-claude", zaiRoute, zaiRoute, "shared")
	l.addPi("b-pi", session.ProviderZai, "shared")
	l.tick(0)
	l.tick(time.Minute)
	if want := []string{"zai-account-api shared"}; !slices.Equal(l.sent, want) {
		t.Errorf("requests = %q, want %q", l.sent, want)
	}
	if claude, pi := l.used("a-claude"), l.used("b-pi"); claude != "10" || pi != "10" {
		t.Errorf("Claude Code shows %s and Pi %s, want 10 on both", claude, pi)
	}
}

// A Pi session that is not on this provider any more loses the reading, also
// when a restarted daemon no longer knows what the transcript said.
func TestRoutedLogin_ASessionThatLeftTheProviderLosesTheReading(t *testing.T) {
	for _, provider := range []string{session.ProviderOpenAI, session.ProviderOther, ""} {
		l := newLoginRig(t)
		l.showsAnEarlierReading(l.addPi("a", provider, "key"))
		l.tick(0)
		if got := l.used("a"); got != "nothing" || len(l.sent) != 0 {
			t.Errorf("provider %q: the session shows %s after %q, want nothing and no request", provider, got, l.sent)
		}
	}
}

// Nothing to show is logged once, with the reason.
func TestRoutedLogin_AFailedLoginIsLoggedOnce(t *testing.T) {
	l := newLoginRig(t)
	l.showsAnEarlierReading(l.addPi("a", session.ProviderZai, "key"))
	delete(l.logins, "/a.jsonl")
	l.tick(0)
	l.tick(time.Minute)
	if got := l.used("a"); got != "nothing" {
		t.Errorf("the session shows %s, want nothing", got)
	}
	if log, want := strings.Join(l.log.info, "\n"), "no current Z.ai quota reading: zaiaccountapi: credential unavailable: no-login"; log != want {
		t.Errorf("log = %q, want %q", log, want)
	}
}

// A login that the provider refuses shows nothing, also after a reading. A
// Claude Code session keeps its last reading with a mark, as before (#2010).
func TestRoutedLogin_ARefusedLoginTakesTheReadingAway(t *testing.T) {
	l := newLoginRig(t)
	l.addRoute("a-claude", zaiRoute, zaiRoute, "shared")
	l.addPi("b-pi", session.ProviderZai, "shared")
	l.tick(0)
	good := l.answer
	l.answer = func(string) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureAuthRejected}
	}
	l.tick(6 * time.Minute)
	if claude, pi := l.used("a-claude"), l.used("b-pi"); claude != "10" || pi != "nothing" {
		t.Errorf("refused: Claude Code shows %s and Pi %s, want 10 and nothing", claude, pi)
	}
	// The next sweep is inside the poller's backoff and sends nothing.
	l.tick(time.Second)
	if pi := l.used("b-pi"); pi != "nothing" {
		t.Errorf("while the poller waits, Pi shows %s, want nothing", pi)
	}
	// A later failure of another kind does not make the login a good one.
	l.answer = func(string) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureNetwork}
	}
	l.tick(time.Minute)
	if pi := l.used("b-pi"); pi != "nothing" {
		t.Errorf("a network failure after the refusal: Pi shows %s, want nothing", pi)
	}
	l.answer = good
	l.tick(3 * time.Minute)
	if pi := l.used("b-pi"); pi != "10" {
		t.Errorf("accepted again: Pi shows %s, want 10", pi)
	}
}

// A failure that says nothing about the login keeps the last reading, marked.
func TestRoutedLogin_AFailedRequestKeepsTheReading(t *testing.T) {
	l := newLoginRig(t)
	l.addPi("a", session.ProviderZai, "key")
	l.tick(0)
	l.answer = func(string) (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureNetwork}
	}
	l.tick(6 * time.Minute)
	if r := l.reading("a"); r == nil || r.RetrievalFailure != string(outbound.QuotaFailureNetwork) {
		t.Errorf("reading = %+v, want the last one, marked with the failure", r)
	}
}
