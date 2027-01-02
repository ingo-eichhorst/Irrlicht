package metrics

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"irrlicht/core/adapters/inbound/agents"
	"irrlicht/core/adapters/inbound/agents/claudecode"
	"irrlicht/core/internal/stringfields"
	"irrlicht/core/pkg/tailer"
)

// keptLedgerStrings lists the string fields of a ledger that stay when the text
// is dropped: ids, paths, model and version names, fixed words.
var keptLedgerStrings = []string{
	"AgentVersion",
	"BackgroundDeadlines.key",
	"BackgroundProcs",
	"BackgroundProcs.key",
	"CumByModel.key",
	"LastEventType",
	"ModelName",
	"OpenBackgroundAgents",
	"ParserState.CWD",
	"ParserState.LastRequestID",
	"ParserState.Provider", // one of the session.Provider constants, never the transcript's own word
	"ParserState.UnsupportedFormatVersion",
	"PendingBashPolls",
	"PendingBashPolls.key",
	"PendingTaskCreates",
	"PendingTaskCreates.key",
	"SessionError.Class",
	"SessionError.Phase",
	"Tasks.ID",
	"Tasks.Status",
}

func TestDropText_LeavesNoUnlistedLedgerText(t *testing.T) {
	var s tailer.LedgerState
	stringfields.Fill(&s)
	dropText(&s)
	if got := stringfields.Left(s); !slices.Equal(got, keptLedgerStrings) {
		t.Errorf("strings left after dropText:\n%s", strings.Join(got, "\n"))
	}
}

// TestDropText_TripwireSeesANewLedgerField is the mutation for the test above.
func TestDropText_TripwireSeesANewLedgerField(t *testing.T) {
	grown := struct {
		tailer.LedgerState
		Remark string
	}{}
	stringfields.Fill(&grown)
	dropText(&grown.LedgerState)
	if got := stringfields.Left(grown); slices.Equal(got, keptLedgerStrings) || !slices.Contains(got, "Remark") {
		t.Errorf("a new text field was not noticed: %v", got)
	}
}

// word is in every text of the transcript below.
const word = "zqsecret"

const ledgerTextTranscript = `{"type":"user","uuid":"u1","timestamp":"2027-01-01T10:00:00.000Z","cwd":"/w","message":{"role":"user","content":"Please read zqsecret"}}
{"type":"ai-title","aiTitle":"Read zqsecret"}
{"type":"assistant","uuid":"a1","timestamp":"2027-01-01T10:00:05.000Z","cwd":"/w","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"%s"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}}
{"type":"system","subtype":"turn_duration","uuid":"s1","timestamp":"2027-01-01T10:00:06.000Z","durationMs":4000}
`

// ledgerRig is a transcript ending in text, and a ledger directory.
func ledgerRig(t *testing.T, text string) (transcript string) {
	t.Helper()
	old := ledgerDirOverride
	SetLedgerDir(t.TempDir())
	t.Cleanup(func() { ledgerDirOverride = old })
	transcript = filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(transcript, fmt.Appendf(nil, ledgerTextTranscript, text), 0o644); err != nil {
		t.Fatal(err)
	}
	return transcript
}

func claudeAdapter(ledgersWithoutText bool) *Adapter {
	return New(Registry{
		Parsers:            map[string]agents.ParserFactory{claudecode.AdapterName: func() tailer.TranscriptParser { return &claudecode.Parser{} }},
		FallbackName:       claudecode.AdapterName,
		LedgersWithoutText: ledgersWithoutText,
	})
}

func compute(t *testing.T, a *Adapter, transcript string) (waiting bool, tokens int64) {
	t.Helper()
	m, err := a.ComputeMetrics(transcript, claudecode.AdapterName)
	if err != nil || m == nil {
		t.Fatalf("ComputeMetrics = %v, %v", m, err)
	}
	return m.IsWaitingForUserInput(), m.CumInputTokens
}

func ledgerHasWord(t *testing.T, transcript string) bool {
	t.Helper()
	data, err := os.ReadFile(ledgerPath(transcript))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(data), word)
}

func TestKeepLedgerText(t *testing.T) {
	transcript := ledgerRig(t, "I read zqsecret.")
	a := claudeAdapter(true)
	compute(t, a, transcript)
	if ledgerHasWord(t, transcript) {
		t.Fatal("the first ledger has text, before anyone said it may")
	}
	a.KeepLedgerText(transcript, true)
	if !ledgerHasWord(t, transcript) {
		t.Error("the ledger has no text although it may, so a restart would lose the title")
	}
	a.KeepLedgerText(transcript, false)
	if ledgerHasWord(t, transcript) {
		t.Error("the text stayed in the ledger after it was no longer allowed")
	}
	a.PurgeDeadBackgroundProcs(transcript, []string{"/x"})
	a.PurgeDeadBackgroundPIDs(transcript, []string{"1"})
	if ledgerHasWord(t, transcript) {
		t.Error("another way to save the ledger wrote the text")
	}
}

// Without numbers-only folders nobody asks, and nothing is dropped.
func TestKeepLedgerText_Off(t *testing.T) {
	transcript := ledgerRig(t, "I read zqsecret.")
	a := claudeAdapter(false)
	compute(t, a, transcript)
	a.KeepLedgerText(transcript, false)
	if !ledgerHasWord(t, transcript) {
		t.Error("the ledger lost its text with the mode off")
	}
}

// The next daemon classifies from the ledger, so what the last message asked
// for has to survive its text, however the agent asked.
func TestDropLedgerText_NextDaemonStillKnowsTheQuestion(t *testing.T) {
	for text, want := range map[string]bool{
		"I read zqsecret. Shall I go on?": true,
		`I read zqsecret. <!-- {\"marker\":\"irrlicht-question\",\"question\":\"zqsecret now\"} -->`: true,
		"I read zqsecret.": false,
	} {
		transcript := ledgerRig(t, text)
		compute(t, claudeAdapter(false), transcript)
		waiting, tokens := compute(t, claudeAdapter(false), transcript) // a restart with the text
		if waiting != want {
			t.Fatalf("%q: waiting = %v with the text, want %v", text, waiting, want)
		}
		if err := DropLedgerText(transcript); err != nil {
			t.Fatal(err)
		}
		if ledgerHasWord(t, transcript) {
			t.Errorf("%q: the text is still in the ledger", text)
		}
		if got, n := compute(t, claudeAdapter(true), transcript); got != want || n != tokens {
			t.Errorf("%q: after a restart waiting = %v and %d tokens, want %v and %d", text, got, n, want, tokens)
		}
	}
}

// A question asked with the marker stands until the user answers it, whatever
// the agent writes after it in the same turn. A restart in between must not
// shorten that.
func TestKeepLedgerText_MarkedQuestionOutlivesARestartInTheTurn(t *testing.T) {
	const asked = `{"type":"user","uuid":"u1","timestamp":"2027-01-01T10:00:00.000Z","cwd":"/w","message":{"role":"user","content":"Please read zqsecret"}}
{"type":"assistant","uuid":"a1","timestamp":"2027-01-01T10:00:05.000Z","cwd":"/w","message":{"id":"m1","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"I look. <!-- {\"marker\":\"irrlicht-question\",\"question\":\"zqsecret now\"} -->"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}}
`
	const turnEnd = `{"type":"user","uuid":"u2","timestamp":"2027-01-01T10:00:06.000Z","cwd":"/w","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
{"type":"assistant","uuid":"a2","timestamp":"2027-01-01T10:00:07.000Z","cwd":"/w","message":{"id":"m2","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"The listing is above."}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}}
{"type":"system","subtype":"turn_duration","uuid":"s1","timestamp":"2027-01-01T10:00:08.000Z","durationMs":4000}
`
	const answer = `{"type":"user","uuid":"u3","timestamp":"2027-01-01T10:01:00.000Z","cwd":"/w","message":{"role":"user","content":"Yes"}}
{"type":"assistant","uuid":"a3","timestamp":"2027-01-01T10:01:07.000Z","cwd":"/w","message":{"id":"m3","role":"assistant","model":"claude-opus-4-6","content":[{"type":"text","text":"Done."}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}}
`
	for _, withoutText := range []bool{false, true} {
		transcript := ledgerRig(t, "")
		for i, step := range []struct {
			lines   string
			waiting bool
		}{{asked, true}, {turnEnd, true}, {answer, false}} {
			flags := os.O_APPEND
			if i == 0 {
				flags = os.O_TRUNC
			}
			f, err := os.OpenFile(transcript, flags|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteString(step.lines)
			if err := errors.Join(err, f.Close()); err != nil {
				t.Fatal(err)
			}
			// A new adapter each time: the daemon was restarted.
			if got, _ := compute(t, claudeAdapter(withoutText), transcript); got != step.waiting {
				t.Errorf("ledger without text %v, step %d: waiting = %v, want %v", withoutText, i, got, step.waiting)
			}
			if withoutText && ledgerHasWord(t, transcript) {
				t.Errorf("step %d: the question's text is in the ledger", i)
			}
		}
	}
}

func TestDropLedgerText_UnreadableOrMissing(t *testing.T) {
	transcript := ledgerRig(t, "")
	if err := DropLedgerText(transcript); err != nil {
		t.Errorf("no ledger: %v", err)
	}
	for name, body := range map[string]string{
		"older schema": `{"schema_version":3,"first_user_text":"zqsecret"}`, "cut off": `{"first_user_text":"zqsecret`,
	} {
		if err := os.WriteFile(ledgerPath(transcript), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := DropLedgerText(transcript); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(ledgerPath(transcript)); !os.IsNotExist(err) {
			t.Errorf("%s: the file is still there", name)
		}
	}
}
