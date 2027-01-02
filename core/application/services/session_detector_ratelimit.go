package services

import (
	"reflect"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// ReceiveClaudeStatusline reports whether a tracked session has the tick's reading
// now, a new one or the last known one. A nil snapshot means this tick supplied no
// usage. See TestStatuslineUpdatesIdleSession for the HTTP path with only the
// statusline permission granted.
func (d *SessionDetector) ReceiveClaudeStatusline(sessionID, transcriptPath string, snap *session.RateLimitSnapshot) bool {
	if sessionID == "" || transcriptPath == "" || (snap != nil && snap.Provider != session.ProviderAnthropic) {
		return false
	}
	var saved *session.SessionState
	accepted := false
	d.pidMgr.WithSessionStateLock(func() {
		st, err := d.repo.Load(sessionID)
		if err != nil || st == nil || st.Adapter != "claude-code" || st.TranscriptPath != transcriptPath {
			return
		}
		if snap == nil {
			// It can show that no subscription pays (agent.QuotaAbsenceObserver),
			// whatever reading the session has.
			d.metrics.IngestRateLimit(transcriptPath, nil)
		}
		current := storedQuota(st)
		if current != nil && current.Provider != session.ProviderAnthropic {
			return
		}
		if snap == nil {
			if current == nil {
				return
			}
			last := *current
			if seen, ok := d.statuslineSeenAt.Load(sessionID); ok {
				last.SampledAt = max(last.SampledAt, seen.(int64))
			}
			last.RetrievalFailure = "missing_rate_limits"
			last.LastSuccessAt = last.SampledAt
			last.LastAttemptAt = d.nowFn().Unix()
			snap = &last
		}
		if st.Metrics == nil {
			st.Metrics = &session.SessionMetrics{}
		}
		st.Metrics.RateLimit = snap

		// AccountBinder.Stamp calls TranscriptStart only for undecided bindings.
		// Leave those to transcript processing (TestStatuslineAccountBinding).
		if st.AccountBinding != nil && st.AccountBinding.Decided {
			d.enricher.binder.Stamp(st)
		}
		next := st.Metrics.RateLimit
		if current == nil || !sameRateLimitReading(current, next) {
			st.Metrics.RateLimitForecastEta = nil
			if err := d.repo.Save(st); err != nil {
				d.log.LogError(logComponentSessionDetector, sessionID, "saving Claude statusline rate limit: "+err.Error())
				return
			}
			saved = st
		}
		// A later transcript pass must see the same reading, including a failure
		// marker (TestStatuslineFailureSurvivesMetricsRefresh) and the time of an
		// unchanged one (TestStatuslineReading_UnchangedKeepsItsOwnTime).
		d.metrics.IngestRateLimit(transcriptPath, next)
		d.statuslineSeenAt.Store(sessionID, next.SampledAt)
		// Also an unchanged one: the log stores it once an hour.
		d.recordQuotaReading(st)
		accepted = true
	})
	if saved != nil {
		d.broadcast(outbound.PushTypeUpdated, saved)
	}
	return accepted
}

// SetProviderRateLimit puts snap on sessionID's Metrics.RateLimit, or clears
// it when snap is nil, for a producer that observes quota outside the
// transcript pipeline — the account sweeps (MuseAccountSweeper, issue #2057;
// MistralVibeSweeper, #2012; RoutedAccountSweeper, #2010 and #2009;
// CopilotAccountSweeper, #2011; AntigravityUsageSweeper, #2366). It reports whether it saved (and broadcast) a
// change.
//
// It only ever touches a snapshot stamped with provider: a write refuses to
// replace another provider's snapshot, and a clear leaves any other
// provider's snapshot alone. It also refuses a reading that does not fit what
// the stored session's transcript says about its provider and about who pays
// (session.ReadingFits): a sweep decides on a session it listed before its
// request. An id that is not in
// the repo when it loads
// (reaped since the caller listed it) is a no-op. That does not cover a
// delete landing between its Load and Save: PIDManager.deleteSession calls
// repo.Delete without taking the session-state lock (pid_manager_exit.go,
// deleteSession), so that Save can write the row back until the liveness
// sweep reaps the dead PID again. A tombstone check (deletedSessions) is not
// used to close it, because processActivity deliberately leaves a tombstone
// in place for a session revived by a turn-done hook, and that check would
// then block every write to a live session.
//
// A reading that differs from the stored one only in its timestamps is not
// re-saved, so a sweep tick that re-reads a cached poll result neither writes
// nor broadcasts, and the stored SampledAt stays the first observation's.
//
// The load-mutate-save runs under PIDManager.WithSessionStateLock, the lock
// processActivity now loads AND saves under (#2161 QA: it used to load
// before taking it, and a pass that loaded before a revoke's clear saved the
// reading back over it). That closes the transcript-pass race, not every
// one: the stale-session refresh still saves the copy it listed when it
// flushes an expired autonomy span or backfills an idle session's project
// (session_detector_refresh.go, refreshStaleSessions), without this lock.
// The caller is expected to re-apply every tick (the account sweeps do) so
// a write lost to one of those returns on the next tick. UpdatedAt is
// deliberately not touched: a quota reading is not session activity.
func (d *SessionDetector) SetProviderRateLimit(sessionID, provider string, snap *session.RateLimitSnapshot) bool {
	if snap != nil && snap.Provider != provider {
		return false
	}
	var saved *session.SessionState
	d.pidMgr.WithSessionStateLock(func() {
		state, err := d.repo.Load(sessionID)
		if err != nil || state == nil {
			return
		}
		current := storedQuota(state)
		if current != nil && current.Provider != provider {
			return
		}
		if !session.ReadingFits(snap, state.Metrics) {
			return
		}
		if !replaceRateLimit(state, current, snap) {
			return
		}
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetector, sessionID, "saving provider rate limit: "+err.Error())
			return
		}
		saved = state
	})
	if saved == nil {
		return false
	}
	d.broadcast(outbound.PushTypeUpdated, saved)
	return true
}

// storedQuota returns the reading st carries, nil for a session without metrics.
func storedQuota(st *session.SessionState) *session.RateLimitSnapshot {
	if st.Metrics == nil {
		return nil
	}
	return st.Metrics.RateLimit
}

// replaceRateLimit puts snap in place of current, the reading st carries, or
// clears it when snap is nil. It reports whether that changed st: clearing
// nothing and the same reading again do not.
func replaceRateLimit(st *session.SessionState, current, snap *session.RateLimitSnapshot) bool {
	switch {
	case snap == nil && current == nil:
		return false
	case snap == nil:
		st.Metrics.RateLimit = nil
		st.Metrics.RateLimitForecastEta = nil
	case current != nil && sameRateLimitReading(current, snap):
		return false
	default:
		if st.Metrics == nil {
			st.Metrics = &session.SessionMetrics{}
		}
		st.Metrics.RateLimit = snap
	}
	return true
}

// listedProviderSnapshot returns st's rate-limit snapshot when it is
// provider's — what a provider sweep compares a new reading against.
func listedProviderSnapshot(st *session.SessionState, provider string) *session.RateLimitSnapshot {
	if st.Metrics == nil || st.Metrics.RateLimit == nil || st.Metrics.RateLimit.Provider != provider {
		return nil
	}
	return st.Metrics.RateLimit
}

// sameRateLimitReading reports whether a and b carry the same reading,
// ignoring the observation timestamps a re-poll always changes.
func sameRateLimitReading(a, b *session.RateLimitSnapshot) bool {
	ac, bc := *a, *b
	ac.SampledAt, bc.SampledAt = 0, 0
	ac.LastSuccessAt, bc.LastSuccessAt = 0, 0
	ac.LastAttemptAt, bc.LastAttemptAt = 0, 0
	return reflect.DeepEqual(ac, bc)
}
