package vibe

import (
	"cmp"
	"time"

	"irrlicht/core/pkg/tailer"
)

// envelopeOf returns the public session state a record carries: a
// projection_delta's last set_envelope, or a projection_advanced snapshot.
func envelopeOf(typ string, payload map[string]any) map[string]any {
	switch typ {
	case recordProjectionAdvanced:
		return jsonObject(payload, "snapshot")
	case recordProjectionDelta:
		var env map[string]any
		for _, op := range jsonObjects(payload, "delta") {
			if jsonString(op, "op") == "set_envelope" {
				env = jsonObject(op, "state")
			}
		}
		return env
	}
	return nil
}

// isTitleRecord reports whether a projection_delta only gave a titled session a
// new title, or changed something else in its envelope after the last turn had
// ended (#2334). Vibe writes one within a few seconds of a session's first turn,
// when a model has named it. Its status is idle, so it would read as one more
// turn end, and without the answer: it is the first record of a new segment. It
// is skipped instead, which leaves the session's state alone. Its tokens and its
// model still count (tailer.applySkippedEvent).
//
// The time tells it from the envelope that ends a turn. At a turn end Vibe sets
// the turn's completedAt and the session's updatedAt from one clock reading; a
// new title moves only updatedAt (source-read, 3.2.9 vibe/_projection.py,
// renamed_session_state). TestTitleRecord_InEveryRecording holds every
// committed recording to that.
//
// Vibe has more writers of such a record: a rename, a second automatic title, a
// title when a compaction lands (vibe/app_server/_session_titles.py,
// TitleCadence), a settings change that voids the context reading
// (clear_context_measurement), and the note that /goal or a `!` command injects
// (TestTitleRecord_OnlyTheTimeMoved). None of them ends anything, so skipping
// them is right too, during a compaction as well
// (TestTitleRecord_CompactionInATitledSession). One from a session without a
// title still reads as a turn end; the only one recorded, 2-12's record 18, came
// during a compaction, where an idle envelope is activity.
//
// Everything else stays a turn end: a failed or archived session, a turn that
// failed, an envelope that names no title or no finished turn, and a record that
// brings a history entry too. The last is not always right: the output of a `!`
// command joins the history of an idle session that way, and no turn ends.
func isTitleRecord(payload, env map[string]any) bool {
	sess, turn := jsonObject(env, "session"), jsonObject(env, "latestTurn")
	ended := jsonInt(turn, "completedAt")
	return len(jsonObjects(payload, "delta")) == 1 &&
		jsonString(jsonObject(sess, "status"), "type") == "idle" &&
		jsonString(sess, "title") != "" &&
		jsonString(turn, "status") != "failed" &&
		ended > 0 && ended < jsonInt(sess, "updatedAt")
}

// applyEnvelope maps the public session state to the event: running is
// activity (or the user's prompt, when the delta appended it), blocked is an
// open prompt, and idle, failed and archived end the turn — except idle while a
// /compact runs, which is activity. It also reads the session's token usage. A
// delta without an envelope — not seen in 3.1.5 — is activity when its entries
// carried anything, and skipped otherwise.
func (p *Parser) applyEnvelope(env map[string]any, user bool, ev *tailer.ParsedEvent) {
	if env == nil {
		p.applyEntriesOnly(user, ev)
		return
	}
	sess := jsonObject(env, "session")
	p.applyUsage(sess, ev)
	status := jsonObject(sess, "status")
	typ := jsonString(status, "type")
	switch typ {
	case "blocked":
		p.openBlockedPrompt(status, ev)
	case "idle", "failed", "archived":
		sessionError := envelopeError(status, jsonObject(env, "latestTurn"))
		if typ == "idle" && p.unified.compacting != "" {
			p.unified.compactionError = sessionError
			p.applyActivity(sess, user, ev)
			return
		}
		p.endCompaction()
		ev.EventType = "turn_done"
		ev.SessionError = sessionError
		p.closeOpen(ev)
	default:
		p.applyActivity(sess, user, ev)
	}
}

// applyActivity reads a running session: the user's prompt when the delta
// appended it, and otherwise the turn's ongoing activity —
// "assistant_message", never "assistant", which IsAgentDone reads as a
// finished turn.
func (p *Parser) applyActivity(sess map[string]any, user bool, ev *tailer.ParsedEvent) {
	if user {
		p.startUserTurn(sess, ev)
		return
	}
	ev.EventType = "assistant_message"
}

// startUserTurn marks ev as the user's prompt, which starts a new turn.
//
// It is stamped with the session's createdAt (measured: the envelope carries
// it) rather than its own time. The tailer measures elapsed time from the
// earliest event it reads, and each segment gets a tailer of its own, so from
// journal times alone elapsed time would restart at every segment. With this
// stamp a segment that opens a turn measures from the session's creation
// (TestUnifiedParser_ElapsedTimeRunsFromSessionCreation). A segment that
// rolled mid-turn holds no user message, so its elapsed time still runs from
// its own first event: measured on the second capture's mid-turn segment
// 0042, 1 s where the session had run 16 s, and MergeMetrics keeps the newer
// pass's non-zero value (session/metrics_merge.go), so the session shows that until
// a later segment opens a turn. A known limitation; restamping other events
// would move times more readers use. Besides
// SessionStartAt, the tailer reads a user event's time only into its message
// history — LastMessageAt and the rate window (RecentEventCount,
// MessagesPerMinute), which move with it — and none of those three is copied
// out of core/pkg/tailer (grep for each finds no reader outside it).
func (p *Parser) startUserTurn(sess map[string]any, ev *tailer.ParsedEvent) {
	ev.EventType = "user_message"
	ev.ClearToolNames = true
	// The tailer drops its open prompts on a user message; so does the parser,
	// so the turn end has nothing stale to close.
	p.unified.openCallbacks = nil
	if ms := jsonInt(sess, "createdAt"); ms > 0 {
		if created := time.UnixMilli(ms); created.Before(ev.Timestamp) {
			ev.Timestamp = created
		}
	}
}

// envelopeError is the session error a turn end carries: a failed session
// (status.type "failed" with its message) or an idle session whose latest turn
// failed (latestTurn.status "failed" with its error). Both are source-read
// (session_protocol.py FailedSessionStatus, FailedPublicTurn) — the capture
// had no failure — and both are terminal: Vibe stopped, and only the next
// turn the user starts clears it. An interrupted turn is not a failure
// (measured: idle, latestTurn.status "interrupted").
func envelopeError(status, latestTurn map[string]any) *tailer.SessionError {
	if jsonString(status, "type") == "failed" {
		return &tailer.SessionError{
			Phase:   tailer.ErrorPhaseTerminal,
			Class:   "session_failed",
			Message: cmp.Or(jsonString(status, "message"), "Mistral Vibe session failed"),
		}
	}
	if jsonString(latestTurn, "status") != "failed" {
		return nil
	}
	e := jsonObject(latestTurn, "error")
	return &tailer.SessionError{
		Phase:   tailer.ErrorPhaseTerminal,
		Class:   cmp.Or(jsonString(e, "code"), "turn_failed"),
		Message: cmp.Or(jsonString(e, "message"), "Mistral Vibe turn failed"),
	}
}

// applyUsage reads the envelope's token counters. contextUsage is the current
// context, a snapshot (Total only, as for 2.x: a snapshot with input or output
// set and no contribution would be summed by the tailer as a delta).
// tokenUsage is cumulative for the session (measured: it only grows, and its
// final 54694 matched Vibe's own exit line); its growth past the cursor is
// this event's contribution. Cached input is part of inputTokens (every
// envelope has totalTokens = inputTokens + outputTokens), so it is split out
// as cache reads, as codex's cached_tokens are.
func (p *Parser) applyUsage(sess map[string]any, ev *tailer.ParsedEvent) {
	if total := jsonInt(jsonObject(sess, "contextUsage"), "totalTokens"); total > 0 {
		ev.Tokens = &tailer.TokenSnapshot{Total: total}
	}
	usage := jsonObject(sess, "tokenUsage")
	if usage == nil {
		return
	}
	cached := jsonInt(usage, "cachedInputTokens")
	cum := tailer.UsageBreakdown{
		Input:     max(0, jsonInt(usage, "inputTokens")-cached),
		Output:    jsonInt(usage, "outputTokens"),
		CacheRead: cached,
	}
	prev := p.unified.cursor
	delta := tailer.UsageBreakdown{
		Input:     max(0, cum.Input-prev.Input),
		Output:    max(0, cum.Output-prev.Output),
		CacheRead: max(0, cum.CacheRead-prev.CacheRead),
	}
	if delta == (tailer.UsageBreakdown{}) {
		return
	}
	p.unified.cursor = cum
	ev.Contribution = &tailer.PerTurnContribution{Usage: delta}
}
