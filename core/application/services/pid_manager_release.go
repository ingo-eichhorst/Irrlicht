package services

import "fmt"

// releaseStreakThreshold is how many sweeps in a row must find a root's
// transcript released before endReleasedRoots ends it (#2080), so that one
// answer racing the agent's move to a new file cannot end a live session
// there: if a codex thread that rolls over to a new segment is released from
// the old one before the detector re-points the session
// (followRolledTranscript), a sweep in between reads "released". The order of
// those two is not measured. The streak covers only this step. A root that is
// not the newest on a shared PID is judged by the same-PID sweep first
// (dedupeByPIDPeriodic), which still retires it on one OwnsSharedPID answer
// (#2077), so for that root the re-point is the only protection.
const releaseStreakThreshold = 2

// releaseKey identifies one release question. A root that is re-pointed at a
// new transcript or bound to a new PID starts its streak again.
type releaseKey struct {
	sessionID      string
	pid            int
	transcriptPath string
}

// releaseOutcome is what endReleasedRoot did with a root whose streak ran out.
type releaseOutcome int

const (
	// releaseKept: the root moved, or its discovery could not answer; a new
	// streak asks again.
	releaseKept releaseOutcome = iota
	// releaseEnded: discovery found no owner at all, and the root ended.
	releaseEnded
	// releaseMisbound: discovery named another live owner, so the root is
	// bound to a process that does not write its transcript.
	releaseMisbound
)

// endReleasedRoots ends each root session whose PID is alive but has released
// the session's transcript for releaseStreakThreshold sweeps in a row, for an
// adapter that declares Process.ReleasedPID (#2080). It reaches the root that
// the same-PID sweep never asks about — the newest on its PID, or the only
// one — which is how a closed codex TUI's root left the dashboard only when the
// managed app-server daemon exited. The streaks are rebuilt every sweep from
// this sweep's answers alone, so any other answer (held, could not ask, not
// asked) resets a root's count. A root found misbound is not asked again while
// it keeps that PID and transcript: its bound process's exit ends it. Returns
// true when it ended a session.
func (pm *PIDManager) endReleasedRoots(snaps []livenessSnapshot) bool {
	if len(pm.releasedPIDs) == 0 {
		return false
	}
	pm.releaseMu.Lock()
	defer pm.releaseMu.Unlock()
	streaks := make(map[releaseKey]int)
	misbound := make(map[releaseKey]bool)
	ended := false
	for _, snap := range snaps {
		key := releaseKey{snap.state.SessionID, snap.pid, snap.transcriptPath}
		if pm.misboundRoots[key] {
			misbound[key] = true
			continue
		}
		if !pm.releasedTranscript(snap) {
			continue
		}
		streaks[key] = pm.releaseStreaks[key] + 1
		if streaks[key] < releaseStreakThreshold {
			continue
		}
		delete(streaks, key)
		switch pm.endReleasedRoot(snap) {
		case releaseEnded:
			ended = true
		case releaseMisbound:
			misbound[key] = true
		}
	}
	pm.releaseStreaks, pm.misboundRoots = streaks, misbound
	return ended
}

// releasedTranscript runs the adapter's release probe for one snapshot. It
// asks only about a root with a transcript and a live PID, of an adapter that
// declares the probe and whose observe consent is granted: a subagent shares
// its parent's PID and is reaped with it, a pre-session has no transcript to
// release, and a dead PID (IsPIDAlive is false for a non-positive one too) is
// reapDeadOrInfraPID's.
func (pm *PIDManager) releasedTranscript(snap livenessSnapshot) bool {
	if snap.parentSessionID != "" || snap.transcriptPath == "" {
		return false
	}
	probe := pm.releasedPIDs[snap.adapter]
	if probe == nil {
		return false
	}
	if !pm.observeAllowed(snap.adapter) {
		return false
	}
	if !pm.IsPIDAlive(snap.pid) {
		return false
	}
	return probe(snap.cwd, snap.transcriptPath, snap.pid)
}

// endReleasedRoot ends snap's root and its children, recorded as
// transcript_removed by deleteSession, unless the root has since moved to
// another PID or transcript (the streak was about the one it had), or the
// adapter's own PID discovery still answers with an owner or an error.
//
// That last check exists because the release probe asked about the bound PID
// only: a root bound to a live process that never held its transcript reads
// "released" every sweep — for codex, a root that inherited a TUI's
// pre-session PID (#2042) while the app-server daemon writes its rollout. For
// codex the discovery is the whole-table writer scan, run once per streak
// that runs out; a root it finds misbound is then skipped (endReleasedRoots),
// and its binding is left as it is.
func (pm *PIDManager) endReleasedRoot(snap livenessSnapshot) releaseOutcome {
	if !pm.stillBoundTo(snap) {
		return releaseKept
	}
	owner, err := pm.discoverOwner(snap.state.SessionID, snap.adapter, snap.cwd, snap.transcriptPath)
	if err != nil || owner > 0 {
		pm.log.LogInfo(logComponentSessionDetector, snap.state.SessionID,
			fmt.Sprintf("pid %d released the session's transcript, but discovery answered pid %d (err %v) — keeping session",
				snap.pid, owner, err))
		if err == nil && owner != snap.pid {
			return releaseMisbound
		}
		return releaseKept
	}
	pm.deleteWithChildren(snap.state,
		fmt.Sprintf("transcript released by live pid %d for %d sweeps — liveness sweep", snap.pid, releaseStreakThreshold))
	return releaseEnded
}

// stillBoundTo reports whether snap's session still exists with the PID and
// transcript the snapshot froze. It reads under assignMu, like the snapshot.
func (pm *PIDManager) stillBoundTo(snap livenessSnapshot) bool {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	state, err := pm.repo.Load(snap.state.SessionID)
	return err == nil && state != nil && state.PID == snap.pid && state.TranscriptPath == snap.transcriptPath
}

// probesRelease reports whether adapter declares a release probe. The session
// detector asks it before following a session to a newer transcript, which
// that probe needs (followRolledTranscript).
func (pm *PIDManager) probesRelease(adapter string) bool {
	return pm.releasedPIDs[adapter] != nil
}
