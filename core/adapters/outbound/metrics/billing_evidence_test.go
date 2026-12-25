package metrics

import (
	"os"
	"path/filepath"
	"testing"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/copilot"
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// TestBillingArrangement_ReachesTheSessionAndSurvivesARestart follows Copilot's
// billing evidence (issue #2011) from the transcript to SessionMetrics, through
// a second Adapter that resumes from the first one's ledger.
func TestBillingArrangement_ReachesTheSessionAndSurvivesARestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("IRRLICHT_HOME", "")
	transcript := filepath.Join(t.TempDir(), "events.jsonl")
	appendLines := func(lines string) {
		f, err := os.OpenFile(transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(lines); err != nil {
			t.Fatal(err)
		}
	}
	daemon := func() *Adapter {
		return New(Registry{
			Parsers:      map[string]agents.ParserFactory{copilot.AdapterName: func() tailer.TranscriptParser { return &copilot.Parser{} }},
			FallbackName: copilot.AdapterName,
		})
	}
	arrangement := func(a *Adapter) string {
		m, err := a.ComputeMetrics(transcript, copilot.AdapterName)
		if err != nil || m == nil {
			t.Fatalf("ComputeMetrics = %v, %v", m, err)
		}
		return m.BillingArrangement
	}

	first := daemon()
	appendLines(`{"type":"session.start","timestamp":"2026-08-05T17:30:40Z","data":{}}
{"type":"session.model_change","timestamp":"2026-08-05T17:30:41Z","data":{"newModel":"gpt-5-mini"}}
{"type":"user.message","timestamp":"2026-08-05T17:30:42Z","data":{"content":"hi"}}
{"type":"assistant.turn_start","timestamp":"2026-08-05T17:30:43Z","data":{}}
{"type":"assistant.message","timestamp":"2026-08-05T17:30:44Z","data":{"model":"gpt-5-mini","content":"hello","outputTokens":3}}
{"type":"assistant.turn_end","timestamp":"2026-08-05T17:30:45Z","data":{}}
`)
	if got := arrangement(first); got != "" {
		t.Fatalf("before any usage reading: billing_arrangement = %q, want none", got)
	}
	appendLines(`{"type":"session.usage_checkpoint","timestamp":"2026-08-05T17:30:46Z","data":{"totalNanoAiu":246065000}}
`)
	if got := arrangement(first); got != session.BillingArrangementPlanAllowance {
		t.Fatalf("after a charged turn: billing_arrangement = %q, want %q", got, session.BillingArrangementPlanAllowance)
	}

	second := daemon()
	appendLines(`{"type":"user.message","timestamp":"2026-08-05T17:31:42Z","data":{"content":"again"}}
`)
	if got := arrangement(second); got != session.BillingArrangementPlanAllowance {
		t.Fatalf("after a daemon restart: billing_arrangement = %q, want the evidence kept", got)
	}
	appendLines(`{"type":"session.model_change","timestamp":"2026-08-05T17:31:43Z","data":{"newModel":"my-own-model"}}
`)
	if got := arrangement(second); got != "" {
		t.Fatalf("after a model change: billing_arrangement = %q, want none", got)
	}
}
