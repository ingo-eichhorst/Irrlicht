package main

import (
	"net/http"
	"net/url"
	"time"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// historyChartKnown validates the requested ?chart= value. Charts implemented
// in Phase 1-3 pass through; anything else is a client error (writes a 400).
// Returns false once it has already written the response, in which case the
// caller must return immediately.
func historyChartKnown(w http.ResponseWriter, chart string) bool {
	if isCostRowChart(chart) {
		return true
	}
	switch chart {
	case "yield":
		// implemented (#373) — handled after range resolution below
	case "dora":
		// implemented (#951) — handled after range resolution below
	case "agents":
		// implemented (Phase 3) — handled after range resolution below
	case "state":
		// implemented (#981, the "Activity Matrix" — time-in-state, the
		// optional second half of #751) — handled after range resolution below
	case chartAutonomyProjects, chartAutonomyDuration:
		// implemented (#1905, the Autonomy section's two elements — the
		// aggregate percentile chart and the per-project panels) — both bring
		// the SAME ?window= vocabulary, resolved in resolveHistoryQuery
	default:
		http.Error(w, "unknown chart: "+chart, http.StatusBadRequest)
		return false
	}
	return true
}

// isCostRowChart reports whether chart is a series made from cost rows.
func isCostRowChart(chart string) bool {
	switch chart {
	case "cost", "tokens", "co2", "models", "providers":
		// implemented (Phase 2); co2 added for issue #829
		return true
	}
	return false
}

// handleGetHistory serves GET /api/v1/history?range=&chart=&group=&start=&end=
// &bucket=&forecast=&forecast_buckets=. Range is a trailing window
// (day|week|month|year), a calendar shorthand (this-month), or an explicit
// start&end (unix seconds). Bucket granularity is downsampled at read time.
// historyQuery is the validated, defaulted request shape handleGetHistory's
// callers (the yield/agents/cost-series branches) all build their response
// from. Assembled by resolveHistoryQuery, which owns every early-exit
// validation so handleGetHistory's own body stays a flat dispatch.
type historyQuery struct {
	chart       string
	group       string
	metric      string
	scopeEcho   string
	rangeKey    string
	start, end  int64
	seriesQuery outbound.SeriesQuery
}

// resolveHistoryWindow resolves a chart's [start, end) window and bucket width
// from whichever window selector that chart owns, writing the 400 and returning
// ok=false on an invalid one.
//
// THREE VOCABULARIES, and the split between them is the point (#1905):
//
//   - Autonomy's ?window= keys are WINDOW LENGTHS: "24h" IS one day.
//   - chart=state's ?granularity= keys are BUCKET WIDTHS times a count, so
//     "24h" there resolves to a THIRTY-DAY window.
//   - everything else uses ?range=/?start=&end= plus a span-derived bucket.
//
// The first two look identical and mean different things, which is why they
// resolve through separate tables rather than one shared map —
// TestAutonomyWindows_AreNotHistoryGranularities is the tripwire that keeps a
// later refactor from merging them.
func resolveHistoryWindow(w http.ResponseWriter, q url.Values, chart string) (rangeKey string, start, end, bucketSeconds int64, ok bool) {
	switch {
	case isAutonomyChart(chart):
		window := q.Get("window")
		if window == "" {
			window = autonomyDefaultWindow()
		}
		bs, s, e, known := resolveAutonomyWindow(window)
		if !known {
			http.Error(w, autonomyWindowError(chart), http.StatusBadRequest)
			return "", 0, 0, 0, false
		}
		return window, s, e, bs, true
	case chart == "state":
		granularity := q.Get("granularity")
		if granularity == "" {
			granularity = "24h"
		}
		bs, s, e, known := resolveHistoryGranularity(granularity)
		if !known {
			http.Error(w, "invalid granularity: use 1m|10m|60m|8h|24h|7d|1mo|6mo|1y", http.StatusBadRequest)
			return "", 0, 0, 0, false
		}
		return granularity, s, e, bs, true
	default:
		rk, s, e, bs, err := history.Window(q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return "", 0, 0, 0, false
		}
		return rk, s, e, bs, true
	}
}

// resolveHistoryQuery parses and validates handleGetHistory's query params,
// writing the appropriate 400 response and returning ok=false on the first
// invalid one.
func resolveHistoryQuery(w http.ResponseWriter, q url.Values) (historyQuery, bool) {
	chart := q.Get("chart")
	if chart == "" {
		chart = "cost"
	}
	if !historyChartKnown(w, chart) {
		return historyQuery{}, false
	}

	metric, group, err := history.Axis(chart, q.Get("group"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return historyQuery{}, false
	}

	refs, refsOK := historyRefFilter(w, q, chart)
	if !refsOK {
		return historyQuery{}, false
	}

	scopeField, scopeValue, scopeEcho := history.Scope(q.Get("scope"))

	planBasis, bok := historyPlanBasis(w, q)
	if !bok {
		return historyQuery{}, false
	}

	rangeKey, start, end, bucketSeconds, wok := resolveHistoryWindow(w, q, chart)
	if !wok {
		return historyQuery{}, false
	}

	seriesQuery := outbound.SeriesQuery{
		Start:         start,
		End:           end,
		BucketSeconds: bucketSeconds,
		Group:         group,
		ScopeField:    scopeField,
		ScopeValue:    scopeValue,
		Refs:          refs,
		PlanBasis:     planBasis,
	}

	return historyQuery{
		chart:       chart,
		group:       group,
		metric:      metric,
		scopeEcho:   scopeEcho,
		rangeKey:    rangeKey,
		start:       start,
		end:         end,
		seriesQuery: seriesQuery,
	}, true
}

// historyRefFilter reads ?ref=name:value (#2373), writing a 400 for a malformed
// one and for a chart that is not made from cost rows: only those carry refs, and
// an unfiltered answer would look like a filtered one.
func historyRefFilter(w http.ResponseWriter, q url.Values, chart string) (session.RefFilter, bool) {
	refs, err := session.ParseRefFilter(q["ref"])
	if err != nil {
		http.Error(w, "invalid ref: "+err.Error(), http.StatusBadRequest)
		return nil, false
	}
	if len(refs) > 0 && !isCostRowChart(chart) {
		http.Error(w, "ref does not apply to chart="+chart, http.StatusBadRequest)
		return nil, false
	}
	return refs, true
}

// historyPlanBasis reads ?cost_basis= (#2369): "plan" measures costs on the
// plan basis, no value leaves them at the API token cost. Anything else is a
// 400 and ok=false.
func historyPlanBasis(w http.ResponseWriter, q url.Values) (planBasis, ok bool) {
	switch q.Get("cost_basis") {
	case "":
		return false, true
	case "plan":
		return true, true
	default:
		http.Error(w, "invalid cost_basis: use cost_basis=plan or leave it out", http.StatusBadRequest)
		return false, false
	}
}

// historyGranularitySpec pairs a named granularity's bucket width with the
// number of buckets its default window shows — the "zoom level" for
// chart=state's activity matrix (#981): picking a granularity changes both
// the bucket width and the visible span at once (e.g. "1 min" buckets show
// the last 45 minutes, "1 year" buckets show the last 8 years).
type historyGranularitySpec struct {
	bucketSeconds int64
	buckets       int64
}

// historyGranularitySpecs is chart=state's only bucket-width source — unlike
// every other chart (downsampled by span in history.Window), the
// activity matrix always resolves both bucket width and window from a single
// named step. The month/6-month/year entries use an averaged bucket width
// (30/182/365 days) rather than true calendar boundaries: the shared series
// pipeline assumes a uniform bucket stride (BucketStarts is a fixed-step
// loop — see StateSeries/AgentsSeries/CostSeries), and switching that to
// variable-width calendar buckets would be a cross-cutting change touching
// every chart, not just this one. Tracked as a known approximation — see the
// feature issue's open questions.
var historyGranularitySpecs = map[string]historyGranularitySpec{
	"1m":  {60, 45},
	"10m": {600, 48},
	"60m": {3600, 24},
	"8h":  {8 * 3600, 21},
	"24h": {86400, 30},
	"7d":  {7 * 86400, 20},
	"1mo": {30 * 86400, 18},
	"6mo": {182 * 86400, 10},
	"1y":  {365 * 86400, 8},
}

// resolveHistoryGranularity resolves a chart=state ?granularity= value into a
// bucket width and a trailing [start, now] window — the default window for
// that granularity's zoom level. ok is false for an unrecognized granularity.
func resolveHistoryGranularity(granularity string) (bucketSeconds, start, end int64, ok bool) {
	spec, known := historyGranularitySpecs[granularity]
	if !known {
		return 0, 0, 0, false
	}
	end = time.Now().Unix()
	start = end - spec.bucketSeconds*spec.buckets
	return spec.bucketSeconds, start, end, true
}
