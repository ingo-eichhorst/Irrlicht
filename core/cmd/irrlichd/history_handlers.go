package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"irrlicht/core/application/services"
	"irrlicht/core/ports/outbound"
)

// serveHistoryDoraChart serves chart=dora (#951): requires exactly one
// ?project=, since DORA metrics are inherently repo-scoped — unlike
// cost/yield's implicit "all projects." Any other resolution failure
// (project not found, not a git repo, no release tags) is a well-formed 200
// with Available:false, not an error, mirroring
// serveHistoryAgentsChart's nil-reader / fetchHistoryCostSeries's
// nil-tracker empty-but-valid payload convention.
//
// ctx is the REQUEST's context, and passing it is half of #1563's bound: the
// other half is services.DoraGitBudget, which this derives from it, but a
// browser that navigates away or a daemon shutting down cancels the git walks
// immediately rather than leaving them to run out that budget for a response
// nobody will read. Before #1563 the git calls were rooted at
// context.Background() inside the adapter, so neither bound existed and this
// handler could hold a connection for `N x 30s` on a server whose WriteTimeout
// is deliberately 0.
func serveHistoryDoraChart(ctx context.Context, w http.ResponseWriter, git historyGitReader, sessions historySessionLister, project string, hq historyQuery) {
	if project == "" {
		http.Error(w, "chart=dora requires ?project=<name>", http.StatusBadRequest)
		return
	}
	if strings.Contains(project, ",") {
		http.Error(w, "chart=dora requires exactly one project, not a comma-separated list", http.StatusBadRequest)
		return
	}

	result, err := services.ComputeDoraMetrics(ctx, git, sessions, project, hq.start, hq.end)
	if err != nil {
		http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
		return
	}

	writeHistoryJSON(w, historyDoraResponse{
		Range:               hq.rangeKey,
		Chart:               "dora",
		Project:             project,
		Start:               hq.start,
		End:                 hq.end,
		Available:           result.Available,
		Message:             result.Message,
		DeploymentFrequency: toDoraMetric(result.DeploymentFrequency),
		LeadTime:            toDoraMetric(result.LeadTime),
		ChangeFailureRate:   toDoraMetric(result.ChangeFailureRate),
		MTTR:                toDoraMetric(result.MTTR),
	})
}

// writeHistoryJSON encodes v as a history endpoint's JSON response body.
func writeHistoryJSON(w http.ResponseWriter, v any) {
	w.Header().Set(headerContentType, contentTypeJSON)
	json.NewEncoder(w).Encode(v)
}

// serveHistoryAgentsChart serves chart=agents: a concurrent-agents series
// reconstructed from lifecycle recordings via ConcurrencyReader.AgentsSeries
// (Phase 3, #751). A nil reader or an unresolved recordings dir yields an
// empty-but-valid payload rather than an error.
func serveHistoryAgentsChart(w http.ResponseWriter, concurrency outbound.ConcurrencyReader, rangeKey, scopeEcho string, query outbound.SeriesQuery) {
	var cr *outbound.ConcurrencyResult
	if concurrency != nil {
		c, err := concurrency.AgentsSeries(query)
		if err != nil {
			http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
			return
		}
		cr = c
	}
	if cr == nil {
		// No reader (recordings dir unresolved): empty-but-valid payload.
		cr = &outbound.ConcurrencyResult{Start: query.Start, End: query.End, BucketSeconds: query.BucketSeconds, BucketStarts: []int64{}, ByKey: map[string][]float64{}, PeakByKey: map[string]float64{}}
	}
	writeHistoryJSON(w, buildAgentsResponse(rangeKey, scopeEcho, cr))
}

// serveHistoryStateChart serves chart=state (#981): a per-project, per-state
// series reconstructed from lifecycle recordings via
// ConcurrencyReader.StateSeries — AgentsSeries' per-state counterpart.
//
// One bucket per canonical state, and the key set is DERIVED
// (outbound.NewStateBuckets, below) rather than fixed at three: unlike the
// history bar's strip — which had a fixed-width code per bucket, and until
// #1805 widened it no spare code to spend — this payload is a map with no
// encoding limit at all, so it has carried `error` since #1801. A nil reader or an unresolved recordings dir yields an
// empty-but-valid payload rather than an error, mirroring
// serveHistoryAgentsChart.
func serveHistoryStateChart(w http.ResponseWriter, concurrency outbound.ConcurrencyReader, rangeKey, scopeEcho string, query outbound.SeriesQuery) {
	var sr *outbound.StateSeriesResult
	if concurrency != nil {
		s, err := concurrency.StateSeries(query)
		if err != nil {
			http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
			return
		}
		sr = s
	}
	if sr == nil {
		sr = &outbound.StateSeriesResult{
			Start: query.Start, End: query.End, BucketSeconds: query.BucketSeconds,
			BucketStarts: []int64{},
			// #1801: the same buckets a real reader would have produced,
			// derived from the vocabulary. Hand-typing the key list here was
			// how a no-reader response came to carry a DIFFERENT set of states
			// from a live one.
			ByState: outbound.NewStateBuckets(),
		}
	}
	writeHistoryJSON(w, buildStateResponse(rangeKey, scopeEcho, sr))
}

// fetchHistoryCostSeries resolves the cost series for the cost/tokens/co2/
// models/providers charts. A nil tracker (init failed) yields an
// empty-but-valid payload so the dashboard renders cleanly instead of
// erroring; ok is false only when a present tracker's query itself failed.
func fetchHistoryCostSeries(tracker outbound.CostTracker, query outbound.SeriesQuery) (series *outbound.CostSeriesResult, ok bool) {
	if tracker == nil {
		return &outbound.CostSeriesResult{Start: query.Start, End: query.End, BucketSeconds: query.BucketSeconds, BucketStarts: []int64{}, ByKey: map[string][]float64{}, Totals: map[string]float64{}}, true
	}
	s, err := tracker.CostSeries(query)
	if err != nil {
		return nil, false
	}
	return s, true
}

// There is no ?include_subagents= any more (#1905 recording). Autonomy counts
// every run, subagent runs included: they are runs Irrlicht recorded, and which
// ones a window holds stopped being a per-request choice. An old client still
// sending the parameter is answered with every run, which is what its
// affirmative setting asked for and a superset of what its default did — never
// an error, because a query parameter that no longer exists is not a bad
// request. The `kind` and `parent` fields on each row are what still tell a
// subagent's run from a top-level one.

// historyChartDeps bundles the readers the non-cost charts need, so the
// dispatcher below takes one value instead of four positional collaborators
// (go:S107).
type historyChartDeps struct {
	sessions    historySessionLister
	concurrency outbound.ConcurrencyReader
	git         historyGitReader
	autonomy    outbound.AutonomySpanStore
}

// serveNonCostHistoryChart answers every chart that is not a cost time series
// and reports whether it did. Each of these reads a different store — completed
// sessions, git, the lifecycle recordings, the autonomy span log — and none of
// them touches the group/metric/scope machinery the cost path needs, which is
// why they resolve here rather than downstream of it.
func serveNonCostHistoryChart(w http.ResponseWriter, r *http.Request, hq historyQuery, deps historyChartDeps) bool {
	switch hq.chart {
	case chartAutonomyProjects:
		// Autonomy (#1905) reads the always-on span log, never the opt-in
		// recordings — see outbound.AutonomySpanStore for why that matters, and
		// history_autonomy_concurrency.go for why the concurrency figure is
		// derived from those same spans rather than from ConcurrencyReader.
		serveHistoryAutonomyProjectsChart(w, deps.autonomy, hq.rangeKey, hq.seriesQuery.BucketSeconds, hq.start, hq.end)
	case chartAutonomyDuration:
		// The same section's aggregate element, over the same store and the
		// same window (#1905) — see history_autonomy_duration.go for why a
		// percentile over every project and a maximum over one are both needed.
		serveHistoryAutonomyDurationChart(w, deps.autonomy, hq.rangeKey, hq.seriesQuery.BucketSeconds, hq.start, hq.end)
	case "yield":
		// A per-project aggregate over completed sessions, not a time series (#373).
		writeHistoryJSON(w, buildYieldResponse(hq.rangeKey, hq.group, hq.start, hq.end, hq.seriesQuery.PlanBasis, deps.sessions))
	case "dora":
		// A per-project period summary computed from git on request (#951).
		serveHistoryDoraChart(r.Context(), w, deps.git, deps.sessions, r.URL.Query().Get("project"), hq)
	case "agents":
		serveHistoryAgentsChart(w, deps.concurrency, hq.rangeKey, hq.scopeEcho, hq.seriesQuery)
	case "state":
		serveHistoryStateChart(w, deps.concurrency, hq.rangeKey, hq.scopeEcho, hq.seriesQuery)
	default:
		return false
	}
	return true
}

func handleGetHistory(tracker outbound.CostTracker, sessions historySessionLister, concurrency outbound.ConcurrencyReader, git historyGitReader, autonomy outbound.AutonomySpanStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		hq, ok := resolveHistoryQuery(w, q)
		if !ok {
			return
		}

		// Every chart that is NOT a cost series answers here and returns; only
		// the cost/tokens/co2/models/providers family falls through to the
		// cost-tracker path below.
		if serveNonCostHistoryChart(w, r, hq, historyChartDeps{
			sessions: sessions, concurrency: concurrency, git: git, autonomy: autonomy,
		}) {
			return
		}

		projects, providers, tokenTypes, ok := historyCrossFilters(q, hq.group)
		if !ok {
			http.Error(w, "invalid token_type: use input|output|cache_read|cache_creation", http.StatusBadRequest)
			return
		}
		hq.seriesQuery.Metric = hq.metric
		hq.seriesQuery.Projects = projects
		hq.seriesQuery.Providers = providers
		hq.seriesQuery.TokenTypes = tokenTypes

		series, ok := fetchHistoryCostSeries(tracker, hq.seriesQuery)
		if !ok {
			http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
			return
		}

		resp := buildHistoryResponse(hq.rangeKey, hq.chart, hq.group, hq.scopeEcho, series, q)
		resp.Ref = hq.seriesQuery.Refs.Strings()
		writeHistoryJSON(w, resp)
	}
}
