// panestate_tokens.go is what irrlicht says about a session on its herdr pane
// (#2373): numbers, states and words from lists in this file, and nothing an
// agent, a user or a provider wrote.
package services

import (
	"math"
	"strconv"
	"time"

	"irrlicht/core/domain/session"
)

// The tokens irrlicht writes to a pane.
const (
	paneTokenState      = session.RefReservedPrefix + "state"
	paneTokenReason     = session.RefReservedPrefix + "reason"
	paneTokenSince      = session.RefReservedPrefix + "since"
	paneTokenCost       = session.RefReservedPrefix + "cost_usd"
	paneTokenTokens     = session.RefReservedPrefix + "tokens"
	paneTokenQuota      = session.RefReservedPrefix + "quota"
	paneTokenQuotaReset = session.RefReservedPrefix + "quota_reset"
)

// noPaneTokens is a report that removes all of them.
func noPaneTokens() map[string]string {
	return map[string]string{
		paneTokenState: "", paneTokenReason: "", paneTokenSince: "", paneTokenCost: "",
		paneTokenTokens: "", paneTokenQuota: "", paneTokenQuotaReset: "",
	}
}

// reasonOther is the reason of an error whose class is not in errorReasons.
const reasonOther = "other"

// waitingReasons names why a session waits, by the classifier rule that said so.
// Two pairs share a word, because the rules differ only in how they know: a hook
// or the transcript reports the permission prompt, and idle_prompt fires only for
// a turn that agent_done already calls waiting.
var waitingReasons = map[string]string{
	string(session.SignalPermissionPrompt): "permission_prompt",
	"transcript_permission_prompt":         "permission_prompt",
	"user_blocking_tool":                   "user_blocking_tool",
	string(session.SignalOpenToolStalled):  "open_tool_stalled",
	string(session.SignalIdlePrompt):       "question",
	ruleAgentDone:                          "question",
}

// errorReasons names why a session is in error, by the class of its error. Each
// class that irrlicht's adapters name themselves keeps its name, and the words
// that recorded Claude Code sessions have for the same three get that name too.
// Some adapters pass on the agent's own class, which is free text and could be
// anything, so a class that is not here becomes reasonOther.
var errorReasons = map[string]string{
	"provider": "provider", "server_error": "provider",
	"rate_limit": "rate_limit", "rate_limit_error": "rate_limit",
	"auth": "auth", "authentication_failed": "auth",
	"quota": "quota", "query": "query", "aborted": "aborted",
	"session_failed": "session_failed", "task_failed": "task_failed",
	"turn_failed": "turn_failed", "terminal_failed": "terminal_failed",
	"unsupported_transcript_version": "unsupported_transcript_version",
	"malformed_retry_record":         "malformed_retry_record",
}

// stateOrigin is when a session's state began and the rule that decided it.
type stateOrigin struct {
	state, rule string
	at          time.Time
}

// paneStateTokens returns every token for st. An empty value is one that is not
// known, or does not apply, and is removed from the pane. origin is the last
// state change seen, which says nothing when it is not about the state st has.
// countsSubagents is set when st's own numbers may include those of its
// subagents.
func paneStateTokens(st *session.SessionState, origin stateOrigin, countsSubagents bool, now time.Time) map[string]string {
	tokens := noPaneTokens()
	tokens[paneTokenState] = st.State
	if origin.state != st.State {
		origin = stateOrigin{}
		if st.State == session.StateWaiting && st.WaitingStartTime != nil {
			origin.at = time.Unix(*st.WaitingStartTime, 0)
		}
	}
	if !origin.at.IsZero() {
		tokens[paneTokenSince] = utcSeconds(origin.at)
	}
	tokens[paneTokenReason] = paneStateReason(st, origin.rule)
	if st.Metrics == nil {
		return tokens
	}
	if !countsSubagents {
		if usd, why := session.VouchedCost(st.Metrics, st.Adapter); why == "" {
			tokens[paneTokenCost] = decimal(usd, 4)
		}
		if n, ok := session.VouchedTokens(st.Metrics); ok {
			tokens[paneTokenTokens] = strconv.FormatInt(n, 10)
		}
	}
	if w := tightestAllowance(st.Metrics.RateLimit, now); w != nil {
		tokens[paneTokenQuota] = decimal(w.UsedPercent, 1)
		if w.ResetsAt > 0 {
			tokens[paneTokenQuotaReset] = utcSeconds(time.Unix(w.ResetsAt, 0))
		}
	}
	return tokens
}

func paneStateReason(st *session.SessionState, rule string) string {
	switch st.State {
	case session.StateWaiting:
		return waitingReasons[rule]
	case session.StateError:
		if st.Metrics != nil && st.Metrics.SessionError != nil {
			if reason, ok := errorReasons[st.Metrics.SessionError.Class]; ok {
				return reason
			}
		}
		return reasonOther
	}
	return ""
}

// tightestAllowance is the plan window that is used up the most, of those that
// have not started over since they were read.
func tightestAllowance(rl *session.RateLimitSnapshot, now time.Time) *session.RateLimitWindow {
	if rl == nil {
		return nil
	}
	var tightest *session.RateLimitWindow
	for i := range rl.Windows {
		w := &rl.Windows[i]
		over := w.ResetsAt > 0 && w.ResetsAt <= now.Unix()
		if !w.IsSubscriptionAllowance() || over {
			continue
		}
		if tightest == nil || w.UsedPercent > tightest.UsedPercent {
			tightest = w
		}
	}
	return tightest
}

func utcSeconds(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// decimal rounds v to at most places digits after the point.
func decimal(v float64, places int) string {
	scale := math.Pow10(places)
	return strconv.FormatFloat(math.Round(v*scale)/scale, 'f', -1, 64)
}
