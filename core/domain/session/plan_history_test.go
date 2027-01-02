package session

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// reading is a stored reading of account a at the given hour after planStart,
// with one 7-day window that ends at the hour reset.
func reading(hour, reset, used float64, change ...func(*QuotaReading)) QuotaReading {
	at := func(h float64) int64 { return planStart + int64(h*float64(planHour)) }
	r := QuotaReading{
		TS: at(hour), Provider: ProviderAnthropic, AccountRef: "a",
		Windows: []RateLimitWindow{{WindowMinutes: sevenDays, ResetsAt: at(reset), UsedPercent: used}},
	}
	for _, c := range change {
		c(&r)
	}
	return r
}

func length(minutes int) func(*QuotaReading) {
	return func(r *QuotaReading) { r.Windows[0].WindowMinutes = minutes }
}

func account(ref string) func(*QuotaReading) {
	return func(r *QuotaReading) { r.AccountRef = ref }
}

// drawn writes h in hours after planStart: "0-168 40%", with "+" behind a figure
// that is at least that, "…" behind the running window, and "168-200 gap".
func drawn(h PlanHistory) string {
	hour := func(ts int64) string { return fmt.Sprintf("%g", float64(ts-planStart)/float64(planHour)) }
	type part struct {
		start int64
		text  string
	}
	var parts []part
	for _, w := range h.Windows {
		text := fmt.Sprintf("%s-%s %v%%", hour(w.Start), hour(w.End), w.UsedPercent)
		if w.AtLeast {
			text += "+"
		}
		if w.Running {
			text += "…"
		}
		parts = append(parts, part{w.Start, text})
	}
	for _, g := range h.Gaps {
		parts = append(parts, part{g.Start, hour(g.Start) + "-" + hour(g.End) + " gap"})
	}
	slices.SortFunc(parts, func(a, b part) int { return int(a.start - b.start) })
	var out []string
	for _, p := range parts {
		out = append(out, p.text)
	}
	return strings.Join(out, ", ")
}

func summary(h PlanHistory) string {
	average := "none"
	if h.AveragePercent != nil {
		average = fmt.Sprintf("%v%%", *h.AveragePercent)
		if h.AverageAtLeast {
			average += "+"
		}
	}
	return fmt.Sprintf("average %s of %d, full %d", average, h.FinishedWindows, h.FullWindows)
}

func TestPlanHistories_Windows(t *testing.T) {
	const week = 168.0
	for _, tc := range []struct {
		name            string
		readings        []QuotaReading
		start, end, now float64 // hours after planStart
		drawn, summary  string
	}{
		{"the highest percentage of a window",
			[]QuotaReading{reading(1, week, 5), reading(50, week, 40), reading(60, week, 38), reading(167.5, week, 41)}, 0, 168, 168,
			"0-168 41%", "average 41% of 1, full 0"},
		{"the running window is not in the average",
			[]QuotaReading{reading(167.5, week, 60), reading(170, 2*week, 3)}, 0, 200, 200,
			"0-168 60%, 168-336 3%…", "average 60% of 1, full 0"},
		{"only a running window has no average",
			[]QuotaReading{reading(1, week, 5)}, 0, 10, 10, "0-168 5%…", "average none of 0, full 0"},
		{"an early reset starts a new window, and both count by their length",
			[]QuotaReading{reading(41.5, week, 80), reading(42, 42+week, 1), reading(209.5, 42+week, 20)}, 0, 210, 210,
			"0-42 80%, 42-210 20%", "average 32% of 2, full 0"},
		{"a reset time that moves by seconds does not",
			[]QuotaReading{reading(1, week, 5), reading(2, week+0.001, 6), reading(3, week, 7)}, 0, 10, 10,
			"0-168 7%…", "average none of 0, full 0"},
		{"the window before does not come back",
			[]QuotaReading{reading(41.5, week, 80), reading(42, 42+week, 1), reading(43, week, 81)}, 0, 50, 50,
			"0-42 80%, 42-210 1%…", "average 80% of 1, full 0"},
		{"a time without a window is a gap, and not 0%",
			[]QuotaReading{reading(1, week, 40), reading(300, 290+week, 7)}, -24, 310, 310,
			"-24-0 gap, 0-168 40%+, 168-290 gap, 290-458 7%…", "average 40%+ of 1, full 0"},
		{"a gap ends now, and not in the future",
			[]QuotaReading{reading(1, week, 40)}, 0, 400, 200, "0-168 40%+, 168-200 gap", "average 40%+ of 1, full 0"},
		{"a pause of less than an hour is no gap",
			[]QuotaReading{reading(1, week, 40), reading(169, 169+week, 7)}, 0, 200, 200,
			"0-168 40%+, 169-337 7%…", "average 40%+ of 1, full 0"},
		{"last seen an hour before the end is complete",
			[]QuotaReading{reading(167, week, 40)}, 0, 168, 168, "0-168 40%", "average 40% of 1, full 0"},
		{"last seen earlier is at least that much",
			[]QuotaReading{reading(166.9, week, 40)}, 0, 168, 168, "0-168 40%+", "average 40%+ of 1, full 0"},
		{"a repeated old percentage does not show the end",
			[]QuotaReading{reading(10, week, 38), reading(20, week, 40), reading(167.5, week, 38)}, 0, 168, 168,
			"0-168 40%+", "average 40%+ of 1, full 0"},
		{"the same percentage at the end does",
			[]QuotaReading{reading(20, week, 14), reading(167.5, week, 13.999999999999998)}, 0, 168, 168, "0-168 14%", "average 14% of 1, full 0"},
		{"a full window cannot be more",
			[]QuotaReading{reading(20, week, 100)}, 0, 168, 168, "0-168 100%", "average 100% of 1, full 1"},
		{"a full running window counts as full",
			[]QuotaReading{reading(20, week, 100)}, 0, 30, 30, "0-168 100%…", "average none of 0, full 1"},
		{"99.96% is not full",
			[]QuotaReading{reading(167.5, week, 99.96)}, 0, 168, 168, "0-168 99.9%", "average 99.9% of 1, full 0"},
		{"a window that only reaches into the range is shown whole",
			[]QuotaReading{reading(167.5, week, 40), reading(335.5, 2*week, 50), reading(503.5, 3*week, 60)}, 200, 330, 600,
			"168-336 50%", "average 50% of 1, full 0"},
		{"windows at the edge of the range are not in it",
			[]QuotaReading{reading(167.5, week, 40), reading(335.5, 2*week, 50), reading(503.5, 3*week, 60)}, 168, 336, 600,
			"168-336 50%", "average 50% of 1, full 0"},
		{"without a window in the range it is all a gap",
			[]QuotaReading{reading(1, week, 40)}, 200, 230, 230, "200-230 gap", "average none of 0, full 0"},
		{"only the longest window counts",
			[]QuotaReading{reading(1, week, 40, func(r *QuotaReading) {
				r.Windows = append([]RateLimitWindow{{WindowMinutes: fiveHours, ResetsAt: planStart + 5*planHour, UsedPercent: 90}}, r.Windows...)
			})}, 0, 10, 10, "0-168 40%…", "average none of 0, full 0"},
		{"a short window seen before the long one it lies in is left out",
			[]QuotaReading{reading(1, 5, 90, length(fiveHours)), reading(2, week, 40)}, 0, 10, 10,
			"0-168 40%…", "average none of 0, full 0"},
		{"a window that lasts longer than its length began when it was read",
			[]QuotaReading{reading(2, 30*24, 10, length(28*24*60))}, 0, 24, 24,
			"0-2 gap, 2-720 10%…", "average none of 0, full 0"},
		{"a reading from a wrong clock does not count",
			[]QuotaReading{reading(1, week, 40), reading(20, week, 90)}, 0, 10, 10, "0-168 40%…", "average none of 0, full 0"},
		{"nor does one with an impossible reset",
			[]QuotaReading{reading(1, 20000, 90), reading(2, week, 40)}, 0, 10, 10, "0-168 40%…", "average none of 0, full 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := func(h float64) int64 { return planStart + int64(h*float64(planHour)) }
			got := PlanHistories(tc.readings, at(tc.start), at(tc.end), time.Unix(at(tc.now), 0))
			if len(got) != 1 {
				t.Fatalf("got %d subscriptions, want 1", len(got))
			}
			if d := drawn(got[0]); d != tc.drawn {
				t.Errorf("drawn   %s\nwant    %s", d, tc.drawn)
			}
			if s := summary(got[0]); s != tc.summary {
				t.Errorf("summary %s\nwant    %s", s, tc.summary)
			}
		})
	}
}

// subscriptions draws every subscription, by provider, account and limit.
func subscriptions(histories []PlanHistory) string {
	var out []string
	for _, h := range histories {
		out = append(out, fmt.Sprintf("%s/%s/%s: %s", h.Provider, h.AccountRef, h.QuotaID, drawn(h)))
	}
	return strings.Join(out, "\n")
}

func TestPlanHistories_NeverMixesSubscriptions(t *testing.T) {
	limit := func(r *QuotaReading) { r.QuotaScope, r.QuotaID = QuotaScopeLimit, "own" }
	codex := func(r *QuotaReading) { r.Provider, r.AccountRef, r.FilledIn = ProviderOpenAI, "", true }
	got := subscriptions(PlanHistories([]QuotaReading{
		reading(1, 168, 10, codex), reading(1, 168, 20, account("")), reading(1, 168, 30, account("b")),
		reading(1, 168, 40), reading(1, 168, 50, limit),
	}, planStart, planStart+10*planHour, time.Unix(planStart+10*planHour, 0)))
	want := "anthropic/a/: 0-168 40%…\nanthropic/a/own: 0-168 50%…\nanthropic/b/: 0-168 30%…\n" +
		"anthropic//: 0-168 20%…\nopenai//: 0-168 10%…"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// After the permission to read the account is taken back, a session's last
// reading is stored once more without it. It must not look like a second
// subscription.
func TestPlanHistories_LeavesOutTheTwinWithoutAnAccount(t *testing.T) {
	filledIn := func(r *QuotaReading) { r.AccountRef, r.FilledIn = "", true }
	for name, tc := range map[string]struct {
		readings []QuotaReading
		want     string
	}{
		"the reading itself":          {[]QuotaReading{reading(1, 168, 40, account("")), reading(1, 168, 40)}, "anthropic/a/: 0-168 40%…"},
		"one that was not stored":     {[]QuotaReading{reading(1, 168, 40), reading(1.5, 168, 40, account(""))}, "anthropic/a/: 0-168 40%…"},
		"a new one without account":   {[]QuotaReading{reading(1, 168, 40), reading(1.5, 168, 41, account(""))}, "anthropic/a/: 0-168 40%…\nanthropic//: 0-168 41%…"},
		"one from before the consent": {[]QuotaReading{reading(1, 168, 40, account("")), reading(1.5, 168, 40)}, "anthropic/a/: 0-168 40%…\nanthropic//: 0-168 40%…"},
		"one from a later hour":       {[]QuotaReading{reading(1, 168, 40), reading(3, 168, 40, account(""))}, "anthropic/a/: 0-168 40%…\nanthropic//: 0-168 40%…"},
		"another provider's":          {[]QuotaReading{reading(1, 168, 40), reading(1, 168, 40, account(""), func(r *QuotaReading) { r.Provider = ProviderOpenAI })}, "anthropic/a/: 0-168 40%…\nopenai//: 0-168 40%…"},
		"a filled-in one":             {[]QuotaReading{reading(1, 168, 40), reading(1.5, 168, 40, filledIn)}, "anthropic/a/: 0-168 40%…\nanthropic//: 0-168 40%…"},
	} {
		t.Run(name, func(t *testing.T) {
			got := subscriptions(PlanHistories(tc.readings, planStart, planStart+10*planHour, time.Unix(planStart+10*planHour, 0)))
			if got != tc.want {
				t.Errorf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestPlanHistories_NamesTheSubscription(t *testing.T) {
	plan := func(product, planType string) func(*QuotaReading) {
		return func(r *QuotaReading) { r.Product, r.PlanType = product, planType }
	}
	got := PlanHistories([]QuotaReading{
		reading(1, 168, 1, plan("old", "old"), func(r *QuotaReading) { r.FilledIn = true }),
		reading(2, 168, 2, plan("new", "max")),
		reading(3, 168, 3, plan("", "")), // a login that nobody confirmed
	}, planStart+100*planHour, planStart+101*planHour, time.Unix(planStart+101*planHour, 0))
	if len(got) != 1 {
		t.Fatalf("got %d subscriptions, want 1", len(got))
	}
	h := got[0]
	if h.Product != "new" || h.PlanType != "max" || h.WindowMinutes != sevenDays {
		t.Errorf("product %q, plan type %q, window %d min, want new, max and 10080", h.Product, h.PlanType, h.WindowMinutes)
	}
	// Of the whole log, although none of them is in the range.
	if h.FirstReading != planStart+planHour || h.LastReading != planStart+3*planHour || h.FilledInUntil != planStart+planHour {
		t.Errorf("first, last, filled in until = %d, %d, %d h, want 1, 3, 1",
			(h.FirstReading-planStart)/planHour, (h.LastReading-planStart)/planHour, (h.FilledInUntil-planStart)/planHour)
	}
}

// The names that the clients read.
func TestPlanHistory_WireNames(t *testing.T) {
	average := 1.5
	got, err := json.Marshal(PlanHistory{
		Provider: "p", AccountRef: "a", QuotaScope: "s", QuotaID: "i", Product: "o", PlanType: "t", WindowMinutes: 1,
		FirstReading: 2, LastReading: 3, FilledInUntil: 4, AveragePercent: &average, AverageAtLeast: true,
		FinishedWindows: 5, FullWindows: 6, DaysWithoutReading: 7,
		Windows: []PastPlanWindow{{Start: 1, End: 2, UsedPercent: 3, LastReading: 4, AtLeast: true, Running: true}},
		Gaps:    []PlanGap{{Start: 1, End: 2}},
	})
	want := `{"provider":"p","account_ref":"a","quota_scope":"s","quota_id":"i","product":"o","plan_type":"t","window_minutes":1,` +
		`"first_reading":2,"last_reading":3,"filled_in_until":4,"average_percent":1.5,"average_at_least":true,` +
		`"finished_windows":5,"full_windows":6,"days_without_reading":7,` +
		`"windows":[{"start":1,"end":2,"used_percent":3,"last_reading":4,"at_least":true,"running":true}],"gaps":[{"start":1,"end":2}]}`
	if err != nil || string(got) != want {
		t.Errorf("got  %s, %v\nwant %s", got, err, want)
	}
}

func TestPlanHistories_DaysWithoutAReading(t *testing.T) {
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	for _, zone := range []string{"UTC", "America/Santiago"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		time.Local = loc
		// In Santiago the day 2026-09-06 begins at 01:00.
		at := func(day, hour int) int64 { return time.Date(2026, 9, day, hour, 0, 0, 0, time.Local).Unix() }
		on := func(ts int64, used float64) QuotaReading {
			return QuotaReading{TS: ts, Provider: "p", Windows: []RateLimitWindow{{WindowMinutes: thirtyDay, ResetsAt: at(28, 0), UsedPercent: used}}}
		}
		readings := []QuotaReading{
			on(at(3, 23), 1), on(at(5, 1), 2), on(at(6, 12), 3),
			on(at(8, 12), 2), // an old percentage, but somebody looked
			// The long window was left out, but somebody looked.
			{TS: at(9, 12), Provider: "p", Windows: []RateLimitWindow{{WindowMinutes: fiveHours, ResetsAt: at(9, 15), UsedPercent: 9}}},
			// Nobody looked: an idle session repeats an earlier window.
			{TS: at(10, 12), Provider: "p", Windows: []RateLimitWindow{{WindowMinutes: thirtyDay, ResetsAt: at(20, 0), UsedPercent: 9}}},
		}
		for _, tc := range []struct {
			name            string
			start, end, now int64
			want            int
		}{
			{"the 4th, 7th and 10th, but not today", at(1, 0), at(11, 15), at(11, 15), 3},
			{"not the days before the first reading", at(1, 0), at(4, 1), at(11, 15), 1},
			{"a day that the range only touches counts whole", at(4, 23), at(7, 1), at(11, 15), 2},
			{"not the days after the range", at(3, 0), at(7, 0), at(11, 15), 1},
			{"a range before the first reading", at(1, 0), at(2, 0), at(11, 15), 0},
			{"a range in the future", at(20, 0), at(25, 0), at(11, 15), 0},
		} {
			got := PlanHistories(readings, tc.start, tc.end, time.Unix(tc.now, 0))
			if len(got) != 1 {
				t.Fatalf("got %d subscriptions, want 1", len(got))
			}
			if got[0].DaysWithoutReading != tc.want {
				t.Errorf("%s, %s: %d days without a reading, want %d", zone, tc.name, got[0].DaysWithoutReading, tc.want)
			}
		}
	}
}

// Whatever the readings are, the windows never overlap, and with the gaps they
// cover the range up to now, except for pauses of up to an hour.
func TestPlanHistories_WindowsAndGapsCoverTheRange(t *testing.T) {
	rng := rand.New(rand.NewPCG(2378, 1))
	sawGap, sawMany := false, false
	for range 3000 {
		var readings []QuotaReading
		hour := 0.0
		for range rng.IntN(40) {
			hour += rng.Float64() * 60
			minutes := []int{fiveHours, sevenDays, sevenDays, sevenDays, thirtyDay}[rng.IntN(5)]
			readings = append(readings, reading(hour, hour+rng.Float64()*float64(minutes)/60, rng.Float64()*110, length(minutes)))
		}
		start := planStart + rng.Int64N(1000*planHour)
		end := start + 1 + rng.Int64N(1000*planHour)
		now := planStart + rng.Int64N(2000*planHour)
		for _, h := range PlanHistories(readings, start, end, time.Unix(now, 0)) {
			if len(h.Gaps) > 0 && len(h.Windows) > 0 {
				sawGap = true
			}
			sawMany = sawMany || len(h.Windows) > 2
			var spans []PlanGap
			for _, w := range h.Windows {
				spans = append(spans, PlanGap{w.Start, w.End})
				if w.End <= start || w.Start >= end {
					t.Fatalf("window %+v is not in the range %d-%d", w, start, end)
				}
				if w.UsedPercent < 0 || w.UsedPercent > 100 || w.Running != (w.End > now) {
					t.Fatalf("window %+v at %d", w, now)
				}
			}
			spans = append(spans, h.Gaps...)
			slices.SortFunc(spans, func(a, b PlanGap) int { return int(a.Start - b.Start) })
			covered := start
			for i, s := range spans {
				if s.End <= s.Start || (i > 0 && s.Start < covered) {
					t.Fatalf("%+v begins before %d or is empty, in %+v", s, covered, h)
				}
				if s.Start-covered > planHour {
					t.Fatalf("nothing covers %d-%d in %+v", covered, s.Start, h)
				}
				covered = s.End
			}
			if min(end, now)-covered > planHour {
				t.Fatalf("nothing covers %d-%d in %+v", covered, min(end, now), h)
			}
		}
	}
	if !sawGap || !sawMany {
		t.Errorf("the random readings gave a window beside a gap: %v, more than two windows: %v", sawGap, sawMany)
	}
}
