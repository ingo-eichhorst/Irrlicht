package metrics

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// TestClaudeCodeBilling_NotOnThePlan: a Claude Code session whose transcript or
// statusline shows that no subscription pays reports so (issue #2369), and goes
// on doing so after a daemon restart.
func TestClaudeCodeBilling_NotOnThePlan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("IRRLICHT_HOME", "")
	// saveLedger makes the folder only once per process, maybe for another test.
	dir, err := LedgerDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const user = `{"type":"user","timestamp":"2026-08-05T17:30:42Z","message":{"role":"user","content":"hi"}}` + "\n"
	answer := func(id, model string) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-08-05T17:30:44Z","requestId":"req_%[1]s","message":{"id":%[1]q,"role":"assistant","model":%[2]q,"stop_reason":"end_turn","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":10,"output_tokens":1000}}}`+"\n", id, model)
	}
	const tick = "" // in then: a statusline without rate_limits
	second := answer("msg_02", "claude-opus-4-6")
	for name, tc := range map[string]struct {
		transcript string
		then       []string // what follows, each a tick or more transcript
		want       string
	}{
		"Anthropic's own name":             {user + answer("msg_01", "claude-opus-4-6"), nil, ""},
		"a dated name":                     {user + answer("msg_01", "claude-haiku-4-5-20251001"), nil, ""},
		"a local answer":                   {user + answer("msg_01", "<synthetic>"), nil, ""},
		"Bedrock's name":                   {user + answer("msg_01", "us.anthropic.claude-opus-4-6-v1"), nil, session.BillingArrangementBYOK},
		"Bedrock's name without a region":  {user + answer("msg_01", "anthropic.claude-haiku-4-5-20251001-v1:0"), nil, session.BillingArrangementBYOK},
		"Vertex's name":                    {user + answer("msg_01", "claude-sonnet-4-5@20250929"), nil, session.BillingArrangementBYOK},
		"Vertex's message id, plain name":  {user + answer("msg_vrtx_01", "claude-opus-4-6"), nil, session.BillingArrangementBYOK},
		"Bedrock's message id, plain name": {user + answer("msg_bdrk_01", "claude-opus-4-6"), nil, session.BillingArrangementBYOK},
		// Before the first answer since it was started, Claude Code has no quota to
		// report on a subscription either. A resumed session then has old answers.
		"no quota before the first answer": {user, []string{tick}, ""},
		"no quota after the first answer":  {user, []string{tick, second, tick}, session.BillingArrangementBYOK},
		"no quota in a resumed session":    {user + answer("msg_01", "claude-opus-4-6"), []string{tick, tick}, ""},
		"no quota after its next answer":   {user + answer("msg_01", "claude-opus-4-6"), []string{tick, second, tick}, session.BillingArrangementBYOK},
	} {
		t.Run(name, func(t *testing.T) {
			transcript := filepath.Join(t.TempDir(), "s1.jsonl")
			if err := os.WriteFile(transcript, []byte(tc.transcript), 0o600); err != nil {
				t.Fatal(err)
			}
			daemon := func() *Adapter {
				return New(Registry{
					Parsers:      map[string]agents.ParserFactory{claudecode.AdapterName: func() tailer.TranscriptParser { return &claudecode.Parser{} }},
					FallbackName: claudecode.AdapterName,
				})
			}
			arrangement := func(a *Adapter) string {
				m, err := a.ComputeMetrics(transcript, claudecode.AdapterName)
				if err != nil || m == nil {
					t.Fatalf("ComputeMetrics = %v, %v", m, err)
				}
				return m.BillingArrangement
			}
			first := daemon()
			arrangement(first)
			written := tc.transcript
			for _, step := range tc.then {
				if step == tick {
					first.IngestRateLimit(transcript, nil)
					continue
				}
				written += step
				if err := os.WriteFile(transcript, []byte(written), 0o600); err != nil {
					t.Fatal(err)
				}
				arrangement(first)
			}
			if got := arrangement(first); got != tc.want {
				t.Errorf("billing_arrangement = %q, want %q", got, tc.want)
			}
			if got := arrangement(daemon()); got != tc.want {
				t.Errorf("after a restart: billing_arrangement = %q, want %q", got, tc.want)
			}
		})
	}
}
