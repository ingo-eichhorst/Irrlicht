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
// requests on that key, and no field of the committed recordings (CLI 1.0.77
// and 1.0.78) names whose key a request used. GitHub's published event types
// have one since, providerModelMetrics on session.usage_checkpoint; no recorded
// checkpoint carries it, so it is not read here. What the recordings do carry
// is totalNanoAiu, the session's running total of AI credits, on
// session.usage_checkpoint and session.shutdown. It rises after every turn on a
// Copilot-hosted model and stays 0 on the two runs with a user's own model
// (TestBillingEvidence_OverTheCommittedRecordings).
//
// So the evidence is a rise of that total since the last model change, with no
// subagent at work since the reading before. The total is the whole session's,
// and a subagent can run on another model than the main one, so a rise beside a
// subagent does not say which of the two was charged.
//
// The evidence is one-sided: a total that did not rise is "not established",
// not "the user's own key". A plan billed in premium requests may never raise
// it; such a session shows no allowance, which is the safe error. What this
// rule cannot see is a charge that has no event of its own in the transcript.
type billingEvidence tailer.BillingEvidence

// Events only the billing evidence reads. No committed recording has the two
// custom-agent ones; they come from GitHub's published event types.
const (
	evSubagentFailed     = "subagent.failed"
	evSubagentSelected   = "subagent.selected"
	evSubagentDeselected = "subagent.deselected"
)

// observe updates the evidence from one transcript event. It is called with
// every event and changes nothing else in the parser. agentID is the event's
// agentId, which only a subagent's events have.
func (b *billingEvidence) observe(typ, agentID string, data map[string]any) {
	if agentID != "" {
		b.Subagent = true
	}
	switch typ {
	case evSessionStart:
		// Nothing has been charged yet, so the first reading is compared with 0.
		*b = billingEvidence{Known: true}
	case evSessionResume:
		// A resume counts as a model change: the CLI that resumes may have been
		// started with other provider settings. The subagents of the CLI before
		// it are gone; one that goes on writes events with its agentId.
		b.RunningSubagents = 0
		b.modelChanged()
	case evModelChange, evAutoModeResolved, evSubagentSelected, evSubagentDeselected:
		// A custom agent the user selects can bring a model of its own.
		b.modelChanged()
	case evSubagentStarted:
		b.RunningSubagents++
	case evSubagentDone, evSubagentFailed:
		b.RunningSubagents = max(0, b.RunningSubagents-1)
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
// repeats its last checkpoint at shutdown. A rise that a subagent may have
// caused changes nothing: what was established about the main model still holds,
// and nothing new is.
func (b *billingEvidence) read(total int64) {
	switch {
	case !b.Known || total < b.Total:
		b.Charged = false
	case total > b.Total:
		b.Charged = b.Charged || !b.Subagent
	case b.Used:
		b.Charged = false
	}
	b.Total, b.Known, b.Used = total, true, false
	b.Subagent = b.RunningSubagents > 0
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
