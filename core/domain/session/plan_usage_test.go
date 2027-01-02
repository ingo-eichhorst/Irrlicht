package session

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

const (
	planHour  = int64(3600)
	planDay   = 24 * planHour
	planStart = int64(1_800_000_000)

	fiveHours = 300
	sevenDays = 10080
	thirtyDay = 43200
)

// planReading is a reading of one subscription window, offsets in seconds
// from planStart.
func planReading(minutes int, sampled, resets int64, percent float64) *RateLimitSnapshot {
	return &RateLimitSnapshot{
		SampledAt: planStart + sampled,
		Windows:   []RateLimitWindow{{WindowMinutes: minutes, ResetsAt: planStart + resets, UsedPercent: percent}},
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestPlanWindowAdvance(t *testing.T) {
	week := 7 * planDay
	for _, tc := range []struct {
		name     string
		readings []*RateLimitSnapshot
		usd      float64 // all rises on a $100 plan
	}{
		{"1% of a monthly window is $1.00", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 10), planReading(thirtyDay, 60, 20*planDay, 11)}, 1},
		{"1% of 28 days is a full month too", []*RateLimitSnapshot{
			planReading(28*24*60, 0, 20*planDay, 10), planReading(28*24*60, 60, 20*planDay, 11)}, 1},
		{"1% of 7 days is $0.23", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 10), planReading(sevenDays, 60, week, 11)}, 10080.0 / 43830},
		{"the first reading only sets the start", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 80)}, 0},
		{"after a reset the whole new value counts", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 1000, 90), planReading(thirtyDay, 2000, 1000+30*planDay, 3)}, 3},
		{"a lower value is ignored and not counted again", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 10), planReading(thirtyDay, 60, 20*planDay, 12),
			planReading(thirtyDay, 120, 20*planDay, 11), planReading(thirtyDay, 180, 20*planDay, 12)}, 2},
		{"an older reading is ignored, higher or not", []*RateLimitSnapshot{
			planReading(thirtyDay, 100, 20*planDay, 10), planReading(thirtyDay, 50, 20*planDay, 15)}, 0},
		// SampledAt is a whole second, and two sessions can report within one.
		{"of two readings in one second the higher one counts", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 10), planReading(thirtyDay, 60, 20*planDay, 11),
			planReading(thirtyDay, 60, 20*planDay, 13)}, 3},
		{"of two readings in one second the lower one changes nothing", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 10), planReading(thirtyDay, 60, 20*planDay, 13),
			planReading(thirtyDay, 60, 20*planDay, 11), planReading(thirtyDay, 60, 20*planDay, 13)}, 3},
		{"old and new window in one second, old first", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 100, 90), planReading(thirtyDay, 60, 100, 92),
			planReading(thirtyDay, 60, 100+30*planDay, 3)}, 5},
		{"old and new window in one second, new first", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 100, 90), planReading(thirtyDay, 60, 100+30*planDay, 3),
			planReading(thirtyDay, 60, 100, 92)}, 3},
		{"two window lengths in one second, short first", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 20), planReading(fiveHours, 60, planHour, 90),
			planReading(sevenDays, 60, week, 21)}, 10080.0 / 43830},
		{"two window lengths in one second, long first", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 20), planReading(sevenDays, 60, week, 21),
			planReading(fiveHours, 60, planHour, 90)}, 10080.0 / 43830},
		{"a jittering reset time is the same window", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 10), planReading(sevenDays, 60, week+60, 11),
			planReading(sevenDays, 120, week+237, 12), planReading(sevenDays, 180, week, 13)}, 3 * 10080.0 / 43830},
		{"a reset time one hour away is the same window", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 10*planDay, 10), planReading(thirtyDay, 60, 10*planDay+planHour, 11),
			planReading(thirtyDay, 120, 10*planDay, 12)}, 2},
		{"a reset time over an hour later is the next window", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 10*planDay, 10), planReading(thirtyDay, 60, 10*planDay+planHour+1, 11)}, 11},
		{"a window that ended early is over", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 23), planReading(sevenDays, 60, week+53*planHour, 0),
			planReading(sevenDays, 120, week+53*planHour, 3)}, 3 * 10080.0 / 43830},
		// An idle session goes on reporting it with a new sample time.
		{"the window that ended early does not come back", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 23), planReading(sevenDays, 60, week+53*planHour, 3),
			planReading(sevenDays, 120, week, 24), planReading(sevenDays, 180, week+53*planHour, 4)}, 4 * 10080.0 / 43830},
		{"the window before does not count", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 10), planReading(thirtyDay, 60, 5*planDay, 95)}, 0},
		{"a window that is already over does not count", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 10), planReading(thirtyDay, 21*planDay, 20*planDay, 40)}, 0},
		{"10079 minutes are the same window as 10080", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 10), planReading(sevenDays-1, 60, week, 11)}, 10079.0 / 43830},
		{"rounding noise is not a rise", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 14), planReading(thirtyDay, 60, 20*planDay, 14.000000000000002)}, 0},
		{"a longer window takes over as a new start", []*RateLimitSnapshot{
			planReading(fiveHours, 0, planHour, 50), planReading(sevenDays, 60, week, 20), planReading(sevenDays, 120, week, 21)}, 10080.0 / 43830},
		{"a shorter window does not replace a running one", []*RateLimitSnapshot{
			planReading(sevenDays, 0, week, 20), planReading(fiveHours, 60, planHour, 1), planReading(fiveHours, 120, planHour, 90),
			planReading(sevenDays, 180, week, 21)}, 10080.0 / 43830},
		{"a shorter window takes over once the longer one is over", []*RateLimitSnapshot{
			planReading(sevenDays, 0, planHour, 20), planReading(fiveHours, 2*planHour, 5*planHour, 10),
			planReading(fiveHours, 3*planHour, 5*planHour, 30)}, 20 * 300.0 / 43830},
		{"more than 100% counts as 100%", []*RateLimitSnapshot{
			planReading(thirtyDay, 0, 20*planDay, 99), planReading(thirtyDay, 60, 20*planDay, 130)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w PlanWindow
			var usd float64
			for _, r := range tc.readings {
				next, ok := PlanWindowOf(r)
				if !ok {
					continue
				}
				var rise float64
				w, rise = w.Advance(next)
				if rise < 0 {
					t.Errorf("a rise of %v: a later rise up to the old level would count twice", rise)
				}
				usd += rise * 100
			}
			if !near(usd, tc.usd) {
				t.Errorf("rises on a $100 plan = %v, want %v", usd, tc.usd)
			}
		})
	}
}

// Two windows in one reading: only the longest allowance counts, and windows
// that are no allowance or have no reset time never do.
func TestPlanWindowOf_LongestSubscriptionAllowance(t *testing.T) {
	later := planStart + planDay
	w, ok := PlanWindowOf(&RateLimitSnapshot{SampledAt: planStart, Windows: []RateLimitWindow{
		{WindowMinutes: fiveHours, ResetsAt: later, UsedPercent: 70},
		{WindowMinutes: sevenDays, ResetsAt: later, UsedPercent: 20},
		{WindowMinutes: thirtyDay, UsedPercent: 30},                                                  // no reset time
		{WindowMinutes: thirtyDay, ResetsAt: later, UsedPercent: 40, LimitKind: LimitKindThroughput}, // not an allowance
	}})
	if want := (PlanWindow{Minutes: sevenDays, ResetsAt: later, UsedPercent: 20, SampledAt: planStart}); !ok || w != want {
		t.Errorf("PlanWindowOf = %+v, %v, want %+v", w, ok, want)
	}
	allowance := []RateLimitWindow{{WindowMinutes: sevenDays, ResetsAt: later, UsedPercent: 60}}
	for name, s := range map[string]*RateLimitSnapshot{
		"nil": nil, "empty": {SampledAt: planStart},
		"separate limit": {SampledAt: planStart, Windows: allowance, QuotaScope: QuotaScopeLimit, QuotaID: "x"},
		"model group":    {SampledAt: planStart, Windows: allowance, QuotaScope: QuotaScopeModelGroup, QuotaID: "x"},
	} {
		if w, ok := PlanWindowOf(s); ok {
			t.Errorf("%s reading gave a window: %+v", name, w)
		}
	}
}

func TestSplitPlanShare(t *testing.T) {
	got := SplitPlanShare(0.04, map[string]float64{"a": 3, "b": 1})
	if len(got) != 2 || !near(got["a"], 0.03) || !near(got["b"], 0.01) {
		t.Errorf("split = %v, want a 0.03, b 0.01", got)
	}
	if got := SplitPlanShare(0.04, nil); len(got) != 0 {
		t.Errorf("split without costs = %v, want nothing", got)
	}
}

func TestPlanPrices(t *testing.T) {
	prices := PlanPrices(nil).Set("2026-03-10", 100).Set("2026-05-01", 200).Set("2026-04-01", 20).Set("2026-05-01", 250)
	if want := (PlanPrices{{"2026-03-10", 100}, {"2026-04-01", 20}, {"2026-05-01", 250}}); !slices.Equal(prices, want) {
		t.Fatalf("prices = %v, want %v", prices, want)
	}
	for day, want := range map[string]float64{
		"2026-01-01": 100, "2026-03-10": 100, "2026-03-31": 100, "2026-04-01": 20, "2026-05-01": 250, "2027-01-01": 250,
	} {
		if got, ok := prices.On(day); !ok || got != want {
			t.Errorf("price on %s = %v, %v, want %v", day, got, ok, want)
		}
	}
	if got, ok := (PlanPrices{}).At(planStart); ok {
		t.Errorf("no prices gave %v", got)
	}
}

func TestValidPlanPrice(t *testing.T) {
	for usd, want := range map[float64]bool{20: true, 0.01: true, 0: false, -1: false, math.Inf(1): false, math.Inf(-1): false} {
		if ValidPlanPrice(usd) != want {
			t.Errorf("ValidPlanPrice(%v) = %v, want %v", usd, !want, want)
		}
	}
	if ValidPlanPrice(math.NaN()) {
		t.Error("NaN is a valid price")
	}
}

// A share is priced with the price of the day it was counted on, and adding to
// a usage leaves the value it came from alone: that one may be on a session
// another goroutine is reading.
func TestPlanUsage_AddAndPrice(t *testing.T) {
	first := PlanUsage{PlanAccount: PlanAccount{Provider: "p", Ref: "acct"}}.Add("2026-03-31", 0.01)
	second := first.Add("2026-03-31", 0.01).Add("2026-04-01", 0.03)
	if first.MonthShare != 0.01 || first.Days[0].Share != 0.01 || len(first.Days) != 1 {
		t.Errorf("Add changed the usage it was called on: %+v", first)
	}
	if !near(second.MonthShare, 0.05) || len(second.Days) != 2 {
		t.Errorf("usage = %+v, want 0.05 over two days", second)
	}
	priced := second.Priced(PlanPrices{{"2026-01-01", 100}, {"2026-04-01", 200}})
	if priced.CostUSD == nil || !near(*priced.CostUSD, 0.02*100+0.03*200) {
		t.Errorf("cost = %v, want 8", priced.CostUSD)
	}
	if got := priced.Priced(nil); got.CostUSD != nil {
		t.Errorf("cost without a price = %v, want none", *got.CostUSD)
	}
}

// Over random readings and costs, everything handed to sessions plus what
// stays outside is the sum of the rises, and no share is negative. The rises
// themselves are checked against a plain maximum per window.
func TestPlanShare_Property(t *testing.T) {
	rng := rand.New(rand.NewPCG(2369, 1))
	for run := range 300 {
		minutes := []int{fiveHours, sevenDays, thirtyDay}[rng.IntN(3)]
		length := int64(minutes) * 60
		var w PlanWindow
		var total, handedOut, outside float64
		now, resets := planStart, planStart+length
		highest, started := 0.0, false
		var want float64
		for range 60 {
			now += 1 + rng.Int64N(length/20)
			if now >= resets {
				resets += length * (1 + (now-resets)/length)
				highest = 0
			}
			jitter := rng.Int64N(61) - 30
			next, ok := PlanWindowOf(&RateLimitSnapshot{SampledAt: now, Windows: []RateLimitWindow{{
				WindowMinutes: minutes, ResetsAt: resets + jitter, UsedPercent: float64(rng.IntN(101))}}})
			if !ok {
				continue // the jitter put the reset before the sample
			}
			var rise float64
			w, rise = w.Advance(next)
			if started {
				want += max(0, next.UsedPercent-highest) / 100 * next.months()
			}
			started, highest = true, max(highest, next.UsedPercent)
			if rise < 0 {
				t.Fatalf("run %d: negative rise %v", run, rise)
			}
			total += rise

			costs := map[string]float64{}
			for _, id := range []string{"a", "b", "c"}[:rng.IntN(4)] {
				costs[id] = 0.01 + rng.Float64()*5
			}
			parts := SplitPlanShare(rise, costs)
			if len(parts) == 0 {
				outside += rise
			}
			for id, p := range parts {
				if p < 0 {
					t.Fatalf("run %d: negative share %v for %s", run, p, id)
				}
				handedOut += p
			}
		}
		if !near(total, handedOut+outside) {
			t.Fatalf("run %d: rises %v, handed out %v, outside %v", run, total, handedOut, outside)
		}
		if !near(total, want) {
			t.Fatalf("run %d: rises %v, want %v from the highest values", run, total, want)
		}
	}
}
