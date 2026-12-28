package main

import (
	"os"
	"testing"
	"time"

	"irrlicht/core/application/services"
)

const deepSeekTestKey = "sk-not-a-real-key-0123456789"

func TestDeepSeekAccountAPI_SweeperIsBuiltOnlyWithItsParts(t *testing.T) {
	api := routedAccountAPIEffects(deepSeekAccountProvider, e2eLog{}, services.NewAccountPoller())
	if api.sweeper(nil, nil, nil, e2eLog{}) == nil {
		t.Fatal("sweeper() returned nil with the production parts; the daemon would start no sweep")
	}
	if newRoutedAccountAPI(deepSeekAccountProvider, services.NewAccountPoller(), nil, nil).sweeper(nil, nil, nil, e2eLog{}) != nil {
		t.Fatal("sweeper() built a sweep with nothing to poll through")
	}
	if routedAccountSweepInterval != time.Minute {
		t.Errorf("sweep interval = %s, but the consent text promises once a minute", routedAccountSweepInterval)
	}
}

func newDeepSeekDaemon(t *testing.T) *routedAccountDaemon {
	t.Helper()
	return newRoutedAccountDaemon(t, deepSeekAccountProvider, "https://api.deepseek.com/anthropic", deepSeekTestKey)
}

// TestDeepSeekAccountAPI_BalanceReachesTheSessionJSON follows one balance
// from the response body to GET /api/v1/sessions through the daemon's own
// wiring, and through the consent row's three states: pending sends nothing,
// granted shows the balance, revoked takes it away.
func TestDeepSeekAccountAPI_BalanceReachesTheSessionJSON(t *testing.T) {
	documented, err := os.ReadFile("../../../replaydata/providers/deepseek/fixtures/balance-response.documented.json")
	if err != nil {
		t.Fatal(err)
	}
	standIn := installHostStandIn(t, "api.deepseek.com", map[string]string{"/user/balance": string(documented)})
	d := newDeepSeekDaemon(t)

	d.sweepUntil("no reading while the permission is pending", noReading)
	if requests, _ := standIn.seen(); len(requests) != 0 {
		t.Fatalf("pending: %v sent before anyone granted the permission", requests)
	}

	d.answer(true)
	rl := d.sweepUntil("the balance", func(rl map[string]any) bool { return rl != nil })
	credits, _ := rl["credits"].(map[string]any)
	for field, want := range map[string]any{
		"has_credits": true, "balance": 110.0, "balance_observed": true, "currency": "CNY",
		"total": 110.0, "granted": 10.0, "topped_up": 100.0,
	} {
		if credits[field] != want {
			t.Errorf("credits.%s = %v, want %v", field, credits[field], want)
		}
	}
	if _, unlimited := credits["unlimited"]; unlimited {
		t.Error("a prepaid balance reads as unlimited")
	}
	assertReadingFields(t, rl, map[string]any{
		"provider": "deepseek", "observation_source": "account_api", "attribution_quality": "confirmed", "quota_scope": "api_key",
	})
	if windows, ok := rl["windows"].([]any); !ok || len(windows) != 0 {
		t.Errorf("windows = %v, want an empty list", rl["windows"])
	}
	if _, named := rl["confirmed_account_ref"]; named {
		t.Errorf("confirmed_account_ref = %v, but the response names no account", rl["confirmed_account_ref"])
	}
	if id, _ := rl["quota_id"].(string); !opaqueQuotaID.MatchString(id) {
		t.Errorf("quota_id = %q, want 16 hex digits of the salted fingerprint", id)
	}
	requests, refused := standIn.seen()
	if len(requests) != 1 || requests[0] != "GET api.deepseek.com/user/balance Bearer "+deepSeekTestKey {
		t.Errorf("requests = %q, want one GET of the documented balance endpoint with the settings file's key", requests)
	}
	if len(refused) != 0 {
		t.Errorf("dials to %v; the balance has one destination", refused)
	}
	d.requireNoKeyStored(deepSeekTestKey)

	d.answer(false)
	d.sweepUntil("no reading after the revoke", noReading)
	if after, _ := standIn.seen(); len(after) != len(requests) {
		t.Errorf("%d request(s) after the revoke", len(after)-len(requests))
	}
}

// assertReadingFields checks that the reading rl, as the sessions API serves it,
// has want's fields with want's values. It may have more.
func assertReadingFields(t *testing.T, rl, want map[string]any) {
	t.Helper()
	for field, value := range want {
		if rl[field] != value {
			t.Errorf("%s = %v, want %v", field, rl[field], value)
		}
	}
}

// An observed zero is a zero on the wire, not an absent balance. "balance"
// itself is omitted at zero (the field's own omitempty), so balance_observed
// is what says it.
func TestDeepSeekAccountAPI_ObservedZeroReachesTheSessionJSON(t *testing.T) {
	installHostStandIn(t, "api.deepseek.com", map[string]string{"/user/balance": `{"is_available":false,"balance_infos":[{"currency":"CNY","total_balance":"0.00","granted_balance":"0.00","topped_up_balance":"0.00"}]}`})
	d := newDeepSeekDaemon(t)
	d.answer(true)

	rl := d.sweepUntil("the zero balance", func(rl map[string]any) bool {
		credits, _ := rl["credits"].(map[string]any)
		return credits["currency"] == "CNY"
	})
	credits, _ := rl["credits"].(map[string]any)
	if credits["balance_observed"] != true || credits["has_credits"] != false {
		t.Fatalf("credits = %v, want an observed balance and has_credits false", credits)
	}
	for _, component := range []string{"total", "granted", "topped_up"} {
		if credits[component] != 0.0 {
			t.Errorf("credits.%s = %v, want 0", component, credits[component])
		}
	}
	if balance, present := credits["balance"]; present {
		t.Errorf("credits.balance = %v, want it omitted at zero", balance)
	}
}

// TestDeepSeekAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production parts through one granted sweep with a loopback-only dial guard
// under the transport. The request the daemon would send must stop at the
// dialer, aimed at api.deepseek.com:443, and the failed first poll must
// publish nothing. That is the assertion, not an assumption, that this suite
// does not reach DeepSeek even when it runs the code that would.
func TestDeepSeekAccountAPI_ProductionPathNeverLeavesLoopback(t *testing.T) {
	guard := installLoopbackOnlyDials(t)
	d := newDeepSeekDaemon(t)
	d.answer(true)

	// The leftover reading is cleared once the poll under the current key has
	// failed, which is what shows the sweep got past the refused dial.
	d.sweepUntil("its leftover balance cleared", noReading)

	refused, _ := guard.snapshot()
	if len(refused) != 1 || refused[0] != "api.deepseek.com:443" {
		t.Fatalf("refused dials = %v, want exactly one to api.deepseek.com:443", refused)
	}
}
