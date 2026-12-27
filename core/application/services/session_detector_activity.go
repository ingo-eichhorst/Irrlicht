package services

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

func (d *SessionDetector) handleTranscriptEvent(id agent.Identity, ev agent.Event) {
	// Workflow bookkeeping files (e.g. journal.jsonl) sit next to agent
	// transcripts in the run directory but are not sessions — drop them
	// before recording so they never surface in the UI (issue #565).
	if isWorkflowBookkeepingFile(ev.TranscriptPath) {
		return
	}

	// Workflow agents sit in a per-run directory, so the watcher reports the
	// ephemeral run id (wf_…) as their project dir. Relabel with the stable
	// layout name — mirroring the "subagents" label plain subagents carry —
	// so logs and recordings group cleanly (issue #565).
	if workflowRunRoot(filepath.Dir(ev.TranscriptPath)) != "" {
		ev.ProjectDir = "subagents/workflows"
	}

	// Record raw inbound event for lifecycle replay. Adapter identity is
	// sourced from the inbound.Watcher's Identity() — see the per-watcher
	// drain goroutine in Run() that wraps each event with its watcher's
	// identity into the merged channel.
	switch ev.Type {
	case agent.EventNewSession:
		d.record(lifecycle.Event{Kind: lifecycle.KindTranscriptNew, SessionID: ev.SessionID, Adapter: id.Name, TranscriptPath: ev.TranscriptPath, FileSize: ev.Size, ProjectDir: ev.ProjectDir, CWD: ev.CWD})
		d.onNewSession(id, ev)
	case agent.EventActivity:
		d.record(lifecycle.Event{Kind: lifecycle.KindTranscriptActivity, SessionID: ev.SessionID, Adapter: id.Name, TranscriptPath: ev.TranscriptPath, FileSize: ev.Size})
		d.onActivity(id, ev)
	case agent.EventRemoved:
		// A segment rotation is not a removal and records none (#2187).
		if next := d.currentSegment(id.Name, ev.TranscriptPath); next != "" {
			d.onSegmentRotated(ev, next)
			return
		}
		d.record(lifecycle.Event{Kind: lifecycle.KindTranscriptRemoved, SessionID: ev.SessionID, Adapter: id.Name, TranscriptPath: ev.TranscriptPath})
		d.onRemoved(id, ev)
	}
}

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

// onNewSession handles a new transcript file appearing.
func (d *SessionDetector) onNewSession(id agent.Identity, ev agent.Event) {
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		fmt.Sprintf(NewSessionInfoFormat, ev.ProjectDir, id.Name))

	// Track project directory for parent derivation.
	d.mu.Lock()
	d.projectSessions[ev.SessionID] = ev.ProjectDir
	d.mu.Unlock()

	// Check if session already exists.
	existing, _ := d.repo.Load(ev.SessionID)
	isNew := existing == nil

	now := d.nowFn().Unix()

	if isNew {
		if !d.admitNewSession(id, &ev) {
			return
		}
		// All new sessions start as ready. Content-based detection on
		// subsequent activity events will transition to working/waiting.
		state := d.buildNewSessionState(id, ev, now)
		if !d.finalizeNewSession(id, ev, state, true) {
			return
		}
	} else {
		d.backfillExistingSession(id, ev, existing, now)
	}

	// PID discovery (async). Each adapter has its own strategy:
	// Claude Code uses CWD-based matching, Codex/Pi use transcript file writer.
	adapter := id.Name
	if !isNew {
		adapter = existing.Adapter
	}
	cwd := ev.CWD
	if !isNew {
		cwd = existing.CWD
	}
	transcriptPath := ev.TranscriptPath
	if !isNew && transcriptPath == "" {
		transcriptPath = existing.TranscriptPath
	}
	go d.pidMgr.DiscoverPIDWithRetry(ev.SessionID, cwd, transcriptPath, adapter)
}

// admitNewSession runs the full new-session admission gate in order:
// recently-deleted cooldown, orphan/live-stale-transcript check, missing-cwd
// check, cached host-gate rejection, and the host-ancestry gate itself. May
// mutate ev.CWD when the stale-transcript check resolves one from the
// transcript so EnrichNewSession doesn't have to re-read it. Returns false
// (already logged) the moment any check rejects the session.
func (d *SessionDetector) admitNewSession(id agent.Identity, ev *agent.Event) bool {
	// Skip transcripts whose session was recently deleted (process exit or
	// /clear cleanup). recentlyDeleted itself allows re-creation once the
	// cooldown has passed and the transcript has fresh activity (--continue).
	if d.recentlyDeleted(*ev) {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
			"skipping recently deleted session")
		return false
	}

	if !d.admitStaleTranscript(id, ev) {
		return false
	}

	// Skip zombie sessions whose worktree has been deleted from disk. A
	// long-dead session can be re-touched via `claude --resume` from another
	// worktree, which refreshes the transcript mtime and would otherwise
	// sneak past the staleness check during a daemon restart (issue #321).
	// The cwd directory missing on disk is an unambiguous orphan signal — no
	// live process can be running in a gone cwd.
	if cwdMissing(ev.CWD) {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
			"skipping session with missing cwd")
		return false
	}

	// Skip sessions previously rejected by the host-ancestry gate below.
	// Checked unconditionally (before looking at id.Name) because the
	// debounce-coalesce path re-enters onNewSession with an empty Identity
	// (see processActivityWithoutIdentity) — without this cache,
	// AllowsSession("", ...) would no-op on the unrecognized adapter name and
	// let an already-rejected non-interactive session slip through on a
	// same-window retry.
	if d.wasHostRejected(ev.SessionID) {
		return false
	}

	return d.admitHost(id, *ev)
}

// recentlyDeleted reports whether ev's session was explicitly deleted
// (process exit, /clear cleanup) recently enough that a late-arriving
// transcript write should still be ignored. Once the cooldown has passed and
// the transcript shows fresh activity, it's a genuine --continue: the
// deletion record is cleared and false is returned. The cooldown prevents
// ghost sessions from late-arriving writes of a dying process.
func (d *SessionDetector) recentlyDeleted(ev agent.Event) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	deletedAt, deleted := d.deletedSessions[ev.SessionID]
	if !deleted {
		return false
	}
	if time.Since(time.Unix(deletedAt, 0)) < d.deletedCooldown || isStaleTranscript(ev.TranscriptPath) {
		return true
	}
	delete(d.deletedSessions, ev.SessionID)
	delete(d.deletedStates, ev.SessionID)
	delete(d.replacedSessions, ev.SessionID)
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		"previously deleted session has fresh activity (--continue), allowing re-creation")
	return false
}

// admitStaleTranscript reports whether a stale transcript should still admit
// a new session: skip orphan transcripts left by exited processes, but not
// when a live process still holds the transcript open for writing (issue
// #2081, see staleTranscriptHolder) or a live agent process owns the
// transcript's cwd (issue #576: consent granted after sessions started makes
// "stale at first sight" the canonical backfill path). A non-stale transcript
// always admits. Threads the transcript-derived cwd into ev so
// EnrichNewSession and PID discovery's fallback don't have to re-read the
// transcript for it.
func (d *SessionDetector) admitStaleTranscript(id agent.Identity, ev *agent.Event) bool {
	if !isStaleTranscript(ev.TranscriptPath) {
		return true
	}
	if pid := d.staleTranscriptHolder(id.Name, *ev); pid > 0 {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("stale transcript but pid %d holds it (open for writing, or by session lease) — creating session", pid))
		return true
	}
	liveCWD, live := d.isLiveStaleSession(id.Name, *ev)
	if !live {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID, "skipping orphan transcript")
		return false
	}
	// Thread the transcript-derived cwd into the event so EnrichNewSession
	// doesn't re-read the transcript for it (and PID discovery gets a usable
	// cwd for its fallback).
	if ev.CWD == "" {
		ev.CWD = liveCWD
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		"stale transcript but live process owns its cwd — creating session")
	return true
}

// wasHostRejected reports whether sessionID was already rejected by the
// host-ancestry gate (issue #784). See admitNewSession's call site for why
// this cache is checked unconditionally, ahead of admitHost itself.
func (d *SessionDetector) wasHostRejected(sessionID string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, rejected := d.hostGateRejected[sessionID]
	return rejected
}

// admitHost reports whether id's adapter may create a session for ev,
// rejecting one whose process was launched by something other than a known
// interactive host (currently antigravity only) — a synchronous, one-shot
// check so a non-interactive process never becomes a visible session in the
// first place, rather than appearing and being reaped later (issue #784).
// Adapters that don't require a known host always admit. A rejection is
// cached in hostGateRejected (see wasHostRejected).
func (d *SessionDetector) admitHost(id agent.Identity, ev agent.Event) bool {
	if !d.pidMgr.RequiresKnownHost(id.Name) {
		return true
	}
	cwd := ev.CWD
	if cwd == "" {
		cwd = d.enricher.git.GetCWDFromTranscript(ev.TranscriptPath)
	}
	if d.pidMgr.AllowsSession(ev.SessionID, id.Name, cwd, ev.TranscriptPath) {
		return true
	}
	d.mu.Lock()
	d.hostGateRejected[ev.SessionID] = struct{}{}
	d.mu.Unlock()
	// Names the other host-gate diagnosis, the way hooks.json's three notes name
	// each other: this line is a walk that RAN and found no allow-listed
	// terminal or IDE, which is #784 working. The gate's own "admitted on a walk
	// it could not complete" line (#1525, component host-gate) is the opposite
	// case — no evidence either way, admitted anyway — and the two were
	// indistinguishable in events.log until that issue, because only this one
	// existed.
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		"skipping session bound to a non-interactive host: the ancestry walk RAN and found no allow-listed "+
			"terminal or IDE (#784). Not to be confused with the host-gate line about a walk that could not be "+
			"COMPLETED, which admits rather than rejects (#1513) and is logged by the gate itself.")
	return false
}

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
	//     activity path below, which asks "did THIS pass change anything".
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
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("failed to save new session: %v", err))
		return false
	}
	d.recordCost(state)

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
		d.recordBypass("new-session", lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, NewState: state.State, Reason: "new session created"})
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
	inputs := classifierInputs(state.Metrics)
	d.recordBypass("new-session-catch-up", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: sessionID,
		NewState:  session.StateWorking,
		Reason:    SyntheticCatchUpTurnStartReason,
		Inputs:    inputs,
	})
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

// followRolledTranscript re-points state at ev's transcript when the agent
// has continued the session in a newer file (#2080), and reports whether it
// did. A paginated codex thread continues in rollout-<ts>-<thread>_<segment>
// .jsonl, whose session_meta.id the codex watcher maps to the same session,
// and the managed app-server daemon then holds only the new file: on the dev
// machine on 2026-10-10, `lsof -p` of the 0.162.1 managed daemon listed the
// `_01a12665…` segment of thread 01a1181a and not its 2026/10/07 rollout.
//
// Only for an adapter that declares a release probe: that probe asks about
// state.TranscriptPath, and the old segment would answer "released" for a
// live thread. The new file must also be newer (transcriptRolledOver), so a
// late event from the old segment never moves the session back. An adapter
// that declares a rolling-segment resolver follows by followSegment's rule
// instead (#2187). Every other adapter keeps the path it has — muse depends on
// that, because its shadow file maps to the same id as the transcript that
// carries the session (see muse's sessionIDFromPath).
//
// Like onRelocated, it drops the old path's tailer cache. Callers hold
// PIDManager.WithSessionStateLock and persist state themselves.
func (d *SessionDetector) followRolledTranscript(state *session.SessionState, ev agent.Event) bool {
	if d.rollsSegments(state.Adapter) {
		return d.followSegment(state, ev.TranscriptPath)
	}
	if !d.pidMgr.probesRelease(state.Adapter) || !transcriptRolledOver(state.TranscriptPath, ev.TranscriptPath) {
		return false
	}
	d.log.LogInfo(logComponentSessionDetector, state.SessionID,
		fmt.Sprintf("transcript continued in %s — following it", filepath.Base(ev.TranscriptPath)))
	d.enricher.PruneMetrics(state.TranscriptPath)
	state.TranscriptPath = ev.TranscriptPath
	return true
}

// transcriptRolledOver reports whether candidate is a different, existing
// transcript whose mtime is strictly newer than current's, or current no
// longer exists. An empty path on either side, or a current transcript that
// cannot be stat'ed for any other reason, is no rollover.
func transcriptRolledOver(current, candidate string) bool {
	if current == "" || candidate == "" {
		return false
	}
	if current == candidate {
		return false
	}
	next, err := os.Stat(candidate)
	if err != nil {
		return false
	}
	prev, err := os.Stat(current)
	if err != nil {
		return os.IsNotExist(err)
	}
	return next.ModTime().After(prev.ModTime())
}

// staleTranscriptHolder returns the pid of a live process holding a stale
// root transcript open for writing, or 0 (issue #2081). It runs before
// isLiveStaleSession because that rescue's assumptions do not hold for codex:
// rollouts sit in date directories rather than project directories, so a live
// root need not be the newest file in its directory, and since codex ~0.162
// one shared app-server daemon holds every live root's rollout open.
// PIDManager.StaleTranscriptWriter decides which adapters are asked.
//
// A subagent transcript is never admitted here. A held subagent rollout says
// nothing about its parent: on the dev machine on 2026-10-11, `lsof -p` of
// the 0.162.1 managed daemon listed subagent rollout 01a122be (session_meta
// thread_source "subagent", parent 01a12197) about 26 hours after its last
// write, while no rollout of the parent was held. Every adapter this probe
// asks reports a subagent's parent as ev.ParentSessionID (codex, dsh and muse
// declare ParentSessionIDFromPath, which fswatcher's eventFor sets on each
// event). A subagent then meets isLiveStaleSession unchanged.
//
// A probe that could not run admits nothing here and is logged, so it reads
// differently in events.log from a probe that found no writer.
func (d *SessionDetector) staleTranscriptHolder(adapter string, ev agent.Event) int {
	if ev.ParentSessionID != "" {
		return 0
	}
	pid, err := d.pidMgr.StaleTranscriptWriter(ev.SessionID, adapter, ev.CWD, ev.TranscriptPath)
	if err != nil {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("stale transcript: could not ask which process holds it open (%v) — trying the cwd rescue", err))
		return 0
	}
	return pid
}

// isLiveStaleSession reports whether a stale transcript should still produce
// a session because a live agent process owns its cwd (issue #576). Checks
// run cheapest-first:
//  1. Subagent transcripts are never rescued — they have no process of their
//     own, and finished subagents are routinely stale.
//  2. Only the newest .jsonl in its directory qualifies — the watcher's
//     initial scan emits every transcript younger than MaxSessionAge, and a
//     single live process can only correspond to the most recent one.
//  3. The transcript must yield a cwd (from the event for scanner-sourced
//     sessions, from transcript content for fswatcher events, which carry
//     no CWD).
//  4. A live process of this adapter's binary must own that cwd.
//
// The resolved cwd is returned alongside the verdict so the caller can reuse
// it instead of re-extracting it from the transcript during enrichment.
func (d *SessionDetector) isLiveStaleSession(adapter string, ev agent.Event) (string, bool) {
	if deriveParentSessionID(ev.TranscriptPath) != "" {
		return "", false
	}
	if !isNewestTranscriptInDir(ev.TranscriptPath) {
		return "", false
	}
	cwd := ev.CWD
	if cwd == "" {
		cwd = d.enricher.git.GetCWDFromTranscript(ev.TranscriptPath)
	}
	if cwd == "" {
		return "", false
	}
	return cwd, d.pidMgr.HasLiveProcessInCWD(adapter, cwd)
}

// onActivity debounces transcript activity events per session. The first event
// fires immediately (so the UI stays responsive), then subsequent events
// within a 2-second window are coalesced into a single processActivity call.
// Each coalesced event extends the window, but only while the session is
// working. For a session in any other state the window ends 2 seconds after its
// first event: extended, it never closed while an agent wrote steadily, and the
// session kept its old state although a turn was running (#2233). A working
// session keeps the extension because it hides unfinished replies: capped too,
// the replays of claudecode 2-1, 2-2 and 2-4 showed ready before the Stop hook.
//
// A turn-end hook leaves the window of the turn it ended open. The first event
// after it does not extend that window but ends it turnEndSettleWindow later,
// however many follow: held for the whole window, the next turn showed
// working only 2 seconds after its last write (#2334). That event does not get
// a pass at once, because it can be the first of several records that finish
// the old turn, and a pass that reads only that one starts a false working.
//
// Identity is forwarded to processActivity (only needed for the rare
// startup-race fallback where state is nil and we want to bootstrap a
// session with a non-empty Adapter). Coalesced events lose identity at the
// debouncedEvents-channel boundary — see Run() for the rationale.
func (d *SessionDetector) onActivity(id agent.Identity, ev agent.Event) {
	sid := ev.SessionID
	// The trace's onActivity hop (#2222); only an activity pass run from here
	// carries it.
	takenAt := d.nowFn()

	d.debounceMu.Lock()
	entry, exists := d.debounce[sid]
	if !exists {
		// First event for this session — fire immediately and start cooldown.
		entry = &debounceEntry{}
		entry.timer = time.AfterFunc(activityDebounceWindow, func() {
			d.debounceMu.Lock()
			e := d.debounce[sid]
			if e != nil && e.pending {
				coalesced := e.latest
				delete(d.debounce, sid)
				d.debounceMu.Unlock()
				// Send to the event loop instead of calling processActivity
				// directly, so all processActivity calls are serialized.
				select {
				case d.debouncedEvents <- coalesced:
				default:
				}
			} else {
				delete(d.debounce, sid)
				d.debounceMu.Unlock()
			}
		})
		d.debounce[sid] = entry
		d.debounceMu.Unlock()
		res := d.processActivity(id, ev, passOrigin{kind: lifecycle.PassActivity, debounce: lifecycle.DebounceImmediate, activityAt: takenAt})
		d.settleDebounceWindow(sid, entry, res)
		return
	}

	// Subsequent event within the debounce window.
	if ev.Terminal {
		// Turn-end signal: short-circuit the debounce, fire immediately.
		entry.timer.Stop()
		delete(d.debounce, sid)
		d.debounceMu.Unlock()
		d.record(lifecycle.Event{Kind: lifecycle.KindDebounceTerminal, SessionID: ev.SessionID})
		d.processActivity(id, ev, passOrigin{kind: lifecycle.PassActivity, debounce: lifecycle.DebounceTerminal, activityAt: takenAt})
		return
	}

	// Coalesce.
	entry.latest = ev
	entry.pending = true
	if entry.turnEnded {
		entry.turnEnded, entry.capped = false, true
		entry.timer.Reset(turnEndSettleWindow)
	} else if !entry.capped {
		entry.timer.Reset(activityDebounceWindow)
	}
	d.debounceMu.Unlock()

	d.record(lifecycle.Event{Kind: lifecycle.KindDebounceCoalesced, SessionID: ev.SessionID})
}

// passResult is what the debounce window needs to know about a pass that just
// ran. The zero value means the pass did not reach a tracked session.
type passResult struct {
	state string // the session's state after the pass
	noOp  bool   // the pass read only skipped records
}

// settleDebounceWindow decides, from the immediate pass that opened the window
// entry, what the window does next. A no-op pass on a waiting session drops it,
// so the next event gets an immediate pass too. Without that a no-op first
// record holds back the record that begins the turn for a whole window, which
// is longer than a quick reply takes (#2233).
//
// Only waiting qualifies for the drop: extending it to ready sessions left two
// claudecode 2-20_user-esc-interrupt replays ending in working, because one
// immediate pass is enough to force ready to working.
func (d *SessionDetector) settleDebounceWindow(sid string, entry *debounceEntry, res passResult) {
	d.debounceMu.Lock()
	defer d.debounceMu.Unlock()
	entry.capped = res.state != "" && res.state != session.StateWorking
	if res.noOp && res.state == session.StateWaiting && d.debounce[sid] == entry && !entry.pending {
		entry.timer.Stop()
		delete(d.debounce, sid)
	}
}

// noteHookPass tells the session's open debounce window, if there is one, what
// the pass of a hook's synthetic event left behind: whether a turn-end hook
// ended the turn the window was opened in. The window stays an ordinary one
// when the turn-end hook left the session working (a subagent or a background
// process still runs), and when another hook runs before the next record, for
// example because it began new work: a working session has unfinished replies
// to hide. A hook that comes after that record changes nothing, so the window
// still ends turnEndSettleWindow after the record. No committed recording has a
// hook in that time.
func (d *SessionDetector) noteHookPass(ev agent.Event, res passResult) {
	if !ev.Synthetic {
		return
	}
	d.debounceMu.Lock()
	defer d.debounceMu.Unlock()
	if entry, ok := d.debounce[ev.SessionID]; ok {
		entry.turnEnded = ev.Terminal && res.state != session.StateWorking
	}
}

// processActivityWithoutIdentity is the entry point for paths where no
// watcher identity is available — debounce-coalesced events and synthetic
// refresh events. See processActivity for what "no identity" implies.
func (d *SessionDetector) processActivityWithoutIdentity(ev agent.Event, o passOrigin) passResult {
	return d.processActivity(agent.Identity{}, ev, o)
}

// processActivity handles a (possibly debounced) transcript activity
// event. It uses content-based detection to determine whether the agent
// is working or waiting for user input.
//
// id is the watcher's Identity only when invoked directly from
// handleTranscriptEvent / onActivity (the first event in a debounce
// window). For the no-identity entry points, call
// processActivityWithoutIdentity instead. o says which entry point this pass
// came from, for the decision trace only.
//
// The result describes the pass for the session's debounce window.
func (d *SessionDetector) processActivity(id agent.Identity, ev agent.Event, o passOrigin) (res passResult) {
	// Load an existing session and run its load-modify-save under ONE hold of
	// the PIDManager's state lock. processActivity spawns a PID-discovery
	// goroutine (state.PID == 0 branch) whose assignPIDLocked writes state.PID
	// on the same *SessionState pointer this loop mutates, so the two must be
	// mutually exclusive (issue #606). The Load is inside the lock too: when it
	// ran before the lock, a writer that takes the lock between them —
	// SetProviderRateLimit clearing a revoked account-API reading — was
	// overwritten by this pass's older copy, so a revoked Z.ai reading
	// survived the sweep tick that cleared it (#2161 QA, 2 of 3 live trials).
	// Why so often is inferred, not measured: the stale-session refresh ticker
	// (5s, re-running this function for working sessions) divides the sweep
	// interval (60s), so the phase between a sweep tick and the nearest
	// refresh tick is fixed for the daemon's life, and when it is small every
	// clear races a refresh pass.
	// TestProcessActivity_NeverResurrectsAClearedProviderSnapshot was seen red
	// with the Load outside the lock.
	found := false
	d.pidMgr.WithSessionStateLock(func() {
		state, err := d.repo.Load(ev.SessionID)
		if err != nil || state == nil {
			return
		}
		found = true
		d.processActivityLocked(id, state, ev, o)
		res = passResult{state: state.State, noOp: state.Metrics != nil && state.Metrics.NoSubstantiveActivity}
	})
	if !found {
		// If the session was explicitly deleted (process exit, /clear cleanup),
		// don't re-create it from a late-arriving transcript write. However,
		// if activity arrives well after deletion (>10s) with a fresh
		// transcript, it's a genuine --continue — clear the flag and allow
		// re-creation. The 10s cooldown prevents ghost sessions from
		// late-arriving writes of a dying process.
		d.mu.Lock()
		deletedAt, deleted := d.deletedSessions[ev.SessionID]
		if deleted && time.Since(time.Unix(deletedAt, 0)) >= d.deletedCooldown && !isStaleTranscript(ev.TranscriptPath) {
			delete(d.deletedSessions, ev.SessionID)
			delete(d.deletedStates, ev.SessionID)
			delete(d.replacedSessions, ev.SessionID)
			deleted = false
			d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
				"previously deleted session has fresh activity (--continue), allowing re-creation")
		}
		// An authoritative turn-done hook (ev.Terminal — opencode's
		// session.idle, hermes' on_session_end) racing this exact teardown
		// still within the cooldown gets one more chance: PIDManager's own
		// process-exit/liveness-sweep teardown cached the session's last
		// known state (cacheDeletedSnapshot) before deleting its repo row.
		// Reviving from that snapshot and running it through the normal
		// classify pass settles it to ready instead of silently dropping the
		// hook against a session that has already been torn down (issue
		// #1772). One-shot: the snapshot is consumed here so a duplicate or
		// later hook for the same id falls through to the ordinary paths —
		// repo.Load succeeds once this pass has re-saved the state.
		// Ordinary (non-Terminal) activity is NOT granted this exception: a
		// plain transcript write racing teardown is exactly the ghost
		// resurrection deletedCooldown exists to block.
		var revive *session.SessionState
		if deleted && ev.Terminal {
			revive = d.deletedStates[ev.SessionID]
			if revive != nil {
				// Only the one-shot snapshot is consumed here. deletedSessions
				// itself is deliberately left in place: the row this pass is
				// about to re-save makes repo.Load succeed again, so nothing
				// downstream ever consults the tombstone for this id again
				// until a fresh deletion re-timestamps it.
				delete(d.deletedStates, ev.SessionID)
			}
		}
		d.mu.Unlock()
		if deleted && revive == nil && d.tryReviveReplacedSession(ev) {
			return passResult{}
		}
		if deleted {
			if revive != nil {
				d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
					"turn-done hook arrived after teardown — settling cached snapshot to ready")
				d.pidMgr.WithSessionStateLock(func() {
					d.processActivityLocked(id, revive, ev, o)
				})
			} else {
				d.traceSkippedEvent(o, ev, lifecycle.SkipSessionDeleted)
			}
			return passResult{}
		}
		// Session not tracked yet — treat as new (startup race where activity
		// arrives before the initial scan). Identity carries the adapter
		// name when invoked from handleTranscriptEvent; debounce/refresh
		// paths pass an empty Identity, in which case state.Adapter starts
		// empty and gets backfilled later when handleTranscriptEvent
		// processes the next transcript event for this session (see the
		// existing-session branch in onNewSession).
		d.onNewSession(id, ev)
	}
	return res
}

// processActivityLocked performs the content-based classification and
// load-modify-save for an already-loaded existing session. It MUST be called
// under PIDManager.WithSessionStateLock so the PID-discovery goroutine it spawns
// can't write state.PID concurrently with this loop's writes (issue #606).
//
// id is the watcher's identity on the first event of a debounce window and
// empty on the coalesced/refresh paths — see processActivity.
//
// Every call leaves one decision-trace line when tracing is on (#2222):
// begun here, before anything can move the state, and written once the pass
// has decided, before finalizeActivityPass hands off to the parent.
func (d *SessionDetector) processActivityLocked(id agent.Identity, state *session.SessionState, ev agent.Event, o passOrigin) {
	pass := d.beginPassTrace(o, state, ev)
	d.backfillAdapterFromIdentity(id, state, ev)
	d.followRolledTranscript(state, ev)
	ev = d.retargetToCurrentSegment(state, ev)
	pendingApplied := d.applyPendingPID(state, ev)

	// Retry PID discovery if not yet known.
	if state.PID == 0 {
		go d.pidMgr.TryDiscoverPID(ev.SessionID, state.CWD, ev.TranscriptPath, state.Adapter)
	}

	// Refresh CWD/branch/project and metrics from transcript (see unwrittenSegment).
	turnsBefore := userTurns(state.Metrics)
	if !d.unwrittenSegment(state.Adapter, ev.TranscriptPath) {
		d.enricher.RefreshOnActivity(state, ev.TranscriptPath)
	}
	if state.Metrics != nil {
		state.Metrics.UserTurnBeganThisPass = userTurns(state.Metrics) > turnsBefore
	}
	d.stashEventTypes(state)

	// A PID bound by applyPendingPID never reached assignPIDLocked's
	// captureRoute: in the race it exists for, assignPIDLocked loads the
	// session after this pass saved the PID and returns early on
	// state.PID == pid (#2010). Captured here, after the CWD refresh above,
	// because a Claude Code route read with no working directory answers
	// unreadable, and captureRoute keeps that answer for good. While the
	// directory is still unknown the route stays nil, which leaves it to the
	// next daemon start's backfillRoute.
	if pendingApplied && state.CWD != "" {
		d.pidMgr.captureRoute(state, state.PID)
	}

	transcriptGrew := d.observeTranscriptGrowth(state, ev)

	// Short-circuit when this pass consumed transcript content but produced
	// no state-relevant change — e.g. Claude Code's post-turn
	// `system/away_summary` recap, which the parser marks Skip=true. The
	// force-bounce below would otherwise see the stale LastEventType from
	// the prior turn_done and flip a ready session back to working
	// (issue #329).
	skipClassification := state.Metrics != nil && state.Metrics.NoSubstantiveActivity &&
		!d.turnEndedUnjudged(state)
	if skipClassification {
		pass.skip(lifecycle.SkipNoSubstantiveActivity)
	}

	// Bounce a ready session back to working on fresh activity BEFORE the
	// background-liveness probe below, which is gated on state==working
	// (issue #445) and would otherwise see this pass's stale `ready` and
	// clear/skip the probe — silently dropping the hold for a background
	// process (e.g. a retried `git push`) launched right after the session
	// had settled to ready. See issue #937. Skipped in lockstep with
	// classifyAndTransition below so a no-substantive-activity pass still
	// can't force the bounce (issue #329).
	if !skipClassification {
		d.forceReadyToWorkingIfActive(state, ev, transcriptGrew)
	}

	// Probe Bash background-process liveness (run_in_background). Must run
	// after RefreshOnActivity (which recomputes metrics, clearing the flag)
	// and before ClassifyState (whose IsAgentDone check reads it). Gated on
	// the transcript-derived count, so only sessions that launched a
	// background process ever shell out. The 5s refreshStaleSessions ticker
	// re-runs this path for working sessions, so a process that exits with no
	// further transcript activity still flips the session ready on re-probe.
	// See issue #445.
	d.applyBackgroundLiveness(state)

	// Drain authoritative subagent-completion signals harvested from this
	// parent's transcript (origin.kind="task-notification" lines parsed by
	// the Claude Code adapter). This is the event-based path to ready for
	// child subagents whose own JSONL ends with stop_reason=null — see
	// issue #134. The defensive finishOrphanedChildren below still runs as
	// a fallback for adapters/versions that don't emit notifications.
	if state.ParentSessionID == "" && state.Metrics != nil && len(state.Metrics.SubagentCompletions) > 0 {
		d.applySubagentCompletions(state.SessionID, state.Metrics.SubagentCompletions)
	}

	d.recordTaskDeltas(id, ev, state)

	// Still record this pass as activity (LastEvent / EventCount / UpdatedAt /
	// broadcast) below even when classification is skipped, so the UI's
	// "last activity" stays fresh — just don't re-run the state machine.
	if !skipClassification {
		pass.classified(d.classifyAndTransition(state, ev))
	}

	// Refresh the unified sub-agent summary (in-process from the adapter
	// plus file-based children from the repo). See ComputeSubagentSummary.
	d.refreshSubagentSummary(state)

	d.endPassTrace(pass, state)
	d.finalizeActivityPass(state, ev, transcriptGrew)
}

// userTurns is m.UserTurns, or 0 for a session without metrics.
func userTurns(m *session.SessionMetrics) int {
	if m == nil {
		return 0
	}
	return m.UserTurns
}

// finalizeActivityPass persists this pass's outcome and runs the parent/child
// follow-ups. Always runs last, so — unlike the rest of processActivityLocked
// — nothing here is ordering-sensitive relative to the caller's other steps;
// extracted purely to keep processActivityLocked's own branching down.
func (d *SessionDetector) finalizeActivityPass(state *session.SessionState, ev agent.Event, transcriptGrew bool) {
	// Only treat this pass as an activity event when the transcript actually
	// grew. A bare refresh-tick re-read of a frozen transcript leaves the
	// activity markers (UpdatedAt / EventCount / LastEvent) alone so the
	// ready-TTL age-out can reap dead sessions (issue #667). A real state
	// transition still bumps UpdatedAt via the write inside the classify block
	// above, so #445's process-exit settle is unaffected.
	if transcriptGrew {
		state.UpdatedAt = d.nowFn().Unix()
		state.EventCount++
		state.LastEvent = "transcript_activity"
	}

	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("failed to save activity update: %v", err))
		return
	}
	d.recordCost(state)

	d.broadcast(outbound.PushTypeUpdated, state)

	// When a parent session finishes, clean up all its child sessions.
	if state.State == session.StateReady && state.ParentSessionID == "" {
		d.cleanupFinishedParent(state)
	}

	// When a child session changes state, re-evaluate the parent — it may
	// be held in working solely because of this child.
	if state.ParentSessionID != "" {
		d.reevaluateParent(state.ParentSessionID)
	}
}

// backfillAdapterFromIdentity fills in an empty Adapter from the watcher's
// identity. A session created via the no-identity fallback (debounce-
// coalesced / synthetic refresh during the startup race, see
// processActivity → onNewSession) starts with Adapter="" and never sees
// another transcript-NEW event while it stays continuously active, so
// onNewSession's existing-session backfill never fires. Doing it here
// unblocks PID discovery (TryDiscoverPID keys off the adapter) and the ghost
// sweep on the very next identity-carrying activity event (issue #643). Runs
// under WithSessionStateLock with the other existing-session writes (issue
// #606).
func (d *SessionDetector) backfillAdapterFromIdentity(id agent.Identity, state *session.SessionState, ev agent.Event) {
	if state.Adapter != "" || id.Name == "" {
		return
	}
	state.Adapter = id.Name
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		fmt.Sprintf("backfilled empty adapter=%s on activity", id.Name))
}

// applyPendingPID applies any deferred PID from a background discovery
// goroutine. This must happen before ClassifyState so that the PID and state
// transition are saved atomically, avoiding the race where
// HandlePIDAssigned's separate Save would overwrite a state change.
//
// It reports whether a pending PID was consumed, so the caller can capture
// the route once the working directory is refreshed.
func (d *SessionDetector) applyPendingPID(state *session.SessionState, ev agent.Event) bool {
	pid, ok := d.pidMgr.ConsumePendingPID(ev.SessionID)
	if !ok {
		return false
	}
	if state.PID != pid {
		state.PID = pid
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("applied deferred pid %d", pid))
	}
	// Capture launcher identity + background-agent marker idempotently —
	// HandlePIDAssigned normally populates them, but this path runs first in
	// startup races where the pending PID is applied before the direct save.
	// captureBackground must follow captureLauncher: it derives Detached from
	// the just-captured TTY (#744).
	d.pidMgr.captureLauncher(state, pid)
	d.pidMgr.captureBackground(state, pid)
	return true
}

// observeTranscriptGrowth reports whether this pass observed new transcript
// bytes. The 5s refreshStaleSessions ticker re-reads working sessions to
// recover missed tool-call events, but for a frozen transcript (e.g. a
// gemini-cli session whose process died mid-turn, pid=0) that re-read sees
// nothing new — yet an unconditional UpdatedAt bump would refresh it to
// wall-clock "now" every tick, defeating the ready-TTL age-out that reaps
// dead sessions (issue #667). Tracks size on the persisted
// LastTranscriptSize so UpdatedAt advances only on real activity. Fail-open:
// a stat error counts as growth so the bump is only ever suppressed when the
// transcript is positively confirmed unchanged.
//
// Extends the #667 byte-growth suppression to a second ghost shape. A PID==0
// session is transcript-first — discovered from its on-disk transcript with
// no agent process to liveness-check (an Antigravity IDE conversation is the
// canonical case). Its transcript can be a system log that keeps appending
// SYSTEM steps (CONVERSATION_HISTORY/CHECKPOINT, all parsed Skip=true) after
// the agent stopped, so the size check alone stays true and re-bumps
// UpdatedAt forever — now-UpdatedAt never crosses readyTTL and the PID==0
// sweep (PIDManager.CheckPIDLiveness) can never reap it (issue #735). When
// this pass consumed only non-substantive lines, treat it as no growth so it
// ages out like a dead-process session (see
// TestCheckPIDLiveness_DeadProcessWorking_Reaped). Scoped to PID==0: a
// PID-bound session is reaped by process liveness instead, and keeps the
// activity bump for noisy post-turn recaps so its "last activity" stays
// fresh (issue #329).
func (d *SessionDetector) observeTranscriptGrowth(state *session.SessionState, ev agent.Event) bool {
	transcriptGrew := true
	if ev.TranscriptPath != "" {
		if fi, err := os.Stat(ev.TranscriptPath); err == nil {
			transcriptGrew = fi.Size() != state.LastTranscriptSize
			state.LastTranscriptSize = fi.Size()
		}
	}
	if state.PID == 0 && state.Metrics != nil && state.Metrics.NoSubstantiveActivity {
		transcriptGrew = false
	}
	return transcriptGrew
}

// recordTaskDeltas records the task-list deltas folded in this pass — one
// task_delta lifecycle event each — so task tracking is an assertable
// observable in onboarding recordings (#662). Per-pass and transient
// (MergeMetrics copies AppliedTaskDeltas with no old-value fallback), so
// each delta is recorded exactly once. Recording-only: does not feed
// ClassifyState.
func (d *SessionDetector) recordTaskDeltas(id agent.Identity, ev agent.Event, state *session.SessionState) {
	if state.Metrics == nil {
		return
	}
	for _, td := range state.Metrics.AppliedTaskDeltas {
		d.record(lifecycle.Event{
			Kind:        lifecycle.KindTaskDelta,
			SessionID:   ev.SessionID,
			Adapter:     id.Name,
			TaskOp:      td.Op,
			TaskID:      td.ID,
			TaskSubject: td.Subject,
			TaskStatus:  td.Status,
		})
	}
}

// classifyAndTransition runs the content-based state-detection pass: it
// overlays the hook/transcript-derived signals ClassifyState reads, computes
// the candidate next state, applies the parent-child and same-pass-collapse
// corrections, and — if the corrected state differs from the current one —
// records and applies the transition with its side effects. Not called when
// this pass's metrics set NoSubstantiveActivity (see processActivityLocked's
// skipClassification guard). A zero-line hook pass still reaches it, which is
// why the verdict comes from ClassifyStateOnEvidence (#2034).
//
// It returns what it decided, for the decision trace (#2222); no decision
// reads the result.
func (d *SessionDetector) classifyAndTransition(state *session.SessionState, ev agent.Event) classifyOutcome {
	// Ready→working (if applicable) already ran in processActivityLocked,
	// before applyBackgroundLiveness — see that call site.

	// Overlay every held signal — the permission prompt (#108), the Stop hook's
	// authoritative turn-done (#1161), the idle_prompt hold (#1173), the
	// PreCompact force-working hold (#657) and the transcript-based
	// stalled-edit-tool fallback (#488) — onto the metrics ClassifyState is
	// about to read. Each signal's own lifecycle
	// rule (persistent vs consume-once, and when it goes stale) is declared in
	// session.signalPolicies rather than spelled out here; see
	// SignalHolds.Overlay for why their application order is load-bearing.
	//
	// Must happen after RefreshOnActivity, which rebuilds metrics from the
	// transcript and so zeroes every transient field these signals set, and
	// before ClassifyState, which reads them.
	//
	// One clock for the whole pass, read once: the overlays and the transition
	// stamp below must agree about when "now" was, and a held signal whose
	// staleness is time-based (session.holdContext) is only meaningful against
	// a single instant.
	passStart := d.nowFn()

	// Arm the transcript-based stalled-edit-tool fallback (#488) before the
	// overlay, not after: it is a held signal like the rest now (#1319), and
	// Overlay is what decides whether it has been open long enough to apply.
	d.armStalledEditTool(state, passStart)

	// Hook-liveness watchdog (#1368), before the overlay on purpose. It counts
	// turns off transcript-derived IsAgentDone, and Overlay is what writes the
	// hook-sourced turn-done onto that field — so measuring after it would let
	// the channel under test contribute to its own alibi. Reading first also
	// means a demotion decided this pass releases this pass's holds, rather
	// than leaving the session pinned for one more.
	releasedHookHolds := d.checkHookLiveness(state, passStart)

	expiries := d.signals.Overlay(state.SessionID, state.Metrics, passStart)
	d.reportHoldExpiries(state, expiries, passStart)

	// Content-based state detection. The tiered form is used here (and only
	// here) so the deciding rule and its authority tier reach the recorded
	// lifecycle event as provenance (#1288).
	now := passStart.Unix()
	verdict := ClassifyStateOnEvidence(state.State, state.Metrics, state.ParentSessionID != "")
	newState, reason := verdict.State, verdict.Reason
	newState, reason, parentHeldWorking := d.holdParentForActiveChildren(state, ev, newState, reason)

	// A synthesizer that fires re-bases the session's effective current state
	// before the real transition is applied. Remembering it here is what lets
	// the provenance stamp below tell "the ladder's verdict still stands" from
	// "something else authored this", structurally — rather than by comparing
	// reason prose, which would couple the correctness of the recorded trace
	// to the wording of a string.
	stateBeforeSynthesis := state.State

	newState, reason = d.synthesizeCollapsedTurnBoundaryIfNeeded(state, ev, classifierCandidate{
		NewState:          newState,
		Reason:            reason,
		ParentHeldWorking: parentHeldWorking,
	})
	newState, reason = d.synthesizeCollapsedWaitingIfNeeded(state, ev, classifierCandidate{
		NewState:          newState,
		Reason:            reason,
		ParentHeldWorking: parentHeldWorking,
	})

	// Did this pass re-base what the classifier was reading, rather than merely
	// read it? Two things can: a synthesizer moved the session's current state
	// out from under the verdict, or a hold ceiling expired and changed the
	// metrics. Both feed the dwell gate below (the provenance stamp re-tests
	// the synthesizer half inline), so the question is asked once, here.
	// Four things make this pass's verdict authoritative rather than a guess
	// the dwell should sit on; admitTransition's doc argues each. A hook-tier
	// verdict IS the correction the dwell waits for; a synthesizer moved the
	// current state out from under the verdict; a hold ceiling changed the
	// metrics it read. Folded here rather than passed separately so the gate
	// keeps one question.
	// releasedHookHolds is the #1368 sibling of the expiry term, and it has to
	// be here rather than fall out of expiries: checkHookLiveness deletes the
	// hold BEFORE Overlay runs, so a watchdog release can never appear in
	// expiries. admitTransition's argument for exempting a ceiling expiry
	// applies verbatim — the hold is gone and nothing re-asserts it, so
	// debouncing the un-pinning only delays it — and with the hook hold dropped
	// the deciding rule is transcript-tier by construction, so the TierHook arm
	// below cannot rescue it either. Without this term the watchdog's whole
	// point (relief in minutes rather than #1360's twelve hours) is handed
	// straight back to a dwell.
	rebased := state.State != stateBeforeSynthesis || len(expiries) > 0 || releasedHookHolds > 0
	authoritative := isAuthoritativePass(verdict.Tier, rebased, state.Metrics)

	judgedFrom := state.State
	dwell := d.admitTransition(state, newState, authoritative, passStart)
	if dwell.Admitted {
		applied := stateTransitionUpdate{NewState: newState, Reason: reason, Now: now}
		switch {
		case parentHeldWorking:
			// The parent hold overrode the ladder: this transition was
			// authored by the parent-child rule, not decided by the rule that
			// fired, so it records no tier rather than a confident wrong one.
		case state.State != stateBeforeSynthesis:
			// The collapsed-waiting synthesizer re-based the current state and
			// re-classified from it. What is being applied really is a
			// classifier verdict — just not the one computed above — so
			// attribute it to the re-run rather than dropping provenance.
			applied.Verdict = ClassifyStateTiered(state.State, state.Metrics)
		default:
			applied.Verdict = verdict
		}
		d.applyStateTransition(state, ev, applied)
	}

	// Cache-creation regression detection (#374). Driven every substantive
	// pass; the detector itself recognises turn boundaries (rising edge of
	// IsAgentDone) and is a no-op otherwise or when disabled.
	if d.cacheBloat != nil {
		d.cacheBloat.OnActivity(state)
	}
	return classifyOutcome{verdict: verdict, from: judgedFrom, candidate: newState, authoritative: authoritative, dwell: dwell, at: passStart}
}

// isAuthoritativePass reports whether this pass's verdict skips the #1366
// dwell: a hook-tier verdict (admitTransition's FIRST class), a pass that
// re-based what the classifier read (SECOND), a pass whose transcript
// resolved a prompt that was open (THIRD, #2205), or a pass that read a new
// user message (FOURTH, #2233). The last two are kept out of rebased because
// they re-base nothing the classifier read.
func isAuthoritativePass(tier session.SignalTier, rebased bool, m *session.SessionMetrics) bool {
	return tier == session.TierHook || rebased ||
		(m != nil && (m.TranscriptPermissionResolvedThisPass || m.UserTurnBeganThisPass))
}

// admitTransition is the #1366 grace-timer gate: the single place that decides
// whether this pass's classified state change is published or held back.
//
// It replaces a bare `newState != state.State`, and it is called on every pass
// rather than only on the passes that produce a change — session.StateDwell
// learns that a proposal was reversed by being told the classifier now agrees
// with the current state, and never learns it otherwise.
//
// It returns the dwell's whole decision rather than a bool, so the decision
// trace (#2222) can tell a held pass from one with nothing to publish; the
// caller publishes on Admitted.
//
// Four classes of change skip the dwell outright. All are cases where
// delaying publication could only lose information, never smooth it.
//
// FIRST: a HOOK-TIER VERDICT. The dwell exists to absorb a lower-tier guess
// being corrected; a TierHook verdict IS the correction, delivered out of band
// by the agent itself, and nothing below it is allowed to retire it anyway. The
// edge that makes this concrete is compact_in_progress — a TierHook rule that
// decides *working* (state_classifier.go). A manual /compact issued while the
// session reads waiting would otherwise serve the full dwell plus a ticker
// interval, directly contradicting that hook handler's own reason for existing:
// "there is no transcript flush coming during the compaction window". Note this
// does NOT subsume the two bypasses below — after a ceiling expiry, and after
// the collapsed-waiting synthesizer re-bases, the deciding rule is
// transcript_activity, at TierTranscript.
// TestClassify_AHookTierVerdictIsNotDebounced.
//
// SECOND: THIS PASS RE-BASED WHAT THE CLASSIFIER READ (the `rebased` argument),
// which is true in either of two ways:
//
//   - A HOLD CEILING FIRED this pass (#1360). An expiry is not a flap and
//     cannot become one: the hold is deleted, nothing re-asserts it, and the
//     ceiling only fires after hours of wall clock. Debouncing it would at
//     best delay the unpinning by a dwell, and at worst lose it entirely — the
//     hold that kept SignalHolds.HasAny true is the very thing that just went
//     away, so refreshStaleSessions' held-session arm stops selecting this
//     session on the same pass that starts the dwell. That is a real hole and
//     it is closed twice over, here and by the Pending arm in
//     refreshStaleSessions, because #1360 exists precisely to guarantee a
//     pinned session eventually unpins and a grace timer must not be able to
//     take that back. TestClassify_CeilingExpiryIsNotSwallowedByTheDwell.
//   - A SYNTHESIZER RE-BASED the current state this pass. In practice that is
//     synthesizeCollapsedWaitingIfNeeded and only it: the collapsed-turn-
//     boundary synthesizer fires from working and re-bases back to working, so
//     it can never make this condition true. The collapsed-waiting synthesizer
//     authors a *pair* of transitions to reconstruct an edge the daemon
//     observed collapsed into one pass — a synthetic working→waiting, then the
//     classifier's verdict from that new base, which for a just-closed
//     user-blocking tool is ordinarily working. That second half is the
//     debounced edge, and holding it back would strand the session in a
//     synthetic waiting the same pass already knows has ended: inventing a
//     stall rather than suppressing a flap.
//     TestClassify_ASynthesizedWaitingIsNotLeftStranded.
//
// THIRD: THIS PASS'S TRANSCRIPT RESOLVED A PROMPT THAT WAS OPEN, by naming it
// (SessionMetrics.TranscriptPermissionResolvedThisPass, #2205; the tailer
// field's doc lists what sets it). The dwell waits for a slower signal to
// correct a guess; here the transcript itself ended the wait, and only a new
// row opens another. A drain at a user prompt is the user typing instead of
// answering, so working is right; a turn_end drain decides ready
// (TestClassifyState_KiroIDE_TurnEndClosesApproval), which is not dwelled
// anyway. A verdict that the session is still waiting — another prompt open,
// a hook hold up — is unaffected, because the classifier decides waiting and
// there is no exit to publish
// (TestClassify_AnAnsweredPromptStillYieldsToAHookHold). The live case it
// fixes is TestSessionDetector_KiroIDE_AnsweredApprovalLeavesWaitingAtOnce.
//
// FOURTH: THIS PASS READ A NEW USER MESSAGE (UserTurnBeganThisPass, #2233). The
// user has just acted on the session, so the advertisement that it needs a
// human has been answered, and a reply shorter than the dwell would otherwise
// never show working. As in the third class, a prompt that is still open keeps
// its waiting verdict, so there is no exit to publish
// (TestClassify_ANewUserMessageStillYieldsToAHookHold).
func (d *SessionDetector) admitTransition(
	state *session.SessionState,
	newState string,
	authoritative bool,
	now time.Time,
) session.DwellDecision {
	if authoritative {
		d.dwell.DropSession(state.SessionID)
		return session.DwellDecision{Admitted: newState != state.State}
	}
	return d.dwell.Decide(state.SessionID, state.State, newState, now)
}

// forceReadyToWorkingIfActive bounces a ready session straight to working
// when its freshly refreshed metrics show activity, so ClassifyState can
// then detect a genuine working→ready transition on this same pass, and so
// the background-liveness probe (see processActivityLocked's call site)
// evaluates against this pass's effective state rather than the prior
// pass's stale `ready`.
//
// Requires either real transcript growth this pass or a hook-synthetic event
// (ev.Synthetic — dispatchHookActivity's PreToolUse/PermissionRequest/
// PreCompact injection, which legitimately precedes the transcript flush).
// Without this guard, an fswatcher pass that fires on a content-less
// transcript touch — e.g. mistral-vibe writing no new bytes while handling a
// synchronous slash command — would force-bounce on the stale LastEventType
// left over from the session's prior turn_done (issue #905).
func (d *SessionDetector) forceReadyToWorkingIfActive(state *session.SessionState, ev agent.Event, transcriptGrew bool) {
	if state.State != session.StateReady || state.Metrics == nil || state.Metrics.LastEventType == "" {
		return
	}
	if !transcriptGrew && !ev.Synthetic {
		return
	}
	// The Notification/idle_prompt hook (#1173) dispatches a synthetic activity
	// on an already-ready session. Skip the bounce while that signal is
	// pending: the intent is that the synthetic event must not force
	// ready→working here (and then reclassify back), which would record a
	// spurious working blip on a session the hook says nothing new about
	// (#2176 changed the purpose from "correct ready→waiting"; the skip itself
	// is unchanged). ClassifyState still routes on its own — to waiting via the
	// idle_prompt rule when the turn reads waiting, to ready otherwise, or to
	// working via transcript_activity should real activity have arrived in the
	// same pass (the SignalIdlePrompt policy goes stale when IsAgentDone flips).
	// Run by hand while writing #2176 (not a committed fixture): deleting this
	// skip turned TestSessionDetector_IdlePromptHook_KeepsFinishedStatementTurnReady
	// red, with ready → working → ready recorded.
	if d.hasPendingIdlePrompt(state.SessionID) {
		return
	}
	// The tail of a turn a hook already ended — the store's or transcript's own
	// record of that turn end, read after the hook — is not new activity, and
	// forcing it would record a ready → working → ready bounce (#2109). See
	// IsHookTurnTail for the four conditions.
	if IsHookTurnTail(d.hookTurnEnd(state.SessionID), ev.Synthetic, state.Metrics) {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID, HookTurnTailReason)
		return
	}
	d.forgetHookTurnEnd(state.SessionID)
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, ForceReadyToWorkingReason)
	d.recordBypass("force-ready", lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, PrevState: session.StateReady, NewState: session.StateWorking, Reason: ForceReadyToWorkingReason})
	state.State = session.StateWorking
}

// hasPendingIdlePrompt reports whether an idle_prompt hook signal is being held
// for the session (#1173). Read by forceReadyToWorkingIfActive to skip the
// ready→working bounce on the hook's synthetic reclassify.
func (d *SessionDetector) hasPendingIdlePrompt(sessionID string) bool {
	return d.signals.Held(sessionID, session.SignalIdlePrompt)
}

// holdParentForActiveChildren fast-forwards a parent's own transition when
// it would otherwise land on ready, or on a turn-done "waiting"
// (question/cue), while a child subagent is still working or waiting, per
// holdIfChildrenActive/hasActiveChildren — mirroring the ready case so the
// dashboard doesn't read "nothing happening" while a subagent runs (issue
// #897). Before holding, it fast-forwards any "orphaned" children —
// subagents whose own tail has no open tool calls but whose transcript ends
// with `stop_reason: null` (Claude Code never writes end_turn for in-process
// subagents) — via holdIfChildrenActive, so a merely stale child doesn't
// hold the parent forever. Returns the (possibly overridden) newState/reason
// and whether the hold fired, so the caller can skip the same-pass
// collapsed-waiting synthesis: that path would otherwise reclassify from
// waiting and undo the hold.
func (d *SessionDetector) holdParentForActiveChildren(state *session.SessionState, ev agent.Event, newState, reason string) (string, string, bool) {
	if state.ParentSessionID != "" {
		return newState, reason, false
	}
	// The waiting case only counts as turn-done (question/cue), not a
	// permission prompt: IsAgentDone gates it, and an open tool call
	// (permission prompt) makes IsAgentDone return false.
	turnDoneWaiting := newState == session.StateWaiting && state.Metrics != nil && state.Metrics.IsAgentDone()
	if newState != session.StateReady && !turnDoneWaiting {
		return newState, reason, false
	}
	if !d.holdIfChildrenActive(state.SessionID, state.Metrics) {
		return newState, reason, false
	}
	logMsg := "holding parent working — active children still running"
	if turnDoneWaiting {
		logMsg = "holding parent working — active children still running (turn ended in waiting cue)"
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, logMsg)
	return session.StateWorking, "", true
}

// classifierCandidate carries the classifier's candidate next state/reason
// plus whether holdParentForActiveChildren already overrode it — keeping
// the synthesizeCollapsed*IfNeeded functions' parameter lists small
// (go:S107) instead of threading each field through individually. Shared by
// synthesizeCollapsedTurnBoundaryIfNeeded and synthesizeCollapsedWaitingIfNeeded.
type classifierCandidate struct {
	NewState          string
	Reason            string
	ParentHeldWorking bool
}

// synthesizeCollapsedTurnBoundaryIfNeeded emits a synthetic
// working→ready→working pair when the tailer's batch scan coalesces a
// genuinely distinct queued turn boundary — e.g. mistral-vibe's in-memory
// message queue, which drains a follow-up prompt synchronously the instant
// the prior turn's agent_running() clears, leaving no observable ready gap
// between the two turns (issue #988). Without this, the debounce/batch scan
// folds both turns' activity into a single working→ready span and the
// queued turn's own start is never observed. Skipped when
// holdParentForActiveChildren already rewrote newState: that parent has
// active children and must stay working, so briefly recording it as ready
// (even synthetically) would misrepresent the hold. Mirrors
// synthesizeCollapsedWaitingIfNeeded's same-pass-collapse shape (issue
// #150) but for a turn_done boundary instead of a user-blocking tool.
func (d *SessionDetector) synthesizeCollapsedTurnBoundaryIfNeeded(state *session.SessionState, ev agent.Event, candidate classifierCandidate) (string, string) {
	newState, reason := candidate.NewState, candidate.Reason
	if candidate.ParentHeldWorking || !ShouldSynthesizeCollapsedTurnBoundary(state.State, state.Metrics) {
		return newState, reason
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, SyntheticTurnSettleReason)
	d.recordBypass("synth-turn-boundary", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: ev.SessionID,
		PrevState: session.StateWorking,
		NewState:  session.StateReady,
		Reason:    SyntheticTurnSettleReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	d.recordBypass("synth-turn-boundary", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: ev.SessionID,
		PrevState: session.StateReady,
		NewState:  session.StateWorking,
		Reason:    SyntheticQueuedTurnStartReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	state.State = session.StateWorking
	return newState, reason
}

// synthesizeCollapsedWaitingIfNeeded emits a synthetic working→waiting
// transition when fswatcher coalesces a user-blocking tool_use
// (AskUserQuestion / ExitPlanMode) with its tool_result into a single pass —
// HasOpenToolCall is already false by the time the classifier runs, so the
// brief waiting episode would otherwise never be observed (issue #150). It
// then reclassifies from waiting so the caller's next transition carries the
// correct "while waiting" phrasing. Skipped when
// holdParentForActiveChildren already rewrote newState: that parent has
// active children and must stay working, and reclassifying from waiting
// would let the user_interrupt rule fire and transition it to ready despite children still
// running — undoing the hold.
func (d *SessionDetector) synthesizeCollapsedWaitingIfNeeded(state *session.SessionState, ev agent.Event, candidate classifierCandidate) (string, string) {
	newState, reason := candidate.NewState, candidate.Reason
	if candidate.ParentHeldWorking || !ShouldSynthesizeCollapsedWaiting(state.State, newState, state.Metrics) {
		return newState, reason
	}
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, SyntheticWaitingReason)
	d.recordBypass("synth-collapsed-waiting", lifecycle.Event{
		Kind:      lifecycle.KindStateTransition,
		SessionID: ev.SessionID,
		PrevState: session.StateWorking,
		NewState:  session.StateWaiting,
		Reason:    SyntheticWaitingReason,
		Inputs:    classifierInputs(state.Metrics),
	})
	state.State = session.StateWaiting
	return ClassifyState(state.State, state.Metrics)
}

// stateTransitionUpdate carries a state transition already determined to
// differ from state.State, plus the timestamp to stamp it with — keeping
// applyStateTransition's parameter list small (go:S107) instead of
// threading each field through individually.
type stateTransitionUpdate struct {
	NewState string
	Reason   string
	Now      int64
	// Verdict is the classifier result this transition came from, carried
	// only so its provenance (deciding rule + tier) reaches the recorded
	// lifecycle event. Zero when the transition was synthesized rather than
	// classified, which records no tier — see withProvenance.
	Verdict StateVerdict
}

// applyStateTransition records and applies a state transition already
// determined to differ from state.State, plus the per-target-state side
// effects: waiting stamps WaitingStartTime, working clears it, and ready
// captures the yield verdict for the revert-correlation sweep (#373).
func (d *SessionDetector) applyStateTransition(state *session.SessionState, ev agent.Event, update stateTransitionUpdate) {
	newState, reason, now := update.NewState, update.Reason, update.Now
	if reason != "" {
		d.log.LogInfo(logComponentSessionDetector, ev.SessionID, reason)
	}
	d.record(lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, PrevState: state.State, NewState: newState, Reason: reason, Inputs: withProvenance(classifierInputs(state.Metrics), update.Verdict)})
	state.State = newState
	state.UpdatedAt = now
	// A hook-decided ready leaves a marker; every other transition drops it.
	d.noteHookTurnEnd(state.SessionID, HookTurnEndOf(newState, update.Verdict, state.Metrics))

	// Autonomy spans (#1905) open and close on this same edge, and read the
	// state BEFORE the per-target-state switch below rewrites it — see
	// applyAutonomySpanTransition. Deliberately not folded into that switch:
	// its `default` arm carries meaning (any state that is not working or
	// ready ends a span under its own name), while the switch below is an
	// exhaustive per-state audit with nothing to say about the states it does
	// not name.
	d.applyAutonomySpanTransition(state, newState, now)

	switch newState {
	case session.StateWaiting:
		state.WaitingStartTime = &now
	case session.StateWorking:
		state.WaitingStartTime = nil
	case session.StateReady:
		// Stamp HEAD + yield verdict on the turn-done → ready edge so the
		// yield sweep can correlate reverts back to it (#373).
		d.enricher.CaptureYieldOnReady(state)
	case session.StateError:
		// #1798, audited deliberately rather than left to the zero case:
		//
		//   - WaitingStartTime is NOT set. It measures how long a human has
		//     been kept waiting on a prompt, and drives the waiting-duration
		//     display; an errored session is not blocked on the user, so
		//     starting that clock would report a fabricated wait.
		//   - WaitingStartTime is NOT cleared either. error is reachable from
		//     waiting (a session blocked on a prompt whose next call fails),
		//     and the settled clearing rule sends it back through working or
		//     ready — both of which own the field above. Clearing it here
		//     would lose a real, still-running wait on a round trip the user
		//     never participated in.
		//   - CaptureYieldOnReady is NOT called. The yield verdict answers
		//     "did this session's work survive in the repo", which is a
		//     question about a FINISHED session; a failed turn has not
		//     finished, and the next successful one will reach ready and
		//     stamp it then. Stamping here would also record a HEAD for a
		//     turn that produced nothing.
	}
}

// cleanupFinishedParent deletes all child sessions of a parent that just
// reached ready, then refreshes and re-persists/re-broadcasts the subagent
// summary so the turn's final parent message has the cleared badge AND the
// repo copy is clean — hook-path transitions re-broadcast the persisted
// summary as-is (#593). Gated on the summary actually changing so the common
// no-children case adds no push traffic.
func (d *SessionDetector) cleanupFinishedParent(state *session.SessionState) {
	prevSummary := state.Subagents
	d.pidMgr.cleanupChildren(state.SessionID)
	d.refreshSubagentSummary(state)
	if state.Subagents.Equal(prevSummary) {
		return
	}
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to persist cleared subagent summary: %v", err))
	}
	d.broadcast(outbound.PushTypeUpdated, state)
}

// applyBackgroundLiveness sets HasLiveBackgroundProcess on the session's
// metrics from the last-known liveness of its background processes — three
// kinds as of #1982: Claude Code's Bash run_in_background launches (probed
// via lsof on their output files), Gemini CLI's backgrounded shell commands
// (probed by signalling their reported PID, issue #661), and Claude Code's
// Monitor tasks, which report neither an output file nor a PID and so are
// asserted alive directly from BackgroundProcessClockBound instead of probed
// — and, for the first two, kicks off an off-loop refresh of that knowledge.
// When true, IsAgentDone returns false and the classifier holds the session
// `working` past end_turn until the process/task ends.
//
// Two deliberate choices (issue #445 review), both still true of the
// Monitor path added by #1982:
//   - Gated on state == working. The feature only ever needs to PREVENT a
//     working→ready transition; it must never RESURRECT a session the user
//     already cancelled (ESC → ready) just because a detached process is still
//     alive. Non-working sessions clear their cache and the flag.
//   - The probe runs in a goroutine, not inline, so a slow filesystem (lsof)
//     can't stall the single event-loop goroutine (and thus every other
//     session). processActivity uses the last-known value — optimistically
//     "alive" on first sight so a not-yet-probed process is never prematurely
//     declared dead — and a completed probe whose verdict changed nudges the
//     event loop (via debouncedEvents) to re-classify promptly. A clock-bound
//     Monitor entry needs none of this: its liveness is already known
//     synchronously, with no filesystem or process call involved.
func (d *SessionDetector) applyBackgroundLiveness(state *session.SessionState) {
	sid := state.SessionID
	m := state.Metrics

	if m == nil || state.State != session.StateWorking || m.BackgroundProcessCount == 0 {
		d.clearBackgroundTracking(sid, m)
		return
	}

	// A clock-bound entry (Claude Code's Monitor task, issue #1982) needs no
	// probe: computeBackgroundProcessMetrics already purges it the pass its
	// deadline passes, so surviving into this function means it is alive by
	// definition — the deadline check IS the liveness answer. Both reads
	// below are independent, side-effect-free field lookups; neither must
	// precede the other.
	clockAlive := m.BackgroundProcessClockBound
	hasProbe := d.hasBackgroundProbe(m)

	if !hasProbe && !clockAlive {
		// No output path, no PID, and no live clock-bound entry either —
		// nothing here can hold the session working.
		d.clearBackgroundTracking(sid, m)
		return
	}

	if !hasProbe {
		// Every open entry is clock-bound (the common Monitor-only case).
		// Routing it through beginBackgroundProbe/runBackgroundLivenessProbe
		// would be worse than a no-op: probeBackgroundLiveness treats an empty
		// outputs/pids list as a CONCLUSIVE "nothing to probe" (not unknown),
		// which reads as dead and would purge the very entry this branch
		// exists to hold. Assert liveness directly instead, and drop any
		// stale probe-cache verdict so a probe that reappears later (the
		// session regains an output/PID entry) starts fresh rather than
		// resuming a stale answer from before this session went clock-bound.
		d.clearBackgroundProbeCache(sid)
		m.HasLiveBackgroundProcess = true
		return
	}

	// The session carries a probeable (output/PID) entry, possibly alongside
	// a clock-bound one. A clock-bound entry can only ADD to the aggregate
	// liveness verdict, never remove from it — even a dead probe verdict for
	// the OTHER entry must not flip HasLiveBackgroundProcess false while a
	// Monitor task is still within its own deadline.
	alive, startProbe := d.beginBackgroundProbe(sid)
	m.HasLiveBackgroundProcess = alive || clockAlive
	if !startProbe {
		return
	}

	outputs := append([]string(nil), m.BackgroundProcessOutputs...) // copy: goroutine must not alias state
	pids := append([]string(nil), m.BackgroundProcessPIDs...)
	go d.runBackgroundLivenessProbe(sid, state.TranscriptPath, outputs, pids)
}

// hasBackgroundProbe reports whether m has a background process AND the
// matching liveness probe to check it: output files (Claude Code, via lsof)
// or PIDs (Gemini CLI, via kill -0). A session with neither has no detached
// process to hold it `working`. Only called once m's non-nilness is
// established by the caller's short-circuiting guard.
func (d *SessionDetector) hasBackgroundProbe(m *session.SessionMetrics) bool {
	hasOutputProbe := len(m.BackgroundProcessOutputs) > 0 && d.bgLiveProbe != nil
	hasPIDProbe := len(m.BackgroundProcessPIDs) > 0 && d.bgPIDProbe != nil
	return hasOutputProbe || hasPIDProbe
}

// clearBackgroundTracking drops sid's liveness/in-flight-probe bookkeeping
// and clears its HasLiveBackgroundProcess flag — the session no longer has a
// background process worth tracking (it finished, left working, or lost its
// last probeable process).
func (d *SessionDetector) clearBackgroundTracking(sid string, m *session.SessionMetrics) {
	d.clearBackgroundProbeCache(sid)
	if m != nil {
		m.HasLiveBackgroundProcess = false
	}
}

// clearBackgroundProbeCache drops sid's liveness/in-flight-probe bookkeeping
// without touching m.HasLiveBackgroundProcess — the half of
// clearBackgroundTracking a caller that is about to assert liveness by some
// OTHER means (applyBackgroundLiveness's clock-bound branch, issue #1982)
// still needs: a stale cached probe verdict must not resurface once the
// session regains a probeable entry later.
func (d *SessionDetector) clearBackgroundProbeCache(sid string) {
	d.bgMu.Lock()
	delete(d.bgLive, sid)
	delete(d.bgProbing, sid)
	delete(d.bgInconclusive, sid)
	d.bgMu.Unlock()
}

// maxInconclusiveBackgroundProbes bounds how many consecutive inconclusive
// verdicts may hold a session's previous liveness answer before the dead
// verdict is accepted anyway.
//
// Holding is right for a transient slow lsof, but "timed out" is not proof of
// transience: a permanently large process table, or a hung network mount that
// lsof blocks on, makes every probe time out forever. Unbounded holding would
// then pin the session `working` for the daemon's lifetime and — because the
// purge is skipped too — leave the ledger entry to replay the same loop after
// a restart. That is exactly the failure the pre-#1299 "always believe the
// silence" behavior avoided, so the bound preserves it as the floor: at the
// ~5s re-probe cadence this holds for roughly half a minute, then degrades to
// the old semantics.
const maxInconclusiveBackgroundProbes = 5

// noteInconclusiveProbe records another consecutive inconclusive verdict for
// sid and reports whether the previous verdict should still be held.
func (d *SessionDetector) noteInconclusiveProbe(sid string, outputs int) bool {
	d.bgMu.Lock()
	n := d.bgInconclusive[sid] + 1
	d.bgInconclusive[sid] = n
	d.bgMu.Unlock()

	hold := n <= maxInconclusiveBackgroundProbes
	if d.log == nil {
		return hold
	}
	// Edge-triggered: the first hold and the give-up, not every cycle — a
	// chronically slow lsof would otherwise emit a line per probe forever.
	switch {
	case n == 1:
		d.log.LogInfo(logComponentSessionDetector, sid, fmt.Sprintf(
			"background liveness probe inconclusive for %d output path(s); holding the previous verdict rather than purging", outputs))
	case !hold && n == maxInconclusiveBackgroundProbes+1:
		d.log.LogError(logComponentSessionDetector, sid, fmt.Sprintf(
			"background liveness probe inconclusive %d times running; accepting the dead verdict for %d output path(s) — a live background process may be purged", n, outputs))
	}
	return hold
}

// commitBackgroundVerdict records the probe outcome for sid and releases the
// in-flight slot, reporting whether the verdict changed (or is the first one)
// and therefore warrants nudging the event loop. When hold is set the previous
// answer is kept instead of the probe's, because the probe didn't find out.
func (d *SessionDetector) commitBackgroundVerdict(sid string, live, hold bool) (changed bool) {
	d.bgMu.Lock()
	defer d.bgMu.Unlock()

	prev, had := d.bgLive[sid]
	if hold {
		// Optimistically alive on first sight, matching beginBackgroundProbe's
		// never-declare-an-unprobed-process-dead rule (#445).
		live = true
		if had {
			live = prev
		}
	}
	d.bgLive[sid] = live
	d.bgProbing[sid] = false
	return !had || prev != live
}

// clearInconclusiveProbes resets sid's run of inconclusive verdicts once a
// probe has actually answered.
func (d *SessionDetector) clearInconclusiveProbes(sid string) {
	d.bgMu.Lock()
	delete(d.bgInconclusive, sid)
	d.bgMu.Unlock()
}

// beginBackgroundProbe reads the last-known liveness verdict for sid
// (optimistically alive on first sight, issue #445, so a not-yet-probed
// process is never prematurely declared dead) and claims the per-session
// in-flight probe slot if none is already running.
func (d *SessionDetector) beginBackgroundProbe(sid string) (alive, startProbe bool) {
	d.bgMu.Lock()
	defer d.bgMu.Unlock()

	known, seen := d.bgLive[sid]
	alive = true
	if seen {
		alive = known
	}
	startProbe = !d.bgProbing[sid]
	if startProbe {
		d.bgProbing[sid] = true
	}
	return alive, startProbe
}

// runBackgroundLivenessProbe shells out (lsof / kill -0) off the event-loop
// goroutine to answer whether any of sid's background processes are still
// alive — a session can carry both a Claude-Code output-file process and a
// Gemini PID process, and stays held while EITHER is alive — purges any
// that probed dead, and nudges the event loop to re-classify when the
// verdict changed (issues #649, #661). Must not alias state: outputs/pids
// are copies taken by the caller before this runs on its own goroutine.
func (d *SessionDetector) runBackgroundLivenessProbe(sid, transcriptPath string, outputs, pids []string) {
	probed := d.probeBackgroundLiveness(transcriptPath, outputs, pids)
	hold := d.holdOnInconclusiveProbe(sid, probed)

	// A held pass must purge nothing: the purge is durable (issue #1299), so
	// presenting the outputs as still-live is what suppresses it. PIDs are
	// unaffected — that probe has no inconclusive state to hold on.
	toPurge := probed
	toPurge.LiveOut = toPurge.LiveOut || hold
	d.purgeDeadBackgroundProcesses(toPurge)

	if d.commitBackgroundVerdict(sid, probed.alive(), hold) {
		d.nudgeReclassify(sid, transcriptPath)
	}
}

// probeBackgroundLiveness runs both liveness probes for one pass. Each kind is
// skipped when the session carries none of it (or its seam is unwired), and a
// skipped output probe is a conclusive "nothing here to keep the session
// alive", not an unknown — only a probe that actually ran can be inconclusive.
func (d *SessionDetector) probeBackgroundLiveness(transcriptPath string, outputs, pids []string) backgroundProbeResult {
	r := backgroundProbeResult{
		TranscriptPath: transcriptPath,
		Outputs:        outputs,
		PIDs:           pids,
		Conclusive:     true,
	}
	if len(outputs) > 0 && d.bgLiveProbe != nil {
		r.LiveOut, r.Conclusive = d.bgLiveProbe(outputs)
	}
	if len(pids) > 0 && d.bgPIDProbe != nil {
		r.LivePID = d.bgPIDProbe(pids)
	}
	return r
}

// holdOnInconclusiveProbe reports whether this pass's verdict must be withheld
// because the output probe never found out.
//
// An inconclusive output probe is not evidence of death, and the purge it would
// otherwise trigger is durable (issue #1299) — so the caller skips it and keeps
// whatever the last real verdict was. The guard tests the pass's overall
// liveness, not just the PID half, so a probe that reports (alive,
// inconclusive) is believed rather than discarded in favour of a stale cache;
// anyLiveOutputWriter never returns that pair today, but the backgroundProbe
// seam permits it.
func (d *SessionDetector) holdOnInconclusiveProbe(sid string, probed backgroundProbeResult) bool {
	if probed.Conclusive || probed.alive() {
		d.clearInconclusiveProbes(sid)
		return false
	}
	return d.noteInconclusiveProbe(sid, len(probed.Outputs))
}

// nudgeReclassify asks the event loop to re-classify sid now rather than
// waiting for the next refresh tick — used on a changed (or first) verdict. The
// send mirrors the debounce-timer path (a single event-loop goroutine owns
// processActivity); it drops if the buffer is full, because the 5s refresh is
// the backstop.
func (d *SessionDetector) nudgeReclassify(sid, transcriptPath string) {
	select {
	case d.debouncedEvents <- agent.Event{Type: agent.EventActivity, SessionID: sid, TranscriptPath: transcriptPath}:
	default:
	}
}

// backgroundProbeResult carries one runBackgroundLivenessProbe pass's probed
// outputs/PIDs and their liveness verdicts — keeping
// purgeDeadBackgroundProcesses's parameter list small (go:S107) instead of
// threading each field through individually.
//
// Conclusive is the output probe's "did I find out?" bit (see backgroundProbe),
// not a second liveness bit: false means the probe timed out, which must never
// be read as death.
type backgroundProbeResult struct {
	TranscriptPath string
	Outputs        []string
	PIDs           []string
	LiveOut        bool
	LivePID        bool
	Conclusive     bool
}

// alive reports whether EITHER kind of background process is still running — a
// session is held `working` while any one of them is (issue #661).
func (r backgroundProbeResult) alive() bool { return r.LiveOut || r.LivePID }

// purgeDeadBackgroundProcesses drops probed-dead outputs/PIDs from the
// tailer's open set and the metrics ledger. A dead process died without a
// transcript-observable termination (e.g. it exited with its parent shell),
// so the ledger entry would otherwise resurrect it as a phantom open process
// on every daemon restart, re-running this probe forever. Scoped to this
// probe's snapshot — a process spawned since must survive and be judged by
// its own probe. Outputs and PIDs are purged independently so a still-live
// one of either kind is kept. See issues #649, #661.
func (d *SessionDetector) purgeDeadBackgroundProcesses(result backgroundProbeResult) {
	if d.metrics == nil {
		return
	}
	transcriptPath, outputs, pids := result.TranscriptPath, result.Outputs, result.PIDs
	if !result.LiveOut && len(outputs) > 0 {
		d.metrics.PurgeDeadBackgroundProcs(transcriptPath, outputs)
	}
	if !result.LivePID && len(pids) > 0 {
		d.metrics.PurgeDeadBackgroundPIDs(transcriptPath, pids)
	}
}

// armStalledEditTool is the producer for the SignalOpenToolStalled hold (#488,
// #1319): it records that a permission-gated file-edit tool
// (Edit/Write/MultiEdit/NotebookEdit) is open, so the policy row can decide —
// stalledEditToolThreshold later — that the agent is blocked on a permission
// prompt the PermissionRequest hook never delivered.
//
// The whole rule beyond "is a tool open right now" lives in the policy row: the
// threshold, the deference to PermissionPending, and dropping the hold when the
// tool closes. This function only observes.
//
// This runs on every classify pass and re-observes the same lingering tool each
// time, so it must arm once: see SignalHolds.HoldIfAbsent for why Hold would be
// wrong here. Measuring from first observation is also why a fresh tool_use
// write is never flagged on the spot — only a later refreshStaleSessions
// re-evaluation of a lingering open tool is, which lets a held prompt flip
// without any new transcript write.
//
// A pass with no metrics arms nothing and releases nothing: Overlay returns
// early on nil metrics, so any existing hold is simply reconsidered on the next
// pass that has some.
func (d *SessionDetector) armStalledEditTool(state *session.SessionState, now time.Time) {
	if state.Metrics == nil || !state.Metrics.HasOpenEditPermissionTool() {
		return
	}
	d.signals.HoldIfAbsent(state.SessionID, session.SignalOpenToolStalled, session.SignalPayload{}, now)
}

// reclassifyFromTranscript re-reads one session's transcript and re-runs the
// classify pipeline, subject to the three preconditions every ticker-driven
// re-read shares. It is the body of both refreshStaleSessions branches, kept
// in one place so those preconditions cannot drift apart — the consent gate
// especially, since a branch that forgot it would silently keep reading a
// revoked adapter and nothing else in the system would object.
//
//   - the interval: a session updated moments ago has nothing new to say, and
//     re-reading it every tick is pure cost;
//   - a transcript to read at all;
//   - consent (#570): this path re-reads independently of the gated watcher
//     pipeline, so after a revoke, persisted sessions would otherwise keep
//     being re-read and re-broadcast every tick — "existing sessions stop
//     updating" must hold.
//
// See refreshStaleSessions' non-working branch for why an idle session is ever
// put through this.
func (d *SessionDetector) reclassifyFromTranscript(state *session.SessionState, now time.Time) {
	// Direction-safe on purpose, and the cost is known and accepted.
	//
	// UpdatedAt is written by this detector through the same nowFn clock, so
	// elapsed is normally non-negative. It can still go negative in
	// production: a session persisted by an earlier daemon run carries a stamp
	// this process's clock need not be ahead of, and a backwards NTP step does
	// the same to live ones. A bare `elapsed < interval` treats that as "just
	// updated" and short-circuits EVERY tick for as long as the skew lasts —
	// so the session's #1360 ceiling can never fire and its #1366 dwell can
	// never resolve, which is precisely the permanently-pinned failure both
	// mechanisms exist to prevent, arriving silently.
	//
	// The accepted cost of the `>= 0` clause is the mirror image: a
	// future-stamped session is re-read once per tick until the clock catches
	// up, and nothing on a no-op pass rewrites the stamp to end that early.
	// Correctness wins — a pinned session is unbounded and invisible, extra
	// stats are bounded and cheap — but the asymmetry is real and a dirty-check
	// in finalizeActivityPass would remove it.
	//
	// The rule: when the two stamps cannot be reconciled, degrade toward doing
	// MORE work, never less.
	if elapsed := now.Sub(time.Unix(state.UpdatedAt, 0)); elapsed >= 0 && elapsed < staleWorkingRefreshInterval {
		return
	}
	if state.TranscriptPath == "" {
		return
	}
	if !d.observeAllowed(state.Adapter) {
		return
	}
	d.processActivityWithoutIdentity(agent.Event{
		Type:           agent.EventActivity,
		SessionID:      state.SessionID,
		TranscriptPath: state.TranscriptPath,
	}, passOrigin{kind: lifecycle.PassRefreshTick})
}

// checkHookLiveness drives the per-adapter hook-liveness watchdog and acts on
// its verdict (#1368).
//
// # Why a demotion must also release the channel's holds
//
// This is the question the issue asks, and the answer is yes: the holds ARE the
// tier being lowered, so a demotion that left them standing would demote
// nothing — the session stays pinned at waiting by the very channel just
// declared dead, and the only observable change is a row in a diagnostics
// bundle. The rest of the argument — why the evidence already collected covers
// those holds, and why releasing one cannot invent a state — lives on
// SignalHolds.ReleaseTier, next to the mechanism, and is deliberately not
// restated here.
//
// What is only true at this altitude: #1360's 12-hour ceilings already drop
// these holds, so this changes WHEN, not WHETHER, and that is the whole value.
// Five turns is minutes; twelve hours is a working day of a session stuck at
// the wrong state. The ceiling remains the backstop for the case the watchdog
// cannot see — an adapter that produces no further turns at all, where there is
// no evidence to convict on. Two mechanisms, different evidence, deliberately
// not merged.
func (d *SessionDetector) checkHookLiveness(state *session.SessionState, at time.Time) int {
	// d.signals is guarded for the reason forgetSessionScopedState states: it
	// is not nil-safe, and struct-literal test detectors reach these paths
	// without one.
	if d.hookLiveness == nil || state == nil || d.signals == nil {
		return 0
	}

	change := d.hookLiveness.OnActivity(state)
	switch change.Transition {
	case HookLivenessSilent:
		d.log.LogError(logComponentSessionDetector, state.SessionID, fmt.Sprintf(
			"hook channel for %s looks dead: %d completed turns with zero hook requests received, "+
				"while its hook consent is granted and its install reported success (%d hook requests seen in total "+
				"this process). Treating %s as %v tier until a hook arrives; any hook-tier holds it placed are being "+
				"released. If the entries have since been removed from the agent's config this reports the same way — "+
				"check them before assuming the receiver is at fault.",
			change.Adapter, change.SilentTurns, change.Receipts, change.Adapter, session.TierTranscript))
		d.record(lifecycle.Event{
			Kind:          lifecycle.KindHookChannelSilent,
			Timestamp:     at,
			SessionID:     state.SessionID,
			Adapter:       change.Adapter,
			SignalTier:    session.TierTranscript.String(),
			SilentTurns:   change.SilentTurns,
			TurnThreshold: change.Threshold,
			HookReceipts:  change.Receipts,
		})
	case HookLivenessRecovered:
		d.log.LogInfo(logComponentSessionDetector, state.SessionID, fmt.Sprintf(
			"hook channel for %s is delivering again after being treated as dead; hook-tier signals are authoritative "+
				"for it once more", change.Adapter))
		d.record(lifecycle.Event{
			Kind:          lifecycle.KindHookChannelRecovered,
			Timestamp:     at,
			SessionID:     state.SessionID,
			Adapter:       change.Adapter,
			SignalTier:    session.TierHook.String(),
			TurnThreshold: change.Threshold,
			HookReceipts:  change.Receipts,
		})
	case HookLivenessUnchanged:
		// The common case, and the silent one.
	}

	if !change.Silent {
		return 0
	}
	// Swept every pass while the adapter is silent, not once at the moment of
	// demotion. A hold placed just before the verdict, or a session that only
	// becomes active afterwards, would otherwise stay pinned — and ReleaseTier
	// is a no-op on a session holding nothing, so the repetition is free.
	released := d.signals.ReleaseTier(state.SessionID, session.TierHook, at)
	d.reportSilentChannelReleases(state, released, at)
	return len(released)
}

// reportSilentChannelReleases logs and records the hook-tier holds dropped
// because their channel was declared silent (#1368).
//
// Split from reportHoldExpiries rather than folded into it: the two describe
// different failures — one hold outliving its ceiling versus one channel
// outliving its usefulness — and a reader who cannot tell them apart from the
// recorded trace cannot tell which of the two fixes applies.
func (d *SessionDetector) reportSilentChannelReleases(state *session.SessionState, released []session.SignalRelease, at time.Time) {
	for _, r := range released {
		d.log.LogInfo(logComponentSessionDetector, state.SessionID, fmt.Sprintf(
			"released held signal %q (%v tier) after %v: the %s hook channel that placed it has stopped delivering, "+
				"so the session is no longer pinned by it",
			r.Kind, r.Tier, r.HeldFor.Round(time.Second), state.Adapter))

		d.record(lifecycle.Event{
			Kind:       lifecycle.KindHookHoldReleased,
			Timestamp:  at,
			SessionID:  state.SessionID,
			Adapter:    state.Adapter,
			SignalKind: string(r.Kind),
			SignalTier: r.Tier.String(),
			HeldForMS:  r.HeldFor.Milliseconds(),
		})
	}
}

// reportHoldExpiries surfaces the holds Overlay dropped because their
// wall-clock ceiling elapsed (#1360). It is the observability half of that
// fix, and it lives here rather than in the domain because core/domain/session
// owns no logger and may not import one — the architecture test enforces that
// direction, so the domain reports expiries as data and the caller decides
// what to do with them.
//
// A ceiling firing means a release that should have arrived never did: the
// hook fired, the PostToolUse (or the transcript's end-of-life marker) did
// not, and the session had been pinned by a signal nothing below it was
// allowed to correct. That is precisely the condition an operator cannot
// otherwise infer from a recording — before this, the only trace was a
// ClassifierInputs bit quietly reading false on some later transition, which
// is indistinguishable from the hold never having been placed.
//
// Both sinks are deliberate and neither substitutes for the other: the log
// line is what a human tailing the daemon sees live, and the lifecycle event
// is what the replay harness reads back out of a recording. Normal staleness
// releases are NOT reported — they are the expected path, and emitting them
// would bury the interesting case in one line per permission denial.
func (d *SessionDetector) reportHoldExpiries(state *session.SessionState, expiries []session.SignalExpiry, at time.Time) {
	for _, e := range expiries {
		d.log.LogInfo(logComponentSessionDetector, state.SessionID, fmt.Sprintf(
			"held signal %q (%v tier) expired after %v, past its %v ceiling — its release never arrived; "+
				"the session is no longer pinned by it",
			e.Kind, e.Tier, e.HeldFor.Round(time.Second), e.Ceiling))

		d.record(lifecycle.Event{
			Kind:       lifecycle.KindHoldExpired,
			Timestamp:  at,
			SessionID:  state.SessionID,
			Adapter:    state.Adapter,
			SignalKind: string(e.Kind),
			SignalTier: e.Tier.String(),
			HeldForMS:  e.HeldFor.Milliseconds(),
			CeilingMS:  e.Ceiling.Milliseconds(),
		})
	}
}

// refreshStaleSessions re-reads working sessions that haven't received a
// file-system watcher event recently. This catches tool calls
// (AskUserQuestion, ExitPlanMode) that were missed because the subscriber
// channel was full during concurrent bursts. It also drives
// retryIdleProjectResolution for idle sessions on the same tick — see that
// method for why idle sessions need a distinct, lighter-weight path (#1021).
func (d *SessionDetector) refreshStaleSessions() {
	sessions, err := d.repo.ListAll()
	if err != nil {
		return
	}
	now := d.nowFn()

	// Autonomy runs left open by a previous daemon that nobody rediscovered
	// are closed here, once their adoption window has passed (#1905
	// recording). Ahead of the per-session loop, because it is about sessions
	// this loop will never see: they are the ones that ended while the daemon
	// was down.
	d.settleUnadoptedAutonomySpans(now.Unix())

	for _, state := range sessions {
		// An autonomy span held open by the flicker grace (#1905) settles
		// here: this ticker is the only thing that revisits a session which
		// finished its turn and then did nothing, which is the most common way
		// a span ends.
		if d.flushExpiredAutonomySpan(state, now.Unix()) {
			if err := d.repo.Save(state); err != nil {
				d.log.LogError(logComponentAutonomySpans, state.SessionID, err.Error())
			}
		}
		switch state.State {
		case session.StateWorking:
			d.reclassifyFromTranscript(state, now)
		// #1798: StateError joins the idle arm rather than falling through to
		// no arm at all. "Idle" here means "not working", and an errored
		// session is exactly that — it is also, by construction, a session
		// that has stopped producing transcript activity, so nothing else will
		// ever bring it back for another look.
		//
		// This is load-bearing, not tidiness. shouldRevisitIdleSession is what
		// asks signals.HasAny, and a classify pass is the ONLY thing that
		// evaluates a hold's ceiling — so leaving error out of this switch
		// made sessionErrorHoldTimeout unreachable: a declared ceiling that
		// could never fire, which is worse than no ceiling because it reads
		// like a safety net in the policy table.
		case session.StateWaiting, session.StateReady, session.StateError:
			d.retryIdleProjectResolution(state, now)

			// Only when something outstanding could make a full pass decide
			// anything new — see shouldRevisitIdleSession for both reasons and
			// why the scoping is deliberate.
			if d.shouldRevisitIdleSession(state.SessionID) {
				d.reclassifyFromTranscript(state, now)
			}
		}
	}

	// The open-run journal is reconciled LAST, against the sessions as this
	// tick leaves them (#1905 recording) — so a run that just closed above is
	// already gone from the set rather than being written out as running and
	// removed a tick later. It also drops entries for sessions that are simply
	// no longer in the repo, which is what keeps the journal from accumulating
	// runs nothing will ever close.
	d.syncOpenAutonomySpans(sessions, now.Unix())
}

// shouldRevisitIdleSession reports whether the ticker has a reason to run a
// full classify pass for a session that is not working. Both disjuncts are
// liveness guarantees for a wall-clock timer that only ever advances inside
// the classify pipeline, and neither implies the other.
//
//   - A HELD SIGNAL (#1360). A ceiling is only evaluated inside
//     SignalHolds.Overlay, Overlay is only reached from the classify pipeline,
//     and both of the hook holds #1360 bounds pin the session at *waiting*
//     — the state this loop used to skip. Without this the pinned session was
//     precisely the one never revisited, so a lost release stayed lost for the
//     life of the process. (That asymmetry is also why compactHoldTimeout
//     appeared to prove the mechanism worked: it pins at working, the state
//     already being re-read. #1387 records that older defect and is pinned by
//     TestSessionDetector_StaleRefreshExpiresAnOrphanedCompactHoldOnAnIdleSession,
//     since a compact hold does reach a non-working session when
//     HandleCompactHook's working-flip dispatch is dropped while the session is
//     not already working.)
//   - A DWELL OUTSTANDING (#1366). The same argument one turn deeper: a grace
//     timer is a *delay* only if a later pass arrives to end it, and on a
//     session nothing else revisits it silently becomes a drop. The case that
//     forces it is a ceiling expiry — dropping the hold is what makes HasAny
//     false, so the first disjunct stops selecting the session on the very
//     pass that needs a follow-up. admitTransition also exempts expiries from
//     the dwell outright; this is the belt to that pair of braces, bounding
//     every dwell whatever started it.
//
// Deliberately not "every non-working session": not re-reading idle
// transcripts is long-standing behaviour with a real cost attached — one stat
// and parse per idle session per tick, on a machine that may be tracking
// dozens — and these two conditions are both rare and the only things such a
// pass could newly decide.
func (d *SessionDetector) shouldRevisitIdleSession(sessionID string) bool {
	if d.signals != nil && d.signals.HasAny(sessionID) {
		return true
	}
	return d.dwell.Pending(sessionID)
}

// retryIdleProjectResolution re-attempts CWD/project/branch backfill for an
// idle session whose ProjectName never resolved — e.g. mistral-vibe's
// meta.json sidecar hadn't been written yet at the moment the transcript
// went quiet. Nothing else ever revisits an idle session, so without this a
// session would stay in the "unknown" project group forever even once the
// sidecar appears (#1021).
//
// Deliberately narrower than the working-session refresh above: it reuses
// metadataEnricher.backfillOne (the same startup-seed backfill path, see
// seedBackfillMetadata) instead of the full processActivityWithoutIdentity
// pipeline, so an idle session already sitting at rest never gets its
// metrics recomputed or its state reclassified — just its CWD/branch/
// project. Bounded by maxIdleProjectResolveAttempts so a session whose cwd
// is genuinely unresolvable (non-git, or an adapter with no sidecar) stops
// being re-read after a bounded window rather than forever.
func (d *SessionDetector) retryIdleProjectResolution(state *session.SessionState, now time.Time) {
	if state.ProjectName != "" || state.TranscriptPath == "" || !d.observeAllowed(state.Adapter) {
		return
	}
	if !d.shouldRetryIdleProjectResolution(state.SessionID) {
		return
	}
	if !d.enricher.backfillOne(state) {
		return
	}
	state.UpdatedAt = now.Unix()
	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, state.SessionID,
			fmt.Sprintf("failed to backfill idle project metadata: %v", err))
		return
	}
	d.broadcast(outbound.PushTypeUpdated, state)
}

// shouldRetryIdleProjectResolution reports whether an idle session should
// get another retryIdleProjectResolution pass this tick, and records the
// attempt. See maxIdleProjectResolveAttempts for the bound and its rationale.
func (d *SessionDetector) shouldRetryIdleProjectResolution(sessionID string) bool {
	d.idleMu.Lock()
	defer d.idleMu.Unlock()
	if d.idleProjectRetryAttempts[sessionID] >= maxIdleProjectResolveAttempts {
		return false
	}
	d.idleProjectRetryAttempts[sessionID]++
	return true
}
