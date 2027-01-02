package main

import (
	"net/url"
	"sort"
	"strconv"

	"irrlicht/core/ports/outbound"
)

// historyUnknownLabel / historyUnknownMinShare govern the "unknown" group
// bucket: rows missing a value on the group axis (branch/provider/model) are
// surfaced as one "unknown" contributor only when they are at least this share
// of the window total; below it the bucket is dropped rather than drawn as a
// misleading sliver. Project/session never produce an empty key.
const (
	historyUnknownLabel    = "unknown"
	historyUnknownMinShare = 0.10
)

// sortKeysByValueDesc orders a group-key → value map's keys deterministically:
// value desc, then name — the ordering every history/agents chart uses for its
// series and top-contributors list.
func sortKeysByValueDesc(values map[string]float64) []string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if values[keys[i]] != values[keys[j]] {
			return values[keys[i]] > values[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// appendSparsePoints appends one [{ts,project,value}] point per non-zero
// bucket, in key order, to dest — the sparse series shape both the cost and
// agents charts render (zero buckets are omitted rather than drawn as gaps).
func appendSparsePoints(dest []historyPoint, keys []string, byKey map[string][]float64, bucketStarts []int64) []historyPoint {
	for _, k := range keys {
		for i, v := range byKey[k] {
			if i >= len(bucketStarts) {
				break
			}
			if v != 0 {
				dest = append(dest, historyPoint{TS: bucketStarts[i], Project: k, Value: v})
			}
		}
	}
	return dest
}

// topHistoryContributors takes the first limit keys (already ordered by
// sortKeysByValueDesc) and renders them as the side panel's ranked list.
func topHistoryContributors(keys []string, values map[string]float64, limit int) []historyContributor {
	out := []historyContributor{}
	for i, k := range keys {
		if i >= limit {
			break
		}
		out = append(out, historyContributor{Label: k, Value: values[k]})
	}
	return out
}

// historyShouldForecast reports whether buildHistoryResponse should attach a
// linear forecast. Forecast projects USD spend; it isn't meaningful for token
// counts, and compounding a linear projection on top of an already-modeled
// CO2e estimate would overstate precision it doesn't have.
func historyShouldForecast(chart string, q url.Values, total float64, bucketCount int) bool {
	return chart != "tokens" && chart != "co2" && historyForecastEnabled(q) && total > 0 && bucketCount > 0
}

// buildHistoryResponse flattens the per-key series into the response envelope:
// a sparse [{ts,project,value}] series (zero buckets omitted), per-key top
// contributors, and an optional linear forecast over the grand per-bucket
// total. The "project" json field carries the group key generically (Phase 1
// wire compat). For chart=tokens it also attaches the in/out/cache token split.
func buildHistoryResponse(rangeKey, chart, group, scope string, s *outbound.CostSeriesResult, q url.Values) historyResponse {
	resolveUnknownBucket(s)

	resp := historyResponse{
		Range:           rangeKey,
		Chart:           chart,
		Group:           group,
		Start:           s.Start,
		End:             s.End,
		BucketSeconds:   s.BucketSeconds,
		BucketStarts:    s.BucketStarts,
		Series:          []historyPoint{},
		TopContributors: []historyContributor{},
		Scope:           scope,
	}

	keys := sortKeysByValueDesc(s.Totals)
	for _, k := range keys {
		resp.Total += s.Totals[k]
	}
	if s.APITotals != nil {
		apiTotal := 0.0
		for _, k := range sortKeysByValueDesc(s.APITotals) {
			apiTotal += s.APITotals[k]
		}
		resp.APITotal = &apiTotal
	}
	resp.Series = appendSparsePoints(resp.Series, keys, s.ByKey, s.BucketStarts)
	resp.TopContributors = topHistoryContributors(keys, s.Totals, 5)

	if s.TokenSplit != nil {
		resp.TokenSplit = &historyTokenSplit{Input: s.TokenSplit.Input, Output: s.TokenSplit.Output, Cache: s.TokenSplit.Cache}
	}

	if historyShouldForecast(chart, q, resp.Total, len(s.BucketStarts)) {
		resp.Forecast = computeLinearForecast(s.BucketStarts, s.BucketSeconds, resp.Total, historyForecastBuckets(q, len(s.BucketStarts)))
	}
	return resp
}

// buildAgentsResponse flattens a concurrency reconstruction into the history
// envelope (#751). It reuses the same sparse [{ts,project,value}] series +
// bucket_starts the cost chart's canvas renderer consumes (so the frontend
// renderer is shared untouched), ranks top contributors by each project's peak
// concurrency, and attaches the peak/average/current summary the agents side
// panel shows. Total carries the exact whole-window peak (the side panel's
// headline). No forecast or token split — neither is meaningful for a count.
func buildAgentsResponse(rangeKey, scope string, c *outbound.ConcurrencyResult) historyResponse {
	resolveUnknownConcurrencyProject(c)

	resp := historyResponse{
		Range:           rangeKey,
		Chart:           "agents",
		Group:           "project",
		Start:           c.Start,
		End:             c.End,
		BucketSeconds:   c.BucketSeconds,
		BucketStarts:    c.BucketStarts,
		Total:           c.Peak,
		Series:          []historyPoint{},
		TopContributors: []historyContributor{},
		Concurrency:     &historyConcurrency{Peak: c.Peak, Average: c.Average, Current: c.Current},
		Scope:           scope,
	}

	keys := sortKeysByValueDesc(c.PeakByKey)
	resp.Series = appendSparsePoints(resp.Series, keys, c.ByKey, c.BucketStarts)
	resp.TopContributors = topHistoryContributors(keys, c.PeakByKey, 5)
	return resp
}

// historyStateProjectLimit caps chart=state's project rows: unlike the cost
// chart's separate top-contributors side list, a state-chart project IS a
// rendered grid row, so only the busiest N are worth showing — years of
// one-off worktree sessions would otherwise render as an unbounded, mostly
// stale row list (issue #1046).
const historyStateProjectLimit = 8

// buildStateResponse flattens a per-state concurrency reconstruction into the
// activity-matrix envelope (#981). Project row order is busiest-first, by
// each project's total count summed across every state and bucket — the same
// "rank by what the reader cares about" convention sortKeysByValueDesc gives
// every other chart's top-contributors list. Rows are capped to the busiest
// historyStateProjectLimit and ByState is pruned to match (#1046).
func buildStateResponse(rangeKey, scope string, s *outbound.StateSeriesResult) historyStateResponse {
	totals := map[string]float64{}
	for _, byProject := range s.ByState {
		for project, vals := range byProject {
			for _, v := range vals {
				totals[project] += v
			}
		}
	}
	resolveUnknownStateProject(s, totals)

	projects := sortKeysByValueDesc(totals)
	if len(projects) > historyStateProjectLimit {
		projects = projects[:historyStateProjectLimit]
	}

	return historyStateResponse{
		Range:         rangeKey,
		Chart:         "state",
		Group:         "project",
		Start:         s.Start,
		End:           s.End,
		BucketSeconds: s.BucketSeconds,
		BucketStarts:  s.BucketStarts,
		Projects:      projects,
		ByState:       pruneStateProjects(s.ByState, projects),
		Concurrency:   &historyConcurrency{Peak: s.Peak, Average: s.Average, Current: s.Current},
		Scope:         scope,
	}
}

// pruneStateProjects drops every by-state project entry outside the capped
// row set kept (EVERY canonical state key is preserved, even if its pruned
// sub-map ends up empty) — the response shouldn't carry per-bucket series for
// rows the client will never draw (#1046). The code iterates byState rather
// than naming states, so it was already correct when #1801 added a fourth;
// this sentence said "all three" and was the copy that went stale.
func pruneStateProjects(byState map[string]map[string][]float64, keep []string) map[string]map[string][]float64 {
	keepSet := make(map[string]bool, len(keep))
	for _, p := range keep {
		keepSet[p] = true
	}
	out := make(map[string]map[string][]float64, len(byState))
	for state, byProject := range byState {
		pruned := make(map[string][]float64, len(keep))
		for project, vals := range byProject {
			if keepSet[project] {
				pruned[project] = vals
			}
		}
		out[state] = pruned
	}
	return out
}

// historyUnknownShareKeep is the one policy decision every chart's "unknown"/
// CWD-less/keyless bucket shares: surfaced only when its value is at least
// historyUnknownMinShare of the window's grand total, dropped otherwise as a
// misleading sliver. Factored out so resolveUnknownBucket/
// resolveUnknownConcurrencyProject/resolveUnknownStateProject each implement
// only their own map shape's mutation, not three copies of this arithmetic.
func historyUnknownShareKeep(value, grand float64) bool {
	return grand > 0 && value/grand >= historyUnknownMinShare
}

// resolveUnknownBucket relabels or drops the "" key that CostSeries emits for
// rows missing a value on the group axis (branch/provider/model), per the ≥10%
// share rule. A no-op for project/session, which always carry a key. What is
// dropped here leaves APITotals too; a kept part stays there under "".
func resolveUnknownBucket(s *outbound.CostSeriesResult) {
	uTotal, ok := s.Totals[""]
	if !ok {
		return
	}
	grand := 0.0
	for _, v := range s.Totals {
		grand += v
	}
	uSeries := s.ByKey[""]
	delete(s.Totals, "")
	delete(s.ByKey, "")
	if historyUnknownShareKeep(uTotal, grand) {
		s.Totals[historyUnknownLabel] = uTotal
		if uSeries != nil {
			s.ByKey[historyUnknownLabel] = uSeries
		}
	} else {
		delete(s.APITotals, "")
	}
}

// resolveUnknownConcurrencyProject is resolveUnknownBucket's chart=agents
// counterpart, over ConcurrencyResult's ByKey/PeakByKey shape — both keyed by
// project, unlike CostSeriesResult's single Totals/ByKey pair (#1046).
func resolveUnknownConcurrencyProject(c *outbound.ConcurrencyResult) {
	uPeak, ok := c.PeakByKey[""]
	if !ok {
		return
	}
	grand := 0.0
	for _, v := range c.PeakByKey {
		grand += v
	}
	uSeries := c.ByKey[""]
	delete(c.PeakByKey, "")
	delete(c.ByKey, "")
	if historyUnknownShareKeep(uPeak, grand) {
		c.PeakByKey[historyUnknownLabel] = uPeak
		if uSeries != nil {
			c.ByKey[historyUnknownLabel] = uSeries
		}
	}
}

// resolveUnknownStateProject is resolveUnknownBucket's chart=state
// counterpart: totals is buildStateResponse's already-computed per-project
// ranking sum (mutated in place); s.ByState's three per-state sub-maps are
// mutated to match — deleting the "" project entirely, or relabeling it to
// historyUnknownLabel in every state that has one, per the same ≥10%-share
// rule (#1046).
func resolveUnknownStateProject(s *outbound.StateSeriesResult, totals map[string]float64) {
	uTotal, ok := totals[""]
	if !ok {
		return
	}
	grand := 0.0
	for _, v := range totals {
		grand += v
	}
	keep := historyUnknownShareKeep(uTotal, grand)
	delete(totals, "")
	if keep {
		totals[historyUnknownLabel] = uTotal
	}
	for _, byProject := range s.ByState {
		vals, ok := byProject[""]
		if !ok {
			continue
		}
		delete(byProject, "")
		if keep {
			byProject[historyUnknownLabel] = vals
		}
	}
}

// historyForecastEnabled defaults to on; ?forecast=false|0 disables it.
func historyForecastEnabled(q url.Values) bool {
	switch q.Get("forecast") {
	case "false", "0":
		return false
	default:
		return true
	}
}

// historyForecastBuckets returns the projection horizon: an explicit positive
// ?forecast_buckets= override, else ~20% of the visible buckets (min 1, cap 60).
func historyForecastBuckets(q url.Values, n int) int {
	if b := q.Get("forecast_buckets"); b != "" {
		if v, err := strconv.Atoi(b); err == nil && v > 0 {
			return v
		}
	}
	h := n / 5
	if h < 1 {
		h = 1
	}
	if h > 60 {
		h = 60
	}
	return h
}

// computeLinearForecast projects future spend by extrapolating the window's
// mean per-bucket rate (total ÷ bucket count) forward over `horizon` buckets —
// a linear extrapolation of cumulative spend. It depends only on the total and
// the elapsed bucket count, not on where in the window the spend landed: the
// same total yields the same projection whether spend was bursty-early or
// bursty-late. (A least-squares fit over the sparse, mostly-zero per-bucket
// deltas does depend on burst position, which made the headline projection
// swing widely for identical totals.) basis is "linear" so the UI labels it an
// estimate.
func computeLinearForecast(bucketStarts []int64, bucketSeconds int64, currentTotal float64, horizon int) *historyForecast {
	n := len(bucketStarts)
	fc := &historyForecast{Basis: "linear", HorizonBuckets: horizon, Series: []historyForecastPoint{}}
	if n == 0 {
		fc.Projected = currentTotal
		return fc
	}
	rate := currentTotal / float64(n) // mean USD per bucket over the window
	lastTS := bucketStarts[n-1]
	for k := 1; k <= horizon; k++ {
		fc.Series = append(fc.Series, historyForecastPoint{TS: lastTS + int64(k)*bucketSeconds, Value: rate})
	}
	fc.Projected = currentTotal + rate*float64(horizon)
	return fc
}
