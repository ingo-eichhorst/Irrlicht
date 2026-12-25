package copilot

import (
	"irrlicht/core/domain/session"
	"irrlicht/core/pkg/tailer"
)

// billingEvidence answers one question about a Copilot session: does its
// transcript show Copilot charging the model in use now (issue #2011)?
//
// The CLI can also run on the user's own model key ("bring your own key"), and
// one session can mix both. The plan's allowance then says nothing about the
// requests on that key, and no field of events.jsonl names whose key a request
// used. What the transcript does carry is totalNanoAiu, the session's running
// total of AI credits, on session.usage_checkpoint and session.shutdown. In the
// committed recordings it rises after every turn on a Copilot-hosted model and
// stays 0 on the two runs with a user's own model
// (TestBillingEvidence_OverTheCommittedRecordings).
//
// So the evidence is a rise of that total since the last model change, and it
// is one-sided: a total that did not rise is "not established", not "the user's
// own key". A plan billed in premium requests may never raise it; such a
// session shows no allowance, which is the safe error.
type billingEvidence tailer.BillingEvidence

// observe updates the evidence from one transcript event. It is called with
// every event and changes nothing else in the parser.
func (b *billingEvidence) observe(typ string, data map[string]any) {
	switch typ {
	case evSessionStart:
		// Nothing has been charged yet, so the first reading is compared with 0.
		*b = billingEvidence{Known: true}
	case evModelChange, evAutoModeResolved, evSessionResume:
		// A resume counts as a change too: the CLI that resumes may have been
		// started with other provider settings.
		b.modelChanged()
	case evTurnStart, evAssistantMessage, evCompactionStart:
		b.Used = true
	case evUsageCheckpoint, evShutdown:
		if total, ok := data["totalNanoAiu"].(float64); ok {
			b.read(int64(total))
		}
	}
}

// modelChanged drops the evidence. A change to a model of the same name counts:
// a user's own model may be called what a Copilot-hosted one is called. If a
// call was made since the last reading, the next rise can belong to that call,
// so the next reading is then only a starting point.
func (b *billingEvidence) modelChanged() {
	b.Charged = false
	if b.Used {
		b.Known, b.Used = false, false
	}
}

// read takes one reading of the running total. A total that did not move keeps
// the verdict only when no call was made since the last reading: the CLI
// repeats its last checkpoint at shutdown.
func (b *billingEvidence) read(total int64) {
	switch {
	case !b.Known || total < b.Total:
		b.Charged = false
	case total > b.Total:
		b.Charged = true
	case b.Used:
		b.Charged = false
	}
	b.Total, b.Known, b.Used = total, true, false
}

// BillingArrangement implements agent.BillingEvidencer.
func (p *Parser) BillingArrangement() string {
	if p.billing.Charged {
		return session.BillingArrangementPlanAllowance
	}
	return ""
}

// GetParserLedger implements tailer.ParserStateProvider for the billing
// evidence alone, so a daemon restart, which resumes reading where the last run
// stopped, does not have to wait for two more readings to know it again.
func (p *Parser) GetParserLedger() tailer.ParserLedger {
	b := tailer.BillingEvidence(p.billing)
	return tailer.ParserLedger{Billing: &b}
}

// SetParserLedger implements tailer.ParserStateProvider.
func (p *Parser) SetParserLedger(l tailer.ParserLedger) {
	if l.Billing != nil {
		p.billing = billingEvidence(*l.Billing)
	}
}
