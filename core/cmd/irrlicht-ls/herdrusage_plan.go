package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"irrlicht/core/domain/session"
)

// accountRefOf names the account s runs on, as the accounts document does: the
// one its quota reading is confirmed for. The account of its plan share is no
// help, for the session can have lost that one since.
func accountRefOf(s *session.SessionState, unavailable map[string]string) *string {
	var account session.PlanAccount
	if m := s.Metrics; m != nil && m.RateLimit != nil {
		account = session.PlanAccount{Provider: m.RateLimit.Provider, Ref: m.RateLimit.ConfirmedAccountRef}
	}
	ref := strPtr(account.PublicRef())
	if ref == nil {
		unavailable["account_ref"] = cmp.Or(account.NoPublicRef(), "Irrlicht could not confirm which account this session runs on")
	}
	return ref
}

// planSharePath is the dotted path of a plan share below its session's prefix.
const planSharePath = "plan_share"

// planShareOf is s's share of its plan, recording under prefix why a value is
// null.
func planShareOf(s *session.SessionState, prefix string, unavailable map[string]string) *planShare {
	u := s.PlanUsage
	if u == nil {
		reason := "Irrlicht has counted no share of a plan for this session"
		if s.State == "" { // from the record of a session that has ended
			reason = "the session has ended, and Irrlicht does not keep its plan share"
		}
		unavailable[prefix+planSharePath] = reason
		return nil
	}
	share := &planShare{MonthPercent: session.RoundPoints(u.MonthShare * 100), UncoveredUSD: u.UncoveredUSD}
	if u.CostUSD == nil {
		unavailable[prefix+planSharePath+".usd"] = "no price is entered for this plan in Irrlicht"
		return share
	}
	usd := max(*u.CostUSD-u.UncoveredUSD, 0)
	share.USD = &usd
	return share
}

// entries is how many entries of d can be left out: every subagent, and every
// session.
func (d usageDoc) entries() int {
	n := len(d.Sessions)
	for _, s := range d.Sessions {
		n += len(s.Subagents)
	}
	return n
}

// without is d without its last n entries, which it counts: the subagents from
// the end first, then the sessions from the end.
func (d usageDoc) without(n int) usageDoc {
	if n == 0 {
		return d
	}
	left := session.LeftOut{}
	d.Sessions = slices.Clone(d.Sessions)
	for i := len(d.Sessions) - 1; i >= 0 && n > 0; i-- {
		s := &d.Sessions[i]
		cut := min(n, len(s.Subagents))
		keep := len(s.Subagents) - cut
		s.Unavailable = maps.Clone(s.Unavailable)
		for j := keep; j < len(s.Subagents); j++ {
			prefix := fmt.Sprintf("subagents.%d.", j)
			maps.DeleteFunc(s.Unavailable, func(field, _ string) bool { return strings.HasPrefix(field, prefix) })
		}
		s.Subagents = s.Subagents[:keep:keep]
		left.Subagents += cut
		n -= cut
	}
	left.Sessions = min(n, len(d.Sessions))
	d.Sessions = d.Sessions[:len(d.Sessions)-left.Sessions]
	d.Shortened = &left
	return d
}
