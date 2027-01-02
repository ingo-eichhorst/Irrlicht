package capacity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLacksCacheWritePrice: no rate in the entry is not a rate of 0 (#2374).
func TestLacksCacheWritePrice(t *testing.T) {
	const entry = `{"max_input_tokens":1000,"mode":"chat","input_cost_per_token":0.000005,"output_cost_per_token":0.00003`
	models := map[string]ModelCapacity{}
	for name, rest := range map[string]string{
		"none":      `}`,
		"null":      `,"cache_creation_input_token_cost":null}`,
		"zero":      `,"cache_creation_input_token_cost":0}`,
		"priced":    `,"cache_creation_input_token_cost":0.00000625}`,
		"only-hour": `,"cache_creation_input_token_cost_above_1hr":0.00001}`,
	} {
		mc, ok := parseLiteLLMEntry(name, json.RawMessage(entry+rest))
		if !ok {
			t.Fatalf("%s: entry skipped", name)
		}
		models[name] = mc
	}
	cm := NewForTest(models)
	for name, want := range map[string]bool{
		"none": true, "null": true, "zero": false, "priced": false, "only-hour": false, "not in the table": false,
	} {
		if got := cm.LacksCacheWritePrice(name); got != want {
			t.Errorf("LacksCacheWritePrice(%q) = %v, want %v", name, got, want)
		}
	}
}

// Writes without a rate are input tokens that nobody discounts or surcharges, so
// the estimate takes the input rate for them, as it did when the writes were not
// told apart (#2374).
func TestUnpricedCacheWritesCostTheInputRate(t *testing.T) {
	const entry = `{"max_input_tokens":1000,"mode":"chat","input_cost_per_token":0.000005`
	none, _ := parseLiteLLMEntry("none", json.RawMessage(entry+`}`))
	zero, _ := parseLiteLLMEntry("zero", json.RawMessage(entry+`,"cache_creation_input_token_cost":0}`))
	cm := NewForTest(map[string]ModelCapacity{"none": none, "zero": zero})
	for model, want := range map[string]float64{"none": 10, "zero": 0} {
		if got, _ := cm.PricedCostUSD(Tokens{Model: model, CacheCreation: 2_000_000}); got != want {
			t.Errorf("PricedCostUSD(%s) = %v, want %v", model, got, want)
		}
		if got, _ := cm.PricedCostFromBreakdown(TokenBreakdown{Model: model, CacheCreate5m: 1_000_000, CacheCreate1h: 1_000_000}); got != want {
			t.Errorf("PricedCostFromBreakdown(%s) = %v, want %v", model, got, want)
		}
	}
}

// A cache file from before the flag says 0 for "no rate" and for "free". It is
// fetched again, and until that works its zeros are no prices.
func TestACacheFromBeforeTheFlagKnowsNoZeroRate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.json")
	t.Setenv("IRRLICHT_MODEL_CAPACITY_CACHE", path)
	for _, tc := range []struct {
		version string
		want    bool // stale, and the 0 is no price
	}{{"remote-v2", true}, {cacheVersion, false}} {
		text := fmt.Sprintf(`{"fetched_at":%q,"config":{"version":%q,"models":{
			"zero":{"pricing":{"input_per_mtok":5,"cache_creation_per_mtok":0}},
			"priced":{"pricing":{"input_per_mtok":5,"cache_creation_per_mtok":6}},
			"only-hour":{"pricing":{"input_per_mtok":5,"cache_creation_1h_per_mtok":9}},
			"no-pricing":{}}}}`, time.Now().Format(time.RFC3339), tc.version)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := IsCacheStale(); got != tc.want {
			t.Errorf("%s: stale = %v, want %v", tc.version, got, tc.want)
		}
		cm := NewForTest(loadCachedRemoteData().Models)
		for model, want := range map[string]bool{"zero": tc.want, "priced": false, "only-hour": false, "no-pricing": false} {
			if got := cm.LacksCacheWritePrice(model); got != want {
				t.Errorf("%s: LacksCacheWritePrice(%s) = %v, want %v", tc.version, model, got, want)
			}
		}
	}
}
