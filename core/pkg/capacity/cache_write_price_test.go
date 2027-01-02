package capacity

import (
	"encoding/json"
	"testing"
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
