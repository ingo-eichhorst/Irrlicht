package accountquota_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/adapters/outbound/copilotaccountapi"
	"irrlicht/core/adapters/outbound/deepseekaccountapi"
	"irrlicht/core/adapters/outbound/kimiaccountapi"
	"irrlicht/core/adapters/outbound/minimaxaccountapi"
	"irrlicht/core/adapters/outbound/mistralvibe"
	"irrlicht/core/adapters/outbound/museaccountapi"
	"irrlicht/core/adapters/outbound/openrouteraccountapi"
	"irrlicht/core/adapters/outbound/zaiaccountapi"
	"irrlicht/core/domain/session"
)

// quotaParsers reads a provider's answer about the user's quota. Each value is
// what the daemon goes on to use.
var quotaParsers = map[string]func([]byte) (any, error){
	"anthropic": func(b []byte) (any, error) {
		kept, err := claudeusage.Keep(b)
		if err != nil {
			return nil, err
		}
		return claudeusage.Limits(kept, fuzzNow)
	},
	"antigravity": func(b []byte) (any, error) {
		return antigravityusage.BuildSnapshot(b, antigravityusage.PoolGemini, fuzzNow)
	},
	"copilot": func(b []byte) (any, error) { return copilotaccountapi.BuildSnapshot(b, fuzzNow) },
	"deepseek": func(b []byte) (any, error) {
		return deepseekaccountapi.BuildSnapshot(b, fuzzNow)
	},
	"kimi":               func(b []byte) (any, error) { return kimiaccountapi.BuildSnapshot(b, fuzzNow) },
	"meta":               func(b []byte) (any, error) { return museaccountapi.BuildSnapshot(b, fuzzNow) },
	"minimax":            func(b []byte) (any, error) { return minimaxaccountapi.BuildSnapshot(b, fuzzNow) },
	"mistral":            func(b []byte) (any, error) { return mistralvibe.BuildSnapshot(b, fuzzNow) },
	"openrouter credits": func(b []byte) (any, error) { return openrouteraccountapi.ParseCredits(b) },
	"openrouter key":     func(b []byte) (any, error) { return openrouteraccountapi.ParseKey(b) },
	"zai":                func(b []byte) (any, error) { return zaiaccountapi.BuildSnapshot(b, fuzzNow) },
}

// fuzzNow lies in the usage window of the MiniMax fixture, which its parser
// refuses once the window is over.
var fuzzNow = time.UnixMilli(1796729661813).UTC()

// FuzzQuotaResponse feeds one body to a provider's parser. It must not panic,
// and a value it accepts must survive the JSON the daemon sends to the
// dashboard, which has no infinity and no NaN. A window it accepts must not end
// more than a year after the answer. Seeds are the answers in
// replaydata/providers/ and those written here, each tried on every parser.
// .github/workflows/fuzz.yml mutates them every night.
func FuzzQuotaResponse(f *testing.F) {
	names := make([]string, 0, len(quotaParsers))
	for name := range quotaParsers {
		names = append(names, name)
	}
	slices.Sort(names)
	accepted := map[string]bool{}
	for _, body := range quotaSeeds(f) {
		for i, name := range names {
			f.Add(uint8(i), body)
			if _, err := quotaParsers[name](body); err == nil {
				accepted[name] = true
			}
		}
	}
	for _, name := range names {
		if !accepted[name] {
			f.Errorf("%s: no seed is a valid answer, so mutations start from refused input only", name)
		}
	}

	f.Fuzz(func(t *testing.T, which uint8, body []byte) {
		name := names[int(which)%len(names)]
		got, err := quotaParsers[name](body)
		if err != nil {
			return
		}
		if _, err := json.Marshal(got); err != nil {
			t.Fatalf("%s: accepted an answer that cannot be sent on: %v\n%s", name, err, body)
		}
		checkWindowsEndWithinAYear(t, name, body, got)
	})
}

// quotaSeeds are the provider fixtures and the answers written here.
func quotaSeeds(f *testing.F) [][]byte {
	f.Helper()
	fixtures, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "replaydata", "providers", "*", "fixtures", "*.json"))
	if err != nil {
		f.Fatal(err)
	}
	bodies := [][]byte{
		// Two fixtures hold less than the answer their parser reads: Meta's has
		// no usage, and Mistral's is without its envelope.
		[]byte(`{"is_subs_active":true,"subs_usage":{"window":{"used_percent":1,"resets_at":1796731215},"weekly":{"used_percent":2.5,"window_duration_mins":10080,"resets_at":1797274352}}}`),
		[]byte(`[{"result":{"data":{"json":{"usage_percentage":0.08,"payg_enabled":false,"reset_at":"2027-01-01T00:00:00Z"}}}}]`),
		// Kimi's fixtures end before fuzzNow, so these are its ratios, its counters and
		// both again.
		[]byte(`{"usages":{"limit_5h":{"used_ratio":0.3,"reset_time":"2026-12-08T15:00:00Z"},"limit_7d":{"used_ratio":"0.2","reset_time":"2026-12-14T00:00:00Z"},"limit_month_total":{"used_ratio":0.4,"reset_time":"2027-01-01T00:00:00Z"}}}`),
		[]byte(`{"usage":{"limit":"100","used":"5","remaining":"95","resetTime":"2026-12-14T00:00:00Z"},"limits":[{"window":{"duration":300,"timeUnit":"TIME_UNIT_MINUTE"},"detail":{"limit":100,"remaining":60,"resetTime":"2026-12-08T15:00:00Z"}}]}`),
		[]byte(`{"usage":{"limit":100,"used":19,"resetTime":"2026-12-14T00:00:01.45Z"},"usages":{"limit_7d":{"used_ratio":0,"reset_time":"2026-12-14T00:00:00Z"}}}`),
		// Two finite numbers whose difference is not.
		[]byte(`{"data":{"total_credits":1.7e308,"total_usage":-1.7e308}}`),
	}
	for _, path := range fixtures {
		body, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	return bodies
}

// checkWindowsEndWithinAYear fails t when got, what name's parser made of body,
// has a window that ends more than a year after fuzzNow.
func checkWindowsEndWithinAYear(t *testing.T, name string, body []byte, got any) {
	t.Helper()
	var resets []int64
	switch got := got.(type) {
	case session.RateLimitSnapshot:
		for _, w := range got.Windows {
			resets = append(resets, w.ResetsAt)
		}
	case []session.ModelLimit:
		for _, l := range got {
			resets = append(resets, l.ResetsAt)
		}
	}
	for _, reset := range resets {
		if reset > fuzzNow.AddDate(1, 0, 1).Unix() {
			t.Fatalf("%s: accepted a window that ends in the year %d\n%s", name, time.Unix(reset, 0).UTC().Year(), body)
		}
	}
}

// TestQuotaParsers_RefuseAResetNobodyHas: no plan has a window that ends years
// from now, so an answer that names one is not a reading. The clients would
// show it as a reset in millions of hours. Every body here is accepted with a
// reset one day ahead, so that the reset alone is what gets it refused.
func TestQuotaParsers_RefuseAResetNobodyHas(t *testing.T) {
	millis := func(at time.Time) string { return strconv.FormatInt(at.UnixMilli(), 10) }
	seconds := func(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }
	rfc3339 := func(at time.Time) string { return at.Format(time.RFC3339) }
	providers := map[string]struct {
		body  string // %s is the reset
		reset func(time.Time) string
	}{
		"antigravity": {`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{"id":"gemini-weekly","remaining_fraction":0.5,"reset_time":"%s"}]}]}}}`, rfc3339},
		"copilot":     {`{"token_based_billing":true,"access_type_sku":"plus_monthly_subscriber_quota","copilot_plan":"individual_pro","quota_snapshots":{"premium_interactions":{"entitlement":100,"quota_remaining":40,"unlimited":false,"quota_reset_at":%s}}}`, seconds},
		"kimi":        {`{"usages":{"limit_7d":{"used_ratio":0.2,"reset_time":"%s"}}}`, rfc3339},
		"meta":        {`{"is_subs_active":true,"subs_usage":{"window":{"used_percent":1,"resets_at":%s}}}`, seconds},
		"minimax":     {`{"model_remains":[{"model_name":"general","current_weekly_used_percent":"8%%","current_weekly_total_percent":"100%%","current_weekly_status":1,"weekly_end_time":%s}],"base_resp":{"status_code":0}}`, millis},
		"mistral":     {`[{"result":{"data":{"json":{"usage_percentage":0.08,"payg_enabled":false,"reset_at":"%s"}}}}]`, rfc3339},
		"zai":         {`{"code":200,"success":true,"data":{"level":"lite","limits":[{"type":"CREDIT_LIMIT","unit":6,"number":1,"usage":10000,"currentValue":2,"remaining":9997,"percentage":1,"nextResetTime":%s}]}}`, millis},
	}
	for name, p := range providers {
		answer := func(reset string) (session.RateLimitSnapshot, error) {
			got, err := quotaParsers[name]([]byte(fmt.Sprintf(p.body, reset)))
			snap, _ := got.(session.RateLimitSnapshot)
			return snap, err
		}
		tomorrow := fuzzNow.AddDate(0, 0, 1)
		if snap, err := answer(p.reset(tomorrow)); err != nil || len(snap.Windows) != 1 || snap.Windows[0].ResetsAt != tomorrow.Unix() {
			t.Errorf("%s: a reset tomorrow gives %+v, %v; the cases below need this body accepted", name, snap.Windows, err)
			continue
		}
		far := map[string]string{
			"in two years":     p.reset(fuzzNow.AddDate(2, 0, 0)),
			"in the year 9999": p.reset(time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)),
		}
		if !strings.Contains(p.body, `"%s"`) { // a reset in quotes is text, which has no year above 9999
			far["at the largest number"] = strconv.FormatInt(math.MaxInt64, 10)
		}
		for when, reset := range far {
			if snap, err := answer(reset); err == nil {
				t.Errorf("%s: accepted a reset %s: %+v", name, when, snap.Windows)
			}
		}
	}
}
