package filesystem

import (
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// StateSeries is AgentsSeries' per-state counterpart (issue #981): it keeps
// working/waiting separate instead of merging them into one "active" count,
// and adds ready as a per-bucket transition histogram. Same coarsening-by-span
// and empty-result conventions as AgentsSeries; one additional pass over the
// already-loaded timelines, no extra file I/O.
func (t *ConcurrencyTracker) StateSeries(q outbound.SeriesQuery) (*outbound.StateSeriesResult, error) {
	start, end, bucketSeconds := q.Start, q.End, q.BucketSeconds
	if bucketSeconds <= 0 || end <= start {
		return emptyStateSeriesResult(start, end, bucketSeconds), nil
	}
	if span := end - start; span/bucketSeconds+1 > maxSeriesBuckets {
		bucketSeconds = (span + maxSeriesBuckets - 1) / maxSeriesBuckets
	}
	n := int((end - start + bucketSeconds - 1) / bucketSeconds)
	out := &outbound.StateSeriesResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  make([]int64, n),
		ByState:       outbound.NewStateBuckets(),
	}
	for i := range out.BucketStarts {
		out.BucketStarts[i] = start + int64(i)*bucketSeconds
	}

	timelines, err := t.loadTimelines()
	if err != nil {
		return nil, err
	}

	byState, instants, current := collectScopedStateIntervals(timelines, q, start, end)
	out.Current = current

	var allActive []interval
	for state, byProject := range byState {
		for project, ivs := range byProject {
			dst, _ := bucketPeakSeries(ivs, start, bucketSeconds, n)
			out.ByState[state][project] = dst
			allActive = append(allActive, ivs...)
		}
	}
	out.Peak, out.Average = totalPeakAndAverage(allActive, start, end)

	for state, byProject := range instants {
		for project, events := range byProject {
			out.ByState[state][project] = bucketTransitionCounts(events, start, bucketSeconds, n)
		}
	}

	return out, nil
}

// bucketTransitionCounts histograms instantaneous transition timestamps into
// the series' buckets — the counterpart of bucketPeakSeries, which measures
// duration states instead. Timestamps outside [start, start+n*bucketSeconds)
// are dropped rather than clamped: a transition outside the window did not
// happen in any of its buckets, and folding it into the nearest one would
// invent activity at an edge.
func bucketTransitionCounts(events []int64, start, bucketSeconds int64, n int) []float64 {
	dst := make([]float64, n)
	for _, ts := range events {
		if idx := int((ts - start) / bucketSeconds); idx >= 0 && idx < n {
			dst[idx]++
		}
	}
	return dst
}

// collectScopedStateIntervals is collectScopedIntervals' per-state
// counterpart: it gathers each in-scope session's working/waiting intervals,
// clamped to [start, end) and grouped by state then project, plus every
// instantaneous transition landing in [start, end), grouped by state then
// project. current counts sessions active (in either duration state) strictly
// across end, matching collectScopedIntervals' "still active now" semantics
// exactly.
//
// The duration seeding is derived from the vocabulary filtered by
// concurrencyActive rather than typed out, so it and stateReconstruction's
// routing (concurrency_timelines.go) cannot disagree about which states have a
// duration — a disagreement would be a nil-map write in
// appendClampedStateIntervals.
func collectScopedStateIntervals(timelines map[string]*sessionTimeline, q outbound.SeriesQuery, start, end int64) (byState map[string]map[string][]interval, instants map[string]map[string][]int64, current float64) {
	byState = newDurationBuckets()
	instants = map[string]map[string][]int64{}
	for sid, tl := range timelines {
		if !concurrencyScopeMatches(q, sid, tl.project) {
			continue
		}
		// See the matching comment in collectScopedIntervals: "" is left raw
		// for history_response.go's resolveUnknownStateProject to decide (issue #1046).
		project := tl.project
		ivs, instantAt := tl.stateReconstruction()
		current += appendClampedStateIntervals(byState, project, ivs, start, end)
		appendInstantsInWindow(instants, project, instantAt, start, end)
	}
	return byState, instants, current
}

// newDurationBuckets seeds one project map per state that HAS a duration —
// outbound.NewStateBuckets' counterpart for the interval side.
//
// Derived by filtering the vocabulary through concurrencyActive rather than
// listing working/waiting, so this and stateReconstruction's routing cannot
// disagree about which states get intervals. A disagreement would surface as a
// nil-map write in appendClampedStateIntervals rather than a wrong number,
// which is the failure mode worth engineering for here.
func newDurationBuckets() map[string]map[string][]interval {
	out := map[string]map[string][]interval{}
	for _, s := range session.CanonicalStates() {
		if concurrencyActive(s) {
			out[s] = map[string][]interval{}
		}
	}
	return out
}

// appendInstantsInWindow folds one session's transition timestamps into the
// shared state -> project -> timestamps index, keeping only those inside
// [start, end).
//
// A key is minted only when there is something to record. An unconditional
// append would create an entry for every in-scope project, which downstream
// turns "no transitions of this kind here" into an empty SERIES — a row of
// zeroes the dashboard draws, rather than an absence it skips.
func appendInstantsInWindow(dst map[string]map[string][]int64, project string, instantAt map[string][]int64, start, end int64) {
	for state, at := range instantAt {
		inWindow := instantsInWindow(at, start, end)
		if len(inWindow) == 0 {
			continue
		}
		if dst[state] == nil {
			dst[state] = map[string][]int64{}
		}
		dst[state][project] = append(dst[state][project], inWindow...)
	}
}

// appendClampedStateIntervals appends every interval in ivs — clamped to
// [start, end), dropping those that clamp to nothing — onto
// byState[<its state>][project], and reports how many of them span end and so
// count as still active "now".
func appendClampedStateIntervals(byState map[string]map[string][]interval, project string, ivs []stateInterval, start, end int64) (current float64) {
	for _, iv := range ivs {
		if iv.enter < end && iv.exit > end {
			current++ // spans the window end → still active "now"
		}
		cl, ok := clampInterval(interval{iv.enter, iv.exit}, start, end)
		if !ok {
			continue
		}
		byState[iv.state][project] = append(byState[iv.state][project], cl)
	}
	return current
}

// instantsInWindow returns the transition timestamps landing in [start, end).
func instantsInWindow(at []int64, start, end int64) []int64 {
	var out []int64
	for _, ts := range at {
		if ts >= start && ts < end {
			out = append(out, ts)
		}
	}
	return out
}

// emptyStateSeriesResult returns a valid zero-data result so the dashboard
// renders a clean empty state instead of erroring.
func emptyStateSeriesResult(start, end, bucketSeconds int64) *outbound.StateSeriesResult {
	return &outbound.StateSeriesResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  []int64{},
		ByState:       outbound.NewStateBuckets(),
	}
}
