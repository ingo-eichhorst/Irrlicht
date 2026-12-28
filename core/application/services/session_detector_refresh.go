package services

import (
	"fmt"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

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

// RunStaleSessionRefreshForTest runs one iteration of the stale-working
// refresh synchronously. Intended for tests that need to exercise the
// periodic re-classification pass without waiting for the real
// staleWorkingRefreshInterval ticker.
func (d *SessionDetector) RunStaleSessionRefreshForTest() {
	d.refreshStaleSessions()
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

// maxIdleProjectResolveAttempts bounds how many refreshStaleSessions ticks
// retry CWD/project resolution for an idle (waiting/ready) session whose
// ProjectName never resolved — e.g. mistral-vibe's meta.json sidecar hadn't
// been written yet at the moment the transcript went quiet (#1021). Without
// a cap, a session in a non-git cwd, or on an adapter with no sidecar at
// all, would be re-read on this ticker forever.
const maxIdleProjectResolveAttempts = 12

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
