package copilot

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// feedBilling runs events through a fresh parser. An event is its type, or for
// a usage reading "checkpoint 5" / "shutdown 5" with the running total. A "*"
// before the type puts a subagent's agentId on it.
func feedBilling(t *testing.T, p *Parser, events ...string) {
	t.Helper()
	short := map[string]string{
		"start": evSessionStart, "resume": evSessionResume, "model": evModelChange, "auto": evAutoModeResolved,
		"turn": evTurnStart, "message": evAssistantMessage, "compaction": evCompactionStart,
		"checkpoint": evUsageCheckpoint, "shutdown": evShutdown, "user": evUserMessage,
		"started": "subagent.started", "completed": "subagent.completed", "failed": "subagent.failed",
		"selected": "subagent.selected", "deselected": "subagent.deselected",
	}
	for _, e := range events {
		e, bySubagent := strings.CutPrefix(e, "*")
		name, total, hasTotal := strings.Cut(e, " ")
		typ, ok := short[name]
		if !ok {
			t.Fatalf("no event called %q", name)
		}
		data := `{"newModel":"m","chosenModel":"m","model":"m"`
		if hasTotal {
			data += `,"totalNanoAiu":` + total
		}
		var raw map[string]any
		if err := json.Unmarshal([]byte(`{"type":"`+typ+`","timestamp":"2026-08-05T17:30:40Z","data":`+data+`}}`), &raw); err != nil {
			t.Fatal(err)
		}
		if bySubagent {
			raw["agentId"] = "call_1"
		}
		p.ParseLine(raw)
	}
}

// TestBillingEvidence_NeedsARiseSinceTheLastModelChange is the rule in cases.
// The rows whose names tools/lib/copilot-quota-mutations_test.sh quotes are the
// targets of its evidence mutations.
func TestBillingEvidence_NeedsARiseSinceTheLastModelChange(t *testing.T) {
	const charged = session.BillingArrangementPlanAllowance
	cases := []struct {
		name   string
		events []string
		want   string
	}{
		{"nothing read yet", []string{"start", "model", "auto", "user", "turn", "message"}, ""},
		{"a first turn Copilot charged", []string{"start", "model", "auto", "user", "turn", "message", "checkpoint 5"}, charged},
		{"the shutdown that repeats the last checkpoint", []string{"start", "model", "turn", "message", "checkpoint 5", "shutdown 5"}, charged},
		{"a second turn under way", []string{"start", "model", "turn", "message", "checkpoint 5", "user", "turn", "message"}, charged},

		{"a user's own model from the start", []string{"start", "model", "turn", "message", "checkpoint 0"}, ""},
		{"a total above zero after a switch to the user's own model",
			[]string{"start", "model", "turn", "message", "checkpoint 5", "model", "turn", "message", "checkpoint 5"}, ""},
		{"right after a model change", []string{"start", "model", "turn", "message", "checkpoint 5", "model"}, ""},
		{"right after the router changed the model", []string{"start", "model", "turn", "message", "checkpoint 5", "auto"}, ""},
		{"right after a resume", []string{"start", "model", "turn", "message", "checkpoint 5", "shutdown 5", "resume"}, ""},
		{"back on a Copilot model", []string{"start", "model", "turn", "message", "checkpoint 5", "model", "turn", "message", "checkpoint 5", "model", "turn", "message", "checkpoint 9"}, charged},
		{"a resumed session Copilot charged again", []string{"start", "model", "turn", "message", "checkpoint 5", "shutdown 5", "resume", "auto", "turn", "message", "checkpoint 7"}, charged},
		{"a charge that belongs to the model before the change",
			[]string{"start", "model", "turn", "message", "model", "turn", "message", "checkpoint 5"}, ""},
		{"a turn no message came back for, charged before the change",
			[]string{"start", "model", "turn", "model", "checkpoint 5"}, ""},
		{"a compaction charged before the change", []string{"start", "model", "compaction", "model", "checkpoint 5"}, ""},
		{"a reply without a turn start, charged before the change", []string{"start", "model", "message", "model", "checkpoint 5"}, ""},
		{"a turn that charged nothing", []string{"start", "model", "turn", "message", "checkpoint 5", "turn", "message", "checkpoint 5"}, ""},

		{"a subagent's charge while the main model may be the user's own",
			[]string{"start", "model", "turn", "message", "*started", "*message", "*completed", "turn", "message", "checkpoint 5"}, ""},
		{"a subagent still at work when the user switched to their own model",
			[]string{"start", "model", "turn", "message", "checkpoint 5", "turn", "*started", "message", "checkpoint 7", "model", "turn", "message", "checkpoint 9"}, ""},
		{"a subagent still at work after the next reading",
			[]string{"start", "model", "turn", "*started", "message", "checkpoint 5", "turn", "message", "checkpoint 9"}, ""},
		{"a subagent known by its reply alone", []string{"start", "model", "turn", "message", "*message", "checkpoint 5"}, ""},
		{"a turn after the subagent is done", []string{"start", "model", "turn", "*started", "*completed", "message", "checkpoint 5", "turn", "message", "checkpoint 9"}, charged},
		{"a turn after the subagent failed", []string{"start", "model", "turn", "*started", "*failed", "message", "checkpoint 5", "turn", "message", "checkpoint 9"}, charged},
		{"a resume after a subagent that never reported its end",
			[]string{"start", "model", "turn", "*started", "message", "checkpoint 5", "resume", "turn", "message", "checkpoint 9", "turn", "message", "checkpoint 11"}, charged},
		{"a subagent on a session Copilot charged before", []string{"start", "model", "turn", "message", "checkpoint 5", "turn", "*started", "*completed", "message", "checkpoint 9"}, charged},
		{"right after a custom agent was selected", []string{"start", "model", "turn", "message", "checkpoint 5", "selected"}, ""},
		{"right after a custom agent was deselected", []string{"start", "model", "turn", "message", "checkpoint 5", "deselected"}, ""},

		{"the first reading of a transcript joined in the middle", []string{"turn", "message", "checkpoint 5"}, ""},
		{"the second reading of a transcript joined in the middle", []string{"checkpoint 5", "turn", "message", "checkpoint 6"}, charged},
		{"a total that went backwards", []string{"start", "model", "turn", "message", "checkpoint 5", "turn", "message", "checkpoint 3"}, ""},
		{"a reading without the total", []string{"start", "model", "turn", "message", "checkpoint"}, ""},
		{"a new session in the same file", []string{"start", "model", "turn", "message", "checkpoint 5", "start"}, ""},
	}
	for _, c := range cases {
		p := &Parser{}
		feedBilling(t, p, c.events...)
		if got := p.BillingArrangement(); got != c.want {
			t.Errorf("%s: arrangement = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestBillingEvidence_SurvivesADaemonRestart: the tailer resumes a transcript
// where the last daemon stopped, so the parser must get its evidence back from
// the ledger, the open question included.
func TestBillingEvidence_SurvivesADaemonRestart(t *testing.T) {
	restart := func(p *Parser) *Parser {
		wire, err := json.Marshal(p.GetParserLedger())
		if err != nil {
			t.Fatal(err)
		}
		var l tailer.ParserLedger
		if err := json.Unmarshal(wire, &l); err != nil {
			t.Fatal(err)
		}
		next := &Parser{}
		next.SetParserLedger(l)
		return next
	}
	p := &Parser{}
	feedBilling(t, p, "start", "model", "turn", "message", "checkpoint 5")
	p = restart(p)
	if got := p.BillingArrangement(); got != session.BillingArrangementPlanAllowance {
		t.Fatalf("after a restart: arrangement = %q, want the evidence kept", got)
	}
	feedBilling(t, p, "turn")
	p = restart(p)
	feedBilling(t, p, "model", "checkpoint 9")
	if got := p.BillingArrangement(); got != "" {
		t.Fatalf("a turn begun before the restart was charged to the model after it: arrangement = %q", got)
	}

	// A subagent that was at work before the restart still is after it.
	p = &Parser{}
	feedBilling(t, p, "start", "model", "turn", "*started", "message", "checkpoint 5")
	p = restart(p)
	feedBilling(t, p, "turn", "message", "checkpoint 9")
	if got := p.BillingArrangement(); got != "" {
		t.Fatalf("a subagent begun before the restart may have been charged: arrangement = %q", got)
	}

	// A ledger from before this evidence existed.
	old := &Parser{}
	old.SetParserLedger(tailer.ParserLedger{})
	feedBilling(t, old, "turn", "message", "checkpoint 5")
	if got := old.BillingArrangement(); got != "" {
		t.Fatalf("with no earlier reading: arrangement = %q, want none until the total is seen to rise", got)
	}
}

// userOwnModels are the models of the two committed recordings that ran on a
// provider of the user's own.
var userOwnModels = map[string]bool{"irrlicht-quota-model": true, "irrlicht-turn-abort-model": true}

// TestBillingEvidence_OverTheCommittedRecordings checks the rule against what
// the CLI wrote: at every reading that follows a model reply, the session is
// charged if, and only if, the model is a Copilot-hosted one. The two sessions
// with subagents are the exception: the total does not say who raised it.
func TestBillingEvidence_OverTheCommittedRecordings(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "..", "..", "..", "replaydata", "agents",
		"copilot", "scenarios", "*", "recordings", "*", "transcript.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	charged, uncharged, shared := 0, 0, 0
	for _, path := range files {
		for _, r := range readingsAfterAReply(t, path) {
			want := ""
			switch {
			case r.subagents:
				shared++
			case userOwnModels[r.model]:
				uncharged++
			default:
				want = session.BillingArrangementPlanAllowance
				charged++
			}
			if r.arrangement != want {
				t.Errorf("%s line %d, model %s: arrangement = %q, want %q", path, r.line, r.model, r.arrangement, want)
			}
		}
	}
	if charged < 40 || uncharged < 1 || shared < 2 {
		t.Fatalf("vacuity: %d charged, %d uncharged and %d readings with subagents in %d recordings", charged, uncharged, shared, len(files))
	}
}

type billingReading struct {
	line               int
	model, arrangement string
	subagents          bool // one ran in the session before the reading
}

// readingsAfterAReply feeds a recording to one parser and returns what it says
// at every usage reading that a model reply came before.
func readingsAfterAReply(t *testing.T, path string) (out []billingReading) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	p, model, subagents := &Parser{}, "", false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for line := 1; sc.Scan(); line++ {
		var raw map[string]any
		if err := json.Unmarshal(sc.Bytes(), &raw); err != nil {
			continue
		}
		p.ParseLine(raw)
		data, _ := raw["data"].(map[string]any)
		subagents = subagents || raw["agentId"] != nil
		switch raw["type"] {
		case evAssistantMessage:
			model = str(data, "model")
		case evUsageCheckpoint, evShutdown:
			if model != "" {
				out = append(out, billingReading{line, model, p.BillingArrangement(), subagents})
			}
			model = ""
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return out
}
