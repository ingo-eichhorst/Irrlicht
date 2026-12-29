package services

import (
	"fmt"
	"path/filepath"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

func (d *SessionDetector) onRemoved(id agent.Identity, ev agent.Event) {
	// A .jsonl "removal" is often a *relocation*, not a deletion. Claude Code
	// derives a session's project-dir slug from its cwd, so when a session cd's
	// into a git worktree it moves its transcript to a new slug (same session
	// id, new path). fsnotify reports the old path's rename as a deletion
	// (fswatcher collapses Rename→Removed), but the session is alive and still
	// working. Re-point tracking at the surviving copy instead of forcing the
	// session to ready (issue #877).
	// Only Claude Code has the measured project-slug relocation behavior.
	// DSH sessions each name their transcript session.vN.jsonl.zstd, so a
	// sibling filename is another session, not proof of a move (#1989).
	if id.Name == "claude-code" {
		if newPath := relocatedTranscript(ev.TranscriptPath); newPath != "" {
			d.onRelocated(ev, newPath)
			return
		}
	}

	d.log.LogInfo(logComponentSessionDetector, ev.SessionID, "session removed")

	// Cancel any pending debounce timer for this session.
	d.debounceMu.Lock()
	if entry, ok := d.debounce[ev.SessionID]; ok {
		entry.timer.Stop()
		delete(d.debounce, ev.SessionID)
	}
	d.debounceMu.Unlock()

	// Remove from project tracking.
	d.mu.Lock()
	delete(d.projectSessions, ev.SessionID)
	d.mu.Unlock()

	// Drop every per-session store — a hook that fired without a clearing
	// partner (e.g. an agent crash mid-overlay), a decided-but-unpublished
	// #1366 transition, an idle-retry counter, the hook-liveness watchdog's
	// rising-edge memory (#1368). Any of them left behind is permanent, and a
	// recycled session ID would inherit it. One seam, shared with the
	// PIDManager reap path; see forgetSessionScopedState.
	d.forgetSessionScopedState(ev.SessionID)

	state, err := d.repo.Load(ev.SessionID)
	if err != nil || state == nil {
		return
	}

	// Run the load-modify-save under the PIDManager's state lock — a
	// PID-discovery goroutine spawned for this session may still be in
	// flight, and its assignPIDLocked writes state.PID/UpdatedAt on the same
	// *SessionState pointer this path mutates (issue #606).
	d.pidMgr.WithSessionStateLock(func() {
		d.onRemovedLocked(state, ev)
	})
}

// onRelocated handles a transcript that moved to a new project-dir slug rather
// than being deleted (see relocatedTranscript). The session is alive and keeps
// its current state — the fix for a session spuriously flipping to ready when
// it cd's into a git worktree (issue #877). Tracking is re-pointed at the
// surviving file so subsequent activity events and metric refreshes follow it.
func (d *SessionDetector) onRelocated(ev agent.Event, newPath string) {
	newProjectDir := filepath.Base(filepath.Dir(newPath))
	d.log.LogInfo(logComponentSessionDetector, ev.SessionID,
		fmt.Sprintf("transcript relocated to %s — session still alive, not marking ready", newProjectDir))

	// Keep the project-dir tracking current for parent derivation.
	d.mu.Lock()
	d.projectSessions[ev.SessionID] = newProjectDir
	d.mu.Unlock()

	state, err := d.repo.Load(ev.SessionID)
	if err != nil || state == nil {
		return
	}

	// Re-point the session (and the metrics tailer) at the surviving file. Under
	// the PIDManager's state lock — a PID-discovery goroutine may still be in
	// flight for this session, writing state.PID/UpdatedAt on this same pointer
	// (issue #606).
	d.pidMgr.WithSessionStateLock(func() {
		if state.TranscriptPath == newPath {
			return // an activity event already followed the move
		}
		// Drop the tailer cache for the now-gone path. The new-path tailer
		// re-reads the full (moved) file on the next activity event, so
		// cumulative metrics are rebuilt intact.
		d.enricher.PruneMetrics(state.TranscriptPath)
		state.TranscriptPath = newPath
		state.UpdatedAt = d.nowFn().Unix()
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetector, ev.SessionID,
				fmt.Sprintf("failed to save relocated transcript path: %v", err))
			return
		}
		d.broadcast(outbound.PushTypeUpdated, state)
	})
}

// relocatedTranscript reports whether a transcript that fsnotify flagged as
// removed actually still exists under a *different* project-dir slug — i.e. it
// was moved, not deleted. Returns the surviving path, or "" for a genuine
// removal.
//
// The scan is scoped to the sibling project dirs of the removed path
// (<projectsRoot>/*/<file>). onRemoved calls it only for Claude Code: DSH
// sessions use the same transcript filename in distinct sibling directories.
// filepath.Glob only returns paths
// that exist, and the removed path no longer does, so any other match is a live
// relocated copy.
//
// Two consequences of that Glob-only-returns-existing-paths property were
// assessed in issue #1088 and both came back benign:
//
//  1. Ordering. Relying on the destination already existing when the Remove
//     arrives would break if Claude Code deleted the source before writing the
//     destination. It does not: a census of every relocated transcript on a
//     real machine (50 files, 2104 relocation markers, up to 179 moves in a
//     single session) found birthtime == the session's first-line timestamp in
//     50/50 cases, while the files kept growing for hours afterwards. The inode
//     is preserved across every move, i.e. the transcript is renamed, never
//     copied or recreated — so the destination exists at the instant the source
//     stops existing. If that ever changed, the fallback here is graceful, not
//     corrupting: the glob returns "", the session flips ready, and the next
//     activity event revives it. That fallback is pinned by
//     TestSessionDetector_Removed_TranscriptGone_FlipsReady.
//
//  2. Subagents. Dir(Dir(removedPath)) resolves a subagent path
//     (<slug>/<parent-id>/subagents/<x>.jsonl) to <slug>/<parent-id>, so
//     sibling slugs are never searched and a relocated subagent is not detected
//     as such. That path is unreachable rather than merely harmless: Claude Code
//     relocates a parent by renaming the whole <parent-id>/ subtree, and
//     renaming a directory leaves the child files' vnodes untouched, so
//     fswatcher (which only emits events for paths ending in .jsonl) never
//     delivers a Remove for the subagent at all. The watcher instead re-walks
//     the destination dir and re-emits the child as a new session at its new
//     path. onRemoved is therefore never called for a relocating subagent.
//     TestRelocatedTranscript pins the limitation so the reasoning is
//     discoverable if the watcher's dir handling ever changes.
func relocatedTranscript(removedPath string) string {
	if removedPath == "" {
		return ""
	}
	projectsRoot := filepath.Dir(filepath.Dir(removedPath))
	matches, err := filepath.Glob(filepath.Join(projectsRoot, "*", filepath.Base(removedPath)))
	if err != nil {
		return ""
	}
	for _, m := range matches {
		if m != removedPath {
			return m
		}
	}
	return ""
}

// onRemovedLocked finishes removal handling for an already-loaded session. It
// MUST be called under PIDManager.WithSessionStateLock so a still-running
// PID-discovery goroutine can't write state.PID concurrently with this path's
// writes (issue #606).
func (d *SessionDetector) onRemovedLocked(state *session.SessionState, ev agent.Event) {
	// Pre-sessions (no transcript) are deleted entirely — the user never
	// sent a message, so there is no useful state to keep.
	if state.TranscriptPath == "" {
		_ = d.repo.Delete(ev.SessionID)
		d.broadcast(outbound.PushTypeDeleted, state)
		return
	}

	// Real sessions: transition to ready.
	if state.State == session.StateReady {
		return
	}

	prevState := state.State
	state.State = session.StateReady
	state.UpdatedAt = d.nowFn().Unix()
	state.Confidence = "high"
	state.LastEvent = "transcript_removed"

	// Stamp the session's HEAD commit + yield verdict now that its work is
	// done, so the yield sweep can later correlate reverts back to it (#373).
	d.enricher.CaptureYieldOnReady(state)

	d.recordBypass("transcript-removed", lifecycle.Event{Kind: lifecycle.KindStateTransition, SessionID: ev.SessionID, PrevState: prevState, NewState: session.StateReady, Reason: "transcript removed"})

	if err := d.repo.Save(state); err != nil {
		d.log.LogError(logComponentSessionDetector, ev.SessionID,
			fmt.Sprintf("failed to save removal state: %v", err))
		return
	}

	d.broadcast(outbound.PushTypeUpdated, state)

	if d.historyTracker != nil {
		d.historyTracker.Remove(ev.SessionID)
	}

	// Drop the in-memory tailer cache and the on-disk ledger file —
	// the transcript is gone, so this state will never change again.
	d.enricher.PruneMetrics(state.TranscriptPath)
}

// HandleProcessExit is the watcher-edge callback core/cmd/irrlichd/startup.go
// wires to the process watcher (kqueue NOTE_EXIT / pidfd). It routes through
// PIDManager.HandleWatcherExit rather than the single-session
// HandleProcessExit primitive: the watcher can only ever name ONE session
// per PID, so when several sessions share a PID (a muse parent plus its
// ParentSessionID-linked subagents — issue #1962), the fan-out resolves
// every session actually bound to pid from the repository and delivers
// process_exited to each of them. A PID held by exactly one session (the
// common case, and every case this method's own tests cover) fans out to
// that one session, so this is a drop-in for the watcher edge — reason
// still describes the triggering edge for the recorded lifecycle trace
// (issue #757).
func (d *SessionDetector) HandleProcessExit(pid int, sessionID, reason string) {
	d.pidMgr.HandleWatcherExit(pid, sessionID, reason)
}

// HandlePIDAssigned records a newly-discovered PID for a session.
func (d *SessionDetector) HandlePIDAssigned(pid int, sessionID string) {
	d.pidMgr.HandlePIDAssigned(pid, sessionID)
}
