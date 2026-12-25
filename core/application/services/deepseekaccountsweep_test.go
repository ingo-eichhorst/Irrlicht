package services

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

const deepSeekEndpoint = "https://api.deepseek.com/anthropic"

// balanceRig runs a routed-account sweep over sessions held as JSON, so each
// tick lists what the last one wrote, as the daemon's repository does.
type balanceRig struct {
	t         *testing.T
	sessions  map[string][]byte
	keys      map[string]string // settings file -> key
	reads     int
	answer    func(key string) (string, error)
	fetches   []string // the key of every request sent
	granted   func() bool
	clock     time.Time
	log       *sweepLogger
	poller    *AccountPoller
	sweeper   *RoutedAccountSweeper
	writes    int
	lastWrite map[string]*session.RateLimitSnapshot
}

func newBalanceRig(t *testing.T, build func(RoutedAccountSweeperDeps) *RoutedAccountSweeper) *balanceRig {
	r := &balanceRig{t: t, sessions: map[string][]byte{}, keys: map[string]string{}, granted: alwaysGranted,
		clock: time.Unix(1798156800, 0), log: &sweepLogger{}, poller: NewAccountPoller(),
		lastWrite: map[string]*session.RateLimitSnapshot{}}
	r.poller.now = func() time.Time { return r.clock }
	r.sweeper = build(RoutedAccountSweeperDeps{
		Sessions: r, Writer: r, Poller: r.poller, Credentials: r, Transport: r,
		Granted: func() bool { return r.granted() }, Log: r.log, Interval: time.Minute,
	})
	return r
}

func newDeepSeekRig(t *testing.T) *balanceRig { return newBalanceRig(t, NewDeepSeekAccountSweeper) }

func (r *balanceRig) save(st *session.SessionState) {
	r.t.Helper()
	data, err := json.Marshal(st)
	if err != nil {
		r.t.Fatal(err)
	}
	r.sessions[st.SessionID] = data
}

func (r *balanceRig) load(id string) *session.SessionState {
	r.t.Helper()
	var st session.SessionState
	if err := json.Unmarshal(r.sessions[id], &st); err != nil {
		r.t.Fatal(err)
	}
	return &st
}

// ListAll lists the sessions in id order, so "the next session" means one.
func (r *balanceRig) ListAll() ([]*session.SessionState, error) {
	var out []*session.SessionState
	for _, id := range slices.Sorted(maps.Keys(r.sessions)) {
		out = append(out, r.load(id))
	}
	return out, nil
}

func (r *balanceRig) SetProviderRateLimit(id, provider string, snap *session.RateLimitSnapshot) bool {
	if snap != nil && snap.Provider != provider {
		r.t.Errorf("session %s was handed a %q reading as %q", id, snap.Provider, provider)
	}
	st := r.load(id)
	if st.Metrics == nil {
		st.Metrics = &session.SessionMetrics{}
	}
	st.Metrics.RateLimit = snap
	r.save(st)
	r.writes++
	r.lastWrite[id] = snap
	return true
}

func (r *balanceRig) Read(route *session.RouteObservation) (routedkey.Credential, error) {
	r.reads++
	key, ok := r.keys[route.SettingsFile]
	if !ok {
		return routedkey.Credential{}, &routedkey.UnavailableError{Package: "test", Reason: routedkey.ReasonNoKey}
	}
	return rigCredential(key), nil
}

func rigCredential(key string) routedkey.Credential {
	return routedkey.Credential{Key: outbound.NewCredential(key), Fingerprint: "fp-" + key}
}

func (r *balanceRig) Fetch(_ context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	key := req.Credential.Reveal()
	r.fetches = append(r.fetches, key)
	body, err := r.answer(key)
	if err != nil {
		return outbound.AccountQuotaResponse{}, err
	}
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(body)}, nil
}

// add stores a session routed to DeepSeek by a settings file holding key.
func (r *balanceRig) add(id, key string) *session.SessionState {
	file := "/" + id + "/.claude/settings.local.json"
	r.keys[file] = key
	st := &session.SessionState{SessionID: id, Adapter: "claude-code",
		Route: &session.RouteObservation{Status: session.RouteObserved, Endpoint: deepSeekEndpoint, Source: "settings:local", SettingsFile: file}}
	r.save(st)
	return st
}

func (r *balanceRig) tick(after time.Duration) {
	r.clock = r.clock.Add(after)
	r.sweeper.sweep(context.Background())
}

// reading is what the session shows, or nil.
func (r *balanceRig) reading(id string) *session.RateLimitSnapshot {
	if st := r.load(id); st.Metrics != nil {
		return st.Metrics.RateLimit
	}
	return nil
}

func (r *balanceRig) requireBalance(id string, want float64) *session.RateLimitSnapshot {
	r.t.Helper()
	snap := r.reading(id)
	if snap == nil || snap.Credits == nil || !snap.Credits.BalanceObserved || snap.Credits.Balance != want {
		r.t.Fatalf("session %s shows %+v, want a balance of %v", id, snap, want)
	}
	return snap
}

func cnyBalance(total string) string {
	return `{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"` + total +
		`","granted_balance":"0.00","topped_up_balance":"` + total + `"}]}`
}

const twoCurrencies = `{"is_available":true,"balance_infos":[` +
	`{"currency":"CNY","total_balance":"7.00","granted_balance":"0","topped_up_balance":"7.00"},` +
	`{"currency":"USD","total_balance":"2.00","granted_balance":"0","topped_up_balance":"2.00"}]}`

func alwaysAnswer(body string) func(string) (string, error) {
	return func(string) (string, error) { return body, nil }
}

func answerPerKey(bodies map[string]string) func(string) (string, error) {
	return func(key string) (string, error) { return bodies[key], nil }
}

func networkDown(string) (string, error) {
	return "", &outbound.QuotaError{Reason: outbound.QuotaFailureNetwork, Detail: "x"}
}

// Only a top-level session whose OBSERVED route names api.deepseek.com is
// bound. The adapter never decides it, in either direction: a dsh session
// with no observed route is not bound, and any adapter with one is.
func TestDeepSeekAccountSweep_BindsOnlyOnAnObservedDeepSeekRoute(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("5.00"))
	r.add("bound", "k")
	otherAgent := r.add("bound-other-agent", "k")
	otherAgent.Adapter = "some-agent"
	r.save(otherAgent)
	for id, change := range map[string]func(*session.SessionState){
		"child":      func(st *session.SessionState) { st.ParentSessionID = "bound" },
		"unreadable": func(st *session.SessionState) { st.Route.Status = session.RouteUnreadable },
		"lookalike":  func(st *session.SessionState) { st.Route.Endpoint = "https://api.deepseek.com.example.com/anthropic" },
		"zai":        func(st *session.SessionState) { st.Route.Endpoint = "https://api.z.ai/api/anthropic" },
		"dsh-adapter-and-model-only": func(st *session.SessionState) {
			st.Adapter, st.Route = "dsh", &session.RouteObservation{Status: session.RouteAbsent}
			st.Metrics = &session.SessionMetrics{ModelName: "deepseek-v4.1-flash"}
		},
	} {
		st := r.add(id, "k")
		change(st)
		r.save(st)
	}

	r.tick(0)

	if got := slices.Sorted(maps.Keys(r.lastWrite)); !slices.Equal(got, []string{"bound", "bound-other-agent"}) {
		t.Errorf("sessions written to = %v, want only the two with an observed DeepSeek route", got)
	}
	if r.reads != 2 {
		t.Errorf("key reads = %d, want 2: a session that is not bound has no key read", r.reads)
	}
}

func TestDeepSeekAccountSweep_NotGrantedReadsNoKeyAndClears(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("5.00"))
	r.add("a", "k")
	r.tick(0)
	r.requireBalance("a", 5)
	reads := r.reads

	r.granted = func() bool { return false }
	r.tick(time.Minute)

	if r.reads != reads {
		t.Errorf("%d key read(s) without the grant, want 0", r.reads-reads)
	}
	if got := r.reading("a"); got != nil {
		t.Errorf("the balance is still shown after the revoke: %+v", got)
	}
}

// Target of D1: a revoke landing while one session's request is in flight
// stops the next session's key read at once.
func TestDeepSeekAccountSweep_RevokeMidSweepStopsTheNextKeyRead(t *testing.T) {
	r := newDeepSeekRig(t)
	granted := true
	r.granted = func() bool { return granted }
	r.answer = func(string) (string, error) {
		granted = false
		return cnyBalance("5.00"), nil
	}
	r.add("a", "key-a")
	r.add("b", "key-b")

	r.tick(0)

	if r.reads != 1 {
		t.Fatalf("key reads = %d, want 1: the second session's key was read after the permission was revoked", r.reads)
	}
}

// Target of D2: two keys are two requests and two balances, told apart on the
// wire by quota_id.
func TestDeepSeekAccountSweep_DifferentKeysNeverShareABalance(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = answerPerKey(map[string]string{"key-a": cnyBalance("7.00"), "key-b": cnyBalance("42.00")})
	r.add("a", "key-a")
	r.add("b", "key-b")

	r.tick(0)

	if !slices.Equal(r.fetches, []string{"key-a", "key-b"}) {
		t.Fatalf("requests sent with %v, want one per key: two keys are two polls", r.fetches)
	}
	a, b := r.requireBalance("a", 7), r.requireBalance("b", 42)
	if a.QuotaID == "" || a.QuotaID == b.QuotaID {
		t.Errorf("quota ids %q and %q, want two non-empty different ones", a.QuotaID, b.QuotaID)
	}
}

func TestDeepSeekAccountSweep_OneKeyIsOnePollAndOneQuotaID(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("7.00"))
	r.add("a", "key-a")
	r.add("b", "key-a")

	r.tick(0)
	r.tick(time.Minute)

	if len(r.fetches) != 1 {
		t.Errorf("requests = %d, want 1 for one key inside the fresh window", len(r.fetches))
	}
	a, b := r.requireBalance("a", 7), r.requireBalance("b", 7)
	if a.QuotaScope != session.BalanceScopeAPIKey || a.QuotaID != rigCredential("key-a").Ref() || a.QuotaID != b.QuotaID {
		t.Errorf("scope %q, ids %q and %q, want both sessions on this key's id", a.QuotaScope, a.QuotaID, b.QuotaID)
	}
	if r.writes != 2 {
		t.Errorf("writes = %d, want 2: an unchanged balance is not rewritten each minute", r.writes)
	}
}

// Target of D6: when the settings file gets another key and the first poll
// under it fails, the old key's balance goes.
func TestDeepSeekAccountSweep_KeyChangeClearsTheOldKeysBalance(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("7.00"))
	st := r.add("a", "key-a")
	r.tick(0)
	r.requireBalance("a", 7)

	r.keys[st.Route.SettingsFile] = "key-b"
	r.answer = networkDown
	r.tick(time.Minute)

	if got := r.reading("a"); got != nil {
		t.Fatalf("the old key's balance is still shown after the key changed: %+v", got)
	}
	if key := routedAccountQuotaKey(session.ProviderDeepSeek, deepseekaccountapi.DestinationKey, "fp-key-a"); r.poller.hasEntry(key) {
		t.Error("the poller still holds the reading of a key no session uses")
	}
}

// Target of D7.
func TestDeepSeekAccountSweep_FailedFirstPollPublishesNothing(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = networkDown
	r.add("a", "k")

	r.tick(0)
	r.tick(time.Second) // inside the failure backoff: no request, still no value

	if got := r.reading("a"); got != nil || r.writes != 0 {
		t.Fatalf("a failed first poll published %+v in %d write(s), want nothing", got, r.writes)
	}
}

func TestDeepSeekAccountSweep_StaleBalanceKeepsItsTimeAndSaysWhy(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("7.00"))
	r.add("a", "k")
	r.tick(0)
	first := r.requireBalance("a", 7)

	r.answer = networkDown
	r.tick(pollFreshWindow + time.Second)

	stale := r.requireBalance("a", 7)
	if stale.RetrievalFailure != string(outbound.QuotaFailureNetwork) || stale.SampledAt != first.SampledAt || stale.LastAttemptAt <= first.LastAttemptAt {
		t.Errorf("stale = %+v, want retrieval_failure network, sampled_at %d kept and a later attempt", stale, first.SampledAt)
	}

	r.answer = alwaysAnswer(cnyBalance("6.00"))
	r.tick(time.Hour)
	if back := r.requireBalance("a", 6); back.RetrievalFailure != "" {
		t.Errorf("recovered reading still says %q", back.RetrievalFailure)
	}
}

// refusalLines are the log lines that name the two-currency refusal.
func refusalLines(log *sweepLogger) (n int) {
	for _, line := range log.info {
		if strings.Contains(line, deepseekaccountapi.ErrMultipleCurrencies.Error()) {
			n++
		}
	}
	return n
}

// A balance in two currencies is shown as nothing: not one of the two, not a
// sum, and not the single-currency balance shown before it.
func TestDeepSeekAccountSweep_TwoCurrenciesShowNothingAndAreLoggedOnce(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = alwaysAnswer(cnyBalance("7.00"))
	r.add("a", "k")
	r.tick(0)
	r.requireBalance("a", 7)

	r.answer = alwaysAnswer(twoCurrencies)
	for range 3 {
		r.tick(pollFreshWindow + time.Second)
		if got := r.reading("a"); got != nil {
			t.Fatalf("a balance in two currencies left %+v on the session, want nothing", got)
		}
	}
	if n := refusalLines(r.log); n != 1 {
		t.Fatalf("the refusal was logged %d time(s) in one streak, want 1; log: %q", n, r.log.info)
	}

	r.answer = alwaysAnswer(cnyBalance("7.00"))
	r.tick(pollFreshWindow + time.Second)
	r.requireBalance("a", 7)
	r.answer = alwaysAnswer(twoCurrencies)
	r.tick(pollFreshWindow + time.Second)
	if n := refusalLines(r.log); n != 2 {
		t.Errorf("the refusal was logged %d time(s) over two streaks, want 2", n)
	}
}

// The refusal's reason reaches the log even when the session was already in a
// failure streak, which is logged only at its start.
func TestDeepSeekAccountSweep_RefusalIsNamedInsideAFailureStreak(t *testing.T) {
	r := newDeepSeekRig(t)
	r.answer = networkDown
	r.add("a", "k")
	r.tick(0)
	if len(r.log.info) != 1 || refusalLines(r.log) != 0 {
		t.Fatalf("setup: log = %q, want the network failure alone", r.log.info)
	}

	r.answer = alwaysAnswer(twoCurrencies)
	r.tick(time.Hour)
	r.tick(time.Minute)

	if n := refusalLines(r.log); n != 1 {
		t.Fatalf("the refusal was logged %d time(s) after a network failure, want 1; log: %q", n, r.log.info)
	}
}
