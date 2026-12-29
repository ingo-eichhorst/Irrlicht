package services

import (
	"fmt"
	"time"

	"irrlicht/core/domain/agent"
)

// reverifyState is one target's episode memory.
type reverifyState struct {
	missing            []string
	stale              []string
	repairs            uint64
	consecutiveRepairs int
	// consecutiveUnreadable escalates the deferral for a config that cannot be
	// parsed. It is a SEPARATE counter from consecutiveRepairs, which is
	// published as a repair count: an unreadable config is never repaired, so
	// borrowing that field to drive the back-off would put a number in the
	// diagnostics bundle claiming writes that never happened.
	consecutiveUnreadable int
	lastOutcome           ReverifyOutcome
	backoff               time.Duration
	nextEligible          time.Time
	lastError             string
}

// reset returns a target to "nothing is going on", used when consent goes away
// and when an intact pass ends an episode. Accumulated back-off is forgotten
// rather than banked: turns spent while the channel was legitimately absent are
// not evidence against it — the same argument #1368's disarm path makes.
func (s *reverifyState) reset() {
	s.missing, s.stale = nil, nil
	s.consecutiveRepairs = 0
	s.consecutiveUnreadable = 0
	s.backoff = 0
	s.nextEligible = time.Time{}
	s.lastError = ""
}

func (v *HookEntryVerifier) recordUnreadable(t reverifyTarget, err error, now time.Time) {
	v.mu.Lock()
	st := v.state[t.id()]
	first := st.lastOutcome != ReverifyUnreadable
	st.lastOutcome = ReverifyUnreadable
	st.lastError = err.Error()
	// Defer the next read as well: a config we cannot parse will not become
	// parseable by being read again in five minutes, and this is the same spin
	// the storm back-off prevents, arriving by a different route.
	//
	// nextEligible is what checkTarget actually reads — setting only backoff
	// would publish a deferral in the diagnostics bundle that does not exist,
	// which is a worse failure than not deferring at all.
	st.consecutiveUnreadable++
	st.backoff = v.backoffFor(st.consecutiveUnreadable)
	st.nextEligible = now.Add(st.backoff)
	v.mu.Unlock()
	v.count(ReverifyUnreadable)
	if first && v.cfg.Log != nil {
		v.cfg.Log.LogError("hooks", "", fmt.Sprintf(
			"%s/%s: cannot re-verify hook entries in %s: %v (#1372). Nothing was written — "+
				"the installer refuses to overwrite a config it cannot parse, so this needs a human "+
				"to fix the file.", t.adapter, t.permKey, t.configPath, err))
	}
}

func (v *HookEntryVerifier) recordIntact(t reverifyTarget) {
	v.mu.Lock()
	st := v.state[t.id()]
	recovered := st.consecutiveRepairs
	st.reset()
	st.lastOutcome = ReverifyIntact
	v.mu.Unlock()
	v.count(ReverifyIntact)
	if recovered > 0 && v.cfg.Log != nil {
		v.cfg.Log.LogInfo("hooks", "", fmt.Sprintf(
			"%s/%s: hook entries verified intact after %d repair(s) — back-off cleared (#1372)",
			t.adapter, t.permKey, recovered))
	}
}

// repair asks the permission service to re-install. It never writes itself.
//
// upgrade, when set, names a variant declaration's version change (#2108): the
// rewrite is the install following the CLI to another major, not damage, and
// is logged as that.
func (v *HookEntryVerifier) repair(t reverifyTarget, status agent.HookEntryStatus, upgrade string, now time.Time, doRepair func(string, string) (bool, error)) {
	if doRepair == nil {
		v.recordDamageWithoutRepair(t, status)
		return
	}

	attempted, err := doRepair(t.adapter, t.permKey)
	if !attempted {
		// The service declined: consent is no longer granted as of the moment
		// it took its lock. That is a consent outcome, not a failed repair —
		// counting it as a failure would put a fabricated error in the bundle,
		// and backing off from it would be backing off from the user's own
		// decision.
		v.mu.Lock()
		st := v.state[t.id()]
		st.reset()
		st.lastOutcome = ReverifyNoConsent
		v.mu.Unlock()
		v.count(ReverifyNoConsent)
		return
	}

	v.mu.Lock()
	st := v.state[t.id()]
	// Captured before lastOutcome is overwritten: the failure branch below logs
	// only on the FIRST failure of an episode, the same once-per-episode rule
	// recordUnreadable and logRepair follow. Without it a permanently failing
	// repair — the shape a CLI below the #1365 version floor produces — writes
	// an error line every pass for the life of the daemon.
	firstFailure := st.lastOutcome != ReverifyRepairFailed
	st.repairs++
	st.consecutiveRepairs++
	st.missing = append([]string(nil), status.Missing...)
	st.stale = append([]string(nil), status.Stale...)
	st.backoff = v.backoffFor(st.consecutiveRepairs)
	st.nextEligible = now.Add(st.backoff)
	n, backoff := st.consecutiveRepairs, st.backoff
	if err != nil {
		st.lastOutcome, st.lastError = ReverifyRepairFailed, err.Error()
	} else {
		st.lastOutcome, st.lastError = ReverifyRepaired, ""
	}
	v.mu.Unlock()

	if err != nil {
		v.count(ReverifyRepairFailed)
		if firstFailure && v.cfg.Log != nil {
			v.cfg.Log.LogError("hooks", "", fmt.Sprintf(
				"%s/%s: failed to re-install hook entries in %s (%s): %v (#1372). The permission now "+
					"carries this as its effect_error (#1362); re-granting it in the wizard retries.",
				t.adapter, t.permKey, t.configPath, status.Damage(), err))
		}
		return
	}

	v.count(ReverifyRepaired)
	if upgrade != "" {
		if v.cfg.Log != nil {
			v.cfg.Log.LogInfo("hooks", "", fmt.Sprintf("%s/%s: %s; rewrote %s in place (#1372)",
				t.adapter, t.permKey, upgrade, t.configPath))
		}
		return
	}
	v.logRepair(t, status, n, backoff)
}

// recordDamageWithoutRepair is the wiring-incomplete case: verification is on,
// repair is not. It reports rather than pretending health, because a row saying
// "missing: Stop, repairs: 0" is the only thing that would make that visible.
func (v *HookEntryVerifier) recordDamageWithoutRepair(t reverifyTarget, status agent.HookEntryStatus) {
	v.mu.Lock()
	st := v.state[t.id()]
	st.missing = append([]string(nil), status.Missing...)
	st.stale = append([]string(nil), status.Stale...)
	st.lastOutcome = ReverifyRepairFailed
	st.lastError = "no repair function is wired"
	v.mu.Unlock()
	v.count(ReverifyRepairFailed)
}

// logRepair reports the first repair of an episode and one storm notice, then
// goes quiet.
//
// A channel under sustained attack must not write a log line per pass forever —
// the same argument #1364 makes for reporting an unrecognized event name once
// and #1368 for reporting a silent channel once. The counters and the
// diagnostics row carry the volume; events.log carries the fact and the shape.
func (v *HookEntryVerifier) logRepair(t reverifyTarget, status agent.HookEntryStatus, n int, backoff time.Duration) {
	if v.cfg.Log == nil {
		return
	}
	switch n {
	case 1:
		v.cfg.Log.LogError("hooks", "", fmt.Sprintf(
			"%s/%s: irrlicht's hook entries were %s in %s and have been re-installed (#1372). "+
				"Something outside irrlicht rewrote that file — an agent settings UI that syncs by "+
				"omission does this on any config change, and the permission stays green throughout.",
			t.adapter, t.permKey, status.Damage(), t.configPath))
	case reverifyStormThreshold:
		v.cfg.Log.LogError("hooks", "", fmt.Sprintf(
			"%s/%s: hook entries have now been re-installed %d times in a row in %s (#1372) — "+
				"something is rewriting that file faster than we repair it. Backing off to at most one "+
				"repair per %s; further repairs are counted in the diagnostics bundle but not logged "+
				"until the install is found intact.",
			t.adapter, t.permKey, n, t.configPath, backoff))
	}
}

// backoffFor is the deferral after n consecutive repairs: base doubled per
// repair, capped. Exponential rather than fixed because the two failure shapes
// need different answers from one rule — a config clobbered once wants the next
// pass to be soon, a config rewritten every few seconds wants the loop to stop
// fighting it — and a cap rather than unbounded growth because the back-off is
// a ceiling, not a latch: an install clobbered once an hour must still be fixed
// once an hour.
func (v *HookEntryVerifier) backoffFor(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	d := v.cfg.BackoffBase
	for i := 1; i < n; i++ {
		if d >= v.cfg.BackoffMax/2 {
			return v.cfg.BackoffMax
		}
		d *= 2
	}
	if d > v.cfg.BackoffMax {
		return v.cfg.BackoffMax
	}
	return d
}
