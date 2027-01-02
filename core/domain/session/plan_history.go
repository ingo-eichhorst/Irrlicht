// plan_history.go works out how well each subscription was used in the past
// (issue #2378) from the stored quota readings: the chart "Plans". Every figure
// is made here, so that both clients show the same ones.
package session

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// PlanHistory is the past of one subscription in a range of time.
type PlanHistory struct {
	Provider string `json:"provider"`
	// AccountRef is empty for readings without a confirmed account, which can
	// come from more than one.
	AccountRef string `json:"account_ref,omitempty"`
	QuotaScope string `json:"quota_scope,omitempty"`
	QuotaID    string `json:"quota_id,omitempty"`
	// Product and PlanType are the latest ones that were reported.
	Product  string `json:"product,omitempty"`
	PlanType string `json:"plan_type,omitempty"`
	// WindowMinutes is the length of the latest window.
	WindowMinutes int `json:"window_minutes"`
	// FirstReading and LastReading are of the whole log, not of the range.
	FirstReading int64 `json:"first_reading"`
	LastReading  int64 `json:"last_reading"`
	// FilledInUntil is the last reading taken from an old session file, 0
	// without one.
	FilledInUntil int64 `json:"filled_in_until,omitempty"`

	// AveragePercent is over the finished windows, each weighted by how long it
	// lasted. nil without one. The running window is low because it is not over.
	AveragePercent *float64 `json:"average_percent,omitempty"`
	// AverageAtLeast says that one of those windows is AtLeast.
	AverageAtLeast  bool `json:"average_at_least,omitempty"`
	FinishedWindows int  `json:"finished_windows"`
	// FullWindows is how many windows reached 100%, the running one included.
	FullWindows int `json:"full_windows"`
	// DaysWithoutReading counts the local days since the first reading, without
	// today. Whether the plan was not used then or only not seen is not known, so
	// they do not lower the average.
	DaysWithoutReading int `json:"days_without_reading"`

	// Windows are those that overlap the range, oldest first. They never
	// overlap each other.
	Windows []PastPlanWindow `json:"windows"`
	// Gaps are the times in the range, up to now, that no window covers.
	Gaps []PlanGap `json:"gaps"`
}

// PastPlanWindow is one allowance window of a subscription.
type PastPlanWindow struct {
	Start int64 `json:"start"`
	// End is the reset time, or the start of the next window when that is
	// earlier.
	End int64 `json:"end"`
	// UsedPercent is the highest percentage reported in the window, rounded down
	// to a tenth: 99.96 is not full.
	UsedPercent float64 `json:"used_percent"`
	LastReading int64   `json:"last_reading"`
	// AtLeast says that no reading is stored from the last hour of the window,
	// so that more may have been used.
	AtLeast bool `json:"at_least,omitempty"`
	Running bool `json:"running,omitempty"`

	percent float64
}

// full reports whether the window reached 100%.
func (w PastPlanWindow) full() bool { return w.UsedPercent >= 100 }

// PlanGap is a time without a window.
type PlanGap struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// PlanHistories works out the past of every subscription in readings, which are
// sorted by time, for the range from start to end. Only the longest allowance
// window of a subscription counts. It leaves out a subscription without one.
func PlanHistories(readings []QuotaReading, start, end int64, now time.Time) []PlanHistory {
	bySubscription := map[string]*planPast{}
	for _, r := range withoutTwins(readings) {
		if r.TS > now.Unix() {
			continue // from a wrong clock
		}
		window, ok := longestPlanWindow(r.Windows, r.TS)
		if !ok || ResetTooFarAhead(window.ResetsAt, time.Unix(r.TS, 0)) {
			continue
		}
		past := bySubscription[r.Subscription()]
		if past == nil {
			past = &planPast{first: r.TS, days: map[string]bool{}}
			bySubscription[r.Subscription()] = past
		}
		past.add(r, window)
	}
	histories := make([]PlanHistory, 0, len(bySubscription))
	for _, past := range bySubscription {
		histories = append(histories, past.history(start, end, now))
	}
	slices.SortFunc(histories, func(a, b PlanHistory) int {
		return cmp.Or(
			cmp.Compare(a.Provider, b.Provider),
			-cmp.Compare(min(len(a.AccountRef), 1), min(len(b.AccountRef), 1)), // without an account last
			cmp.Compare(a.AccountRef, b.AccountRef),
			cmp.Compare(a.QuotaScope, b.QuotaScope),
			cmp.Compare(a.QuotaID, b.QuotaID),
		)
	})
	return histories
}

// withoutTwins leaves out the readings that are stored a second time without
// their account. After the permission to read the account is taken back, a
// session goes on holding its last reading, now without one. The account has a
// row with the same value from that hour, no later than the twin: the log stores
// a value once an hour. A filled-in reading is no twin, because the log had not
// begun yet.
func withoutTwins(readings []QuotaReading) []QuotaReading {
	canBeTwin := func(r QuotaReading) bool { return r.AccountRef == "" && !r.FilledIn }
	if !slices.ContainsFunc(readings, canBeTwin) {
		return readings
	}
	type hourlyValue struct {
		subscription string
		value        uint64
		hour         int64
	}
	of := func(r QuotaReading) hourlyValue {
		r.AccountRef = ""
		return hourlyValue{r.Subscription(), r.Value(), r.Hour()}
	}
	confirmed := map[hourlyValue]int64{}
	for _, r := range readings {
		if r.AccountRef == "" {
			continue
		}
		key := of(r)
		if _, ok := confirmed[key]; !ok {
			confirmed[key] = r.TS
		}
	}
	return slices.DeleteFunc(slices.Clone(readings), func(r QuotaReading) bool {
		if !canBeTwin(r) {
			return false
		}
		first, ok := confirmed[of(r)]
		return ok && first <= r.TS
	})
}

// planPast is one subscription while its readings are gone through.
type planPast struct {
	latest  QuotaReading // with the last Product and PlanType that had a value
	first   int64
	filled  int64
	current PlanWindow // the reading counted so far
	windows []PastPlanWindow
	days    map[string]bool // the local days with a reading
}

// add folds in the next reading r, whose longest window is window.
func (p *planPast) add(r QuotaReading, window PlanWindow) {
	if r.FilledIn {
		p.filled = r.TS
	}
	r.Product = cmp.Or(r.Product, p.latest.Product)
	r.PlanType = cmp.Or(r.PlanType, p.latest.PlanType)
	p.latest = r

	highest := p.current.UsedPercent
	step := p.current.step(window)
	p.current, _ = p.current.Advance(window)
	switch step {
	case planStepNone:
		// It says nothing about the window that counts. But when it is of a
		// shorter one, somebody looked that day; an earlier window is only what
		// an idle session repeats.
		if window.Minutes < p.current.Minutes-1 {
			p.days[PlanDay(r.TS)] = true
		}
		return
	case planStepStart, planStepNext:
		p.windows = append(p.windows, PastPlanWindow{Start: r.TS, LastReading: r.TS})
	case planStepSame:
		// A lower percentage is an old one: it does not show how full the
		// window was at this time.
		if window.UsedPercent > highest-minPlanRise {
			p.windows[len(p.windows)-1].LastReading = r.TS
		}
	}
	p.days[PlanDay(r.TS)] = true
	w := &p.windows[len(p.windows)-1]
	w.End, w.percent = p.current.ResetsAt, p.current.UsedPercent
	// A window has begun when it is read, whatever its length says.
	w.Start = min(w.Start, w.End-int64(p.current.Minutes)*60)
}

// history is the past of p in the range from start to end.
func (p *planPast) history(start, end int64, now time.Time) PlanHistory {
	h := PlanHistory{
		Provider: p.latest.Provider, AccountRef: p.latest.AccountRef,
		QuotaScope: p.latest.QuotaScope, QuotaID: p.latest.QuotaID,
		Product: p.latest.Product, PlanType: p.latest.PlanType,
		WindowMinutes: p.current.Minutes,
		FirstReading:  p.first, LastReading: p.latest.TS, FilledInUntil: p.filled,
		DaysWithoutReading: p.daysWithout(start, end, now),
		Windows:            []PastPlanWindow{}, Gaps: []PlanGap{},
	}
	var used, seconds float64
	covered := start
	for _, w := range p.finish(now.Unix()) {
		if w.End <= start || w.Start >= end {
			continue
		}
		h.Windows = append(h.Windows, w)
		h.addGap(covered, w.Start)
		covered = w.End
		if w.full() {
			h.FullWindows++
		}
		if !w.Running {
			h.FinishedWindows++
			h.AverageAtLeast = h.AverageAtLeast || w.AtLeast
			length := float64(w.End - w.Start)
			used, seconds = used+w.percent*length, seconds+length
		}
	}
	h.addGap(covered, min(end, now.Unix()))
	if h.FinishedWindows > 0 {
		average := tenthDown(used / seconds)
		h.AveragePercent = &average
	}
	return h
}

// addGap adds the time from start to end when it is a gap. Reset times are not
// more exact than planResetTolerance, so a shorter one is none.
func (h *PlanHistory) addGap(start, end int64) {
	if end-start > planResetTolerance {
		h.Gaps = append(h.Gaps, PlanGap{Start: start, End: end})
	}
}

// finish gives the windows their end and the figures that depend on it. A
// window ends where the next one begins. One that began no earlier than the next
// is left out: a shorter window that was all there was to read until the longer
// one it lies in was reported.
func (p *planPast) finish(now int64) []PastPlanWindow {
	windows := slices.Clone(p.windows)
	limit := int64(math.MaxInt64)
	kept := len(windows)
	for i := len(windows) - 1; i >= 0; i-- {
		w := windows[i]
		w.End = min(w.End, limit)
		if w.End <= w.Start {
			continue
		}
		limit = w.Start
		w.UsedPercent = tenthDown(w.percent)
		w.Running = w.End > now
		w.AtLeast = !w.Running && !w.full() && w.End-w.LastReading > QuotaRepeatSeconds
		kept--
		windows[kept] = w
	}
	return windows[kept:]
}

// daysWithout counts the local days from the first reading to yesterday that
// overlap the range and have no reading.
func (p *planPast) daysWithout(start, end int64, now time.Time) int {
	y, m, d := now.Local().Date()
	end = min(end, time.Date(y, m, d, 0, 0, 0, 0, time.Local).Unix())
	y, m, d = time.Unix(max(start, p.first), 0).Date()
	n := 0
	for ; time.Date(y, m, d, 0, 0, 0, 0, time.Local).Unix() < end; d++ {
		// Noon, because a day on which the clocks change may have no midnight.
		if !p.days[PlanDay(time.Date(y, m, d, 12, 0, 0, 0, time.Local).Unix())] {
			n++
		}
	}
	return n
}

// tenthDown rounds a percentage down to a tenth, without the noise that
// providers send.
func tenthDown(percent float64) float64 {
	return math.Floor((percent+minPlanRise)*10) / 10
}
