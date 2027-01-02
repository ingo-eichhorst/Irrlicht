package main

import (
	"fmt"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents/codex"
)

// codexPipelineChecks are the Codex cases of
// TestHerdrUsage_PipelineKeepsUnknownsNull (#2374). In Codex the input count
// holds what was read from the cache and what was written to it.
var codexPipelineChecks = map[string]func(*testing.T, *usagePipeline){
	"counts all four types and prices them": func(t *testing.T, p *usagePipeline) {
		s := p.answerFor(t, codex.AdapterName, "codex-known", codexModel("gpt-writes-priced"),
			codexUsage(`"input_tokens":1000000,"cached_input_tokens":400000,"cache_write_input_tokens":0,"output_tokens":100000`),
			codexUsage(`"input_tokens":3000000,"cached_input_tokens":1400000,"cache_write_input_tokens":600000,"output_tokens":200000`))
		wantTokens(t, s, 1000000.0, 200000.0, 1400000.0, 600000.0)
		// 1M x 5 + 0.2M x 30 + 1.4M x 0.5 + 0.6M x 6.25
		if got := pipelineField(s, "cost.usd"); got != 15.45 {
			t.Errorf("cost.usd = %v, want 15.45; unavailable = %v", got, s["unavailable"])
		}
	},
	"a file without the cache-write count does not read as 0": func(t *testing.T, p *usagePipeline) {
		s := p.answerFor(t, codex.AdapterName, "codex-old", codexModel("gpt-writes-priced"),
			codexUsage(`"input_tokens":1000,"cached_input_tokens":400,"output_tokens":100`))
		wantTokens(t, s, 600.0, 100.0, 400.0, nil)
		wantNoCost(t, s, "only the token types")
	},
	"a file that gets the count later stays unknown": func(t *testing.T, p *usagePipeline) {
		s := p.answerFor(t, codex.AdapterName, "codex-upgraded", codexModel("gpt-writes-priced"),
			codexUsage(`"input_tokens":1000,"cached_input_tokens":400,"output_tokens":100`),
			codexUsage(`"input_tokens":3000,"cached_input_tokens":1400,"cache_write_input_tokens":0,"output_tokens":200`))
		wantTokens(t, s, 1600.0, 200.0, 1400.0, nil)
		wantNoCost(t, s, "only the token types")
	},
	"cache writes without a price make the cost null": func(t *testing.T, p *usagePipeline) {
		s := p.answerFor(t, codex.AdapterName, "codex-unpriced", codexModel("gpt-writes-unpriced"),
			codexUsage(`"input_tokens":1000,"cached_input_tokens":400,"cache_write_input_tokens":100,"output_tokens":100`))
		wantTokens(t, s, 500.0, 100.0, 400.0, 100.0)
		wantNoCost(t, s, "gpt-writes-unpriced (cache writes)")
	},
	"no cache writes need no price for them": func(t *testing.T, p *usagePipeline) {
		s := p.answerFor(t, codex.AdapterName, "codex-none-written", codexModel("gpt-writes-unpriced"),
			codexUsage(`"input_tokens":1000000,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":0`))
		if got := pipelineField(s, "cost.usd"); got != 5.0 {
			t.Errorf("cost.usd = %v, want 5; unavailable = %v", got, s["unavailable"])
		}
	},
	"a price of 0 is a price": func(t *testing.T, p *usagePipeline) {
		s := p.answerFor(t, codex.AdapterName, "codex-free-writes", codexModel("gpt-writes-free"),
			codexUsage(`"input_tokens":2000000,"cached_input_tokens":0,"cache_write_input_tokens":1000000,"output_tokens":0`))
		if got := pipelineField(s, "cost.usd"); got != 5.0 {
			t.Errorf("cost.usd = %v, want 5; unavailable = %v", got, s["unavailable"])
		}
	},
}

func codexModel(name string) string {
	return fmt.Sprintf(`{"timestamp":"2026-11-21T10:00:00Z","type":"turn_context","payload":{"model":%q}}`, name)
}

// codexUsage is a token_count event with these totals for the session.
func codexUsage(totals string) string {
	return `{"timestamp":"2026-11-21T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{` +
		totals + `},"last_token_usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}}`
}

func wantTokens(t *testing.T, s map[string]any, input, output, cacheRead, cacheWrite any) {
	t.Helper()
	for field, want := range map[string]any{"input": input, "output": output, "cache_read": cacheRead, "cache_write": cacheWrite} {
		if got := pipelineField(s, "tokens."+field); got != want {
			t.Errorf("tokens.%s = %v, want %v; unavailable = %v", field, got, want, s["unavailable"])
		}
	}
}

// wantNoCost requires a null cost whose reason names cause.
func wantNoCost(t *testing.T, s map[string]any, cause string) {
	t.Helper()
	if got := pipelineField(s, "cost.usd"); got != nil {
		t.Errorf("cost.usd = %v, want null", got)
	}
	if reason, _ := s["unavailable"].(map[string]any)["cost.usd"].(string); !strings.Contains(reason, cause) {
		t.Errorf("unavailable[cost.usd] = %q, want it to name %q", reason, cause)
	}
}
