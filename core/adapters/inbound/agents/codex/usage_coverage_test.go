package codex

import (
	"encoding/json"
	"testing"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// usageLine is a token_count event whose total_token_usage is totals.
func usageLine(t *testing.T, totals string) map[string]interface{} {
	t.Helper()
	var raw map[string]interface{}
	line := `{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":` + totals + `}}}`
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

// restarted is a new parser with what p's ledger keeps, through its JSON form.
func restarted(t *testing.T, p *Parser) *Parser {
	t.Helper()
	data, err := json.Marshal(p.GetParserLedger())
	if err != nil {
		t.Fatal(err)
	}
	var ledger tailer.ParserLedger
	if err := json.Unmarshal(data, &ledger); err != nil {
		t.Fatal(err)
	}
	next := &Parser{}
	next.SetParserLedger(ledger)
	return next
}

// TestParser_CacheWritesAreTakenOffTheInput uses the numbers of Codex's own test
// (parses_cache_write_token_usage): an input of 100, 40 read and 60 written.
func TestParser_CacheWritesAreTakenOffTheInput(t *testing.T) {
	p := &Parser{}
	ev := p.ParseLine(usageLine(t, `{"input_tokens":100,"cached_input_tokens":40,"cache_write_input_tokens":60,"output_tokens":10}`))
	want := tailer.UsageBreakdown{Output: 10, CacheRead: 40, CacheCreation5m: 60}
	if ev.Contribution == nil || ev.Contribution.Usage != want {
		t.Fatalf("contribution = %+v, want %+v", ev.Contribution, want)
	}
	ev = restarted(t, p).ParseLine(usageLine(t, `{"input_tokens":300,"cached_input_tokens":90,"cache_write_input_tokens":80,"output_tokens":15}`))
	want = tailer.UsageBreakdown{Input: 130, Output: 5, CacheRead: 50, CacheCreation5m: 20}
	if ev.Contribution == nil || ev.Contribution.Usage != want {
		t.Errorf("contribution after a restart = %+v, want %+v", ev.Contribution, want)
	}
}

// TestParser_UsageCoverageFollowsTheFile: what a session's usage counts is what
// its file says, also after a restart (#2374).
func TestParser_UsageCoverageFollowsTheFile(t *testing.T) {
	const (
		withWrites = `{"input_tokens":100,"cached_input_tokens":40,"cache_write_input_tokens":0,"output_tokens":10}`
		noWrites   = `{"input_tokens":90,"cached_input_tokens":40,"output_tokens":9}`
	)
	// Without the count, the input may hold writes.
	writesUnknown := []session.TokenType{session.TokenOutput, session.TokenCacheRead}
	oldLedger := func(cursor tailer.UsageBreakdown) *Parser {
		p := &Parser{}
		p.SetParserLedger(tailer.ParserLedger{CumCursor: &cursor})
		return p
	}
	read := func(lines ...string) *Parser {
		p := &Parser{}
		for _, l := range lines {
			p.ParseLine(usageLine(t, l))
		}
		return p
	}
	legacy := &Parser{}
	legacy.ParseLine(map[string]interface{}{"type": "message", "role": "assistant",
		"usage": map[string]interface{}{"input_tokens": 5.0, "output_tokens": 1.0}})

	for _, tc := range []struct {
		name string
		p    *Parser
		want []session.TokenType
	}{
		{"nothing read yet", read(), session.TokenTypes()},
		{"every total has the count", read(withWrites), session.TokenTypes()},
		{"no total has it", read(noWrites), writesUnknown},
		{"it came later", read(noWrites, withWrites), writesUnknown},
		{"an empty total without it", read(`{"input_tokens":0,"output_tokens":0}`, withWrites), session.TokenTypes()},
		{"usage without a total", legacy, nil},
		{"a ledger from before, with usage", oldLedger(tailer.UsageBreakdown{Input: 1}), writesUnknown},
		{"a ledger from before, without usage", oldLedger(tailer.UsageBreakdown{}), session.TokenTypes()},
	} {
		for _, p := range map[string]*Parser{"": tc.p, " after a restart": restarted(t, tc.p)} {
			cov := p.UsageCoverage()
			if !cov.ExcludesSubagents {
				t.Errorf("%s: ExcludesSubagents = false", tc.name)
			}
			for _, typ := range session.TokenTypes() {
				want := false
				for _, w := range tc.want {
					want = want || w == typ
				}
				if got := cov.Observes(typ); got != want {
					t.Errorf("%s: counts %s = %v, want %v", tc.name, typ, got, want)
				}
			}
		}
	}
}
