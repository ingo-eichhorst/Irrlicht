package main

import (
	"net/http"
	"time"

	"irrlicht/core/ports/outbound"
)

// Autonomy (#1905) — the History view's own top-level section: TWO ELEMENTS
// over one data source, sharing one window vocabulary and one Range control.
//
//	THE AGGREGATE CHART (chart=autonomy_duration, history_autonomy_duration.go)
//	— p95/p50/p5 of run duration over EVERY project, with the plane between
//	p95 and p5 filled as a band. "Is autonomy getting better across the
//	machine."
//	THE PROJECT PANELS (chart=autonomy_projects, history_autonomy_panels.go)
//	— per project, a
//	LINE of the longest run in each time bucket and a HISTOGRAM under it of how
//	many runs were working at the same time. "What did THIS project do." Only
//	one panel is drawn at a time; the client picks which.
//
// The two are not redundant, and the reason is the shape of the figure. A
// maximum over one project is that project's own story, and a maximum charted
// across every project is a chart of whoever ran longest that day. A percentile
// over the whole population is the trend, and a percentile over one project's
// four runs is not a percentile. Each element carries the figure the other
// cannot.
//
// WHAT IS STILL GONE. chart=autonomy_spans — the per-project run strip, its
// end-reason colours, glyphs, legend and pixel-collapse ladder — stays deleted:
// the section's subject is how LONG a run was, not how it ended. `Reason` stays
// on the wire and in the store all the same. Nothing renders it today; it costs
// one string per row and it is the one field that cannot be recovered after the
// fact, so it keeps being recorded.
//
// Everything is served from the always-on span log (outbound.AutonomySpanStore),
// never from the opt-in lifecycle recordings that back chart=agents/state — the
// concurrency figure included. That is not a preference: on a machine with no
// `recordings` directory the lifecycle-derived Agents chart is blank while the
// span log is complete, so a concurrency number taken from recordings would be
// missing exactly where this one is not.
const chartAutonomyProjects = "autonomy_projects"

// autonomyPanelCount is how many project panels the daemon puts on the wire.
//
// A SAFETY CAP, NOT A DESIGN. It was 5 when the section drew five panels
// stacked; the client draws ONE at a time now and picks it from a dropdown, so
// the daemon has to send every project the dropdown can offer or the picker
// would be a list of five with the rest invisible. 200 is high enough that no
// real machine reaches it (the reference machine's 1-year window holds 93
// projects) and low enough that a pathological install cannot make the payload
// unbounded. MoreProjects keeps counting anything past it, honestly, so a
// machine that DOES reach it says so rather than silently truncating.
//
// The panels stay RANKED — greatest total autonomous time in the window first,
// never longest single run: one lucky overnight run would otherwise promote a
// project nobody has touched in a month over the one that has been working all
// week. Rank 1 is what a client defaults to, and each panel states its own
// TotalSeconds so the ranking can be checked rather than trusted.
const autonomyPanelCount = 200

// autonomyWindowSpec pairs one Range's bucket width with its bucket count.
//
// SEPARATE FROM historyGranularitySpecs ON PURPOSE, and the separation is
// load-bearing (#1905). The keys look alike and mean opposite things: there, a
// key names a BUCKET WIDTH which is then multiplied by a count, so "24h"
// resolves to a THIRTY-DAY window. Here a key names the WINDOW ITSELF. Merging
// the two tables in a later refactor would silently redefine what a user's
// "24h" means; TestAutonomyWindows_AreNotHistoryGranularities is the tripwire.
type autonomyWindowSpec struct {
	bucketSeconds int64
	buckets       int64
}

// autonomyWindowSpecs is the section's Range vocabulary — ONE table for BOTH
// elements, and shared on purpose (#1905).
//
// The two charts are drawn one above the other over the same instants, so a
// reader compares them by eye; two windows would let the aggregate show a month
// while the panel below it showed a year, with nothing on screen saying they
// disagreed. The run strip's separate Span vocabulary was exactly that failure
// and went with the strip. 30 days is the floor: anything shorter has too few
// spans per bucket for a percentile to mean anything.
var autonomyWindowSpecs = map[string]autonomyWindowSpec{
	"30d": {86400, 30},     // 30 daily buckets
	"1y":  {7 * 86400, 52}, // 52 weekly buckets
}

// isAutonomyChart reports whether a ?chart= value is one of the Autonomy
// section's two elements — both of which resolve their window from ?window=
// instead of the usual ?range=/?bucket= pair.
func isAutonomyChart(chart string) bool {
	return chart == chartAutonomyProjects || chart == chartAutonomyDuration
}

// autonomyDefaultWindow is the ?window= value assumed when the client sends
// none. One value, because there is one vocabulary.
func autonomyDefaultWindow() string { return "30d" }

// resolveAutonomyWindow resolves ?window= into a trailing [start, end) window
// plus its bucket width. ok is false for a window the section does not offer.
func resolveAutonomyWindow(window string) (bucketSeconds, start, end int64, ok bool) {
	spec, known := autonomyWindowSpecs[window]
	if !known {
		return 0, 0, 0, false
	}
	end = time.Now().Unix()
	return spec.bucketSeconds, end - spec.bucketSeconds*spec.buckets, end, true
}

// autonomyWindowError is the 400 body for an unrecognized ?window=. It names
// the chart that was asked for rather than the section, so a caller that sent
// the wrong window to the right chart is told which request failed.
func autonomyWindowError(chart string) string {
	return "invalid window for chart=" + chart + ": use 30d|1y"
}

// serveHistoryAutonomyProjectsChart serves chart=autonomy_projects. A nil store
// yields an empty-but-valid payload rather than an error, mirroring
// serveHistoryAgentsChart.
func serveHistoryAutonomyProjectsChart(w http.ResponseWriter, store outbound.AutonomySpanStore, window string, bucketSeconds, start, end int64) {
	res, ok := readAutonomySpans(w, store, outbound.AutonomySpanQuery{Start: start, End: end})
	if !ok {
		return
	}
	writeHistoryJSON(w, buildAutonomyProjectsResponse(window, bucketSeconds, start, end, res))
}

// readAutonomySpans performs the store read, substituting an empty result for a
// nil store and writing a 500 on error. ok is false once it has written a
// response.
//
// DELIBERATELY UNLIMITED, and shared by both elements. The run strip capped its
// read at 20 000 rows because it drew one column per run and could not draw more
// than its own pixel width; both surviving elements reduce every run to a
// per-bucket figure. A percentile computed from a clipped span list is wrong,
// and a concurrency peak computed from one is wrong silently and always
// downwards. A cap here would be a number nobody could check.
func readAutonomySpans(w http.ResponseWriter, store outbound.AutonomySpanStore, q outbound.AutonomySpanQuery) (*outbound.AutonomySpanResult, bool) {
	if store == nil {
		return &outbound.AutonomySpanResult{Spans: []outbound.AutonomySpan{}}, true
	}
	res, err := store.SpansInWindow(q)
	if err != nil {
		http.Error(w, errInternalErrorMsg, http.StatusInternalServerError)
		return nil, false
	}
	if res == nil {
		res = &outbound.AutonomySpanResult{Spans: []outbound.AutonomySpan{}}
	}
	return res, true
}
