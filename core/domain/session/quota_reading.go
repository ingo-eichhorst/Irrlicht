package session

import (
	"fmt"
	"hash/fnv"
	"math"
	"strings"
)

// QuotaRepeatSeconds is how often the quota log stores a value that stays the
// same. It is what tells "still 40%" from "nobody looked".
const QuotaRepeatSeconds = 60 * 60

// QuotaReading is one stored reading of one subscription (#2378): how full each
// of its limit windows was, and when that was seen. The quota log
// (filesystem.QuotaLog) keeps one per line.
type QuotaReading struct {
	TS       int64  `json:"ts"`
	Provider string `json:"provider"`
	// AccountRef is the confirmed account, empty when none was confirmed. Such
	// readings can come from more than one account.
	AccountRef string `json:"account_ref,omitempty"`
	// QuotaScope and QuotaID name the part of the plan the reading is about:
	// QuotaScopeModelGroup or QuotaScopeLimit. Empty for a reading of the whole
	// plan.
	QuotaScope string `json:"quota_scope,omitempty"`
	QuotaID    string `json:"quota_id,omitempty"`
	Product    string `json:"product,omitempty"`
	PlanType   string `json:"plan_type,omitempty"`
	// Windows are the allowance windows as they were reported.
	Windows []RateLimitWindow `json:"windows"`
	// FilledIn marks a reading taken from an old session file.
	FilledIn bool `json:"filled_in,omitempty"`
}

// QuotaReadingOf is the reading to store for s. ok is false for one that says
// nothing new about a subscription: one that is only repeated because the last
// poll failed or Claude Code's statusline came without a quota, one without a
// confirmed provider, and one without an allowance window, such as a prepaid
// balance.
func QuotaReadingOf(s *RateLimitSnapshot) (r QuotaReading, ok bool) {
	if s == nil || s.RetrievalFailure != "" || s.Provider == "" || s.AttributionQuality != AttributionQualityConfirmed {
		return QuotaReading{}, false
	}
	r = QuotaReading{
		TS: s.SampledAt, Provider: s.Provider, AccountRef: s.ConfirmedAccountRef,
		Product: s.Product, PlanType: s.PlanType,
	}
	// Any other scope goes with an id that changes at each start of the daemon.
	if s.QuotaScope == QuotaScopeModelGroup || s.QuotaScope == QuotaScopeLimit {
		r.QuotaScope, r.QuotaID = s.QuotaScope, s.QuotaID
	}
	for i := range s.Windows {
		if s.Windows[i].IsSubscriptionAllowance() {
			r.Windows = append(r.Windows, s.Windows[i])
		}
	}
	return r, len(r.Windows) > 0
}

// Subscription is what r is a reading of.
func (r QuotaReading) Subscription() string {
	return strings.Join([]string{r.Provider, r.AccountRef, r.QuotaScope, r.QuotaID}, "\x00")
}

// Hour is the clock hour r is from. The quota log stores a value once in each,
// and PlanHistories finds the second copy of a reading by it.
func (r QuotaReading) Hour() int64 { return r.TS / QuotaRepeatSeconds }

// Value identifies what r reports, apart from when. Providers send
// 14.000000000000002 for 14 and a reset time that moves by seconds, so a tenth
// of a percent and a minute are the smallest changes. The percentage is rounded
// down: 99.96 must not pass for 100.
//
// The product is left out. It comes from the account's login, and a session goes
// on reporting the same reading without it once somebody else is logged in.
func (r QuotaReading) Value() uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, "%q", r.PlanType)
	for _, w := range r.Windows {
		fmt.Fprintf(h, " %d %.0f %d %q %q", w.WindowMinutes, math.Floor(w.UsedPercent*10), w.ResetsAt/60, w.Measure, w.LimitKind)
	}
	return h.Sum64()
}
