package session

import "time"

// ImminentWindow returns the window with the soonest projected cap given the
// current snapshot — defined as the one with the highest UsedPercent. Returns
// nil when the snapshot has no windows or every window is at zero (rendering
// has no signal to display).
//
// Throughput windows are skipped (issue #2013). This is the one place the
// throughput/allowance distinction has to bite, because everything that
// renders a quota chip or projects a burn-down reads this function: ForecastCap
// below builds its linear fit on whatever it returns, so letting a
// requests-per-minute ceiling through here would put a service limit on the
// plan-allowance forecast. A throughput-only snapshot therefore returns nil —
// "showing nothing", which #2013 §1.4 prefers to showing it as an allowance.
func (s *RateLimitSnapshot) ImminentWindow() *RateLimitWindow {
	if s == nil || len(s.Windows) == 0 {
		return nil
	}
	var best *RateLimitWindow
	for i := range s.Windows {
		w := &s.Windows[i]
		if !w.IsSubscriptionAllowance() { // #2013: a ceiling is not the chip to show
			continue
		}
		if best == nil || w.UsedPercent > best.UsedPercent {
			best = w
		}
	}
	if best == nil || best.UsedPercent <= 0 {
		return nil
	}
	return best
}

// ForecastCap projects when UsedPercent for the most-imminent window will hit
// 100% given a history of snapshots. The projection is a simple linear fit
// over the recent samples: rate = (latest.UsedPercent - earliest.UsedPercent)
// / (latest.SampledAt - earliest.SampledAt). The history is expected to be
// "sample on change" — callers should drop duplicate-percent samples before
// passing them in so zero-delta noise from statusline ticks doesn't flatten
// the slope (see issue #309 cadence-gotcha findings).
//
// Returns nil when:
//   - history is shorter than 2 samples (no slope possible),
//   - the slope is non-positive (usage is flat or decreasing),
//   - the projected ETA is after the window's ResetsAt (the user won't hit
//     the cap in the current window).
//
// The returned time is rounded to the nearest second.
func ForecastCap(history []RateLimitSnapshot, now time.Time) *time.Time {
	if len(history) < 2 {
		return nil
	}
	latest := history[len(history)-1]
	earliest := history[0]
	imminent := latest.ImminentWindow()
	if imminent == nil {
		return nil
	}
	// Find the same window in the earliest snapshot — match on WindowMinutes
	// rather than slice index, since providers may reorder. Tolerate ±1
	// minute (Codex v1 quirk: 299/10079). WindowMinutes alone is not enough:
	// two distinct quotas can share a nominal duration (e.g. two unrelated
	// 5-hour windows), so also require ResetsAt to agree — the same window
	// instance rolls over at the same wall-clock time across nearby
	// samples, while two different quotas' reset times are unrelated (issue
	// #1994).
	// The earlier sample must be an allowance too (#2013). ImminentWindow
	// already guarantees `imminent` is one, but the match below is on
	// duration and reset time alone, and a throughput ceiling sharing a
	// reset instant with an allowance would otherwise pair with it and
	// contribute its slope to a plan-cap forecast.
	//
	// And the two samples must be the same provider's (#2010 §1.3, "Equal-
	// duration windows are not the same quota"): Z.ai's GLM Coding Plan and
	// Anthropic both sell a five-hour window, and a history spanning both
	// would otherwise pair them whenever their reset instants coincide.
	// Reachability, stated rather than implied: today's caller
	// (metrics.Adapter.ComputeMetrics) builds the history from the
	// transcript tailer only, which never holds a Z.ai snapshot — the Z.ai
	// reading arrives through the account-API sweep instead. This is the
	// domain rule the forecast keeps if that ever changes. A row written
	// before #1994 has Provider "" and pairs only with another such row.
	if earliest.Provider != latest.Provider { // #2010: a quota needs its provider, not only its duration
		return nil
	}
	var prev *RateLimitWindow
	for i := range earliest.Windows {
		w := &earliest.Windows[i]
		if !w.IsSubscriptionAllowance() { // #2013: pair like quota with like
			continue
		}
		if abs(w.WindowMinutes-imminent.WindowMinutes) <= 1 && w.ResetsAt == imminent.ResetsAt {
			prev = w
			break
		}
	}
	if prev == nil {
		return nil
	}
	dtSeconds := latest.SampledAt - earliest.SampledAt
	if dtSeconds <= 0 {
		return nil
	}
	dPct := imminent.UsedPercent - prev.UsedPercent
	if dPct <= 0 {
		return nil
	}
	ratePerSecond := dPct / float64(dtSeconds)
	remaining := 100.0 - imminent.UsedPercent
	if remaining <= 0 {
		// Already at or past the cap — surface the current time.
		t := now.Round(time.Second)
		return &t
	}
	secondsToCap := remaining / ratePerSecond
	// Convert the float seconds-until-cap to a Duration without first
	// truncating the float: `Duration(secondsToCap) * Second` would
	// cast 12.7 → 12 before multiplying, losing sub-second precision.
	// Multiplying then casting preserves it (rounded by Duration's
	// integer nanosecond representation).
	eta := time.Unix(latest.SampledAt, 0).Add(time.Duration(secondsToCap * float64(time.Second)))
	if imminent.ResetsAt > 0 && eta.After(time.Unix(imminent.ResetsAt, 0)) {
		// Won't hit cap before the window rolls over.
		return nil
	}
	eta = eta.Round(time.Second)
	return &eta
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
