package services

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/openrouteraccountapi"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

const openRouterEndpoint = "https://openrouter.ai/api"

// openRouterCase is one row of testdata/openrouter_combinations.json. Key and
// Credits are what the two endpoints answer now: a JSON value is the
// response's data, a string is the outbound.QuotaFailureReason the request
// failed with. Earlier is what they answered before that, six minutes apart,
// when the row needs a past.
type openRouterCase struct {
	Name    string `json:"name"`
	Earlier []struct {
		Key     json.RawMessage `json:"key"`
		Credits json.RawMessage `json:"credits"`
	} `json:"earlier"`
	Key     json.RawMessage `json:"key"`
	Credits json.RawMessage `json:"credits"`
	// Want is the reading, nil for none.
	Want *struct {
		Product string  `json:"product"`
		Balance float64 `json:"balance"`
		Unknown bool    `json:"unknown"`
		Failure string  `json:"failure"`
		// FromEarlier: the reading has the time of the last earlier step,
		// because its bound was read then, or because the sweep does not
		// rewrite a reading that says the same (sameRateLimitReading).
		FromEarlier bool `json:"from_earlier"`
	} `json:"want"`
	// Log is part of the one line logged, "" when nothing may be logged.
	Log string `json:"log"`
}

// openRouterRig is balanceRig with an answer per endpoint.
type openRouterRig struct {
	*balanceRig
	answers map[string]json.RawMessage // destination key -> answer
	sent    map[string]int             // destination key -> requests
}

func newOpenRouterRig(t *testing.T) *openRouterRig {
	r := &openRouterRig{answers: map[string]json.RawMessage{}, sent: map[string]int{}}
	r.balanceRig = newBalanceRig(t, func(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
		deps.Transport = r
		return NewOpenRouterAccountSweeper(deps)
	})
	st := r.add("a", "key-a")
	st.Route.Endpoint = openRouterEndpoint
	r.save(st)
	return r
}

func (r *openRouterRig) set(key, credits json.RawMessage) {
	r.answers[openrouteraccountapi.KeyDestinationKey] = key
	r.answers[openrouteraccountapi.CreditsDestinationKey] = credits
}

func (r *openRouterRig) Fetch(_ context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	r.sent[req.DestinationKey]++
	answer := r.answers[req.DestinationKey]
	var failure string
	if json.Unmarshal(answer, &failure) == nil {
		return outbound.AccountQuotaResponse{}, &outbound.QuotaError{Reason: outbound.QuotaFailureReason(failure)}
	}
	return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(`{"data":` + string(answer) + `}`)}, nil
}

// openRouterCases reads the rows of testdata/openrouter_combinations.json.
func openRouterCases(t *testing.T) []openRouterCase {
	t.Helper()
	data, err := os.ReadFile("testdata/openrouter_combinations.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []openRouterCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatalf("the table has %d rows; it was read short", len(cases))
	}
	return cases
}

// TestOpenRouterAccountSweep_Combinations runs the table of how /key and
// /credits combine through the production sweep, poller and parsers. Every
// row is swept a second time inside the poller's backoff, where a failure
// comes back without its error: the reading must stay and the line must not
// be logged again.
func TestOpenRouterAccountSweep_Combinations(t *testing.T) {
	for _, c := range openRouterCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			r := newOpenRouterRig(t)
			var earlier int64
			for i, step := range c.Earlier {
				r.set(step.Key, step.Credits)
				r.tick(6 * time.Minute)
				if r.reading("a") == nil {
					t.Fatalf("setup: earlier step %d showed no reading", i)
				}
				earlier = r.clock.Unix()
				r.log.info = nil
			}
			r.set(c.Key, c.Credits)
			r.tick(6 * time.Minute)
			now := r.clock.Unix()
			requireOpenRouterReading(t, r, c, earlier, now)
			r.tick(time.Second)
			requireOpenRouterReading(t, r, c, earlier, now)
			assertOpenRouterLog(t, r, c.Log)
		})
	}
}

func requireOpenRouterReading(t *testing.T, r *openRouterRig, c openRouterCase, earlier, now int64) {
	t.Helper()
	got := r.reading("a")
	if c.Want == nil {
		if got != nil {
			t.Fatalf("the session shows %s %+v, want no reading", got.Product, *got.Credits)
		}
		return
	}
	if got == nil || got.Credits == nil {
		t.Fatalf("the session shows no reading, want %+v; log %q", *c.Want, r.log.info)
	}
	if got.Credits.Unlimited {
		t.Error("the reading says unlimited; a key without a limit still spends the account's credits")
	}
	if got.Product != c.Want.Product {
		t.Errorf("product = %q, want %q", got.Product, c.Want.Product)
	}
	if got.Credits.BalanceObserved == c.Want.Unknown {
		t.Errorf("balance observed = %v, want %v", got.Credits.BalanceObserved, !c.Want.Unknown)
	}
	if got.Credits.Balance != c.Want.Balance {
		t.Errorf("balance = %v, want %v", got.Credits.Balance, c.Want.Balance)
	}
	if got.Credits.HasCredits != (c.Want.Balance > 0) {
		t.Errorf("has_credits = %v with a balance of %v", got.Credits.HasCredits, got.Credits.Balance)
	}
	if wantUnit := map[bool]string{true: "", false: "USD"}[c.Want.Unknown]; got.Credits.Currency != wantUnit {
		t.Errorf("currency = %q, want %q", got.Credits.Currency, wantUnit)
	}
	if got.RetrievalFailure != c.Want.Failure {
		t.Errorf("retrieval failure = %q, want %q", got.RetrievalFailure, c.Want.Failure)
	}
	assertOpenRouterReadingTimes(t, got, c, earlier, now)
	if got.Provider != session.ProviderOpenRouter || got.QuotaScope != session.BalanceScopeAPIKey ||
		got.QuotaID != rigCredential("key-a").Ref() || got.ConfirmedAccountRef != "" {
		t.Errorf("identity = %s %s %q %q", got.Provider, got.QuotaScope, got.QuotaID, got.ConfirmedAccountRef)
	}
}

// assertOpenRouterReadingTimes checks when the shown bound was read and when the
// last attempt to read it was made: now, or in the last earlier step.
func assertOpenRouterReadingTimes(t *testing.T, got *session.RateLimitSnapshot, c openRouterCase, earlier, now int64) {
	t.Helper()
	sampled := now
	if c.Want.FromEarlier {
		sampled = earlier
	}
	if got.SampledAt != sampled || got.LastSuccessAt != sampled {
		t.Errorf("sampled at %d, last success %d, want %d: the time the shown bound was read", got.SampledAt, got.LastSuccessAt, sampled)
	}
	attempted := sampled
	if c.Want.Failure != "" {
		attempted = now
	}
	if got.LastAttemptAt != attempted {
		t.Errorf("last attempt = %d, want %d", got.LastAttemptAt, attempted)
	}
}

// assertOpenRouterLog checks that the sweeps logged one line with want in it, or
// nothing when want is "", and never an error or a value from a response.
func assertOpenRouterLog(t *testing.T, r *openRouterRig, want string) {
	t.Helper()
	switch {
	case want == "" && len(r.log.info) != 0:
		t.Errorf("logged %q; this is a normal state", r.log.info)
	case want != "" && (len(r.log.info) != 1 || !strings.Contains(r.log.info[0], want)):
		t.Errorf("logged %q, want one line with %q", r.log.info, want)
	}
	for _, line := range r.log.info {
		if strings.Contains(line, "SCOPE-VALUE") {
			t.Errorf("the log repeats a value from the response: %q", line)
		}
	}
	if len(r.log.errs) != 0 {
		t.Errorf("logged as an error: %q", r.log.errs)
	}
}

// Both endpoints are asked in every sweep, also while one of them fails: a
// poll key a sweep does not use is forgotten, and a forgotten backoff would
// let the failing endpoint be asked again every minute.
func TestOpenRouterAccountSweep_AFailingEndpointKeepsTheOthersCacheAndItsOwnBackoff(t *testing.T) {
	good := json.RawMessage(`{"byok_usage":0,"limit":5,"limit_remaining":5,"total_credits":9,"total_usage":1}`)
	down := json.RawMessage(`"network"`)
	for _, c := range []struct {
		failing, other string
		key, credits   json.RawMessage
	}{
		{openrouteraccountapi.KeyDestinationKey, openrouteraccountapi.CreditsDestinationKey, down, good},
		{openrouteraccountapi.CreditsDestinationKey, openrouteraccountapi.KeyDestinationKey, good, down},
	} {
		r := newOpenRouterRig(t)
		r.set(c.key, c.credits)
		r.tick(0)
		r.tick(31 * time.Second) // past the first backoff of 30 s
		r.tick(31 * time.Second) // inside the second one of 60 s
		if r.sent[c.failing] != 2 || r.sent[c.other] != 1 {
			t.Errorf("%s down: requests = %v, want 2 to it and 1 to %s", c.failing, r.sent, c.other)
		}
	}
}

// A permission that goes away between the two requests stops the second one,
// and a half-read account is not shown.
func TestOpenRouterAccountSweep_RevokeBetweenTheTwoRequestsShowsNothing(t *testing.T) {
	r := newOpenRouterRig(t)
	r.set(json.RawMessage(`{"byok_usage":0,"limit":5,"limit_remaining":5}`), json.RawMessage(`{"total_credits":9,"total_usage":1}`))
	r.granted = func() bool { return !r.keyAnswered() }

	r.tick(0)

	if r.sent[openrouteraccountapi.KeyDestinationKey] != 1 || r.sent[openrouteraccountapi.CreditsDestinationKey] != 0 {
		t.Fatalf("requests = %v, want only the one to /key", r.sent)
	}
	if got := r.reading("a"); got != nil {
		t.Fatalf("a reading was attached after the permission went away: %+v", *got)
	}
}

// keyAnswered reports whether the poller holds a published /key answer.
func (r *openRouterRig) keyAnswered() bool {
	r.poller.mu.Lock()
	defer r.poller.mu.Unlock()
	for key, e := range r.poller.cache {
		if key.Scope == openrouteraccountapi.KeyDestinationKey && e.obs.HasValue {
			return true
		}
	}
	return false
}

// The arrangement comes from /key and the amount can come from /credits, so
// both must have been read with one key. The poller's /credits entry for key
// A is filled here with a body fetched with key B.
func TestOpenRouterAccountSweep_CreditsReadWithAnotherKeyAreNeverAttached(t *testing.T) {
	r := newOpenRouterRig(t)
	r.set(json.RawMessage(`{"byok_usage":0,"limit":50,"limit_remaining":50}`), json.RawMessage(`{"total_credits":9,"total_usage":1}`))
	if _, err := r.poller.Poll(context.Background(), PollRequest{
		Key:            routedAccountQuotaKey(session.ProviderOpenRouter, openrouteraccountapi.CreditsDestinationKey, rigCredential("key-a").Fingerprint),
		Granted:        alwaysGranted,
		DestinationKey: openrouteraccountapi.CreditsDestinationKey,
		Resolver:       resolvedCredential{cred: rigCredential("key-b")}, Transport: r,
	}); err != nil {
		t.Fatal(err)
	}

	r.tick(0)

	if got := r.reading("a"); got != nil {
		t.Fatalf("the credits of another key were attached to this session: %+v", *got.Credits)
	}
}
