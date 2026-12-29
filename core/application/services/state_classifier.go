// StateClassifier provides pure functions for session state classification.
// These functions encapsulate the decision tree that maps transcript metrics
// onto one of session.CanonicalStates() — see events.md for the tree itself
// and for why the failure branch is evaluated above the activity branch.
package services

import "irrlicht/core/domain/session"

// StateVerdict is the full result of a classification pass: the state to move
// to, the human-readable reason, and — the part #1288 adds — which rule
// decided and on what tier of the authority ladder its evidence arrived.
//
// The tier is provenance, not prose. It is recorded as structured data on the
// lifecycle event rather than folded into Reason, because Reason strings are
// pinned byte-for-byte by 338 committed replay goldens: putting the tier there
// would rewrite every one of them and destroy their value as a regression net
// for this very refactor.
type StateVerdict struct {
	State  string
	Reason string
	// Tier is where the deciding evidence came from. TierNone when no rule
	// fired at all.
	Tier session.SignalTier
	// Rule is the deciding rule's stable id, for logs and traces.
	Rule string
}

// ClassifyState applies the decision ladder to determine what state a session
// should be in based on its current state and latest metrics.
//
// Returns (newState, reason). An empty reason means no transition occurred.
// This is the ubiquitous entry point; use ClassifyStateTiered where the
// deciding tier is wanted too.
func ClassifyState(currentState string, metrics *session.SessionMetrics) (string, string) {
	v := ClassifyStateTiered(currentState, metrics)
	return v.State, v.Reason
}

// ClassifyStateTiered is ClassifyState with provenance: it reports which rule
// decided and which tier of the authority ladder its evidence arrived on.
func ClassifyStateTiered(currentState string, metrics *session.SessionMetrics) StateVerdict {
	if metrics == nil {
		return StateVerdict{State: currentState}
	}
	for _, rule := range stateRules {
		if rule.when != nil && !rule.when(currentState, metrics) {
			continue
		}
		state, reason := rule.decide(currentState, metrics)
		return StateVerdict{State: state, Reason: reason, Tier: rule.tierFor(metrics), Rule: rule.id}
	}
	// Unreachable while the ladder ends in an always-firing rule; kept so a
	// future edit that removes it degrades to "no transition" rather than to
	// an out-of-range panic.
	return StateVerdict{State: currentState}
}

// ClassifyStateOnEvidence is ClassifyStateTiered with the ladder's total
// default refused when there is nothing to reason from: a transcript_activity
// verdict for a session without classifiable evidence (see
// hasClassifiableEvidence) is discarded, and currentState stands (#2034). The
// live detector and the sidecar replay both call it. Only transcript_activity
// is discarded: every rung above it has a `when` that needs a metrics field to
// be set, so a hook-tier verdict still stands on a zero-line hook pass.
func ClassifyStateOnEvidence(currentState string, metrics *session.SessionMetrics, isChild bool) StateVerdict {
	v := ClassifyStateTiered(currentState, metrics)
	if v.Rule == ruleTranscriptActivity && !hasClassifiableEvidence(metrics, isChild) {
		return StateVerdict{State: currentState}
	}
	return v
}

// hasClassifiableEvidence reports whether the ladder has something to reason
// from: a substantive transcript event has been parsed (LastEventType is
// cumulative), or the session is a child, which must read working so
// hasActiveChildren counts it (#889). The birth guard (#1447) and
// ClassifyStateOnEvidence (#2034) share it, so the two cannot drift apart.
func hasClassifiableEvidence(metrics *session.SessionMetrics, isChild bool) bool {
	if metrics == nil {
		return false
	}
	return isChild || metrics.LastEventType != ""
}

// transitionTo returns (target, reason) when currentState differs from
// target, or (currentState, "") as a no-op when it's already there — the
// repeated "transition or no-op" shape used by every ClassifyState rule.
func transitionTo(currentState, target, reason string) (string, string) {
	if currentState != target {
		return target, reason
	}
	return currentState, ""
}
