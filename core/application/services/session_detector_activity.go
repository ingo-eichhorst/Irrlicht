package services

import (
	"path/filepath"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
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
