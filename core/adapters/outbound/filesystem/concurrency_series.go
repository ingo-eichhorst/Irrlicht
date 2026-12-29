package filesystem

import (
	"sort"

	"irrlicht/core/ports/outbound"
)

// AgentsSeries reconstructs a per-project concurrent-agents time series over
// [Start, End) bucketed into BucketSeconds-wide buckets, plus the exact
// peak/average/current total concurrency. One pass over every recording file.
// A missing recordings dir (the common case — --record is opt-in) yields an
// empty result, never an error.
func (t *ConcurrencyTracker) AgentsSeries(q outbound.SeriesQuery) (*outbound.ConcurrencyResult, error) {
	start, end, bucketSeconds := q.Start, q.End, q.BucketSeconds
	if bucketSeconds <= 0 || end <= start {
		return emptyConcurrencyResult(start, end, bucketSeconds), nil
	}
	// Coarsen the bucket if the span would otherwise blow past the ceiling,
	// keeping the allocation and payload bounded — same rule as CostSeries.
	if span := end - start; span/bucketSeconds+1 > maxSeriesBuckets {
		bucketSeconds = (span + maxSeriesBuckets - 1) / maxSeriesBuckets
	}
	n := int((end - start + bucketSeconds - 1) / bucketSeconds)
	out := &outbound.ConcurrencyResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  make([]int64, n),
		ByKey:         map[string][]float64{},
		PeakByKey:     map[string]float64{},
	}
	for i := range out.BucketStarts {
		out.BucketStarts[i] = start + int64(i)*bucketSeconds
	}

	timelines, err := t.loadTimelines()
	if err != nil {
		return nil, err
	}

	byProject, all, current := collectScopedIntervals(timelines, q, start, end)
	out.Current = current

	// Per-project per-bucket peak concurrency.
	for project, ivs := range byProject {
		dst, peak := bucketPeakSeries(ivs, start, bucketSeconds, n)
		out.ByKey[project] = dst
		out.PeakByKey[project] = peak
	}

	// Exact total peak (max simultaneous across all projects) and time-weighted
	// average over [start, end).
	out.Peak, out.Average = totalPeakAndAverage(all, start, end)
	return out, nil
}

// collectScopedIntervals gathers each in-scope session's active intervals,
// clamped to [start, end), grouped by project for the per-bucket peak series
// and flattened for the exact total peak/average. current counts sessions
// active strictly across end — their real, pre-clamp interval spans "now".
func collectScopedIntervals(timelines map[string]*sessionTimeline, q outbound.SeriesQuery, start, end int64) (byProject map[string][]interval, all []interval, current float64) {
	byProject = map[string][]interval{}
	for sid, tl := range timelines {
		if !concurrencyScopeMatches(q, sid, tl.project) {
			continue
		}
		// tl.project may be "" (no event ever carried a CWD) — left raw here,
		// same as CostSeriesResult, so history_response.go's share-based unknown-bucket
		// rule (resolveUnknownConcurrencyProject) is the sole place that
		// decides whether to surface or drop it (issue #1046).
		project := tl.project
		for _, iv := range tl.activeIntervals() {
			if iv.enter < end && iv.exit > end {
				current++ // spans the window end → still active "now"
			}
			cl, ok := clampInterval(iv, start, end)
			if !ok {
				continue
			}
			byProject[project] = append(byProject[project], cl)
			all = append(all, cl)
		}
	}
	return byProject, all, current
}

// clampInterval clips iv to [start, end), reporting ok=false when the
// clamped span is empty.
func clampInterval(iv interval, start, end int64) (interval, bool) {
	a, b := iv.enter, iv.exit
	if a < start {
		a = start
	}
	if b > end {
		b = end
	}
	if b <= a {
		return interval{}, false
	}
	return interval{a, b}, true
}

// bucketPeakSeries computes one project's per-bucket peak concurrency series
// (length n, starting at start and stepping by bucketSeconds) plus its exact
// peak across ivs.
func bucketPeakSeries(ivs []interval, start, bucketSeconds int64, n int) ([]float64, float64) {
	dst := make([]float64, n)
	peak := 0.0
	sweepIntervals(ivs, func(t0, t1 int64, v float64) {
		if v > peak {
			peak = v
		}
		lo := int((t0 - start) / bucketSeconds)
		hi := int((t1 - 1 - start) / bucketSeconds)
		if lo < 0 {
			lo = 0
		}
		if hi >= n {
			hi = n - 1
		}
		for i := lo; i <= hi; i++ {
			if v > dst[i] {
				dst[i] = v
			}
		}
	})
	return dst, peak
}

// totalPeakAndAverage computes the exact max-simultaneous count across all
// projects and the time-weighted average over [start, end).
func totalPeakAndAverage(all []interval, start, end int64) (peak, average float64) {
	integral := 0.0
	sweepIntervals(all, func(t0, t1 int64, v float64) {
		if v > peak {
			peak = v
		}
		integral += v * float64(t1-t0)
	})
	if end > start {
		average = integral / float64(end-start)
	}
	return peak, average
}

// emptyConcurrencyResult returns a valid zero-data result so the dashboard
// renders a clean empty state instead of erroring.
func emptyConcurrencyResult(start, end, bucketSeconds int64) *outbound.ConcurrencyResult {
	return &outbound.ConcurrencyResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  []int64{},
		ByKey:         map[string][]float64{},
		PeakByKey:     map[string]float64{},
	}
}

// concurrencyScopeMatches applies a drilldown scope to a session. Recordings
// carry only project and session id, so a scope on project/session filters
// directly; a scope on an axis recordings don't carry (branch/provider/model)
// matches nothing rather than silently returning everything.
func concurrencyScopeMatches(q outbound.SeriesQuery, sessionID, project string) bool {
	switch q.ScopeField {
	case "":
		return true
	case "project":
		return project == q.ScopeValue
	case "session":
		return sessionID == q.ScopeValue
	default:
		return false
	}
}

// sweepIntervals walks a set of half-open intervals in time order and calls fn
// for each maximal [t0, t1) segment with the overlap count active during it.
// Zero-overlap gaps are skipped. At a shared timestamp, exits (-1) are applied
// before entries (+1) so abutting intervals ([a,T) then [T,b)) don't read as
// overlapping.
func sweepIntervals(ivs []interval, fn func(t0, t1 int64, value float64)) {
	type ev struct {
		ts int64
		d  int
	}
	evs := make([]ev, 0, len(ivs)*2)
	for _, iv := range ivs {
		if iv.exit <= iv.enter {
			continue
		}
		evs = append(evs, ev{iv.enter, +1}, ev{iv.exit, -1})
	}
	if len(evs) == 0 {
		return
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].ts != evs[j].ts {
			return evs[i].ts < evs[j].ts
		}
		return evs[i].d < evs[j].d // -1 before +1 at equal ts
	})
	cur := 0
	prev := evs[0].ts
	for _, e := range evs {
		if e.ts > prev {
			if cur > 0 {
				fn(prev, e.ts, float64(cur))
			}
			prev = e.ts
		}
		cur += e.d
	}
}
