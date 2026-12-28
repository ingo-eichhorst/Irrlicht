package tailer

// applySessionError maintains the sticky session-level error (issue #1798):
// it records a failure the parser reported on this event, and clears a
// standing one once the session recovers.
//
// IT LIVES IN applyMetadata ON PURPOSE, and that is the single most important
// line in this function. scanParsedLine routes an event down one of two
// mutually exclusive paths — applySkippedEvent for Skip=true, processParsedEvent
// otherwise — and applyMetadata is the ONLY thing both of them call. Folding
// this into processParsedEvent alone would work for whichever adapters happen
// to route their error as an ordinary event, silently drop the rest, and pass
// every test written against an adapter that worked — the exact shape of the
// TranscriptPermissionPending defect (#1256), which was correct in the parser,
// correct under replay, and dropped on the only path that mattered.
//
// WHICH SIDE OF THE FORK AN ERROR LANDS ON IS AN ADAPTER-LOCAL CHOICE, and it
// has already moved once. Both of #1799's producers ship Skip=true —
// claudecode's `system`/`api_error` falls through handleSystemEvent's catch-all,
// and copilot's `session.error` is skipped so it cannot become the session's
// LastEventType and flip is_agent_done false for a turn that really ended. That
// is a routing decision each adapter makes on its own grounds and may revisit;
// this placement is what makes the fold independent of it. (Both paths stay
// exercised regardless — see TestSessionError_RecordedOnBothRoutingPaths, which
// runs one transcript twice with Skip toggled.)
//
// Note the consequence for the skipped side: applySkippedEvent must also report
// the pass as substantive, or the detector's #329 short-circuit drops it. It
// does so by using this function's own return value (relayed through
// applyMetadata) rather than re-deriving the same verdict independently — see
// clearSessionErrorOnRecovery's return value.
//
// Ordering within the event is deliberate: a parser reporting BOTH a failure
// and a turn boundary on one event is reporting a turn that ended in failure,
// so the error is recorded after the clear and survives.
//
// Returns whether this event retired a standing error — see
// clearSessionErrorOnRecovery.
func (t *TranscriptTailer) applySessionError(parsed *ParsedEvent) bool {
	cleared := t.clearSessionErrorOnRecovery(parsed)
	if parsed.SessionError != nil {
		t.sessionError = parsed.SessionError
	}
	return cleared
}

// clearSessionErrorOnRecovery implements the settled clearing rule from #1796:
// THE NEXT SUCCESSFUL TURN CLEARS THE ERROR, and nothing else does. There is
// no minimum hold and no timeout.
//
// Three events count as that next successful turn — the original two halves
// of "error→working when the next turn starts, error→ready on turn_done",
// plus a third #1858 added for the one shape neither of those can see:
//
//   - a turn boundary (EventType "turn_done") — the retry case. The session
//     sat red for the whole retry window; the turn then completed, so the
//     failure is over and the session settles to ready. This is what makes
//     provider-overloaded-retry end green rather than staying red forever.
//   - a genuine user message — the next turn starting. A user who types again
//     has moved on; holding the previous turn's failure against the new one
//     would pin a terminal error red for the rest of the session, since a
//     give-up produces no turn boundary of its own to clear it.
//   - an agent-initiated resume (ParsedEvent.IsAgentResume) — the SAME "next
//     turn starting" fact as the line above, for when the adapter's own
//     agent writes that opening prompt instead of the user typing it.
//     claudecode's auto-continuation (sent once a usage limit resets) and
//     the wrapper it uses to resume a stalled subagent are both isMeta:true
//     and short-circuited by handleUserEvent before ClearToolNames is ever
//     raised, so StartsNewUserTurn is false for the very event that starts
//     the recovery turn (#1858). See IsAgentResume and ClearedByAgentResume.
//
// A TOOL RESULT IS NOT A RECOVERY. That is what StartsNewUserTurn encodes —
// see it for why a bare ClearToolNames check would clear the error on the next
// tool round-trip, i.e. within about a second.
//
// A TURN BOUNDARY ONLY COUNTS FOR A RETRYING ERROR (#1799), AND AN AGENT
// RESUME ONLY COUNTS FOR A TERMINAL ONE (#1858) — deliberately opposite
// phases, not one merged check. Which phases each retires is
// ClearedByTurnBoundary's and ClearedByAgentResume's decision respectively,
// not this function's — the Stop hook applies the identical
// ClearedByTurnBoundary rule through IngestTurnBoundary, and the two must not
// be able to drift. See those predicates for why each phase is included or
// excluded; in particular ClearedByAgentResume for why a resume-shaped event
// is not also given an early exit against a RETRYING error, which keeps its
// existing single exit through the turn-boundary bullet above.
//
// It is not hypothetical. In the committed 2-14_turn-aborted-by-error
// recording, claudecode writes `system`/`turn_duration` on the line IMMEDIATELY
// after the "API Error: …" epilogue, and both land in the same read pass — so
// without the distinction the failure was cleared inside the very pass that
// recorded it, and the session never went red at all. (Not a flicker: the
// tailer emits one snapshot per pass, so there is no intra-pass state for
// anything to observe.) Reproduce the ordering with:
//
//	jq -c '{t:.type, sub:.subtype, apiErr:.isApiErrorMessage}' \
//	  replaydata/agents/claudecode/scenarios/2-14_turn-aborted-by-error/recordings/*/transcript.jsonl
//
// RETURNS WHETHER IT ACTUALLY CLEARED THE ERROR (#1858 review finding). A
// clear on a Skip=true pass changes what STATE the session is in exactly the
// same way a session error ARRIVING on one does (applySkippedEvent's
// `parsed.SessionError != nil` block, next to its caller) — so it must mark
// that pass substantive or the detector's #329 short-circuit sits on the
// stale state until whatever transcript activity happens to follow next. An
// earlier version of this method had no return value, and applySkippedEvent
// independently RE-DERIVED "is this event about to clear a terminal error" by
// reading parsed.IsAgentResume and t.sessionError.ClearedByAgentResume()
// itself, one line before calling into this method through applyMetadata —
// the same two-field check written out twice, required to stay in lockstep
// by comment rather than by the compiler. Returning the verdict directly
// removes the second copy: the mutating call is the only place that knows
// whether it mutated.
func (t *TranscriptTailer) clearSessionErrorOnRecovery(parsed *ParsedEvent) bool {
	if t.sessionError == nil {
		return false
	}
	if parsed.StartsNewUserTurn() {
		t.sessionError = nil
		return true
	}
	if parsed.IsAgentResume && t.sessionError.ClearedByAgentResume() {
		t.sessionError = nil
		return true
	}
	if parsed.EventType == "turn_done" && t.sessionError.ClearedByTurnBoundary() {
		t.sessionError = nil
		return true
	}
	return false
}

// IngestTurnBoundary records that a turn ended, delivered out of band rather
// than read off the transcript — today the Stop hook, via
// SessionDetector.HandleStopHook (#1799). Broken out so an HTTP handler can
// update a session without driving the parser, exactly as IngestRateLimit is.
//
// IT APPLIES THE SAME CLEARING RULE AS THE TRANSCRIPT ARM, through the same
// predicate (ClearedByTurnBoundary). A Stop hook and the `turn_done` line it
// races describe ONE event, so a rule that differed between them would be
// decided by which arrived first — and the daemon has no control over that.
// #1799's first draft cleared unconditionally here and erased the terminal
// failures the transcript arm had just been taught to keep, through the other
// channel, on the same turn boundary, in the same change.
//
// WHY IT IS NEEDED AT ALL. The classifier's session_error rule is guarded on
// !HookTurnDone, but SignalTurnDone is consume-once, so HookTurnDone is true for
// exactly the one classify pass that consumed the hold — a ONE-PASS
// SUPPRESSION, not a clear. Without an equivalent clear in the tailer, a
// recoverable error suppressed on the hook's pass reappears on the next one:
// the spurious error → ready → error pair #1798 recorded and deferred to the
// first producer.
//
// WHAT IT IS NOT: a latch. HandleStopHook runs before the classify pass that
// tails the transcript, so on the common ordering this fires while the tailer
// has not yet read the error line — and the error recorded a moment later must
// stand, because this boundary describes the turn BEFORE it. The one-pass
// suppression is handled where it happens, in classifyAgentDone; see there.
//
// The caller (the metrics adapter) holds the per-tailer lock, mirroring
// IngestRateLimit.
func (t *TranscriptTailer) IngestTurnBoundary() {
	if t.sessionError.ClearedByTurnBoundary() {
		t.sessionError = nil
	}
}
