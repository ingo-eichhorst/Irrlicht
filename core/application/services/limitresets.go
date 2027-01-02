// limitresets.go keeps the open limit resets of each Codex subscription and puts them
// on the readings of its sessions (issue #2380).
package services

import (
	"reflect"
	"sync"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// AccountLimitResets is the last good answer about each account's limit resets. It
// belongs to the account and not to a session: Stamp puts the same one on every
// reading that is confirmed for that account, and on no other.
type AccountLimitResets struct {
	granted func() bool
	now     func() time.Time

	mu    sync.Mutex
	known map[string]session.LimitResets // by the account's confirmed id
}

// NewAccountLimitResets keeps nothing yet. granted is asked each time something is
// shown, so that nothing is after a revoke; nil means never granted.
func NewAccountLimitResets(granted func() bool) *AccountLimitResets {
	return &AccountLimitResets{granted: granted, now: time.Now, known: map[string]session.LimitResets{}}
}

// Learn replaces what is known of account.
func (a *AccountLimitResets) Learn(account string, resets session.LimitResets) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.known[account] = resets
}

// Forget drops everything that is known, for a revoke.
func (a *AccountLimitResets) Forget() {
	a.mu.Lock()
	defer a.mu.Unlock()
	clear(a.known)
}

// of is what can be shown for account right now, or nil when that is unknown.
func (a *AccountLimitResets) of(account string) *session.LimitResets {
	if account == "" || a.granted == nil || !a.granted() {
		return nil
	}
	a.mu.Lock()
	known, ok := a.known[account]
	a.mu.Unlock()
	if !ok {
		return nil
	}
	return known.At(a.now())
}

// Stamp puts the resets of its account on st's reading, or takes away what the
// reading carries when they are unknown now. It reports whether that changed the
// reading. Like AccountBinder.Stamp it replaces the reading with a copy, because the
// pointer may be shared. Without a receiver it does nothing.
//
// It has to run after the AccountBinder, which says whose reading it is, and after
// every transcript pass: that builds the reading anew, without the resets.
func (a *AccountLimitResets) Stamp(st *session.SessionState) (changed bool) {
	if a == nil || st == nil || st.Metrics == nil || st.Metrics.RateLimit == nil {
		return false
	}
	var resets *session.LimitResets
	if rl := st.Metrics.RateLimit; rl.Provider == session.ProviderOpenAI {
		resets = a.of(rl.ConfirmedAccountRef)
	}
	if reflect.DeepEqual(st.Metrics.RateLimit.Resets, resets) {
		return false
	}
	reading := *st.Metrics.RateLimit
	reading.Resets = resets
	st.Metrics.RateLimit = &reading
	return true
}

// SetAccountLimitResets installs what is known of the accounts' limit resets, for
// every transcript pass and for RefreshLimitResets. nil (the default) shows none.
// Call before Run.
func (d *SessionDetector) SetAccountLimitResets(a *AccountLimitResets) {
	d.enricher.resets = a
}

// RefreshLimitResets brings the limit resets on sessionID's stored reading up to
// date, for a session that has no transcript pass of its own right now. It reports
// whether it saved (and broadcast) a change. It runs under the lock of the transcript
// passes, as SetProviderRateLimit does and for the same reasons, and leaves UpdatedAt
// alone: this is not session activity.
func (d *SessionDetector) RefreshLimitResets(sessionID string) bool {
	var saved *session.SessionState
	d.pidMgr.WithSessionStateLock(func() {
		state, err := d.repo.Load(sessionID)
		if err != nil || state == nil || !d.enricher.resets.Stamp(state) {
			return
		}
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetector, sessionID, "saving limit resets: "+err.Error())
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
