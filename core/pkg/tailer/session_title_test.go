package tailer

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// titleParser is testParser plus one line type, {"type":"title"}, which it
// turns into a skipped event carrying a SessionTitle — the shape the claudecode
// parser gives its `custom-title` / `ai-title` records (issue #2210). Keeping
// the adapter out of these tests pins the tailer's own precedence rules.
type titleParser struct{ testParser }

func (p *titleParser) ParseLine(raw map[string]interface{}) *ParsedEvent {
	if raw["type"] != "title" {
		return p.testParser.ParseLine(raw)
	}
	text, _ := raw["text"].(string)
	custom, _ := raw["custom"].(bool)
	return &ParsedEvent{
		Timestamp:    ParseTimestamp(raw),
		Skip:         true,
		SessionTitle: &SessionTitle{Text: text, Custom: custom},
	}
}

func newTitleTailer(path string) *TranscriptTailer {
	tl := newTestTailer(path)
	tl.parser = &titleParser{}
	return tl
}

func aiTitle(text string) map[string]interface{} {
	return map[string]interface{}{"type": "title", "text": text}
}

func customTitle(text string) map[string]interface{} {
	return map[string]interface{}{"type": "title", "text": text, "custom": true}
}

func tailTitle(t *testing.T, tl *TranscriptTailer) *SessionMetrics {
	t.Helper()
	m, err := tl.TailAndProcess()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A custom title wins by kind, not by recency: a later generated title never
// replaces it, a newer custom title does — within one pass and across passes.
func TestSessionTitle_CustomOutranksLaterAITitle(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"type": "user", "timestamp": ts(0)},
		aiTitle("Generated one"),
		customTitle("My name"),
		aiTitle("Generated two"),
	})
	tl := newTitleTailer(path)
	if got := tailTitle(t, tl).SessionTitle; got != "My name" {
		t.Fatalf("ai → custom → ai in one pass: SessionTitle = %q, want the custom title", got)
	}

	appendTranscriptLine(t, path, aiTitle("Generated three"))
	if got := tailTitle(t, tl).SessionTitle; got != "My name" {
		t.Errorf("a later ai-title pass: SessionTitle = %q, want the custom title kept", got)
	}

	appendTranscriptLine(t, path, customTitle("Renamed again"))
	if got := tailTitle(t, tl).SessionTitle; got != "Renamed again" {
		t.Errorf("a newer custom title: SessionTitle = %q, want it to replace the old one", got)
	}
}

// Without a custom title, the latest generated title wins.
func TestSessionTitle_LatestAITitleWins(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		aiTitle("First guess"),
		aiTitle("Better guess"),
	})
	if got := tailTitle(t, newTitleTailer(path)).SessionTitle; got != "Better guess" {
		t.Errorf("SessionTitle = %q, want the latest ai title", got)
	}
}

// A title-only pass is a passive upgrade like away_summary: it must not count
// as activity (the detector would otherwise bounce a ready session back to
// working, #329), but its title must still reach the metrics.
func TestSessionTitle_TitleOnlyPassIsNotSubstantive(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		{"type": "user", "timestamp": ts(0)},
		{"type": "assistant", "timestamp": ts(1)},
		{"type": "system", "subtype": "turn_duration", "timestamp": ts(2)},
	})
	tl := newTitleTailer(path)
	if m := tailTitle(t, tl); m.LastEventType != "turn_done" {
		t.Fatalf("pass 1 LastEventType = %q, want turn_done", m.LastEventType)
	}

	appendTranscriptLine(t, path, aiTitle("Lanterns in fog haiku"))
	m := tailTitle(t, tl)
	if !m.NoSubstantiveActivity {
		t.Errorf("title-only pass NoSubstantiveActivity = false, want true")
	}
	if m.LastEventType != "turn_done" {
		t.Errorf("title-only pass LastEventType = %q, want turn_done kept", m.LastEventType)
	}
	if m.SessionTitle != "Lanterns in fog haiku" {
		t.Errorf("title-only pass SessionTitle = %q, want the title surfaced", m.SessionTitle)
	}
}

// The title names the session, not the turn: a real user message — which
// clears the turn-scoped summary, question and away_summary — must keep both
// the title and its custom kind.
func TestSessionTitle_SurvivesUserMessage(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		customTitle("My name"),
	})
	tl := newTitleTailer(path)
	tailTitle(t, tl)

	appendTranscriptLine(t, path, map[string]interface{}{"type": "user", "timestamp": ts(5)})
	m := tailTitle(t, tl)
	if m.UserTurns != 1 {
		t.Fatalf("UserTurns = %d, want 1 — the fixture's user line must register as a user turn "+
			"or this test cannot see the reset it guards against", m.UserTurns)
	}
	if m.SessionTitle != "My name" {
		t.Errorf("after a user message SessionTitle = %q, want the custom title kept", m.SessionTitle)
	}

	appendTranscriptLine(t, path, aiTitle("Generated after the turn"))
	if got := tailTitle(t, tl).SessionTitle; got != "My name" {
		t.Errorf("ai-title after a user message: SessionTitle = %q, want the custom kind to survive the reset", got)
	}
}

// Title text is cleaned to one line, and a title that cleans to nothing is no
// title at all — it neither blanks the current one nor claims the custom kind.
func TestSessionTitle_BlankTitleIsIgnored(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		aiTitle("Fix\n  the\tbuild"),
	})
	tl := newTitleTailer(path)
	if got := tailTitle(t, tl).SessionTitle; got != "Fix the build" {
		t.Fatalf("SessionTitle = %q, want whitespace collapsed to one line", got)
	}

	appendTranscriptLine(t, path, customTitle(" \n\t "))
	if got := tailTitle(t, tl).SessionTitle; got != "Fix the build" {
		t.Errorf("after a blank custom title SessionTitle = %q, want the previous title kept", got)
	}

	appendTranscriptLine(t, path, aiTitle("Ship the fix"))
	if got := tailTitle(t, tl).SessionTitle; got != "Ship the fix" {
		t.Errorf("SessionTitle = %q, want a later ai title to win — a blank custom title must not hold the custom kind", got)
	}
}

// The ledger carries the custom kind across a restart. The restarted tailer
// resumes at LastOffset and never sees the custom-title record again, so
// without the persisted kind the next generated title would replace it.
func TestSessionTitle_LedgerRoundTripKeepsCustomPrecedence(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		aiTitle("Generated one"),
		customTitle("My name"),
	})
	before := newTitleTailer(path)
	tailTitle(t, before)

	raw, err := json.Marshal(before.GetLedgerState())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"session_title":{"text":"My name","custom":true}`) {
		t.Fatalf("persisted ledger lacks the custom title: %s", raw)
	}
	var restored LedgerState
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}

	after := newTitleTailer(path)
	after.SetLedgerState(restored)
	if got := tailTitle(t, after).SessionTitle; got != "My name" {
		t.Errorf("resume-at-EOF pass SessionTitle = %q, want the persisted title surfaced", got)
	}

	appendTranscriptLine(t, path, aiTitle("Generated two"))
	if got := tailTitle(t, after).SessionTitle; got != "My name" {
		t.Errorf("ai-title after restart: SessionTitle = %q, want the persisted custom title kept", got)
	}
}

// The title is derived from the file's content, so an in-place rewrite drops
// it with the other accumulators and the re-read from byte 0 re-derives it.
func TestSessionTitle_ResetsOnRewrite(t *testing.T) {
	path := writeTranscriptLines(t, []map[string]interface{}{
		customTitle("Old custom name"),
	})
	tl := newTitleTailer(path)
	tailTitle(t, tl)

	rewritten := writeTranscriptLines(t, []map[string]interface{}{
		aiTitle("New generated name"),
		{"type": "padding", "pad": strings.Repeat("x", 2000)},
	})
	data, err := os.ReadFile(rewritten)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if got := tailTitle(t, tl).SessionTitle; got != "New generated name" {
		t.Errorf("after an in-place rewrite SessionTitle = %q, want the rewritten file's title — "+
			"the rotation reset must drop the old custom title", got)
	}
}
