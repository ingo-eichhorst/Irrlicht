package services

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
)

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
	return d.recentlyDeletedLocked(ev)
}

// recentlyDeletedLocked is recentlyDeleted for a caller that holds d.mu.
func (d *SessionDetector) recentlyDeletedLocked(ev agent.Event) bool {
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
