package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	minimaxTestKey = "sk-cp-not-a-real-key-0123456789"
	minimaxPath    = "/backend/account/token_plan/remains_percent"
)

// minimaxBodyFrom is the documented example with its two resets moved to one
// hour and five days from now: a window that has reset is not published.
func minimaxBodyFrom(t *testing.T, now time.Time) string {
	t.Helper()
	b, err := os.ReadFile("../../../replaydata/providers/minimax/fixtures/remains-percent.documented.json")
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for old, reset := range map[string]time.Time{"1796731215319": now.Add(time.Hour), "1797274352477": now.Add(120 * time.Hour)} {
		if strings.Count(body, old) != 1 {
			t.Fatalf("the documented example does not hold %s once", old)
		}
		body = strings.Replace(body, old, fmt.Sprint(reset.UnixMilli()), 1)
	}
	return body
}

// TestMinimaxAccountAPI_QuotaReachesTheSessionJSON follows one reading per
// region from the response body to GET /api/v1/sessions through the daemon's
// own wiring, and through the consent row's three states: pending sends
// nothing, granted shows the quota, revoked takes it away. The stand-in answers
// for the route's own host only, so a request to the other region is a refused
// dial.
func TestMinimaxAccountAPI_QuotaReachesTheSessionJSON(t *testing.T) {
	for _, host := range []string{"api.minimax.io", "api.minimax.cn"} {
		t.Run(host, func(t *testing.T) {
			now := time.Now()
			standIn := installHostStandIn(t, host, map[string]string{minimaxPath: minimaxBodyFrom(t, now)})
			d := newRoutedAccountDaemon(t, minimaxAccountProvider, "https://"+host+"/anthropic", minimaxTestKey)

			d.sweepUntil("no reading while the permission is pending", noReading)
			if requests, refused := standIn.seen(); len(requests)+len(refused) != 0 {
				t.Fatalf("pending: %v sent, %v dialled before anyone granted the permission", requests, refused)
			}

			d.answer(true)
			rl := d.sweepUntil("the quota", func(rl map[string]any) bool { return rl != nil })
			assertDocumentedQuota(t, rl, now)
			requests, refused := standIn.seen()
			if len(requests) != 1 || requests[0] != "GET "+host+minimaxPath+" Bearer "+minimaxTestKey {
				t.Errorf("requests = %q, want one GET of the documented address with the settings file's key", requests)
			}
			if len(refused) != 0 {
				t.Errorf("dials to %v; the key belongs to %s", refused, host)
			}
			d.requireNoKeyStored(minimaxTestKey)

			d.answer(false)
			d.sweepUntil("no reading after the revoke", noReading)
			if after, _ := standIn.seen(); len(after) != len(requests) {
				t.Errorf("%d request(s) after the revoke", len(after)-len(requests))
			}
		})
	}
}

// assertDocumentedQuota checks that rl is the reading of minimaxBodyFrom(t, now):
// its two windows, its identity, and no field the response does not name.
func assertDocumentedQuota(t *testing.T, rl map[string]any, now time.Time) {
	t.Helper()
	windows, _ := rl["windows"].([]any)
	var got []string
	for _, w := range windows {
		w := w.(map[string]any)
		got = append(got, fmt.Sprintf("%v min %v%% until %.0f", w["window_minutes"], w["used_percent"], w["resets_at"]))
	}
	want := fmt.Sprintf("300 min 8%% until %d, 10080 min 19%% until %d", now.Add(time.Hour).Unix(), now.Add(120*time.Hour).Unix())
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("windows = %s, want %s", s, want)
	}
	assertReadingFields(t, rl, map[string]any{
		"provider": "minimax", "product": "MiniMax Coding Plan", "observation_source": "account_api", "attribution_quality": "confirmed",
	})
	for _, field := range []string{"plan_type", "confirmed_account_ref", "quota_id", "credits", "reached_type"} {
		if v, present := rl[field]; present {
			t.Errorf("%s = %v, but the response does not name one", field, v)
		}
	}
}

// Target of K2 in tools/lib/minimax-coding-plan-mutations_test.sh: with the permission granted, a pay-as-you-go key on the same
// host still sends nothing.
func TestMinimaxAccountAPI_PayAsYouGoKeySendsNothing(t *testing.T) {
	const key = "sk-api-not-a-real-key-0123456789"
	standIn := installHostStandIn(t, "api.minimax.io", map[string]string{minimaxPath: minimaxBodyFrom(t, time.Now())})
	d := newRoutedAccountDaemon(t, minimaxAccountProvider, "https://api.minimax.io/anthropic", key)
	d.answer(true)

	// The leftover reading is cleared by a sweep that saw the grant and then
	// refused the key, which is what shows that the sweep ran.
	d.sweepUntil("its leftover reading cleared", noReading)

	if requests, refused := standIn.seen(); len(requests)+len(refused) != 0 {
		t.Errorf("requests = %q, dials = %v, want none", requests, refused)
	}
	d.requireNoKeyStored(key)
}

// A 200 that refuses the key is no reading: end to end, the session shows
// nothing instead of an empty or zero quota.
func TestMinimaxAccountAPI_ARefusalInA200ShowsNothing(t *testing.T) {
	standIn := installHostStandIn(t, "api.minimax.io", map[string]string{minimaxPath: `{"base_resp":{"status_code":1016,"status_msg":"invalid api key"}}`})
	d := newRoutedAccountDaemon(t, minimaxAccountProvider, "https://api.minimax.io/anthropic", minimaxTestKey)
	d.answer(true)
	d.sweepUntil("its leftover reading cleared", noReading)
	d.sweepUntil("still no reading at the next sweep", noReading)
	if requests, _ := standIn.seen(); len(requests) != 1 {
		t.Errorf("requests = %q, want one: the second sweep is inside the backoff", requests)
	}
}

// TestMinimaxAccountAPI_ProductionPathNeverLeavesLoopback drives the
// production parts through one granted sweep per region with a loopback-only
// dial guard under the transport. The request the daemon would send must stop
// at the dialer, aimed at the route's own host. That is the assertion, not an
// assumption, that this suite does not reach MiniMax even when it runs the code
// that would.
func TestMinimaxAccountAPI_ProductionPathNeverLeavesLoopback(t *testing.T) {
	for _, host := range []string{"api.minimax.io", "api.minimax.cn"} {
		t.Run(host, func(t *testing.T) {
			guard := installLoopbackOnlyDials(t)
			d := newRoutedAccountDaemon(t, minimaxAccountProvider, "https://"+host+"/anthropic", minimaxTestKey)
			d.answer(true)
			d.sweepUntil("its leftover reading cleared", noReading)
			if refused, _ := guard.snapshot(); len(refused) != 1 || refused[0] != host+":443" {
				t.Fatalf("refused dials = %v, want exactly one to %s:443", refused, host)
			}
		})
	}
}
