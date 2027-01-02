package services

import (
	"fmt"
	"strings"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// NewSessionInfoFormat is the birth line every session gets in the event log:
// the directory its transcript appeared in, and the adapter that owns it.
//
// EXPORTED for the same reason as SubagentOrphanedInfoFormat — the directory is
// what tells tools/autonomy-backfill a Claude Code session was a SUBAGENT (its
// transcript lives under SubagentDirName), and a reworded line would otherwise
// leave the tool silently classifying every child as top-level.
//
// Two %s: the project directory, then the adapter name.
const NewSessionInfoFormat = "new session detected in %s (adapter=%s)"

// buildNewSessionState constructs the initial SessionState for a
// just-admitted new session and enriches it with git metadata and metrics.
func (d *SessionDetector) buildNewSessionState(id agent.Identity, ev agent.Event, now int64) *session.SessionState {
	parentID := ev.ParentSessionID
	if parentID == "" {
		parentID = deriveParentSession(ev.TranscriptPath)
	}
	state := &session.SessionState{
		Version:         1,
		SessionID:       ev.SessionID,
		State:           session.StateReady,
		Adapter:         id.Name,
		TranscriptPath:  ev.TranscriptPath,
		CWD:             ev.CWD,
		DaemonVersion:   d.version,
		ParentSessionID: parentID,
		FirstSeen:       now,
		UpdatedAt:       now,
		Confidence:      "medium",
		EventCount:      1,
		LastEvent:       "transcript_new",
	}

	// Record parent-child linkage if detected.
	if state.ParentSessionID != "" {
		d.record(lifecycle.Event{Kind: lifecycle.KindParentLinked, SessionID: ev.SessionID, ParentSessionID: state.ParentSessionID})
	}

	// Resolve git metadata and compute initial metrics.
	d.enricher.EnrichNewSession(state, ev)

	// Classify the session against its own freshly-computed metrics instead of
	// leaving it at the generic "ready until proven otherwise" bootstrap.
	//
	// This used to apply to CHILD sessions only. Two independent reasons it
	// must apply to every session:
	//
	// A child's own first activity event may not arrive for a while — the
	// same background-workflow discovery lag that leaves its parent needing
	// holdParentWorkingForNewChild (in finalizeNewSession) below: a child stuck
	// at ready doesn't count as active in hasActiveChildren, so the parent's
	// hold can't survive past the child's own next activity pass — e.g. the
	// periodic stale-session sweep would see the parent's own turn-done
	// metrics unchanged, find no active children, and flip it straight back
	// to ready (issue #889).
	//
	// And a TOP-LEVEL session can be discovered with a turn already open. That
	// is invisible for an agent whose transcript file appears empty and fills
	// in later (Claude Code creates the file, then writes) — there is
	// genuinely nothing to classify at discovery. GitHub Copilot creates
	// events.jsonl only when the first prompt is sent, so the file ALREADY
	// holds the open turn when the watcher first sees it: the whole first turn
	// sits in the discovery backlog and the session was born `ready` while the
	// agent was demonstrably generating (10.9s in one recording; a SIGKILLed
	// session never left ready at all). Replaying the same transcript offline
	// produced the correct ready->working, which is what identified it as a
	// live-path-only gap rather than a parser one (#1256).
	//
	// Sessions with nothing to classify are unaffected — but "nothing to
	// classify" has TWO shapes and only one of them is nil.
	//
	// ClassifyState short-circuits on a nil *SessionMetrics, so an adapter
	// whose transcript does not exist or is empty at discovery is safe. An
	// adapter whose transcript exists and was PARSED, but whose every line so
	// far carries no observable signal, gets non-nil metrics that describe
	// nothing — and non-nil metrics enter the rule ladder, which is
	// deliberately total: its last rung (`transcript_activity`) has a nil
	// `when` and always fires, returning `working`. So the insubstantial case
	// was decided as "generating" on zero evidence.
	//
	// Codex hit this on every session (#1447). It is header-linked (#1055),
	// so the fswatcher parks the zero-byte create and emits EventNewSession
	// only once the first line is readable — its birth event therefore ALWAYS
	// carries a parseable file. The two lines present at that moment,
	// `session_meta` and `event_msg`/`task_started`, are both Skip=true in its
	// parser. Result: every codex session was born `working` and stayed there
	// until its first real turn boundary.
	//
	// The guard is LastEventType, not NoSubstantiveActivity. Both describe
	// "nothing happened", but they answer different questions and only one of
	// them is the question being asked here:
	//
	//   - NoSubstantiveActivity is PER-PASS (`linesParsed > 0 && !substantive`).
	//     An EMPTY pass — zero lines read, e.g. a birth event re-emitted by the
	//     fswatcher's reconcile sweep (#1286) for a file already tailed — leaves
	//     it FALSE, which would wave the insubstantial session straight through
	//     this guard and back to `working`. It is the right flag for the
	//     activity path (processActivityLocked), which asks "did THIS pass change anything".
	//   - LastEventType is CUMULATIVE: non-empty exactly when at least one
	//     substantive event has ever been parsed off this transcript. That is
	//     the birth question — "is there anything at all to classify" — and it
	//     is the same bail forceReadyToWorkingIfActive already uses.
	//
	// With no substantive event on record, every rule in the ladder is
	// reasoning from absence, so the bootstrap `ready` stands.
	//
	// CHILDREN ARE EXEMPT, which is why this is an `||` and not one condition.
	// The child arm above is not about evidence — it is about a child being
	// COUNTED. A child born `ready` does not count in hasActiveChildren, so a
	// parent whose own turn-done metrics are unchanged has nothing holding it
	// and the stale-session sweep flips it back to `ready` while the subagent
	// is still running (#889). Zero-byte-create parking is gated on
	// header-linkage and codex is the only adapter that declares it, so a
	// Claude Code subagent transcript really does emit its birth event at size
	// zero — exactly the population #889 is about, and exactly the one an
	// evidence-only guard would drop. Applying the guard to children too was
	// this fix's own first draft; it silently re-opened #889 and is what the
	// child case in session_detector_bornready_test.go now pins.
	//
	// The #1256 copilot case is untouched: its events.jsonl already holds a
	// real user message at discovery, so LastEventType is set and the open
	// turn is still caught here.
	if shouldClassifyAtBirth(state) {
		if newState, _ := ClassifyState(state.State, state.Metrics); newState != state.State {
			state.State = newState
		}
	}

	// A session born `working` is a RUN ALREADY UNDER WAY, and its autonomy
	// span opens here (#1905 recording).
	//
	// It cannot open in applyStateTransition, which is where every other span
	// opens: the block above assigns state.State directly and by design — the
	// session does not yet exist for anything to transition. That is precisely
	// why the run went unrecorded, and why the fix has to be at the birth site
	// rather than folded into the transition path. See openAutonomySpanAtBirth
	// for the start it picks and what it marks.
	d.openAutonomySpanAtBirth(state, now)
	return state
}

// shouldClassifyAtBirth reports whether a just-built session should be run
// through ClassifyState instead of keeping its bootstrap `ready`.
//
// Two independent reasons to say yes, spelled out separately because they are
// answering different questions — see the commentary in buildNewSessionState
// for why each exists:
//
//   - it is a CHILD, which must be born `working` so hasActiveChildren counts
//     it and the stale-session sweep cannot release its parent (#889); or
//   - something substantive has actually been parsed off the transcript, so
//     the ladder has evidence to reason from rather than defaulting (#1447).
func shouldClassifyAtBirth(state *session.SessionState) bool {
	return hasClassifiableEvidence(state.Metrics, state.ParentSessionID != "")
}

// finalizeNewSession persists a freshly built session, records its creation
// events, broadcasts it, and runs the two post-create side effects that
// depend on it already being visible: holding a stalled parent working, and
// clearing out any pre-session placeholder for the same project. Returns
// false if the save failed (already logged), so the caller stops there.
func (d *SessionDetector) finalizeNewSession(id agent.Identity, ev agent.Event, state *session.SessionState, retirePreSessions bool) bool {
	state.Refs = d.parentRefs(state.ParentSessionID)
	d.pidMgr.WithSessionStateLock(func() { d.trackPlanUsage(state) })
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("failed to save new session: %v", err))
		return false
	}
	d.recordCost(state)
	d.recordQuotaReading(state)

	// Record pre-session detection (proc-* IDs only — real transcript
	// sessions are already covered by KindTranscriptNew in handleTranscriptEvent).
	if strings.HasPrefix(ev.SessionID, "proc-") {
		d.record(lifecycle.Event{Kind: lifecycle.KindPreSessionCreated, SessionID: ev.SessionID, Adapter: id.Name, ProjectDir: ev.ProjectDir, CWD: ev.CWD})
	}

	// When a real transcript session arrives, remove any pre-sessions for the
	// same project. Match by projectDir first (Claude Code layout), then
	// fall back to CWD (Codex/Pi have different transcript layouts). Moved
	// ahead of the transition record below so ShouldSynthesizeCatchUpTurn
	// (issue #996) can see its return value.
	supersedingLivePreSession := false
	if retirePreSessions && ev.TranscriptPath != "" {
		supersedingLivePreSession = d.cleanupPreSessionsForProject(ev.ProjectDir, state.CWD, id.Name, ev.SessionID)
	}

	// Record initial state transition(s): the ordinary flat "new session
	// created" record, or — if catching up on a swallowed first turn
	// (issue #996) — a synthetic ready->working->ready pair instead, mirroring
	// synthesizeCollapsedTurnBoundaryIfNeeded's pattern (issue #988) for a
	// different collapsed-boundary shape. The liveness proof fed into
	// ShouldSynthesizeCatchUpTurn differs by branch: top-level sessions use
	// supersedingLivePreSession (a pre-session is only ever minted for a
	// top-level OS process); child/subagent sessions have no pre-session of
	// their own, so they use parentProcessLive instead — proof their parent's
	// OS process is still running right now, not a cold-restart rediscovery
	// of old history (issue #999).
	liveSignal := supersedingLivePreSession
	if state.ParentSessionID != "" {
		liveSignal = d.pidMgr.parentProcessLive(state.ParentSessionID)
	}
	if ShouldSynthesizeCatchUpTurn(liveSignal, state.Metrics) {
		d.recordCatchUpTurn(ev.SessionID, state)
	} else {
		d.recordBypass("new-session", lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, NewState: state.State, Reason: "new session created", Inputs: birthInputs(state)})
	}

	d.broadcast(outbound.PushTypeCreated, state)

	// This child's parent may have already flipped to ready before this
	// child was discovered (e.g. a background Workflow-tool run whose
	// turn-done fired while it had no active children yet). Hold it working
	// now instead of waiting for the parent's own next transcript/hook event
	// to catch it (issue #889).
	if state.ParentSessionID != "" {
		d.holdParentWorkingForNewChild(state.ParentSessionID)
	}

	return true
}

// birthInputs says which rule gave a session that waits from the start its
// state, and is nil for any other. A session is classified while it is built,
// before there is an event to put the rule on, and the same metrics give the
// same verdict again.
func birthInputs(state *session.SessionState) *lifecycle.ClassifierInputs {
	verdict := ClassifyStateTiered(session.StateReady, state.Metrics)
	if state.State != session.StateWaiting || verdict.State != state.State {
		return nil
	}
	return withProvenance(classifierInputs(state.Metrics), verdict)
}

// recordCatchUpTurn emits the synthetic pair (into working, then out of it)
// representing a turn that had already completed by the time this session
// was first discovered (issue #996) — see ShouldSynthesizeCatchUpTurn.
// state.State is left as already classified; only the recorded lifecycle
// history changes. The pair ends in that classified state, so a first turn
// that ended in a question is recorded as waiting, not ready (#2233). A
// session still classified working keeps the ready ending: the pair records a
// turn that completed.
func (d *SessionDetector) recordCatchUpTurn(sessionID string, state *session.SessionState) {
	settled := state.State
	if settled == session.StateWorking {
		settled = session.StateReady
	}
	d.log.LogInfo(logComponentSessionDetector, sessionID, SyntheticCatchUpTurnDoneReason)
	d.recordBypass("new-session-catch-up", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: sessionID,
		NewState:  session.StateWorking,
		Reason:    SyntheticCatchUpTurnStartReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	inputs := birthInputs(state)
	if inputs == nil {
		inputs = classifierInputs(state.Metrics)
	}
	d.recordBypass("new-session-catch-up", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: sessionID,
		PrevState: session.StateWorking,
		NewState:  settled,
		Reason:    SyntheticCatchUpTurnDoneReason,
		Inputs:    inputs,
	})
}

// backfillExistingSession fills in TranscriptPath/Adapter on an
// already-known session when an earlier processActivity fallback
// (debounce/refresh) created it without one — the watcher's identity on this
// transcript event is the authoritative source. A known TranscriptPath is
// replaced only by followRolledTranscript's rule. Runs under the PIDManager's
// state lock: a discovery goroutine spawned by the earlier event may still
// be in flight, and its assignPIDLocked writes state.PID/UpdatedAt on this
// same pointer (issue #606).
func (d *SessionDetector) backfillExistingSession(id agent.Identity, ev agent.Event, existing *session.SessionState, now int64) {
	d.pidMgr.WithSessionStateLock(func() {
		changed := false
		if existing.TranscriptPath == "" {
			existing.TranscriptPath = ev.TranscriptPath
			changed = true
		}
		if existing.Adapter == "" && id.Name != "" {
			existing.Adapter = id.Name
			changed = true
		}
		if d.followRolledTranscript(existing, ev) {
			changed = true
		}
		if !changed {
			return
		}
		existing.UpdatedAt = now
		if err := d.repo.Save(existing); err != nil {
			d.log.LogError(logComponentSessionDetector, ev.SessionID,
				fmt.Sprintf("failed to update existing session: %v", err))
		}
	})
}
