// account_usage.go is the rule behind GET /api/v1/accounts (issue #2374): how
// full each limit window of a subscription is, and which sessions filled it.
// Values and pure functions only: services.AccountUsageTracker keeps the state
// they work on.
package session

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

// PublicRef is a name for a that says nothing about its owner: the provider and
// the first 16 hex digits of a SHA-256 over the provider and the account id. It
// is the same on every machine. It is "" for no account, and for an account id
// that holds an email address, of which not even the hash is given out: who
// knows the address could tell that it is this one.
func (a PlanAccount) PublicRef() string {
	if a.IsZero() || strings.Contains(a.Ref, "@") {
		return ""
	}
	sum := sha256.Sum256([]byte(a.Provider + "\x00" + a.Ref))
	return a.Provider + ":" + hex.EncodeToString(sum[:])[:16]
}

// NoPublicRef is why a has no PublicRef, "" when it is no account at all.
func (a PlanAccount) NoPublicRef() string {
	if a.IsZero() || a.PublicRef() != "" {
		return ""
	}
	return "the account id holds an email address, which Irrlicht does not pass on"
}

// QuotaSubject is what a quota reading is about: a subscription, or a part of it
// with limits of its own. AccountRef is empty for a login Irrlicht could not
// confirm; Login then tells several of those apart (LoginOf).
type QuotaSubject struct {
	Provider   string `json:"provider"`
	AccountRef string `json:"account_ref,omitempty"`
	Scope      string `json:"quota_scope,omitempty"`
	ID         string `json:"quota_id,omitempty"`
	Login      int    `json:"login,omitempty"`
}

// Account is the login behind q, zero when it is not confirmed.
func (q QuotaSubject) Account() PlanAccount {
	if q.AccountRef == "" {
		return PlanAccount{}
	}
	return PlanAccount{Provider: q.Provider, Ref: q.AccountRef}
}

// QuotaSubjectOf is the subject of s. ok is false for a reading that says
// nothing new about a subscription: one that is only repeated because the last
// poll failed, and one without a confirmed provider.
func QuotaSubjectOf(s *RateLimitSnapshot) (q QuotaSubject, ok bool) {
	if s == nil || s.RetrievalFailure != "" || s.Provider == "" || s.AttributionQuality != AttributionQualityConfirmed {
		return QuotaSubject{}, false
	}
	q = QuotaSubject{Provider: s.Provider, AccountRef: s.ConfirmedAccountRef}
	// Any other scope goes with an id that changes at each start of the daemon.
	if s.QuotaScope == QuotaScopeModelGroup || s.QuotaScope == QuotaScopeLimit {
		q.Scope, q.ID = s.QuotaScope, s.QuotaID
	}
	return q, true
}

// SubscriptionUsage is what Irrlicht knows about the limits of one subject.
type SubscriptionUsage struct {
	QuotaSubject
	// PlanType is the plan as the agent or the provider names it.
	PlanType string `json:"plan_type,omitempty"`
	// Source is the ObservationSource of the last reading.
	Source  string       `json:"source,omitempty"`
	Windows []UsedWindow `json:"windows"`
}

// Describe takes over what s says about the plan itself.
func (u *SubscriptionUsage) Describe(s *RateLimitSnapshot) {
	u.PlanType = cmp.Or(s.PlanType, s.Product, u.PlanType)
	u.Source = cmp.Or(s.ObservationSource, u.Source)
}

// LastConfirmed is when a reading last told the state of any window.
func (u SubscriptionUsage) LastConfirmed() int64 {
	var last int64
	for _, w := range u.Windows {
		last = max(last, w.ConfirmedAt)
	}
	return last
}

// LoginOf picks the one of logins, whose accounts are not confirmed, that the
// windows of a reading are of, or -1. Nothing but the windows tells: two logins
// hardly ever have one that ends at the same time. It prefers a login with the
// same window over one that only could have it.
func LoginOf(logins []SubscriptionUsage, read []UsedWindow) int {
	possible := -1
	for i, u := range logins {
		same, known := u.hasWindowsOf(read)
		if same {
			return i
		}
		if !known && possible < 0 {
			possible = i
		}
	}
	return possible
}

// hasWindowsOf reports whether u is the login that read is of. It goes by the
// longest window that can tell. One cannot when it has ended, when it has no
// reset time, and while it is unused: an unused window begins anew with every
// reading.
func (u SubscriptionUsage) hasWindowsOf(read []UsedWindow) (same, known bool) {
	for _, next := range slices.SortedFunc(slices.Values(read), func(a, b UsedWindow) int { return b.Minutes - a.Minutes }) {
		i := slices.IndexFunc(u.Windows, next.SameLimit)
		if i < 0 {
			continue
		}
		w := u.Windows[i]
		unused := w.UsedPercent < minPlanRise && next.ResetsAt > w.ResetsAt
		if w.ResetsAt == 0 || next.ResetsAt == 0 || w.Over(next.SampledAt) || unused {
			continue
		}
		return abs64(next.ResetsAt-w.ResetsAt) <= sameWindowSeconds, true
	}
	return false, false
}

// UsedWindow is one limit window with the sessions that used it.
type UsedWindow struct {
	// PlanWindow is the highest reading of the window so far.
	PlanWindow
	Measure string `json:"measure,omitempty"`
	// ConfirmedAt is the sample time of the newest reading with that value.
	ConfirmedAt int64 `json:"confirmed_at"`
	// SharedSince is from when on rises are given to sessions.
	SharedSince int64 `json:"shared_since"`
	// Sessions are the points, percent of the window, of each session.
	Sessions map[string]SessionPoints `json:"sessions,omitempty"`
}

// SessionPoints is one session's part of a window.
type SessionPoints struct {
	ParentID string  `json:"parent_session_id,omitempty"`
	Points   float64 `json:"points"`
}

// UsedWindowsOf are the allowance windows of s, each as if it were the first
// reading. One without a length is left out, for it could not be told from the
// others, and so is one that was over when it was sampled.
func UsedWindowsOf(s *RateLimitSnapshot) []UsedWindow {
	var out []UsedWindow
	for i := range s.Windows {
		w := &s.Windows[i]
		if !w.IsSubscriptionAllowance() || w.WindowMinutes <= 0 || (w.ResetsAt > 0 && w.ResetsAt <= s.SampledAt) {
			continue
		}
		out = append(out, UsedWindow{
			PlanWindow: PlanWindow{
				Minutes: w.WindowMinutes, ResetsAt: max(w.ResetsAt, 0),
				UsedPercent: min(max(w.UsedPercent, 0), 100), SampledAt: s.SampledAt,
			},
			Measure: w.Measure, ConfirmedAt: s.SampledAt, SharedSince: s.SampledAt,
		})
	}
	return out
}

// SameLimit reports whether w and o are readings of the same limit, if perhaps
// of two windows after one another. Codex reports 299 and 10079 for 300 and
// 10080 (RateLimitWindow).
func (w UsedWindow) SameLimit(o UsedWindow) bool {
	return w.Measure == o.Measure && abs(w.Minutes-o.Minutes) <= 1
}

// Over reports whether the window has ended at the Unix time now. One without a
// reset time has for certain once its whole length has gone by.
func (w UsedWindow) Over(now int64) bool {
	if w.ResetsAt > 0 {
		return now >= w.ResetsAt
	}
	return now >= w.ConfirmedAt+w.length()
}

func (w UsedWindow) length() int64 { return int64(w.Minutes) * 60 }

// Take folds next, a reading of the same limit, into w. rise is how many points
// the window rose by, and begins whether next is the first reading of a new
// window: that one starts with no sessions, at SharedSince.
//
// PlanWindow.Advance has the rule for what counts. A reading it does not count
// renews ConfirmedAt when it has the same value for the same window. A lower one
// does not: an idle session goes on reporting what it last saw.
func (w UsedWindow) Take(next UsedWindow) (out UsedWindow, rise float64, begins bool) {
	if w.ResetsAt == 0 || next.ResetsAt == 0 {
		out, begins = w.takeWithoutReset(next)
		return out, 0, begins
	}
	counted, share := w.Advance(next.PlanWindow)
	if counted == w.PlanWindow {
		if next.UsedPercent > w.UsedPercent-minPlanRise && abs64(next.ResetsAt-w.ResetsAt) <= planResetTolerance {
			w.ConfirmedAt = max(w.ConfirmedAt, next.SampledAt)
		}
		return w, 0, false
	}
	begins = counted.ResetsAt-w.ResetsAt > planResetTolerance
	if begins {
		// A window can end early, so the last reading of the one before counts too.
		w.SharedSince = max(counted.ResetsAt-next.length(), w.ConfirmedAt)
		w.Sessions, w.ConfirmedAt = nil, 0
	}
	w.PlanWindow = counted
	w.ConfirmedAt = max(w.ConfirmedAt, next.SampledAt)
	return w, share / counted.months() * 100, begins
}

// takeWithoutReset is Take when one of the two has no reset time. Nothing tells
// then where a window ends, so the newest reading holds, no rise is counted and
// each one can be the first of a new window. While a window with a known end
// runs, a reading without one is left aside.
func (w UsedWindow) takeWithoutReset(next UsedWindow) (out UsedWindow, begins bool) {
	if next.SampledAt < w.ConfirmedAt || (w.ResetsAt > 0 && !w.Over(next.SampledAt)) {
		return w, false
	}
	return next, true
}

// Give adds points to a session.
func (w *UsedWindow) Give(sessionID, parentID string, points float64) {
	if w.Sessions == nil {
		w.Sessions = map[string]SessionPoints{}
	}
	s := w.Sessions[sessionID]
	s.ParentID = cmp.Or(parentID, s.ParentID)
	s.Points += points
	w.Sessions[sessionID] = s
}

// Unattributed is the part of the window no session stands for.
func (w UsedWindow) Unattributed() float64 {
	rest := w.UsedPercent
	for _, s := range w.Sessions {
		rest -= s.Points
	}
	return max(rest, 0)
}

func abs64(x int64) int64 { return max(x, -x) }
