package session

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// AccountsSchema is the version of AccountsDocument.
const AccountsSchema = 1

// AccountsDocument answers GET /api/v1/accounts and `irrlicht-ls
// --herdr-accounts` (#2374): the limits of every account Irrlicht knows. A value
// it cannot vouch for is null, with the reason in the nearest Unavailable under
// the field's dotted path.
type AccountsDocument struct {
	Schema      int               `json:"schema"`
	SampledAt   string            `json:"sampled_at"`
	Accounts    []AccountLimits   `json:"accounts"`
	Unavailable map[string]string `json:"unavailable,omitempty"`
	// Shortened is set when entries were left out to keep the document short.
	Shortened *LeftOut `json:"shortened,omitempty"`
}

// LeftOut counts what a shortened document does not list.
type LeftOut struct {
	Accounts  int `json:"accounts,omitempty"`
	Sessions  int `json:"sessions,omitempty"`
	Subagents int `json:"subagents,omitempty"`
}

// AccountLimits are the limits of one account, or of one part of its plan.
type AccountLimits struct {
	Provider   string  `json:"provider"`
	AccountRef *string `json:"account_ref"`
	PlanType   *string `json:"plan_type"`
	// LimitScope and LimitID name the part of the plan the limits hold for.
	// Without them they hold for all of it.
	LimitScope  string            `json:"limit_scope,omitempty"`
	LimitID     string            `json:"limit_id,omitempty"`
	Source      *string           `json:"source"`
	Windows     []AccountWindow   `json:"windows"`
	Unavailable map[string]string `json:"unavailable,omitempty"`
}

// AccountWindow is one limit window. UsedPercent is the sum of the points of
// Sessions, UnattributedPoints and LeftOut.
type AccountWindow struct {
	WindowMinutes int      `json:"window_minutes"`
	Measure       string   `json:"measure,omitempty"`
	UsedPercent   *float64 `json:"used_percent"`
	ResetsAt      *string  `json:"resets_at"`
	Expired       *bool    `json:"expired"`
	SampledAt     string   `json:"sampled_at"`
	AgeSeconds    int64    `json:"age_seconds"`
	// Sessions are the sessions that used the window, most points first.
	Sessions           []WindowSession `json:"sessions"`
	SessionsSince      *string         `json:"sessions_since"`
	UnattributedPoints *float64        `json:"unattributed_points"`
	// LeftOut are the sessions a shortened document does not list.
	LeftOut *WindowLeftOut `json:"left_out,omitempty"`
}

// WindowSession is one session's part of a window, in percent of the window.
type WindowSession struct {
	SessionID       string  `json:"session_id"`
	ParentSessionID string  `json:"parent_session_id,omitempty"`
	Points          float64 `json:"points"`
}

// WindowLeftOut sums up sessions that are not listed.
type WindowLeftOut struct {
	Sessions int     `json:"sessions"`
	Points   float64 `json:"points"`
}

// BuildAccountsDocument lists subs as they stand at now: confirmed accounts with
// a running window first, so that what is left out of a long document last is
// what matters most.
func BuildAccountsDocument(subs []SubscriptionUsage, now time.Time) AccountsDocument {
	doc := AccountsDocument{Schema: AccountsSchema, SampledAt: utc(now.Unix()), Accounts: []AccountLimits{}}
	subs = slices.DeleteFunc(slices.Clone(subs), func(u SubscriptionUsage) bool {
		return len(u.Windows) == 0 || isCoveredBy(u, subs, now.Unix())
	})
	rank := func(u SubscriptionUsage) int {
		switch running := u.running(now.Unix()); {
		case len(running) == 0:
			return 2
		case u.Account().IsZero():
			return 1
		}
		return 0
	}
	slices.SortFunc(subs, func(a, b SubscriptionUsage) int {
		return cmp.Or(rank(a)-rank(b), strings.Compare(a.Provider, b.Provider), strings.Compare(a.AccountRef, b.AccountRef),
			strings.Compare(a.Scope, b.Scope), strings.Compare(a.ID, b.ID), a.Login-b.Login)
	})
	for _, u := range subs {
		doc.Accounts = append(doc.Accounts, limitsOf(u, now.Unix()))
	}
	if len(doc.Accounts) == 0 {
		doc.Unavailable = map[string]string{"accounts": "Irrlicht has no reading of an account's limits"}
	}
	return doc
}

// running are the windows of u that have not ended at now.
func (u SubscriptionUsage) running(now int64) []UsedWindow {
	return slices.DeleteFunc(slices.Clone(u.Windows), func(w UsedWindow) bool { return w.Over(now) })
}

// sameWindowSeconds is how far apart two readings may put the end of one window
// to be taken for the same login's. Two accounts can well have windows that
// end within the same hour, so it is tighter than planResetTolerance. That
// constant's measurement found at most 237 s within one window.
const sameWindowSeconds = 5 * 60

// isCoveredBy reports whether u, whose account is not confirmed, adds nothing to
// a confirmed account in subs: each of its running windows is there too, as full
// or fuller. A session from before its account was confirmed leaves such a
// reading behind.
func isCoveredBy(u SubscriptionUsage, subs []SubscriptionUsage, now int64) bool {
	if !u.Account().IsZero() {
		return false
	}
	running := u.running(now)
	return slices.ContainsFunc(subs, func(c SubscriptionUsage) bool {
		if c.Account().IsZero() || c.Provider != u.Provider || c.Scope != u.Scope || c.ID != u.ID {
			return false
		}
		for _, w := range running {
			if !slices.ContainsFunc(c.Windows, func(o UsedWindow) bool {
				return w.SameLimit(o) && w.ResetsAt > 0 && abs64(w.ResetsAt-o.ResetsAt) <= sameWindowSeconds && o.UsedPercent >= w.UsedPercent
			}) {
				return false
			}
		}
		return true
	})
}

// Reasons of an AccountsDocument.
const (
	reasonUnconfirmed = "Irrlicht could not confirm which account this reading belongs to"
	reasonNoReset     = "the provider names no time at which the window resets"
)

func limitsOf(u SubscriptionUsage, now int64) AccountLimits {
	a := AccountLimits{
		Provider: u.Provider, LimitScope: u.Scope, LimitID: u.ID,
		Windows: []AccountWindow{}, Unavailable: map[string]string{},
	}
	text := func(field, value, reason string) *string {
		if value == "" {
			a.Unavailable[field] = reason
			return nil
		}
		return &value
	}
	a.AccountRef = text("account_ref", u.Account().PublicRef(), cmp.Or(u.Account().NoPublicRef(), reasonUnconfirmed))
	a.PlanType = text("plan_type", u.PlanType, "the reading names no plan")
	a.Source = text("source", u.Source, "the reading does not say where it comes from")
	for i, w := range slices.SortedFunc(slices.Values(u.Windows), func(x, y UsedWindow) int {
		return cmp.Or(x.Minutes-y.Minutes, strings.Compare(x.Measure, y.Measure))
	}) {
		a.Windows = append(a.Windows, windowOf(w, now, u.Account().IsZero(), func(field, reason string) {
			a.Unavailable[fmt.Sprintf("windows.%d.%s", i, field)] = reason
		}))
	}
	return a
}

// windowOf is w as it stands at now. null records why a field is null.
func windowOf(w UsedWindow, now int64, unconfirmed bool, null func(field, reason string)) AccountWindow {
	out := AccountWindow{
		WindowMinutes: w.Minutes, Measure: w.Measure,
		SampledAt: utc(w.ConfirmedAt), AgeSeconds: max(now-w.ConfirmedAt, 0),
	}
	over := w.Over(now)
	if w.ResetsAt > 0 {
		at := utc(w.ResetsAt)
		out.ResetsAt = &at
	} else {
		null("resets_at", reasonNoReset)
	}
	if over || w.ResetsAt > 0 {
		out.Expired = &over
	} else {
		null("expired", reasonNoReset)
	}

	noSessions := ""
	switch {
	case over:
		noSessions = "the window has ended, and Irrlicht has no reading of the one after it"
		null("used_percent", noSessions)
	case unconfirmed:
		noSessions = reasonUnconfirmed
	case w.ResetsAt == 0:
		noSessions = reasonNoReset
	}
	if !over {
		used := RoundPoints(w.UsedPercent)
		out.UsedPercent = &used
	}
	if noSessions != "" {
		for _, field := range []string{"sessions", "sessions_since", "unattributed_points"} {
			null(field, noSessions)
		}
		return out
	}
	since, rest := utc(w.SharedSince), RoundPoints(w.Unattributed())
	out.SessionsSince, out.UnattributedPoints = &since, &rest
	out.Sessions = []WindowSession{}
	for _, id := range slices.Sorted(maps.Keys(w.Sessions)) {
		s := w.Sessions[id]
		out.Sessions = append(out.Sessions, WindowSession{SessionID: id, ParentSessionID: s.ParentID, Points: RoundPoints(s.Points)})
	}
	slices.SortStableFunc(out.Sessions, func(x, y WindowSession) int { return cmp.Compare(y.Points, x.Points) })
	return out
}

// RoundPoints rounds away floating-point noise such as 14.000000000000002.
func RoundPoints(x float64) float64 { return math.Round(x*10000) / 10000 }

func utc(unix int64) string { return time.Unix(unix, 0).UTC().Format(time.RFC3339) }
