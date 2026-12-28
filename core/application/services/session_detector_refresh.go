package services

import (
	"fmt"
	"time"

	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/lifecycle"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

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
