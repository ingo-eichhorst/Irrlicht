// plan_usage.go is the rule that turns the quota percentages of a subscription
// into each session's share of the plan's price (issue #2369). Pure functions
// and values only: services.PlanUsageTracker keeps the state they work on.
package session

import (
	"math"
	"slices"
	"strings"
	"time"
)

const (
	// minutesPerMonth is a twelfth of a year of 365.25 days.
	minutesPerMonth = 43830
	// fullMonthMinutes is the shortest window that counts as a whole month,
	// so 1% of a monthly window is exactly 1% of the monthly price.
	fullMonthMinutes = 28 * 24 * 60
	// minPlanRise is the smallest rise, in percentage points, that counts as
	// one. Providers send 14.000000000000002 for 14 (RateLimitWindow).
	minPlanRise = 0.001
	// planResetTolerance is how many seconds the reset times of two readings of
	// one window may differ. It is not a part of the window's length, because a
	// 7-day window can end days early. Measured on 2027-01-01 by comparing the
	// reset times of neighbouring readings, 35,624 seven-day ones from the Codex
	// session files of one host: 33,001 pairs had the same time, 2,561 differed
	// by up to 5 s, 9 by up to 60 s, 1 by up to 10 minutes, and 51 by more than
	// an hour. Inside one window the time stayed within 237 s of its first value.
	// How much Claude's reset time jitters has not been measured.
	planResetTolerance = 60 * 60
)

// PlanAccount is one subscription login: the billing provider and the
// account reference confirmed for it.
type PlanAccount struct {
	Provider string `json:"provider"`
	Ref      string `json:"account_ref"`
}

// IsZero reports whether a names no account.
func (a PlanAccount) IsZero() bool { return a.Provider == "" || a.Ref == "" }

// Key is the account as one string, the form a cost row stores.
func (a PlanAccount) Key() string {
	if a.IsZero() {
		return ""
	}
	return a.Provider + "/" + a.Ref
}

// PlanAccountOfKey is the account whose Key is key.
func PlanAccountOfKey(key string) PlanAccount {
	provider, ref, _ := strings.Cut(key, "/")
	return PlanAccount{Provider: provider, Ref: ref}
}

// Plan is the subscription behind one account.
type Plan struct {
	PlanAccount
	// Product is the plan's name as the agent reports it, "" when it has none.
	Product string     `json:"product,omitempty"`
	Prices  PlanPrices `json:"prices,omitempty"`
	// Window is the last reading counted. It is stored so that a restart does
	// not count a rise a second time.
	Window PlanWindow `json:"window"`
}

// PlanWindow is what one quota reading says about the account's longest
// subscription-allowance window. The zero value means "no reading yet".
type PlanWindow struct {
	Minutes     int     `json:"window_minutes"`
	ResetsAt    int64   `json:"resets_at"`
	UsedPercent float64 `json:"used_percent"`
	SampledAt   int64   `json:"sampled_at"`
}

// PlanWindowOf returns the longest subscription-allowance window of s. A
// reading with a QuotaScope does not count: 1% of a limit for some models is not
// 1% of the plan, and its reset time would pass for the plan's.
func PlanWindowOf(s *RateLimitSnapshot) (PlanWindow, bool) {
	if s == nil || s.QuotaScope != "" {
		return PlanWindow{}, false
	}
	return longestPlanWindow(s.Windows, s.SampledAt)
}

// longestPlanWindow is the longest subscription-allowance window in windows. A
// window with no reset time, or one that was already over when it was sampled,
// does not count: an idle session goes on reporting the window it last saw.
func longestPlanWindow(windows []RateLimitWindow, sampledAt int64) (PlanWindow, bool) {
	var longest PlanWindow
	for i := range windows {
		w := &windows[i]
		if !w.IsSubscriptionAllowance() || w.ResetsAt <= sampledAt || w.WindowMinutes <= longest.Minutes {
			continue
		}
		longest = PlanWindow{
			Minutes:     w.WindowMinutes,
			ResetsAt:    w.ResetsAt,
			UsedPercent: min(max(w.UsedPercent, 0), 100),
			SampledAt:   sampledAt,
		}
	}
	return longest, longest.Minutes > 0
}

// months is how much of a month the whole window is worth.
func (w PlanWindow) months() float64 {
	if w.Minutes >= fullMonthMinutes {
		return 1
	}
	return float64(w.Minutes) / minutesPerMonth
}

// planStep is what the next reading of an account is to the one counted so far.
type planStep int

const (
	// planStepNone: an older reading, or one of an earlier or a shorter window.
	planStepNone planStep = iota
	// planStepStart: the first reading, or the first one of a window of another
	// length.
	planStepStart
	// planStepNext: the next window of the same length.
	planStepNext
	// planStepSame: the same window.
	planStepSame
)

// step is the one rule for where a window begins. Advance counts by it, and
// PlanHistories draws by it.
//
//   - A reading that is older changes nothing: the readings of one account
//     arrive through several sessions and out of order. One of the same second
//     counts like a newer one.
//   - A reset time more than planResetTolerance later is the next window. One
//     that much earlier is an earlier window, which an idle session goes on
//     reporting with a new sample time; it changes nothing.
//   - A longer window takes over as a new starting point. A shorter one does
//     so only once the longer one is over, because a provider may leave a
//     window out of a reading.
func (w PlanWindow) step(next PlanWindow) planStep {
	if w.Minutes == 0 {
		return planStepStart
	}
	if next.SampledAt < w.SampledAt {
		return planStepNone
	}
	// Codex reports 299 and 10079 for 300 and 10080 (RateLimitWindow).
	switch longer := next.Minutes - w.Minutes; {
	case longer > 1, longer < -1 && next.SampledAt >= w.ResetsAt:
		return planStepStart
	case longer < -1:
		return planStepNone
	}
	moved := next.ResetsAt - w.ResetsAt
	if moved < -planResetTolerance {
		return planStepNone
	}
	if moved > planResetTolerance {
		return planStepNext
	}
	return planStepSame
}

// Advance folds the next reading of the same account into w, the reading
// counted so far. It returns the reading to count from now on and the rise
// between the two as a share of a month of the plan, 0 when there is none: a
// starting point has no rise, the next window starts at 0, and a reading that is
// not higher than the highest one seen in its window changes nothing.
func (w PlanWindow) Advance(next PlanWindow) (PlanWindow, float64) {
	counted := w.UsedPercent
	switch w.step(next) {
	case planStepNone:
		return w, 0
	case planStepStart:
		return next, 0
	case planStepNext:
		counted = 0
	case planStepSame:
		if next.UsedPercent-counted < minPlanRise {
			return w, 0
		}
	}
	return next, (next.UsedPercent - counted) / 100 * next.months()
}

// SplitPlanShare divides share among sessions in proportion to the API token
// cost each one added. costs holds only positive amounts.
func SplitPlanShare(share float64, costs map[string]float64) map[string]float64 {
	var total float64
	for _, c := range costs {
		total += c
	}
	parts := make(map[string]float64, len(costs))
	if total <= 0 {
		return parts
	}
	for id, c := range costs {
		parts[id] = share * c / total
	}
	return parts
}

// PlanUsage is the part of its subscription a session has used.
type PlanUsage struct {
	PlanAccount
	// MonthShare is the cumulative share of one month of the plan: 0.01 is 1%
	// of the monthly price.
	MonthShare float64 `json:"month_share"`
	// Days splits MonthShare by the local day it was counted on, so that a
	// price entered or changed later prices each day on its own.
	Days []PlanDayShare `json:"days,omitempty"`
	// UncoveredUSD is the API token cost no share stands for: what the session
	// cost before its account's first reading and after it lost the account.
	UncoveredUSD float64 `json:"uncovered_usd,omitempty"`
	// CostUSD is what the session costs: the share at the prices of its days
	// plus UncoveredUSD. nil while no price is known for the account.
	CostUSD *float64 `json:"cost_usd,omitempty"`
}

// PlanDayShare is the share counted on one local day ("2027-01-01").
type PlanDayShare struct {
	Day   string  `json:"day"`
	Share float64 `json:"share"`
}

// Account is the login the share belongs to; zero for a nil usage.
func (u *PlanUsage) Account() PlanAccount {
	if u == nil {
		return PlanAccount{}
	}
	return u.PlanAccount
}

// Add returns u with share counted on day. u itself is not changed.
func (u PlanUsage) Add(day string, share float64) PlanUsage {
	u.MonthShare += share
	u.Days = slices.Clone(u.Days)
	if n := len(u.Days); n > 0 && u.Days[n-1].Day == day {
		u.Days[n-1].Share += share
	} else {
		u.Days = append(u.Days, PlanDayShare{Day: day, Share: share})
	}
	return u
}

// Priced returns u with CostUSD worked out from prices.
func (u PlanUsage) Priced(prices PlanPrices) PlanUsage {
	u.CostUSD = nil
	if len(prices) == 0 {
		return u
	}
	usd := u.UncoveredUSD
	for _, d := range u.Days {
		monthly, _ := prices.On(d.Day)
		usd += d.Share * monthly
	}
	u.CostUSD = &usd
	return u
}

// PlanPrice is a plan's monthly price from one local day on.
type PlanPrice struct {
	From       string  `json:"from"`
	MonthlyUSD float64 `json:"monthly_usd"`
}

// PlanPrices is the price history of one account, earliest day first.
type PlanPrices []PlanPrice

// ValidPlanPrice reports whether usd can be a monthly price.
func ValidPlanPrice(usd float64) bool {
	return usd > 0 && !math.IsInf(usd, 1)
}

// PlanDay is the local day of a Unix time, the form prices and shares use.
func PlanDay(ts int64) string {
	return time.Unix(ts, 0).Format(time.DateOnly)
}

// On returns the price of day. A price holds until the next one, and the
// first also holds for the days before it. ok is false without any price.
func (p PlanPrices) On(day string) (usd float64, ok bool) {
	if len(p) == 0 {
		return 0, false
	}
	usd = p[0].MonthlyUSD
	for _, price := range p {
		if price.From <= day {
			usd = price.MonthlyUSD
		}
	}
	return usd, true
}

// At is On for a Unix time.
func (p PlanPrices) At(ts int64) (usd float64, ok bool) {
	if len(p) < 2 {
		return p.Current() // none, or the same on every day
	}
	return p.On(PlanDay(ts))
}

// Current is the price entered last. ok is false without any price.
func (p PlanPrices) Current() (usd float64, ok bool) {
	if len(p) == 0 {
		return 0, false
	}
	return p[len(p)-1].MonthlyUSD, true
}

// Set returns p with usd as the price from day on. It replaces a price that
// starts on the same day, so a typing error can be corrected.
func (p PlanPrices) Set(day string, usd float64) PlanPrices {
	byDay := func(e PlanPrice, day string) int { return strings.Compare(e.From, day) }
	out := slices.Clone(p)
	i, found := slices.BinarySearchFunc(out, day, byDay)
	if found {
		out[i].MonthlyUSD = usd
		return out
	}
	return slices.Insert(out, i, PlanPrice{From: day, MonthlyUSD: usd})
}
