package services

import (
	"fmt"
	"time"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// HandlePIDAssigned records a newly-discovered PID for a session, registers it
// with the ProcessWatcher, and cleans up old sessions that shared the same PID.
//
// The PID is saved directly to the repo AND stored as a pending PID. The direct
// save ensures the PID is persisted even if no subsequent processActivity call
// happens. The pending PID is a safety net: if this direct save races with a
// concurrent processActivity and overwrites a state transition (e.g. working →
// ready), the next processActivity call will consume the pending PID and
// re-classify the state correctly.
func (pm *PIDManager) HandlePIDAssigned(pid int, sessionID string) {
	pm.assignPID(pid, sessionID, "")
}

// assignPID is HandlePIDAssigned, and logs message first. It reports false, with
// nothing logged, recorded or stored, when there is no pid or the session may not
// have it (claimRefused).
func (pm *PIDManager) assignPID(pid int, sessionID, message string) bool {
	if pid <= 0 {
		return false
	}
	state, stale, refused := pm.claimAndStorePID(pid, sessionID, message)
	if refused {
		return false
	}
	if state == nil {
		return true
	}

	// Register with ProcessWatcher for exit monitoring.
	if pm.pw != nil {
		if err := pm.pw.Watch(pid, sessionID); err != nil {
			pm.log.LogError(logComponentSessionDetector, sessionID,
				fmt.Sprintf("failed to watch pid %d: %v", pid, err))
		}
	}

	pm.cleanupStalePIDHolders(stale, sessionID, pid)
	return true
}

// claimAndStorePID is assignPID's part under assignmentMu: the claim is judged and
// the PID stored with no other assignment in between.
func (pm *PIDManager) claimAndStorePID(pid int, sessionID, message string) (state *session.SessionState, stale []*session.SessionState, refused bool) {
	pm.assignmentMu.Lock()
	defer pm.assignmentMu.Unlock()
	if pm.claimRefused(pid, sessionID) {
		return nil, nil, true
	}
	if message != "" {
		pm.log.LogInfo(logComponentSessionDetector, sessionID, message)
	}
	pm.record(lifecycle.Event{Kind: lifecycle.KindPIDDiscovered, SessionID: sessionID, PID: pid})

	// Store pending PID FIRST so processActivity can correct any stale state
	// that our direct save below might overwrite.
	pm.pendingMu.Lock()
	pm.pendingPIDs[sessionID] = pid
	pm.pendingMu.Unlock()

	// Assign the PID and collect stale same-PID sessions under assignMu so
	// concurrent assignments don't race on the shared SessionState pointers.
	// Callbacks (Watch, delete) run after the lock is released.
	claims := pm.snapshotSharedPIDClaims(pid, sessionID)
	confirmed := pm.confirmSharedPIDClaims(pid, claims)
	state, stale = pm.assignPIDLocked(pid, sessionID, confirmed)
	return state, stale, false
}

type sharedPIDClaim struct {
	sessionID, adapter, cwd, transcriptPath string
}

func (pm *PIDManager) snapshotSharedPIDClaims(pid int, sessionID string) []sharedPIDClaim {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	winner := pm.sharedPIDClaimWinnerLocked(sessionID)
	if winner == nil {
		return nil
	}
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	return collectSharedPIDClaimsLocked(states, pid, winner)
}

func (pm *PIDManager) sharedPIDClaimWinnerLocked(sessionID string) *session.SessionState {
	winner, err := pm.repo.Load(sessionID)
	if err != nil {
		return nil
	}
	if winner == nil {
		return nil
	}
	if winner.ParentSessionID != "" {
		return nil
	}
	if pm.sharedPIDOwners[winner.Adapter] == nil {
		return nil
	}
	return winner
}

func collectSharedPIDClaimsLocked(states []*session.SessionState, pid int, winner *session.SessionState) []sharedPIDClaim {
	var claims []sharedPIDClaim
	for _, old := range states {
		if old.Adapter != winner.Adapter {
			continue
		}
		if !isDedupDeleteCandidate(old, pid, winner) {
			continue
		}
		claims = append(claims, sharedPIDClaimOf(old))
	}
	return claims
}

func (pm *PIDManager) confirmSharedPIDClaims(pid int, claims []sharedPIDClaim) map[string]sharedPIDClaim {
	confirmed := make(map[string]sharedPIDClaim)
	for _, claim := range claims {
		if pm.confirmsSharedPID(claim, claim.adapter, pid) {
			confirmed[claim.sessionID] = claim
		}
	}
	return confirmed
}

func (pm *PIDManager) confirmsSharedPID(claim sharedPIDClaim, winnerAdapter string, pid int) bool {
	if pid <= 0 {
		return false
	}
	if claim.adapter != winnerAdapter {
		return false
	}
	probe := pm.sharedPIDOwners[claim.adapter]
	if probe == nil {
		return false
	}
	if !pm.observeAllowed(claim.adapter) {
		return false
	}
	return probe(claim.cwd, claim.transcriptPath, pid)
}

// observeAllowed reports whether adapter's observe consent is granted. A nil
// gate allows everything, as SessionDetector.observeAllowed does.
func (pm *PIDManager) observeAllowed(adapter string) bool {
	return pm.consentGate == nil || pm.consentGate(adapter)
}

func sharedPIDClaimOf(state *session.SessionState) sharedPIDClaim {
	return sharedPIDClaim{
		sessionID: state.SessionID, adapter: state.Adapter,
		cwd: state.CWD, transcriptPath: state.TranscriptPath,
	}
}

func sharedPIDClaimStillMatches(old *session.SessionState, claim sharedPIDClaim) bool {
	return old.Adapter == claim.adapter && old.CWD == claim.cwd && old.TranscriptPath == claim.transcriptPath
}

// cleanupStalePIDHolders deletes every unproven same-PID root in stale. The
// default is exclusive ownership (e.g. /clear replacing a transcript UUID).
// An adapter that proves both roots still own the PID keeps both rows. Each
// deletion emits transcript_removed so the pattern is recoverable from the offline replay
// stream — without it, replay-based analysis sees the old UUID's
// session_created and state transitions but never a corresponding removal,
// and the session looks "leaked" in the recording (issue #169).
func (pm *PIDManager) cleanupStalePIDHolders(stale []*session.SessionState, sessionID string, pid int) {
	for _, old := range stale {
		pm.log.LogInfo(logComponentSessionDetector, old.SessionID,
			fmt.Sprintf("replaced by new session %s (same pid %d) — deleting", sessionID, pid))

		pm.record(lifecycle.Event{
			Kind:           lifecycle.KindTranscriptRemoved,
			SessionID:      old.SessionID,
			Adapter:        old.Adapter,
			TranscriptPath: old.TranscriptPath,
		})

		// Fire before the delete so a re-key handler's own Load(old.SessionID)
		// is guaranteed to still succeed (issue #997).
		if pm.onSessionSuperseded != nil {
			pm.onSessionSuperseded(old.SessionID, sessionID)
		}
		if pm.onSessionDeleted != nil {
			pm.onSessionDeleted(old.SessionID)
		}
		if pm.onSessionReplaced != nil {
			pm.onSessionReplaced(old, pid)
		}

		_ = pm.repo.Delete(old.SessionID)
		pm.broadcast(outbound.PushTypeDeleted, old)
	}
}

// assignPIDLocked persists pid onto sessionID's state and returns it along with
// the unproven non-subagent sessions currently holding the same PID (the stale
// ones the caller should delete). It holds assignMu across the load-modify-save
// and the same-PID scan so concurrent assignments can't race on the repo's
// shared SessionState pointers. Returns (nil, nil) when there is nothing to do
// (session gone, or PID already assigned). Subagent sessions share the parent's
// PID, so no cleanup is reported for them.
func (pm *PIDManager) assignPIDLocked(pid int, sessionID string, confirmed map[string]sharedPIDClaim) (*session.SessionState, []*session.SessionState) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()

	state, _ := pm.repo.Load(sessionID)
	if state == nil || state.PID == pid {
		return nil, nil
	}

	state.PID = pid
	pm.captureLauncher(state, pid)
	pm.captureBackground(state, pid) // after captureLauncher: needs the TTY (#744)
	pm.captureRoute(state, pid)      // independent of the two above (#2002)
	state.UpdatedAt = time.Now().Unix()
	_ = pm.repo.Save(state)

	if state.ParentSessionID != "" {
		return state, nil
	}

	states, err := pm.repo.ListAll()
	if err != nil {
		return state, nil
	}
	// isDedupDeleteCandidate carries the #1960 proc-*-never-evicts-real guard
	// (a scanner poll's later proc-<pid> claim must never delete a real,
	// transcript-backed session already holding the PID — confirmed via live
	// muse recordings and reproduced in
	// TestHandlePIDAssigned_PresessionNeverEvictsRealSession, which stays
	// green under this extraction) alongside the general same-pid duplicate
	// policy this loop used to spell out inline. Both now live in that one
	// predicate, shared with the seed-time (dedupeByPID) and periodic
	// (dedupeByPIDPeriodic) reconciliation paths (issue #1992). A leftover
	// proc-* row this predicate declines to evict here is not orphaned: it is
	// still cleanly retired, in the correct direction, by
	// sweepSupersededPreSessionsPeriodic's PID-match branch on the next
	// SweepDeadPIDs tick (matchPID: "always safe, no grace period").
	return state, stalePIDHolders(states, pid, state, confirmed)
}

func stalePIDHolders(states []*session.SessionState, pid int, winner *session.SessionState, confirmed map[string]sharedPIDClaim) []*session.SessionState {
	var stale []*session.SessionState
	for _, old := range states {
		if !isDedupDeleteCandidate(old, pid, winner) || confirmedSharedPIDHolder(old, winner, confirmed) {
			continue
		}
		stale = append(stale, old)
	}
	return stale
}

func confirmedSharedPIDHolder(old, winner *session.SessionState, confirmed map[string]sharedPIDClaim) bool {
	claim, ok := confirmed[old.SessionID]
	return ok && old.Adapter == winner.Adapter && sharedPIDClaimStillMatches(old, claim)
}

// claimRefused reports whether sessionID may not have pid, as the adapter's
// Process.MayClaimPID decides (#2330). Without that check, a session that ended
// before its process was bound finds the process of a live one in the same
// directory, takes it, and the live row is deleted as the replaced one.
//
// False without a MayClaimPID and for a subagent, which shares its parent's PID.
// The caller holds assignmentMu, so no holder can change before the assignment.
func (pm *PIDManager) claimRefused(pid int, sessionID string) bool {
	adapter, transcriptPath, holders := pm.claimParties(pid, sessionID)
	mayClaim := pm.pidClaims[adapter]
	if mayClaim == nil || !pm.observeAllowed(adapter) {
		return false
	}
	if len(holders) == 0 {
		return !mayClaim(pid, transcriptPath, "")
	}
	for _, holderPath := range holders {
		if !mayClaim(pid, transcriptPath, holderPath) {
			return true
		}
	}
	return false
}

// claimParties returns the root that wants pid and the transcripts of the roots
// of its adapter that would be deleted if it got it. No adapter for a session
// that is gone, is a subagent or has the pid already.
func (pm *PIDManager) claimParties(pid int, sessionID string) (adapter, transcriptPath string, holders []string) {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	claimant, _ := pm.repo.Load(sessionID)
	if claimant == nil || claimant.ParentSessionID != "" || claimant.PID == pid || pm.pidClaims[claimant.Adapter] == nil {
		return "", "", nil
	}
	states, _ := pm.repo.ListAll()
	for _, holder := range states {
		if holder.Adapter == claimant.Adapter && isDedupDeleteCandidate(holder, pid, claimant) {
			holders = append(holders, holder.TranscriptPath)
		}
	}
	return claimant.Adapter, claimant.TranscriptPath, holders
}
