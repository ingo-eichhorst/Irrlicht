package services

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const (
	// accountUsageRetention is how long an account stays listed after its last
	// reading. No window is longer than a month.
	accountUsageRetention = 35 * 24 * time.Hour
	// accountAgeSaveInterval is how often the age alone of a reading is stored.
	// After a restart it can look this much older than it is.
	accountAgeSaveInterval = time.Minute
)

// AccountUsageTracker keeps how full each limit window of each account is, and
// which sessions filled it (issue #2374). Every window is shared out by itself,
// by the rule PlanUsageTracker uses for a plan's longest window: a rise goes to
// the sessions that added API token cost since the rise before it, in proportion
// to that cost (session.SplitPlanShare). One that finds no session within
// planRiseGrace stays unattributed.
//
// The costs and the rises that wait are in memory only. A restart loses what was
// open then, and the points it stood for stay unattributed.
type AccountUsageTracker struct {
	store outbound.AccountUsageStore
	log   outbound.Logger
	now   func() time.Time

	mu       sync.Mutex
	loadErr  error // set when the stored windows could not be read
	subjects map[session.QuotaSubject]*accountUsage
	savedAt  time.Time
}

type accountUsage struct {
	session.SubscriptionUsage // without its Windows, which are below
	windows                   []*openWindow
}

type openWindow struct {
	session.UsedWindow
	costs map[costKey]float64 // API token cost added since the last rise that was given out
	rises []windowRise        // no session found yet, oldest first
}

// costKey is one session in one minute, so that a new window can tell the cost
// of its own time from that of the window before.
type costKey struct {
	sessionID, parentID string
	minute              int64
}

type windowRise struct {
	points float64
	at     time.Time
}

// NewAccountUsageTracker loads the stored windows. now may be nil.
func NewAccountUsageTracker(store outbound.AccountUsageStore, log outbound.Logger, now func() time.Time) *AccountUsageTracker {
	if now == nil {
		now = time.Now
	}
	t := &AccountUsageTracker{store: store, log: log, now: now, subjects: map[session.QuotaSubject]*accountUsage{}}
	stored, err := store.Load()
	if err != nil {
		t.loadErr = fmt.Errorf("stored account windows not readable: %w", err)
		log.LogError("account-usage", "", t.loadErr.Error())
	}
	for _, u := range stored {
		a := &accountUsage{SubscriptionUsage: u}
		for _, w := range u.Windows {
			a.windows = append(a.windows, &openWindow{UsedWindow: w})
		}
		t.subjects[u.QuotaSubject] = a
	}
	return t
}

// ObserveReading takes in a quota reading of a session or of a poll. It gets the
// same one many times.
func (t *AccountUsageTracker) ObserveReading(s *session.RateLimitSnapshot) {
	subject, ok := session.QuotaSubjectOf(s)
	now := t.now()
	if !ok || s.SampledAt > now.Add(planClockSkew).Unix() {
		return
	}
	read := slices.DeleteFunc(session.UsedWindowsOf(s), func(w session.UsedWindow) bool { return session.ResetTooFarAhead(w.ResetsAt, now) })
	if len(read) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if subject.AccountRef == "" {
		if subject.Login, ok = t.loginOf(subject, read, now); !ok {
			return
		}
	}
	a := t.subjects[subject]
	if a == nil {
		a = &accountUsage{SubscriptionUsage: session.SubscriptionUsage{QuotaSubject: subject}}
		t.subjects[subject] = a
	}
	last := a.stored().LastConfirmed()
	newest := s.SampledAt >= last
	plan, source := a.PlanType, a.Source
	if newest {
		a.Describe(s)
	}
	changed := plan != a.PlanType || source != a.Source
	aged := false
	for _, next := range read {
		c, o := a.take(next, last, now)
		changed, aged = changed || c, aged || o
	}
	if newest {
		changed = a.dropEnded(read, s.SampledAt) || changed
	}
	if changed || (aged && now.Sub(t.savedAt) >= accountAgeSaveInterval) {
		t.save(now)
	}
}

// loginOf numbers the unconfirmed login that the windows in read are of, a new
// one when it is none of those known (session.LoginOf). ok is false for a reading
// of none of them that is over by now: an old session goes on repeating it. The
// caller holds t.mu.
func (t *AccountUsageTracker) loginOf(subject session.QuotaSubject, read []session.UsedWindow, now time.Time) (login int, ok bool) {
	var logins []session.SubscriptionUsage
	for s, a := range t.subjects {
		if subject.Login = s.Login; s == subject {
			logins = append(logins, a.stored())
		}
	}
	if len(logins) == 0 {
		return 0, true
	}
	slices.SortFunc(logins, func(x, y session.SubscriptionUsage) int { return x.Login - y.Login })
	if i := session.LoginOf(logins, read); i >= 0 {
		return logins[i].Login, true
	}
	return logins[len(logins)-1].Login + 1, slices.ContainsFunc(read, func(w session.UsedWindow) bool { return !w.Over(now.Unix()) })
}

// ObserveCost takes in usd of API token cost that a session has added on
// account. It does nothing until the account has had a reading.
func (t *AccountUsageTracker) ObserveCost(state *session.SessionState, account session.PlanAccount, usd float64) {
	subject := session.QuotaSubject{Provider: account.Provider, AccountRef: account.Ref}
	if state.Metrics != nil {
		// A session that reports a separate limit uses that one.
		if q, ok := session.QuotaSubjectOf(state.Metrics.RateLimit); ok && q.Account() == account {
			subject = q
		}
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.subjects[subject]
	if a == nil || usd <= 0 {
		return
	}
	changed := false
	for _, w := range a.windows {
		w.addCost(costKey{state.SessionID, state.ParentSessionID, now.Unix() / 60}, usd)
		changed = w.share(now) || changed
	}
	if changed {
		t.save(now)
	}
}

// take folds next into the window of the same limit, or adds it. last is the
// sample time of the newest reading so far: a limit that one no longer had is
// not brought back by an old session file.
func (a *accountUsage) take(next session.UsedWindow, last int64, now time.Time) (changed, aged bool) {
	i := slices.IndexFunc(a.windows, func(w *openWindow) bool { return w.SameLimit(next) })
	if i < 0 && next.Over(last) {
		return false, false
	}
	if i < 0 {
		a.windows = append(a.windows, &openWindow{UsedWindow: next})
		return true, false
	}
	w := a.windows[i]
	was := w.UsedWindow
	taken, rise, begins := was.Take(next)
	w.UsedWindow = taken
	if begins {
		w.rises = nil
		w.dropCostsBefore(taken.SharedSince)
	}
	if rise > 0 {
		w.rises = append(w.rises, windowRise{points: rise, at: now})
	}
	shared := w.share(now)
	return shared || was.PlanWindow != taken.PlanWindow, was.ConfirmedAt != taken.ConfirmedAt
}

// dropEnded removes the windows that were over at the sample time of a newer
// reading without them. It reports whether there was one.
func (a *accountUsage) dropEnded(read []session.UsedWindow, sampledAt int64) bool {
	n := len(a.windows)
	a.windows = slices.DeleteFunc(a.windows, func(w *openWindow) bool {
		return w.Over(sampledAt) && !slices.ContainsFunc(read, w.SameLimit)
	})
	return len(a.windows) != n
}

func (w *openWindow) addCost(key costKey, usd float64) {
	if w.costs == nil {
		w.costs = map[costKey]float64{}
	}
	if _, known := w.costs[key]; !known {
		// Without readings no rise ever clears the costs.
		w.dropCostsBefore((key.minute - int64(w.Minutes)) * 60)
	}
	w.costs[key] += usd
}

func (w *openWindow) dropCostsBefore(start int64) {
	for key := range w.costs {
		if (key.minute+1)*60 <= start {
			delete(w.costs, key)
		}
	}
}

// share gives the rises that wait to the sessions that added cost, or does
// nothing while there are none. It reports whether it gave any.
func (w *openWindow) share(now time.Time) bool {
	w.rises = slices.DeleteFunc(w.rises, func(r windowRise) bool { return now.Sub(r.at) > planRiseGrace })
	if len(w.rises) == 0 || len(w.costs) == 0 {
		return false
	}
	var points float64
	for _, r := range w.rises {
		points += r.points
	}
	bySession, parents := map[string]float64{}, map[string]string{}
	for key, usd := range w.costs {
		bySession[key.sessionID] += usd
		parents[key.sessionID] = key.parentID
	}
	w.Sessions = cloneSessionPoints(w.Sessions)
	for id, part := range session.SplitPlanShare(points, bySession) {
		w.Give(id, parents[id], part)
	}
	w.rises = nil
	clear(w.costs)
	return true
}

// cloneSessionPoints keeps what Accounts handed out from changing.
func cloneSessionPoints(m map[string]session.SessionPoints) map[string]session.SessionPoints {
	out := make(map[string]session.SessionPoints, len(m)+1)
	for id, p := range m {
		out[id] = p
	}
	return out
}

func (a *accountUsage) stored() session.SubscriptionUsage {
	u := a.SubscriptionUsage
	u.Windows = make([]session.UsedWindow, 0, len(a.windows))
	for _, w := range a.windows {
		u.Windows = append(u.Windows, w.UsedWindow)
	}
	return u
}

// Accounts returns every account with a reading.
func (t *AccountUsageTracker) Accounts() []session.SubscriptionUsage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.accounts(t.now())
}

// accounts drops the accounts without a reading for accountUsageRetention and
// returns the others in a fixed order. The caller holds t.mu.
func (t *AccountUsageTracker) accounts(now time.Time) []session.SubscriptionUsage {
	out := []session.SubscriptionUsage{}
	for subject, a := range t.subjects {
		u := a.stored()
		if now.Sub(time.Unix(u.LastConfirmed(), 0)) > accountUsageRetention {
			delete(t.subjects, subject)
			continue
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(x, y session.SubscriptionUsage) int {
		key := func(u session.SubscriptionUsage) string {
			return strings.Join([]string{u.Provider, u.AccountRef, u.Scope, u.ID}, "\x00")
		}
		return cmp.Or(strings.Compare(key(x), key(y)), x.Login-y.Login)
	})
	return out
}

// save stores the windows. Ones that could not be read are never overwritten.
// The caller holds t.mu.
func (t *AccountUsageTracker) save(now time.Time) {
	t.savedAt = now
	if t.loadErr != nil {
		return // reported at the start
	}
	if err := t.store.Save(t.accounts(now)); err != nil {
		t.log.LogError("account-usage", "", fmt.Sprintf("failed to store the account windows: %v", err))
	}
}
