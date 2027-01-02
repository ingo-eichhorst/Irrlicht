package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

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

// historyGroupKnown validates the requested ?group= axis, writing a 400 and
// returning false for anything outside the supported set.
func historyGroupKnown(w http.ResponseWriter, group string) bool {
	switch group {
	case "project", "branch", "provider", "model", "session":
		// implemented (Phase 2)
	case "token_type":
		// implemented (faceted) — tokens metric only (validated below)
	default:
		http.Error(w, "unknown group: "+group, http.StatusBadRequest)
		return false
	}
	return true
}

// historyMetricAndGroup derives the measured metric and the effective
// stacking axis from chart and the requested group. chart picks the measured
// metric for tokens/co2; models/providers/agents are presets that pin the
// stacking axis to that dimension (one-click "cost by X"; agents is
// reconstructed per project only), overriding whatever ?group= requested.
func historyMetricAndGroup(chart, group string) (metric, effectiveGroup string) {
	switch chart {
	case "tokens":
		return "tokens", group
	case "co2":
		return "co2", group
	case "models":
		return "cost", "model"
	case "providers":
		return "cost", "provider"
	case "agents":
		return "cost", "project"
	case "state":
		// Same project-only limitation as agents: recordings carry no
		// branch/provider/model axis. Metric is unused for chart=state (it
		// never touches CostTracker), "cost" is just a harmless placeholder.
		return "cost", "project"
	default:
		return "cost", group
	}
}

// historyGroupMetricMismatch reports the one invalid chart/group combination:
// token_type is inherently a token concept — it can't slice cost (we store no
// per-token-type cost on disk).
func historyGroupMetricMismatch(group, metric string) bool {
	return group == "token_type" && metric != "tokens"
}

// historyScopeEcho renders a parsed ?scope= drilldown back into its
// "field:value" wire form, or "" when there is no active scope.
func historyScopeEcho(field, value string) string {
	if field == "" {
		return ""
	}
	return field + ":" + value
}

// historyCrossFilters resolves the orthogonal ?project=/?provider=/?token_type=
// cross-filters (comma-separated, multi-value). The active group dimension is
// never filtered — drop whichever matches it — so a dimension is never both a
// stacking axis and a filter. ok is false for an invalid ?token_type=, which
// the caller turns into a 400.
func historyCrossFilters(q url.Values, group string) (projects, providers, tokenTypes []string, ok bool) {
	projects = parseCSVParam(q.Get("project"))
	providers = parseCSVParam(q.Get("provider"))
	tokenTypes, ok = parseTokenTypeFilter(q.Get("token_type"))
	if !ok {
		return nil, nil, nil, false
	}
	switch group {
	case "project":
		projects = nil
	case "provider":
		providers = nil
	case "token_type":
		tokenTypes = nil
	}
	return projects, providers, tokenTypes, true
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
		rk, s, e, valid := resolveHistoryRange(q)
		if !valid {
			http.Error(w, "invalid range: use range=day|week|month|year|this-month or start&end (unix seconds)", http.StatusBadRequest)
			return "", 0, 0, 0, false
		}
		return rk, s, e, historyBucketSeconds(q, e-s), true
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

	group := q.Get("group")
	if group == "" {
		group = "project"
	}
	if !historyGroupKnown(w, group) {
		return historyQuery{}, false
	}

	metric, group := historyMetricAndGroup(chart, group)
	if historyGroupMetricMismatch(group, metric) {
		http.Error(w, "group=token_type requires chart=tokens", http.StatusBadRequest)
		return historyQuery{}, false
	}

	refs, refsOK := historyRefFilter(w, q, chart)
	if !refsOK {
		return historyQuery{}, false
	}

	scopeField, scopeValue := parseHistoryScope(q.Get("scope"))
	scopeEcho := historyScopeEcho(scopeField, scopeValue)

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

// parseHistoryScope parses a ?scope=field:value drilldown filter, used to
// re-scope the series to one contributor. Returns empty field/value (no filter)
// for an empty, malformed, or unknown-field scope. The value may itself contain
// colons (split on the first only).
func parseHistoryScope(s string) (field, value string) {
	i := strings.IndexByte(s, ':')
	if i <= 0 || i == len(s)-1 {
		return "", ""
	}
	switch f := s[:i]; f {
	case "project", "branch", "provider", "model", "session":
		return f, s[i+1:]
	}
	return "", ""
}

// parseCSVParam splits a comma-separated multi-value filter param into its
// trimmed, non-empty values. Returns nil (no constraint) for an empty param.
func parseCSVParam(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseTokenTypeFilter parses the ?token_type= cross-filter into validated token
// kinds. An empty param is no filter (nil, true); an unrecognized kind is
// rejected (nil, false) so the handler can 400 rather than silently ignore it.
func parseTokenTypeFilter(s string) ([]string, bool) {
	raw := parseCSVParam(s)
	if raw == nil {
		return nil, true
	}
	valid := map[string]bool{}
	for _, k := range outbound.TokenTypeKeys {
		valid[k] = true
	}
	for _, p := range raw {
		if !valid[p] {
			return nil, false
		}
	}
	return raw, true
}

// resolveHistoryRange resolves the requested window to [start, end) unix
// seconds. Precedence: explicit start&end → calendar shorthand / trailing
// window via range. Missing range defaults to "day". Returns ok=false on a
// malformed explicit range or an unknown range key.
func resolveHistoryRange(q url.Values) (rangeKey string, start, end int64, ok bool) {
	if s := q.Get("start"); s != "" {
		startN, err1 := strconv.ParseInt(s, 10, 64)
		endN, err2 := strconv.ParseInt(q.Get("end"), 10, 64)
		if err1 != nil || err2 != nil || endN <= startN {
			return "", 0, 0, false
		}
		return "custom", startN, endN, true
	}
	rk := q.Get("range")
	if rk == "" {
		rk = "day"
	}
	now := time.Now()
	nowUnix := now.Unix()
	switch rk {
	case "day", "week", "month", "year":
		return rk, nowUnix - costTimeframeSeconds[rk], nowUnix, true
	case "this-month":
		first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		return rk, first.Unix(), nowUnix, true
	default:
		return "", 0, 0, false
	}
}

// historyBucketSeconds picks a bucket width: an explicit positive ?bucket=
// override, else downsampled by span — 1 m for ≤2 d, 1 h for ≤14 d, else 1 d.
func historyBucketSeconds(q url.Values, span int64) int64 {
	if b := q.Get("bucket"); b != "" {
		if v, err := strconv.ParseInt(b, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	switch {
	case span <= 2*24*3600:
		return 60
	case span <= 14*24*3600:
		return 3600
	default:
		return 86400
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
// every other chart (downsampled by span via historyBucketSeconds), the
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
