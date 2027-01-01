// billing.go: what shows that a Claude Code session does not run on a Claude
// subscription (issue #2369). The login in .claude.json shows nothing: it stays
// in place while an API key, Bedrock or Vertex pays.
//
// The evidence is one-sided. Without any, the session may still run on a key:
// a -p session has no statusline, and an API answer to a key looks like one to
// a subscription. And a reading of the subscription's quota outweighs it all,
// see services.paidByPlan.
package claudecode

import (
	"strings"

	"irrlicht/core/domain/session"
)

// servedByCloud reports whether an assistant line came from Amazon Bedrock or
// Google Vertex. The model name alone does not settle it: Google's documented
// answer names a plain claude-3-opus-20240229 beside the id msg_vrtx_…. The
// committed recordings have neither form, and msg_bdrk_ is Bedrock's id by
// analogy, not seen in a transcript.
func servedByCloud(raw map[string]interface{}) bool {
	message, _ := raw["message"].(map[string]interface{})
	id, _ := message["id"].(string)
	model := modelNameFromMessage(raw)
	return strings.HasPrefix(id, "msg_vrtx_") || strings.HasPrefix(id, "msg_bdrk_") ||
		strings.Contains(model, "anthropic.claude") || // us.anthropic.claude-opus-4-6-v1
		strings.HasPrefix(model, "claude-") && strings.Contains(model, "@") // claude-sonnet-4-5@20250929
}

// ObserveNoQuota implements agent.QuotaAbsenceObserver. A statusline without
// rate_limits counts only once an answer has come since the first such one. On
// a subscription too, Claude Code has no quota to report from its start to its
// first answer, and a resumed session's transcript holds answers already.
func (p *Parser) ObserveNoQuota() {
	if p.noQuotaSince == nil {
		since := p.lastRequestID
		p.noQuotaSince = &since
	}
	p.offPlan = p.offPlan || p.lastRequestID != *p.noQuotaSince
}

// BillingArrangement implements agent.BillingEvidencer.
func (p *Parser) BillingArrangement() string {
	if p.offPlan {
		return session.BillingArrangementBYOK
	}
	return ""
}
