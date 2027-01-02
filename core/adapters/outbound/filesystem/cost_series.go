package filesystem

import (
	"os"
	"path/filepath"
	"strings"

	"irrlicht/core/ports/outbound"
)

// seriesAgg tracks one session's running cumulative values while a cost file is
// scanned, so the next in-range row's delta can be measured. prev is the
// previous cumulative value of the selected metric; prevIn/prevOut/prevRead/
// prevCreate back the per-token-kind deltas (the in/out/cache split and the
// token_type bands). Unlike Phase 1, deltas are attributed to the group key on
// the row that closes each interval (see scanSeries), so a session that changes
// branch/model/provider mid-flight splits correctly.
type seriesAgg struct {
	prev       float64
	hasPrev    bool
	prevIn     float64
	prevOut    float64
	prevRead   float64
	prevCreate float64
	prevAPI    float64
	plan       planMeter // used only with SeriesQuery.PlanBasis
}

// advance seeds/updates a session's running baselines to the current row's
// values. A method (not a per-row closure) so the scan loop allocates nothing.
func (s *seriesAgg) advance(cv cumulativeSnapshot) {
	s.prev = cv.metric
	s.prevIn, s.prevOut, s.prevRead, s.prevCreate = cv.in, cv.out, cv.read, cv.create
	s.prevAPI = cv.api
	s.hasPrev = true
}

// maxSeriesBuckets caps how many buckets CostSeries will allocate, so a wide
// span paired with a tiny bucket (e.g. a custom range with ?bucket=1) can't
// force a multi-gigabyte allocation. When the requested granularity would
// exceed it, the bucket is coarsened to keep [start, end) covered within the
// ceiling; the result reports the BucketSeconds actually used.
const maxSeriesBuckets = 10000

// rowKey returns a row's value on the requested group axis. For project an
// empty value falls back to the filename (matching CostsInWindows); the other
// axes return "" for a missing value, which the handler buckets as "unknown".
func rowKey(r snapshotRow, group, fallback string) string {
	switch group {
	case "branch":
		return r.Branch
	case "provider":
		return r.Provider
	case "model":
		return r.Model
	case "session":
		return r.Session
	default: // project
		if r.Project != "" {
			return r.Project
		}
		return fallback
	}
}

// rowTokenSum returns the row's cumulative token count summed over the selected
// token kinds. sel names which counters the tokens metric measures; an
// unfiltered query selects all four, matching the plain in+out+cache total.
func rowTokenSum(r snapshotRow, sel map[string]bool) float64 {
	var s float64
	if sel["input"] {
		s += float64(r.CumIn)
	}
	if sel["output"] {
		s += float64(r.CumOut)
	}
	if sel["cache_read"] {
		s += float64(r.CumRead)
	}
	if sel["cache_creation"] {
		s += float64(r.CumCreate)
	}
	return s
}

// providerKey is the provider filter/grouping value for a row, surfacing a
// missing provider under "unknown" so the empty-provider slice is selectable by
// an explicit provider filter (the handler relabels the grouped "" key the same
// way via its ≥10% rule).
func providerKey(r snapshotRow) string {
	if r.Provider == "" {
		return "unknown"
	}
	return r.Provider
}

// addBand folds one token kind's positive per-bucket delta into out under the
// kind's key — used when grouping the tokens metric by token_type, where each
// in-range row contributes up to four bands. A deselected kind (token_type
// filter) or a non-positive delta contributes nothing.
func addBand(out *outbound.CostSeriesResult, key string, idx, n int, d float64, sel map[string]bool) {
	if !sel[key] || d <= 0 {
		return
	}
	dst := out.ByKey[key]
	if dst == nil {
		dst = make([]float64, n)
		out.ByKey[key] = dst
	}
	dst[idx] += d
	out.Totals[key] += d
}

// seriesFilter is SeriesQuery's cross-filter set resolved to lookup form for the
// scan loop. A nil projects/providers map means no constraint on that axis;
// tokens is always populated (all four kinds when unfiltered) and names which
// token counters the tokens metric sums. groupByToken is true when the series
// is keyed by token type (a row contributes bands, not a single group key).
// planPrice is set for a cost query on the plan basis while a price is known.
type seriesFilter struct {
	projects     map[string]bool
	providers    map[string]bool
	tokens       map[string]bool
	groupByToken bool
	planPrice    outbound.PlanPricer
}

// resolveSeriesFilter materializes the query's cross-filters once per request so
// the per-row scan does only map lookups. A token_type filter is honored only
// for the tokens metric (it can't slice cost).
func resolveSeriesFilter(q outbound.SeriesQuery) seriesFilter {
	f := seriesFilter{groupByToken: q.Group == "token_type"}
	if len(q.Projects) > 0 {
		f.projects = make(map[string]bool, len(q.Projects))
		for _, p := range q.Projects {
			f.projects[p] = true
		}
	}
	if len(q.Providers) > 0 {
		f.providers = make(map[string]bool, len(q.Providers))
		for _, p := range q.Providers {
			f.providers[p] = true
		}
	}
	f.tokens = make(map[string]bool, len(outbound.TokenTypeKeys))
	if q.Metric == "tokens" && len(q.TokenTypes) > 0 {
		for _, tt := range q.TokenTypes {
			f.tokens[tt] = true
		}
	} else {
		for _, tt := range outbound.TokenTypeKeys {
			f.tokens[tt] = true
		}
	}
	return f
}

// CostSeries returns an incremental time series bucketed into fixed
// bucketSeconds-wide buckets spanning [Start, End) (unix seconds), keyed by the
// query's group axis, plus each key's total over the range. A session's
// increment in a bucket is the increase in its cumulative metric across the
// rows that fall in that bucket, attributed to the group value on the row that
// closes the interval; the last row before Start (or, failing that, the first
// in-range row) seeds the baseline so pre-range cost is never attributed to the
// first bucket. Because snapshot values are monotonic, summing a key's buckets
// yields the same (max − baseline) total CostsInWindows computes for the
// matching trailing window. One pass over every cost file.
func (t *CostTracker) CostSeries(q outbound.SeriesQuery) (*outbound.CostSeriesResult, error) {
	start, end, bucketSeconds := q.Start, q.End, q.BucketSeconds
	if bucketSeconds <= 0 || end <= start {
		return &outbound.CostSeriesResult{
			Start:         start,
			End:           end,
			BucketSeconds: bucketSeconds,
			BucketStarts:  []int64{},
			ByKey:         map[string][]float64{},
			Totals:        map[string]float64{},
		}, nil
	}
	// Bound the bucket count: coarsen the bucket if the span would otherwise
	// blow past the ceiling, keeping the allocation (and JSON payload) bounded
	// regardless of caller-supplied start/end/bucket.
	if span := end - start; span/bucketSeconds+1 > maxSeriesBuckets {
		bucketSeconds = (span + maxSeriesBuckets - 1) / maxSeriesBuckets
	}
	n := int((end - start + bucketSeconds - 1) / bucketSeconds)
	out := &outbound.CostSeriesResult{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		BucketStarts:  make([]int64, n),
		ByKey:         map[string][]float64{},
		Totals:        map[string]float64{},
	}
	if q.Metric == "tokens" {
		out.TokenSplit = &outbound.TokenSplit{}
	}
	for i := range out.BucketStarts {
		out.BucketStarts[i] = start + int64(i)*bucketSeconds
	}

	filter := resolveSeriesFilter(q)
	if q.PlanBasis && seriesMetricIsCost(q.Metric) {
		filter.planPrice = t.planPrices()
	}
	if filter.planPrice != nil {
		out.APITotals = map[string]float64{}
	}

	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), costFileExt) {
			continue
		}
		fallback := strings.TrimSuffix(e.Name(), costFileExt)
		if err := t.scanSeries(filepath.Join(t.dir, e.Name()), q, filter, bucketSeconds, n, fallback, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// scanSeries streams one cost file once and folds its sessions' per-bucket
// increments into out, keyed by the group value on each interval's end row and
// filtered to the query's scope and cross-filters. A row whose group value is
// empty is keyed under "" (the unknown bucket); for the project axis the empty
// value falls back to the filename, mirroring CostsInWindows. When grouping by
// token_type each in-range row contributes one band per selected token kind
// instead of a single group key.
func (t *CostTracker) scanSeries(path string, q outbound.SeriesQuery, f seriesFilter, bucketSeconds int64, n int, fallback string, out *outbound.CostSeriesResult) error {
	aggs := make(map[string]*seriesAgg)
	// sc bundles the scan-wide constants (fixed for every row in this file)
	// so accumulateGroupedDelta doesn't need them as five separate params
	// (go:S107).
	sc := &seriesScanCtx{out: out, q: q, f: f, fallback: fallback}
	return scanCostFile(path, func(r snapshotRow) {
		s := aggs[r.Session]
		if s == nil {
			s = &seriesAgg{}
			aggs[r.Session] = s
		}
		apiCost := r.Cost
		if f.planPrice != nil {
			r.Cost = s.plan.advance(r, f.planPrice)
		}
		if scanSeriesRowExcluded(r, q, f, fallback) {
			return
		}
		cv := cumulativeSnapshot{
			metric: seriesMetricValue(r, q, f.tokens),
			in:     float64(r.CumIn),
			out:    float64(r.CumOut),
			read:   float64(r.CumRead),
			create: float64(r.CumCreate),
			api:    apiCost,
		}

		if s.seedOrSkip(r, q, cv) {
			return
		}
		if !q.Refs.Match(r.Refs) {
			// Spent under other labels: not in the answer, and not to be
			// counted as an increase of the next row either.
			s.advance(cv)
			return
		}

		// The guards above filter rows to [Start, End), so the index is always
		// within [0, n-1] — no clamp needed.
		idx := int((r.TS - q.Start) / bucketSeconds)
		sc.accumulateGroupedDelta(r, idx, n, s, cv)
		if out.TokenSplit != nil {
			accumulateTokenSplit(out.TokenSplit, f, s, cv)
		}
		if d := cv.api - s.prevAPI; out.APITotals != nil && d > 0 {
			out.APITotals[rowKey(r, q.Group, fallback)] += d
		}
		s.advance(cv)
	})
}

// cumulativeSnapshot bundles one row's current cumulative metric + token
// values — threaded through seedOrSkip/advance/accumulateGroupedDelta/
// accumulateTokenSplit as a single value instead of five separate floats
// (go:S107).
type cumulativeSnapshot struct {
	metric float64
	in     float64
	out    float64
	read   float64
	create float64
	api    float64 // API token cost, which metric is not on the plan basis
}

// seriesScanCtx bundles scanSeries' per-file constants (out, q, f, fallback)
// so accumulateGroupedDelta can take them as one value instead of four
// separate params (go:S107) — all four are fixed for the lifetime of one
// scanSeries call, not per-row state.
type seriesScanCtx struct {
	out      *outbound.CostSeriesResult
	q        outbound.SeriesQuery
	f        seriesFilter
	fallback string
}

// scanSeriesRowExcluded reports whether a row falls outside the query's scope
// drilldown or cross-filters. Cross-filters skip non-matching rows (like
// scope). Project/provider are session-constant in practice, so a skipped
// row carries its baseline forward exactly as the scope drilldown already
// does.
func scanSeriesRowExcluded(r snapshotRow, q outbound.SeriesQuery, f seriesFilter, fallback string) bool {
	if q.ScopeField != "" && rowKey(r, q.ScopeField, fallback) != q.ScopeValue {
		return true
	}
	if f.projects != nil && !f.projects[rowKey(r, "project", fallback)] {
		return true
	}
	if f.providers != nil && !f.providers[providerKey(r)] {
		return true
	}
	return false
}

// seriesMetricIsCost reports whether seriesMetricValue reads a row's cost.
func seriesMetricIsCost(metric string) bool { return metric != "tokens" && metric != "co2" }

// seriesMetricValue resolves a row's value on the query's selected metric:
// the token sum over the filter's selected token kinds, the CO2 estimate, or
// (the default) cost.
func seriesMetricValue(r snapshotRow, q outbound.SeriesQuery, tokens map[string]bool) float64 {
	switch q.Metric {
	case "tokens":
		return rowTokenSum(r, tokens)
	case "co2":
		return r.CO2Grams
	default:
		return r.Cost
	}
}

// seedOrSkip implements scanSeries' pre-range/window-end/first-observation
// short-circuits for one row. Returns true when the row was fully handled
// here (the caller stops processing it): a pre-range row or a session's
// first observation with no pre-range baseline both seed s's running values
// with no delta; a row at/after the window end contributes nothing. In the
// degenerate q.Start > q.End case a row can be both, and pre-range wins.
func (s *seriesAgg) seedOrSkip(r snapshotRow, q outbound.SeriesQuery, cv cumulativeSnapshot) bool {
	if r.TS < q.Start || (r.TS < q.End && !s.hasPrev) {
		s.advance(cv)
		return true
	}
	return r.TS >= q.End
}

// accumulateGroupedDelta folds one row's contribution into out's per-key
// series at bucket idx: when grouping by token type, each selected token
// kind contributes its own band (addBand); otherwise the row's positive
// delta on the query's metric is folded into its group key's series.
func (sc *seriesScanCtx) accumulateGroupedDelta(r snapshotRow, idx, n int, s *seriesAgg, cv cumulativeSnapshot) {
	if sc.f.groupByToken {
		addBand(sc.out, "input", idx, n, cv.in-s.prevIn, sc.f.tokens)
		addBand(sc.out, "output", idx, n, cv.out-s.prevOut, sc.f.tokens)
		addBand(sc.out, "cache_read", idx, n, cv.read-s.prevRead, sc.f.tokens)
		addBand(sc.out, "cache_creation", idx, n, cv.create-s.prevCreate, sc.f.tokens)
		return
	}
	if d := cv.metric - s.prev; d > 0 {
		key := rowKey(r, sc.q.Group, sc.fallback)
		dst := sc.out.ByKey[key]
		if dst == nil {
			dst = make([]float64, n)
			sc.out.ByKey[key] = dst
		}
		dst[idx] += d
		sc.out.Totals[key] += d
	}
}

// accumulateTokenSplit folds one row's per-kind deltas into ts, honoring the
// filter's selected token kinds — used alongside the grouped series so a
// tokens-metric query can report the input/output/cache split regardless of
// its Group axis.
func accumulateTokenSplit(ts *outbound.TokenSplit, f seriesFilter, s *seriesAgg, cv cumulativeSnapshot) {
	if f.tokens["input"] {
		if d := cv.in - s.prevIn; d > 0 {
			ts.Input += d
		}
	}
	if f.tokens["output"] {
		if d := cv.out - s.prevOut; d > 0 {
			ts.Output += d
		}
	}
	var cache float64
	if f.tokens["cache_read"] {
		if d := cv.read - s.prevRead; d > 0 {
			cache += d
		}
	}
	if f.tokens["cache_creation"] {
		if d := cv.create - s.prevCreate; d > 0 {
			cache += d
		}
	}
	ts.Cache += cache
}
