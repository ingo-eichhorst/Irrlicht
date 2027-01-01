package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"irrlicht/core/domain/session"
)

const (
	kimiTestKey = "not-a-real-kimi-key-0123456789"
	kimiPath    = "/coding/v1/usages"
	// kimiRefusal is the body both hosts sent with a 401 to a request without a key
	// (docs/providers/catalog.md, "Kimi (Kimi Code)").
	kimiRefusal = `{"error":{"message":"Invalid Authentication","type":"invalid_authentication_error"}}`
)

var kimiHosts = []string{"api.kimi.com", "api.kimi.ai"}

// kimiBodyFrom is a fixture with its resets moved to after now: a window that has
// reset is not shown.
func kimiBodyFrom(t *testing.T, name string, resets map[string]time.Time) string {
	t.Helper()
	b, err := os.ReadFile("../../../replaydata/providers/kimi/fixtures/" + name)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	for old, reset := range resets {
		if !strings.Contains(body, old) {
			t.Fatalf("%s does not hold %s", name, old)
		}
		body = strings.ReplaceAll(body, old, reset.UTC().Format(time.RFC3339))
	}
	return body
}

// TestKimiAccountAPI_QuotaReachesTheSessionJSON: an answer with used
// ratios, one with counters and one with both, on either host.
func TestKimiAccountAPI_QuotaReachesTheSessionJSON(t *testing.T) {
	now := time.Now().UTC()
	fiveHours, week, month := now.Add(time.Hour), now.Add(120*time.Hour), now.Add(480*time.Hour)
	for shape, tc := range map[string]struct{ body, windows string }{
		"ratios": {
			kimiBodyFrom(t, "usages-ratios.typed.json", map[string]time.Time{
				"2026-09-11T18:00:00Z": fiveHours, "2026-09-17T00:00:00Z": week, "2026-10-01T00:00:00Z": month}),
			fmt.Sprintf("300 min 30%% until %d, 10080 min 20%% until %d, %d min 40%% until %d",
				fiveHours.Unix(), week.Unix(), session.MonthMinutes(month), month.Unix()),
		},
		"counters": {
			kimiBodyFrom(t, "usages-counters.typed.json", map[string]time.Time{
				"2026-07-23T23:27:17.211Z": fiveHours, "2026-07-30T13:27:17.211Z": week}),
			fmt.Sprintf("300 min 0%% until %d, 10080 min 5%% until %d", fiveHours.Unix(), week.Unix()),
		},
		"both": {
			kimiBodyFrom(t, "usages-both.published.json", map[string]time.Time{
				"2026-10-06T13:23:46.915474Z": fiveHours, "2026-10-06T13:23:46Z": fiveHours, "2026-10-22T14:26:29Z": month}),
			fmt.Sprintf("300 min 100%% until %d, %d min 55.31%% until %d", fiveHours.Unix(), session.MonthMinutes(month), month.Unix()),
		},
	} {
		for _, host := range kimiHosts {
			t.Run(shape+"/"+host, planQuotaReading{
				provider: kimiAccountProvider, product: "Kimi Code",
				host: host, path: kimiPath, route: "https://" + host + "/coding/", key: kimiTestKey,
				body: tc.body, windows: tc.windows,
			}.reachesTheSessionJSON)
		}
	}
}

// A refused key shows no quota, and is not asked again at once.
func TestKimiAccountAPI_ARefusedKeyShowsNothing(t *testing.T) {
	standIn := installHostStandIn(t, "api.kimi.ai", map[string]string{kimiPath: kimiRefusal})
	standIn.answerWith(http.StatusUnauthorized)
	d := newRoutedAccountDaemon(t, kimiAccountProvider, "https://api.kimi.ai/coding/", kimiTestKey)
	d.answer(true)
	d.sweepUntil("its leftover reading cleared", noReading)
	d.sweepUntil("still no reading at the next sweep", noReading)
	if requests, _ := standIn.seen(); len(requests) != 1 {
		t.Errorf("requests = %q, want one: the second sweep is inside the backoff", requests)
	}
}

// TestKimiAccountAPI_ProductionPathNeverLeavesLoopback drives the production parts
// through one granted sweep per host with a loopback-only dial guard under the
// transport. The request the daemon would send must stop at the dialer, aimed at the
// route's own host, so this suite does not reach Kimi even when it runs the code that
// would.
func TestKimiAccountAPI_ProductionPathNeverLeavesLoopback(t *testing.T) {
	for _, host := range kimiHosts {
		t.Run(host, func(t *testing.T) {
			guard := installLoopbackOnlyDials(t)
			d := newRoutedAccountDaemon(t, kimiAccountProvider, "https://"+host+"/coding/", kimiTestKey)
			d.answer(true)
			d.sweepUntil("its leftover reading cleared", noReading)
			if refused, _ := guard.snapshot(); len(refused) != 1 || refused[0] != host+":443" {
				t.Fatalf("refused dials = %v, want exactly one to %s:443", refused, host)
			}
		})
	}
}
