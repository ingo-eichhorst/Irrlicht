package services

import (
	"fmt"
	"strings"

	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// dedupeByPID removes non-subagent sessions that share a PID with a newer
// sibling (e.g. orphans left by /clear). Subagent and proc-* sessions are
// exempt from the dedup.
func (pm *PIDManager) dedupeByPID(states []*session.SessionState, newestByPID map[int]*session.SessionState) {
	for pid, newest := range newestByPID {
		for _, state := range states {
			if !isDedupDeleteCandidate(state, pid, newest) {
				continue
			}
			if pm.confirmsSharedPID(sharedPIDClaimOf(state), newest.Adapter, pid) {
				continue
			}
			if s, _ := pm.repo.Load(state.SessionID); s == nil {
				continue
			}
			pm.retireSamePIDDuplicate(logComponentSessionDetectorSeed, state,
				fmt.Sprintf("duplicate pid %d (keeping %s) — deleting", pid, newest.SessionID))
		}
	}
}

// retireSamePIDDuplicate removes a same-PID victim on the startup (dedupeByPID)
// and periodic (retireUnprovenPIDVictim) paths. For an adapter that declares a
// SharedPIDOwner, both callers reach here only after confirmsSharedPID declined
// the victim — normally because its own probe found it no longer owns the
// shared PID (for codex: the app-server released its rollout, #2077), else
// because the probe could not confirm (inconclusive read, a different winning
// adapter, consent withdrawn) — so the session is gone either way, and the
// removal is recorded as transcript_removed exactly as cleanupStalePIDHolders
// records the assignment-time one. Every other
// adapter's victim is a bookkeeping duplicate (#1992) and stays unrecorded.
// TestSamePIDRetirement_ReleasedCodexRootRecordsTranscriptRemoved and
// TestSamePIDRetirement_NonOptInDuplicateRecordsNothing pin both halves.
func (pm *PIDManager) retireSamePIDDuplicate(tag string, victim *session.SessionState, msg string) {
	if pm.sharedPIDOwners[victim.Adapter] != nil {
		pm.record(lifecycle.Event{
			Kind:           lifecycle.KindTranscriptRemoved,
			SessionID:      victim.SessionID,
			Adapter:        victim.Adapter,
			TranscriptPath: victim.TranscriptPath,
		})
	}
	pm.removeSessionUntracked(tag, victim, msg, "")
}

// removeSessionUntracked deletes s via the same log→onSessionSuperseded→
// onSessionDeleted→repo.Delete→broadcast sequence used by the reconciliation
// sweeps (dedup and pre-session supersession). Unlike deleteSession/
// deleteWithChildren, it does NOT emit a lifecycle recorder event — these
// paths reconcile bookkeeping artifacts (a duplicate PID row, a superseded
// proc-* placeholder) rather than tearing down a session whose disappearance
// belongs in the offline replay trace. tag and msg are the caller's log
// identity and message, kept verbatim so log output is unchanged by this
// extraction. supersededBy is the reconciled session's id s is being retired
// in favor of (empty for a plain same-PID dedup, which has no single
// superseding identity to re-key state onto — issue #997).
//
// The same-PID startup and periodic paths reach here through
// retireSamePIDDuplicate, which records transcript_removed first when the
// victim's adapter declares a SharedPIDOwner — there the removal is a session
// ending, not a bookkeeping row (#2077).
func (pm *PIDManager) removeSessionUntracked(tag string, s *session.SessionState, msg string, supersededBy string) {
	pm.log.LogInfo(tag, s.SessionID, msg)
	if supersededBy != "" && pm.onSessionSuperseded != nil {
		pm.onSessionSuperseded(s.SessionID, supersededBy)
	}
	if pm.onSessionDeleted != nil {
		pm.onSessionDeleted(s.SessionID)
	}
	_ = pm.repo.Delete(s.SessionID)
	pm.broadcast(outbound.PushTypeDeleted, s)
}

// isDedupDeleteCandidate returns true when victim is a duplicate PID
// candidate. The caller still checks opt-in shared-PID ownership before
// deletion — and only for candidates: the winner is never one, so for an
// adapter declaring a SharedPIDOwner a root whose probe would no longer
// confirm the PID is kept while it is the winner (for the startup and
// periodic sweeps, the newest root on that PID), until a newer root binds the
// PID or the process exits (#2077's residual). An adapter that also declares
// a ReleasedPID has that winner ended by CheckPIDLiveness's release step
// instead, once its transcript is released (endReleasedRoots, #2080).
//
// This candidate policy is shared by all three same-PID reconciliation paths
// (issue #1992 unified these from two independent spellings):
// assignment-time cleanup (assignPIDLocked's same-PID scan, acted on by
// cleanupStalePIDHolders), seed-time dedup (dedupeByPID, via SeedPIDs), and
// the periodic sweep (dedupeByPIDPeriodic, via CheckPIDLiveness).
//
//   - A subagent (ParentSessionID != "") is never a victim: it shares its
//     parent's PID by design, never its own.
//   - A proc-* victim is never evicted by this policy either — proc-*
//     retirement is the presession-sweep family's job alone
//     (findSupersedingSession / sweepSupersededPreSessions[Periodic]).
//   - A proc-* winner never evicts anything here (issue #1960): only a real
//     session superseding a proc-* placeholder is ever a valid direction, and
//     that direction is, again, the presession-sweep family's — confirmed via
//     TestHandlePIDAssigned_PresessionNeverEvictsRealSession, which stays
//     green under this extraction.
//   - A pid <= 0 selects no victim (issue #2157): PID 0 means "no PID found
//     yet", not a PID two sessions share. Of the three paths, only the
//     periodic sweep reaches here with one — HandlePIDAssigned returns early
//     for pid <= 0 and seedAlivePIDs tracks only state.PID > 0, while
//     snapshotPeriodicPIDVictims tracks every row — and before this guard it
//     deleted every PID-0 root but the newest. PID-0 rows keep their own
//     cleanup: the liveness sweep's TTL branch, isOrphanAtSeed and
//     reapStaleChild. TestIsDedupDeleteCandidate and
//     TestCheckPIDLiveness_PeriodicDedup_PIDZeroRootsAreNotDuplicates were
//     seen red without it.
func isDedupDeleteCandidate(victim *session.SessionState, pid int, winner *session.SessionState) bool {
	if pid <= 0 {
		return false
	}
	if victim.PID != pid || victim.SessionID == winner.SessionID {
		return false
	}
	if victim.ParentSessionID != "" || strings.HasPrefix(victim.SessionID, "proc-") {
		return false
	}
	return !strings.HasPrefix(winner.SessionID, "proc-")
}

type periodicPIDVictim struct {
	state         *session.SessionState
	winner        string
	winnerAdapter string
	claim         sharedPIDClaim
	pid           int
}

// dedupeByPIDPeriodic retires a real-UUID duplicate root session sharing a
// live PID with a newer sibling, minted after startup (issue #1992 — the
// real-UUID sibling of #645's proc-* gap). dedupeByPID only ever runs once,
// synchronously, inside SeedPIDs, before the event loop begins and before
// this sweep's own goroutine is spawned — see SeedPIDs' thread-safety doc
// comment. A duplicate that comes into existence after that point (the
// observed production shape: a Save racing a same-PID Delete re-creates the
// row cleanupStalePIDHolders just deleted — a separate, deliberately
// unfiled defect; see cleanupStalePIDHolders/removeSessionUntracked) is
// invisible to every other reaper and would otherwise survive until the next
// daemon restart.
//
// It reuses trackNewestByPID (the single "who wins" policy — already
// excluding subagents and proc-* placeholders from winning, issue #1961) and
// isDedupDeleteCandidate (the single "same pid, keep winner, drop victim"
// policy, issue #1992) so this path can never disagree with SeedPIDs'
// dedupeByPID or assignPIDLocked's assignment-time cleanup about what counts
// as a stale duplicate.
//
// Runs off the event loop (CheckPIDLiveness, on the SweepDeadPIDs ticker).
// Mirrors sweepSupersededPreSessionsPeriodic's shape exactly: it snapshots
// the session list and computes the victim list under assignMu — the same
// lock assignPIDLocked and snapshotLivenessStates take, so its reads never
// race a concurrent discovery goroutine's write of state.PID (issue #628) —
// then releases the lock before acting. Never holding assignMu across a
// delete callback is the invariant documented on assignMu itself. Deletion
// routes through removeSessionUntracked, which fires onSessionDeleted and so
// tombstones the id via SessionDetector.removeFromProjectSessions the same
// way every other reconciliation delete does — the tombstone is what keeps
// admitNewSession's recentlyDeleted check (which runs before
// admitStaleTranscript in the admission gate; confirmed by reading
// admitNewSession) from letting a late event for the deleted duplicate's
// frozen transcript re-mint it.
func (pm *PIDManager) dedupeByPIDPeriodic() {
	for _, victim := range pm.snapshotPeriodicPIDVictims() {
		pm.retireUnprovenPIDVictim(victim)
	}
}

func (pm *PIDManager) snapshotPeriodicPIDVictims() []periodicPIDVictim {
	pm.assignMu.Lock()
	defer pm.assignMu.Unlock()
	states, err := pm.repo.ListAll()
	if err != nil {
		return nil
	}
	newestByPID := make(map[int]*session.SessionState)
	for _, state := range states {
		pm.trackNewestByPID(state, newestByPID)
	}
	return selectPeriodicPIDVictims(states, newestByPID)
}

func selectPeriodicPIDVictims(states []*session.SessionState, newestByPID map[int]*session.SessionState) []periodicPIDVictim {
	var victims []periodicPIDVictim
	for pid, winner := range newestByPID {
		for _, state := range states {
			if !isDedupDeleteCandidate(state, pid, winner) {
				continue
			}
			victims = append(victims, periodicPIDVictim{
				state: state, winner: winner.SessionID,
				winnerAdapter: winner.Adapter, claim: sharedPIDClaimOf(state), pid: pid,
			})
		}
	}
	return victims
}

func (pm *PIDManager) retireUnprovenPIDVictim(victim periodicPIDVictim) {
	if pm.confirmsSharedPID(victim.claim, victim.winnerAdapter, victim.pid) {
		return
	}
	if state, _ := pm.repo.Load(victim.state.SessionID); state == nil {
		return
	}
	pm.retireSamePIDDuplicate(logComponentSessionDetector, victim.state,
		fmt.Sprintf("duplicate pid %d (keeping %s) — deleting", victim.state.PID, victim.winner))
}
