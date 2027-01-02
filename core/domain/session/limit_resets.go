package session

import (
	"cmp"
	"slices"
	"time"
)

// LimitResets are the limit resets an account has open: each one sets a used-up
// limit back to full before its normal reset time, once, and is lost when it expires
// (issue #2380). It is a fact about the account, like the reading it is part of.
//
// A reading without it says that the number is not known, which is never the same as
// none.
type LimitResets struct {
	// Available is how many are open, as the provider counts them.
	Available int64 `json:"available"`
	// List describes the open ones the provider gave details of, the next to expire
	// first. It can be shorter than Available: the provider may shorten it, or give
	// the number alone.
	List []LimitReset `json:"list,omitempty"`
	// SampledAt is when the provider said so, in Unix seconds.
	SampledAt int64 `json:"sampled_at"`
}

// LimitReset is one open limit reset.
type LimitReset struct {
	// Title is the provider's own words for what the reset refills. It can be empty.
	Title string `json:"title,omitempty"`
	// ExpiresAt is when the reset is lost, in Unix seconds. 0 means that it does not
	// expire.
	ExpiresAt int64 `json:"expires_at,omitempty"`
}

// LimitResetsMaxAge is how long an answer is shown when there is no newer one.
const LimitResetsMaxAge = 24 * time.Hour

// SortByExpiry puts the next reset to expire first, and those that do not expire
// last.
func (r *LimitResets) SortByExpiry() {
	slices.SortStableFunc(r.List, func(a, b LimitReset) int {
		if (a.ExpiresAt == 0) != (b.ExpiresAt == 0) {
			return cmp.Compare(b.ExpiresAt, a.ExpiresAt)
		}
		return cmp.Compare(a.ExpiresAt, b.ExpiresAt)
	})
}

// At is what is left of r at now, or nil when that is unknown. A reset is gone from
// its expiry time on, and the number falls with it: no new answer is needed for
// that. r itself stays as it is.
//
// Nothing is left of an answer that is LimitResetsMaxAge old. The same goes for one
// whose last reset has expired: the provider has not said that there are none now,
// and only the provider may say 0.
func (r LimitResets) At(now time.Time) *LimitResets {
	if now.Sub(time.Unix(r.SampledAt, 0)) >= LimitResetsMaxAge {
		return nil
	}
	open := make([]LimitReset, 0, len(r.List))
	for _, reset := range r.List {
		if reset.ExpiresAt == 0 || reset.ExpiresAt > now.Unix() {
			open = append(open, reset)
		}
	}
	if expired := len(r.List) - len(open); expired > 0 {
		r.Available -= int64(expired)
		if r.Available <= 0 {
			return nil
		}
	}
	r.List = open
	if len(open) == 0 {
		r.List = nil
	}
	return &r
}
