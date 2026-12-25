package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"irrlicht/core/adapters/outbound/openrouteraccountapi"
)

const openRouterTestKey = "sk-or-not-a-real-key-0123456789"

func newOpenRouterDaemon(t *testing.T) *routedAccountDaemon {
	t.Helper()
	return newRoutedAccountDaemon(t, openRouterAccountProvider, "https://openrouter.ai/api", openRouterTestKey)
}

func openRouterFixture(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile("../../../replaydata/providers/openrouter/fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// identifiedKey is the budget fixture with the identifying fields a real
// response has, so that a leak of one has something to leak.
func identifiedKey(t *testing.T) string {
	t.Helper()
	var resp map[string]map[string]any
	if err := json.Unmarshal([]byte(openRouterFixture(t, "key-no-byok.shape.json")), &resp); err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]string{
		"label": "IDENTIFYING-label", "creator_user_id": "IDENTIFYING-user",
		"organization_id": "IDENTIFYING-org", "workspace_id": "IDENTIFYING-workspace",
	} {
		resp["data"][field] = value
	}
	budget := resp["data"]["effective_budget"].(map[string]any)
	budget["guardrail_id"], budget["budget_id"] = "IDENTIFYING-guardrail", "IDENTIFYING-budget"
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// TestOpenRouterAccountAPI_ReadingReachesTheSessionJSON follows one reading
// from the two response bodies to GET /api/v1/sessions through the daemon's
// own wiring, and through the consent row's three states: pending sends
// nothing, granted shows the reading, revoked takes it away.
func TestOpenRouterAccountAPI_ReadingReachesTheSessionJSON(t *testing.T) {
	standIn := installHostStandIn(t, "openrouter.ai", map[string]string{
		"/api/v1/key":     identifiedKey(t),
		"/api/v1/credits": openRouterFixture(t, "credits-response.documented.json"),
	})
	d := newOpenRouterDaemon(t)

	d.sweepUntil("no reading while the permission is pending", noReading)
	if requests, _ := standIn.seen(); len(requests) != 0 {
		t.Fatalf("pending: %v sent before anyone granted the permission", requests)
	}

	d.answer(true)
	rl := d.sweepUntil("the reading", func(rl map[string]any) bool { return rl != nil })
	requireFields(t, "credits", rl["credits"], map[string]any{
		"has_credits": true, "balance": 17.5, "balance_observed": true, "currency": "USD",
	})
	quotaID, _ := rl["quota_id"].(string)
	if !opaqueQuotaID.MatchString(quotaID) {
		t.Errorf("quota_id = %q, want 16 hex digits of the salted fingerprint", quotaID)
	}
	for field, want := range map[string]any{
		"provider": "openrouter", "product": "OpenRouter budget", "observation_source": "account_api",
		"attribution_quality": "confirmed", "quota_scope": "api_key",
	} {
		if rl[field] != want {
			t.Errorf("%s = %v, want %v", field, rl[field], want)
		}
	}
	if windows, ok := rl["windows"].([]any); !ok || len(windows) != 0 {
		t.Errorf("windows = %v, want an empty list", rl["windows"])
	}
	if _, named := rl["confirmed_account_ref"]; named {
		t.Errorf("confirmed_account_ref = %v; the account is not named", rl["confirmed_account_ref"])
	}
	requests, refused := standIn.seen()
	slices.Sort(requests)
	want := []string{
		"GET openrouter.ai/api/v1/credits Bearer " + openRouterTestKey,
		"GET openrouter.ai/api/v1/key Bearer " + openRouterTestKey,
	}
	if !slices.Equal(requests, want) || len(refused) != 0 {
		t.Errorf("requests = %q, dials elsewhere %v, want %q", requests, refused, want)
	}
	d.requireNoKeyStored(openRouterTestKey)
	st, err := d.repo.Load(routedTestSessionID)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), "IDENTIFYING") {
		t.Errorf("the stored session names who owns the key: %s", stored)
	}

	d.answer(false)
	d.sweepUntil("no reading after the revoke", noReading)
	if after, _ := standIn.seen(); len(after) != len(requests) {
		t.Errorf("%d request(s) after the revoke", len(after)-len(requests))
	}
}

// requireFields checks a decoded JSON object for exactly want's fields.
func requireFields(t *testing.T, what string, got any, want map[string]any) {
	t.Helper()
	object, _ := got.(map[string]any)
	if len(object) != len(want) {
		t.Errorf("%s = %v, want %v", what, object, want)
	}
	for field, value := range want {
		if object[field] != value {
			t.Errorf("%s.%s = %v, want %v", what, field, object[field], value)
		}
	}
}

// Three of the four values of a balance as an API client sees them. A key
// without a limit whose credits OpenRouter refuses reads as unknown, not as
// unlimited and not as zero; the missing reading is the test above's revoke.
func TestOpenRouterAccountAPI_UnknownZeroAndNegativeStayApartInTheSessionJSON(t *testing.T) {
	for name, c := range map[string]struct {
		credits string // fixture, "" to have /credits refused
		want    map[string]any
	}{
		"unknown":  {"", map[string]any{"has_credits": false}},
		"zero":     {"credits-zero.shape.json", map[string]any{"has_credits": false, "balance_observed": true, "currency": "USD"}},
		"negative": {"credits-negative.shape.json", map[string]any{"has_credits": false, "balance": -4.25, "balance_observed": true, "currency": "USD"}},
	} {
		t.Run(name, func(t *testing.T) {
			bodies := map[string]string{"/api/v1/key": openRouterFixture(t, "key-no-limit.shape.json")}
			if c.credits != "" {
				bodies["/api/v1/credits"] = openRouterFixture(t, c.credits)
			}
			installHostStandIn(t, "openrouter.ai", bodies)
			d := newOpenRouterDaemon(t)
			d.answer(true)
			rl := d.sweepUntil("the new reading", func(rl map[string]any) bool { return rl["product"] == "OpenRouter credits" })
			requireFields(t, "credits", rl["credits"], c.want)
			if failure, marked := rl["retrieval_failure"]; marked {
				t.Errorf("retrieval_failure = %v on a complete answer", failure)
			}
		})
	}
}

// The documented example has byok_usage above 0, so its key gets no reading,
// and the leftover one is cleared.
func TestOpenRouterAccountAPI_DocumentedBYOKKeyShowsNoBalance(t *testing.T) {
	standIn := installHostStandIn(t, "openrouter.ai", map[string]string{
		"/api/v1/key":     openRouterFixture(t, "key-response.documented.json"),
		"/api/v1/credits": openRouterFixture(t, "credits-response.documented.json"),
	})
	d := newOpenRouterDaemon(t)
	d.answer(true)
	d.sweepUntil("its leftover balance cleared", noReading)
	if requests, _ := standIn.seen(); len(requests) != 2 {
		t.Errorf("requests = %v, want both endpoints asked", requests)
	}
}

// TestOpenRouterAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production parts through one granted sweep with a loopback-only dial guard
// under the transport. Both requests the daemon would send must stop at the
// dialer, aimed at openrouter.ai:443, and nothing may be published. That is
// the assertion, not an assumption, that this suite does not reach OpenRouter
// even when it runs the code that would.
func TestOpenRouterAccountAPI_ProductionPathNeverLeavesLoopback(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	d := newOpenRouterDaemon(t)
	d.answer(true)

	d.sweepUntil("its leftover balance cleared", noReading)

	refused, allowed := guard.snapshot()
	want := make([]string, len(openrouteraccountapi.Destinations()))
	for i := range want {
		want[i] = "openrouter.ai:443"
	}
	if !slices.Equal(refused, want) {
		t.Fatalf("refused dials = %v, want one per destination: %v", refused, want)
	}
	if allowed == 0 {
		t.Error("no dial was let through; the test's own API reads should have been")
	}
}
