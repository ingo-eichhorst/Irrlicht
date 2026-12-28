package outbound

import (
	"irrlicht/core/domain/session"
)

// ConcurrencyResult is the reconstruction of concurrent-agent counts over time
// from lifecycle recordings, returned by ConcurrencyReader.AgentsSeries (issue
// #751, History tab Phase 3). It parallels CostSeriesResult: BucketStarts holds
// each bucket's start (unix seconds) and ByKey maps a project to its per-bucket
// peak concurrency (each slice has len == len(BucketStarts)). PeakByKey is each
// project's peak concurrency over the whole window (drives the top-projects
// list). Peak/Average/Current summarize the exact total concurrency across all
// projects: the window maximum, the time-weighted mean, and the count of
// sessions still active at End ("now").
type ConcurrencyResult struct {
	Start         int64                `json:"start"`
	End           int64                `json:"end"`
	BucketSeconds int64                `json:"bucket_seconds"`
	BucketStarts  []int64              `json:"bucket_starts"`
	ByKey         map[string][]float64 `json:"by_key"`
	PeakByKey     map[string]float64   `json:"peak_by_key"`
	Peak          float64              `json:"peak"`
	Average       float64              `json:"average"`
	Current       float64              `json:"current"`
}

// StateSeriesResult is the reconstruction of per-project, per-state agent
// counts over time, returned by ConcurrencyReader.StateSeries (issue #981,
// the optional "time-in-state" second half of #751). It parallels
// ConcurrencyResult: BucketStarts holds each bucket's start (unix seconds).
// ByState maps each state in session.CanonicalStates() to a project ->
// per-bucket slice (each slice has len == len(BucketStarts)); every canonical
// state is always a key, so a client tells "nothing happened in this window"
// from "this daemon does not know that state" by whether the key exists.
// Working/waiting counts are per-bucket peak concurrency in that specific
// state — the same semantics as ConcurrencyResult.ByKey, just split by state
// instead of merged into one "active" count. Ready and error counts are the
// number of sessions that transitioned into that state within the bucket:
// neither is concurrency-active, so neither has a duration to be concurrent
// in, and a transition histogram is what is left (see stateReconstruction for
// why the split follows concurrencyActive rather than a second list).
// Peak/Average/Current mirror ConcurrencyResult's working+waiting summary (the
// "how busy" headline), computed over the same reconstructed intervals — an
// errored session contributes to none of the three, by the same settled rule.
type StateSeriesResult struct {
	Start         int64                           `json:"start"`
	End           int64                           `json:"end"`
	BucketSeconds int64                           `json:"bucket_seconds"`
	BucketStarts  []int64                         `json:"bucket_starts"`
	ByState       map[string]map[string][]float64 `json:"by_state"`
	Peak          float64                         `json:"peak"`
	Average       float64                         `json:"average"`
	Current       float64                         `json:"current"`
}

// NewStateBuckets returns an empty StateSeriesResult.ByState with one bucket
// per canonical lifecycle state.
//
// Derived from session.CanonicalStates() rather than typed out (#1801). The
// key list existed as a literal in THREE places — StateSeries,
// emptyStateSeriesResult, and history_handlers.go's nil-reader fallback — and all
// three said working/waiting/ready, so #1798's fourth state was missing from
// the wire in three places at once and no client could have drawn a red
// segment even once a producer existed. It lives here, beside the type whose
// field it builds, because the three callers span the adapter, the daemon
// command, and this package's own tests.
func NewStateBuckets() map[string]map[string][]float64 {
	states := session.CanonicalStates()
	out := make(map[string]map[string][]float64, len(states))
	for _, s := range states {
		out[s] = map[string][]float64{}
	}
	return out
}

// ConcurrencyReader reconstructs a concurrent-agents time series from the
// lifecycle recordings irrlichd writes under <dataDir>/recordings when started
// with --record (issue #751). It is the read-side counterpart to EventRecorder
// and the recordings analog of CostTracker.CostSeries. Implementations must be
// safe for concurrent use. AgentsSeries/StateSeries honor SeriesQuery's window,
// bucket width, and scope filter; the group axis is always project (the only
// axis recordings carry), so Group is ignored.
type ConcurrencyReader interface {
	AgentsSeries(q SeriesQuery) (*ConcurrencyResult, error)
	// StateSeries is AgentsSeries' per-state counterpart (issue #981): where
	// AgentsSeries merges working+waiting into one "active" count, StateSeries
	// keeps one bucket per canonical state — see StateSeriesResult, whose key
	// set NewStateBuckets derives from session.CanonicalStates().
	StateSeries(q SeriesQuery) (*StateSeriesResult, error)
}
