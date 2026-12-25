package services

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/minimaxaccountapi"
	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

const (
	minimaxGlobalRoute = "https://api.minimax.io/anthropic"
	minimaxChinaRoute  = "https://api.minimax.cn/anthropic"
	minimaxPlanKey     = "sk-cp-not-a-real-key"
)

// minimaxRig is balanceRig with the production key reader over settings held
// in memory, and a record of which destination each request went to.
type minimaxRig struct {
	*balanceRig
	settings map[string]map[string]string // settings file -> env block
	sent     []string                     // "destination key"
	sentAt   []time.Time
}

func newMinimaxRig(t *testing.T) *minimaxRig {
	t.Helper()
	r := &minimaxRig{settings: map[string]map[string]string{}}
	reader, err := routedkey.NewReader(minimaxaccountapi.KeyProvider, func(path string, _ map[string]struct{}) (map[string]string, error) {
		return r.settings[path], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.balanceRig = newBalanceRig(t, func(deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
		deps.Credentials, deps.Transport = reader, r
		return NewMinimaxAccountSweeper(deps)
	})
	r.answer = func(string) (string, error) { return r.quota("8%", "19%"), nil }
	return r
}

func (r *minimaxRig) Fetch(ctx context.Context, req outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
	r.sent = append(r.sent, req.DestinationKey+" "+req.Credential.Reveal())
	r.sentAt = append(r.sentAt, r.clock)
	return r.balanceRig.Fetch(ctx, req)
}

// addRoute stores a session routed to route by a settings file that names base
// and holds key.
func (r *minimaxRig) addRoute(id, route, base, key string) {
	file := "/" + id + "/.claude/settings.local.json"
	r.settings[file] = map[string]string{"ANTHROPIC_BASE_URL": base, "ANTHROPIC_AUTH_TOKEN": key}
	r.save(&session.SessionState{SessionID: id, Adapter: "claude-code",
		Route: &session.RouteObservation{Status: session.RouteObserved, Endpoint: route, Source: "settings:local", SettingsFile: file}})
}

// quota is a body whose windows reset one hour and five days from the rig's
// clock.
func (r *minimaxRig) quota(fiveHour, weekly string) string {
	return fmt.Sprintf(`{"model_remains":[{"model_name":"general",`+
		`"current_interval_used_percent":%q,"current_interval_total_percent":"100%%","current_interval_status":1,"end_time":%d,`+
		`"current_weekly_used_percent":%q,"current_weekly_total_percent":"100%%","current_weekly_status":1,"weekly_end_time":%d}],`+
		`"base_resp":{"status_code":0,"status_msg":"success"}}`,
		fiveHour, r.clock.Add(time.Hour).UnixMilli(), weekly, r.clock.Add(120*time.Hour).UnixMilli())
}

func refusedWith(code int) string {
	return fmt.Sprintf(`{"base_resp":{"status_code":%d,"status_msg":"RESPONSE-CONTENT"}}`, code)
}

// used is what a session shows: "8/19", or "nothing".
func (r *minimaxRig) used(id string) string {
	s := r.reading(id)
	if s == nil {
		return "nothing"
	}
	var out []string
	for _, w := range s.Windows {
		out = append(out, fmt.Sprint(w.UsedPercent))
	}
	return strings.Join(out, "/")
}

// Target of K4 in tools/lib/minimax-coding-plan-mutations_test.sh: each key goes to the region its own route names, also when one
// key is used in both.
func TestMinimaxAccountSweep_AKeyGoesOnlyToItsOwnRegion(t *testing.T) {
	r := newMinimaxRig(t)
	r.addRoute("china", minimaxChinaRoute, minimaxChinaRoute, "sk-cp-c")
	r.addRoute("global", minimaxGlobalRoute, minimaxGlobalRoute, "sk-cp-g")
	r.addRoute("upper", "https://API.MINIMAX.CN/anthropic", "https://API.MINIMAX.CN/anthropic", "sk-cp-u")

	r.tick(0)

	want := []string{"minimax-account-api-china sk-cp-c", "minimax-account-api sk-cp-g", "minimax-account-api-china sk-cp-u"}
	if !slices.Equal(r.sent, want) {
		t.Errorf("requests = %q, want %q", r.sent, want)
	}
	for _, id := range []string{"china", "global", "upper"} {
		if got := r.used(id); got != "8/19" {
			t.Errorf("session %s shows %s, want 8/19", id, got)
		}
	}
}

// Target of K1 and K3: a session that names no region of the plan, whose
// settings file names another region than its route, or whose key is not a plan
// key, sends nothing.
func TestMinimaxAccountSweep_SendsNothingForAnyOtherKey(t *testing.T) {
	for name, tc := range map[string]struct{ route, base, key, log string }{
		"pay-as-you-go key":         {minimaxGlobalRoute, minimaxGlobalRoute, "sk-api-SECRET", "no current MiniMax quota reading: minimaxaccountapi: credential unavailable: not-a-plan-key"},
		"pay-as-you-go key, china":  {minimaxChinaRoute, minimaxChinaRoute, "sk-api-SECRET", "no current MiniMax quota reading: minimaxaccountapi: credential unavailable: not-a-plan-key"},
		"file names another region": {minimaxGlobalRoute, minimaxChinaRoute, "sk-cp-SECRET", "no current MiniMax quota reading: minimaxaccountapi: credential unavailable: settings-file-names-another-region"},
		"pay-as-you-go host":        {"https://api-us.minimax.io/anthropic", "https://api-us.minimax.io/anthropic", "sk-cp-SECRET", ""},
		"lookalike host":            {"https://api.minimax.io.example.com/", "https://api.minimax.io.example.com/", "sk-cp-SECRET", ""},
		"another provider":          {"https://api.z.ai/api/anthropic", "https://api.z.ai/api/anthropic", "sk-cp-SECRET", ""},
	} {
		r := newMinimaxRig(t)
		r.addRoute("a", tc.route, tc.base, tc.key)
		r.tick(0)
		if len(r.sent) != 0 {
			t.Errorf("%s: requests = %q, want none", name, r.sent)
		}
		if got := r.used("a"); got != "nothing" {
			t.Errorf("%s: the session shows %s, want nothing", name, got)
		}
		if log := strings.Join(append(r.log.info, r.log.errs...), "\n"); log != tc.log {
			t.Errorf("%s: log = %q, want %q", name, log, tc.log)
		}
	}
}

// minimaxFailing drives a session through one good reading and then an hour of
// one failing answer, and returns the rig.
func minimaxFailing(t *testing.T, failure func() (string, error)) *minimaxRig {
	t.Helper()
	r := newMinimaxRig(t)
	r.addRoute("a", minimaxGlobalRoute, minimaxGlobalRoute, minimaxPlanKey)
	r.tick(0)
	if got := r.used("a"); got != "8/19" {
		t.Fatalf("setup: the session shows %s, want 8/19", got)
	}
	r.answer = func(string) (string, error) { return failure() }
	for range 60 {
		r.tick(time.Minute)
	}
	return r
}

// Target of C2, C3 and C4: MiniMax's refusal, an HTTP 200 with a code in the body,
// is treated exactly as a 401 from the transport: same request times, so the
// same backoff, the last good reading kept, and the same failure on it.
func TestMinimaxAccountSweep_ARefusalInA200IsA401(t *testing.T) {
	as401 := minimaxFailing(t, func() (string, error) {
		return "", &outbound.QuotaError{Reason: outbound.QuotaFailureAuthRejected, Detail: "HTTP 401"}
	})
	as200 := minimaxFailing(t, func() (string, error) { return refusedWith(1016), nil })

	if got := as200.used("a"); got != "8/19" {
		t.Errorf("after the refusals the session shows %s, want the last good reading 8/19", got)
	} else if got := as200.reading("a").RetrievalFailure; got != "auth_rejected" {
		t.Errorf("retrieval failure = %q, want auth_rejected", got)
	}
	if !slices.EqualFunc(as200.sentAt, as401.sentAt, time.Time.Equal) {
		t.Errorf("a refusal in a 200 sent %d requests at %v, a 401 sent %d at %v: want the same backoff",
			len(as200.sentAt), as200.sentAt, len(as401.sentAt), as401.sentAt)
	}
	// 5 min fresh, then the doubling backoff on a one-minute sweep. Without a
	// backoff every tick from the fifth on would ask: 57 requests.
	if n := len(as401.sentAt); n > 10 {
		t.Errorf("setup: a 401 was asked again %d times in an hour; the backoff this compares with is gone", n)
	}
	if !reflect.DeepEqual(as200.reading("a"), as401.reading("a")) {
		t.Errorf("a refusal in a 200 shows %+v, a 401 shows %+v", as200.reading("a"), as401.reading("a"))
	}
	if log := strings.Join(as200.log.info, "\n"); !strings.Contains(log, "status_code 1016") || strings.Contains(log, "RESPONSE-CONTENT") {
		t.Errorf("log = %q, want the status code and nothing else from the body", log)
	}
}

// Any other code, and a 200 that is not MiniMax's body at all, is a failure
// too, but not one of the key.
func TestMinimaxAccountSweep_AnotherErrorInA200KeepsTheReading(t *testing.T) {
	for name, body := range map[string]string{"code 1002": refusedWith(1002), "no status": `{}`, "not JSON": `<html>`} {
		r := minimaxFailing(t, func() (string, error) { return body, nil })
		if got := r.used("a"); got != "8/19" {
			t.Errorf("%s: the session shows %s, want the last good reading 8/19", name, got)
			continue
		}
		if got := r.reading("a").RetrievalFailure; got != "provider_error" {
			t.Errorf("%s: retrieval failure = %q, want provider_error", name, got)
		}
	}
}

func TestMinimaxAccountSweep_ARefusalWithoutAnEarlierReadingShowsNothing(t *testing.T) {
	r := newMinimaxRig(t)
	r.addRoute("a", minimaxGlobalRoute, minimaxGlobalRoute, minimaxPlanKey)
	r.answer = alwaysAnswer(refusedWith(1016))
	r.tick(0)
	if got := r.used("a"); got != "nothing" {
		t.Errorf("a refused key shows %s, want nothing", got)
	}
}

// feedbackResolver records what the poller tells a resolver about the
// credential it served.
type feedbackResolver struct {
	fakeResolver
	accepted, rejected int
}

func (r *feedbackResolver) CredentialAccepted() { r.accepted++ }
func (r *feedbackResolver) CredentialRejected() { r.rejected++ }

// Target of C1. CheckBody decides before anything downstream of the fetch does, and a
// request without one takes any 2xx as a success, as before #2010.
func TestAccountPoller_CheckBodyIsTheFetchesOwnVerdict(t *testing.T) {
	for name, tc := range map[string]struct {
		check              func([]byte) error
		accepted, rejected int
	}{
		"none":            {nil, 1, 0},
		"accepts":         {func([]byte) error { return nil }, 1, 0},
		"refuses the key": {minimaxaccountapi.CheckBody, 0, 1},
		"other failure":   {func([]byte) error { return &outbound.QuotaError{Reason: outbound.QuotaFailureProvider} }, 0, 0},
	} {
		resolver := &feedbackResolver{fakeResolver: fakeResolver{secret: "tok"}}
		obs, err := NewAccountPoller().Poll(context.Background(), PollRequest{
			Key:     AccountQuotaKey{Provider: "example", Account: "a", Scope: "s"},
			Granted: alwaysGranted, Resolver: resolver, DestinationKey: "d", CheckBody: tc.check,
			Transport: &fakeTransport{fn: func(int, outbound.AccountQuotaRequest) (outbound.AccountQuotaResponse, error) {
				return outbound.AccountQuotaResponse{StatusCode: 200, Body: []byte(refusedWith(1016))}, nil
			}},
		})
		if (err == nil) != (tc.accepted == 1) || obs.HasValue != (tc.accepted == 1) {
			t.Errorf("%s: observation %+v, %v", name, obs, err)
		}
		if resolver.accepted != tc.accepted || resolver.rejected != tc.rejected {
			t.Errorf("%s: the resolver was told accepted %d, rejected %d times, want %d and %d",
				name, resolver.accepted, resolver.rejected, tc.accepted, tc.rejected)
		}
	}
}
