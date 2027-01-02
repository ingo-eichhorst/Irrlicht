package pi

import (
	"path/filepath"
	"testing"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

func modelChange(provider any) map[string]any {
	line := map[string]any{"type": "model_change", "modelId": "m"}
	if provider != nil {
		line["provider"] = provider
	}
	return line
}

func answer(provider any) map[string]any {
	message := map[string]any{"role": "assistant", "stopReason": "stop", "model": "m"}
	if provider != nil {
		message["provider"] = provider
	}
	return map[string]any{"type": "message", "message": message}
}

// Issue #2396: the provider of the session's current model, from both kinds of
// line that name one. The later line counts.
func TestParser_TranscriptProvider(t *testing.T) {
	user := map[string]any{"type": "message", "message": map[string]any{"role": "user", "provider": "zai"}}
	for name, tc := range map[string]struct {
		lines []map[string]any
		want  string
	}{
		"nothing named yet":                     {nil, ""},
		"zai":                                   {[]map[string]any{modelChange("zai")}, session.ProviderZai},
		"kimi-coding":                           {[]map[string]any{modelChange("kimi-coding")}, session.ProviderKimi},
		"openai-codex":                          {[]map[string]any{modelChange("openai-codex")}, session.ProviderOpenAI},
		"an answer names it too":                {[]map[string]any{answer("zai")}, session.ProviderZai},
		"the other region is another product":   {[]map[string]any{modelChange("zai-coding-cn")}, session.ProviderOther},
		"a provider without a plan here":        {[]map[string]any{modelChange("zai"), modelChange("anthropic")}, session.ProviderOther},
		"Irrlicht's own name is not Pi's":       {[]map[string]any{modelChange("kimi")}, session.ProviderOther},
		"back again":                            {[]map[string]any{modelChange("zai"), modelChange("anthropic"), modelChange("zai")}, session.ProviderZai},
		"the answer came from another":          {[]map[string]any{modelChange("zai"), answer("openai-codex")}, session.ProviderOpenAI},
		"an answer without a provider":          {[]map[string]any{modelChange("zai"), answer(nil)}, session.ProviderZai},
		"an answer with an unreadable one":      {[]map[string]any{modelChange("zai"), answer(7.0)}, session.ProviderOther},
		"a model change without a provider":     {[]map[string]any{modelChange("zai"), modelChange(nil)}, session.ProviderOther},
		"a model change with an empty provider": {[]map[string]any{modelChange("zai"), modelChange("")}, session.ProviderOther},
		"a user's message names none":           {[]map[string]any{modelChange("openai-codex"), user}, session.ProviderOpenAI},
	} {
		p := &Parser{}
		for _, line := range tc.lines {
			p.ParseLine(line)
		}
		if got := p.TranscriptProvider(); got != tc.want {
			t.Errorf("%s: provider = %q, want %q", name, got, tc.want)
		}
	}
}

// Only the shared Codex quota needs an identity stamp. A stamp for a plan that
// is polled would lie over its quota at every transcript pass.
func TestParser_APlanProviderIsNotStampedOnTheEvent(t *testing.T) {
	for name := range planProviders {
		if ev := (&Parser{}).ParseLine(modelChange(name)); ev.RateLimit != nil {
			t.Errorf("%s: the model change stamped %+v", name, ev.RateLimit)
		}
	}
}

// A restarted daemon reads on from the offset in its ledger and does not see the
// model change again.
func TestParser_TheProviderSurvivesARestartAndNotARewrite(t *testing.T) {
	path := writeLines(t, []map[string]any{{"type": "session", "cwd": "/w"}, modelChange("zai")})
	before := &Parser{}
	tl := tailer.NewTranscriptTailer(path, before, AdapterName)
	if _, err := tl.TailAndProcess(); err != nil {
		t.Fatal(err)
	}
	after := &Parser{}
	tailer.NewTranscriptTailer(filepath.Clean(path), after, AdapterName).SetLedgerState(tl.GetLedgerState())
	if got := after.TranscriptProvider(); got != session.ProviderZai {
		t.Errorf("after the restart the provider is %q, want %q", got, session.ProviderZai)
	}
	after.ResetForRotation()
	if got := after.TranscriptProvider(); got != "" {
		t.Errorf("after a rewrite the provider is %q before a line was read", got)
	}
}
