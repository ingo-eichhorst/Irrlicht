package muse

import "irrlicht/core/pkg/tailer"

// parseApprovalEvent dispatches on payload.event.kind for kind:"approval"
// (format-spec §5).
func (p *Parser) parseApprovalEvent(payload map[string]any, ev *tailer.ParsedEvent) {
	event, _ := payload["event"].(map[string]any)
	switch str(event, "kind") {
	case approvalRequested:
		parseApprovalRequested(event, ev)
	case approvalDecisionApplied:
		parseApprovalDecisionApplied(event, ev)
	case approvalReviewCompleted:
		parseApprovalReviewCompleted(event, ev)
	default:
		// automated_review_started (the :auto-review LLM-judge's own
		// review-start notice) and stage_requirement_resolved (a
		// per-requirement resolution notice distinct from the
		// pending_action_id "requested" opened above, format-spec §5) stay
		// pure bookkeeping about HOW a decision is being reached: whether
		// the wait opens at all is decided by requested's own
		// presentation_phase (parseApprovalRequested), and re-opened, if
		// the judge doesn't cleanly auto-approve, by
		// automated_review_completed's own outcome
		// (parseApprovalReviewCompleted, case above) — issue #1978.
		// Neither of these two intermediate notices itself changes
		// whether the agent is blocked on the user.
		ev.Skip = true
	}
}

// parseApprovalRequested opens a permission prompt: the agent is blocked
// awaiting an approval decision on one tool call, keyed by pending_action_id
// (format-spec §5) — UNLESS presentation_phase says muse's own :auto-review
// LLM judge is deciding first, not the user. See this file's "requested's
// presentation_phase" doc section for the measured corpus split and timing
// (issue #1978).
func parseApprovalRequested(event map[string]any, ev *tailer.ParsedEvent) {
	id := str(event, "pending_action_id")
	if id == "" {
		ev.Skip = true
		return
	}
	if str(event, "presentation_phase") == presentationPhaseAutomatedReviewing {
		// Open nothing: the judge is deciding, not the user, so there is
		// no user-visible wait yet. Deliberately Skip=true rather than
		// some other EventType such as "function_call" — that would
		// fabricate an open tool call this record does not represent.
		// It is safe to skip because the session is already "working",
		// not "ready": the tool call this approval covers was already
		// opened by the preceding assistant_tool_calls_committed record
		// (EventType "function_call"), so this event has nothing left to
		// contribute to session state — it is pure bookkeeping about HOW
		// the pending decision will be reached, the same category as
		// automated_review_started/stage_requirement_resolved in
		// parseApprovalEvent's default branch.
		ev.Skip = true
		return
	}
	ev.EventType = "permission_requested"
	ev.PermissionRequestIDs = []string{id}
}

// parseApprovalReviewCompleted closes the :auto-review judge's own review
// lifecycle and, when the review did NOT cleanly auto-approve, re-opens the
// permission prompt this pending_action_id names — the wait has genuinely
// become the user's (issue #1978). Re-opens when ANY of: status is not
// "approved" (the only escalation value observed in this corpus is
// "escalated"), timed_out is true, or failure is present and non-null. On a
// clean auto-approval (status "approved", timed_out false, failure
// absent/null) this stays Skip=true — the same outcome every
// automated_review_completed record had before this fix, since it fell into
// parseApprovalEvent's default branch.
func parseApprovalReviewCompleted(event map[string]any, ev *tailer.ParsedEvent) {
	id := str(event, "pending_action_id")
	cleanApproval := str(event, "status") == approvalReviewStatusApproved &&
		!boolField(event, "timed_out") &&
		!hasNonNilField(event, "failure")
	if id == "" || cleanApproval {
		ev.Skip = true
		return
	}
	ev.EventType = "permission_requested"
	ev.PermissionRequestIDs = []string{id}
}

// parseApprovalDecisionApplied closes the prompt its pending_action_id
// names, whatever the decision — an approval and a denial both mean the
// agent is no longer blocked on this particular prompt.
func parseApprovalDecisionApplied(event map[string]any, ev *tailer.ParsedEvent) {
	id := str(event, "pending_action_id")
	if id == "" {
		ev.Skip = true
		return
	}
	ev.EventType = "permission_completed"
	ev.PermissionResolvedIDs = []string{id}
}
