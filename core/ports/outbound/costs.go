package outbound

import "irrlicht/core/domain/session"

// TokenTypeKeys are the four token-kind keys used when grouping the tokens
// metric by token_type (one stacked band each) and as the vocabulary of the
// token_type cross-filter. Order is the natural input→output→cache reading.
var TokenTypeKeys = []string{"input", "output", "cache_read", "cache_creation"}

// SeriesQuery parameterizes CostTracker.CostSeries (issue #750). It carries the
// window + bucket width, which group axis to key the matrix by, which metric to
// measure, and an optional scope filter (only rows whose ScopeField equals
// ScopeValue are counted — the drilldown primitive). Group "project" preserves
// Phase 1 behavior (the filename is the fallback key); the other axes read the
// matching snapshot column, with an empty value bucketed under "" (the unknown
// key, surfaced or dropped by the handler's ≥10% rule). Group "token_type"
// (tokens metric only) keys by token kind, splitting each row's token deltas
// into the four TokenTypeKeys bands.
//
// Projects/Providers/TokenTypes are orthogonal cross-filters (faceted History):
// each is an OR-set within its dimension, AND across dimensions, and an empty
// slice means no constraint. Projects/Providers skip non-matching rows (like
// the scope drilldown); TokenTypes restricts which token counters the tokens
// metric sums (a no-op for cost). The handler clears whichever filter matches
// the active Group — a dimension is never both grouped and filtered.
type SeriesQuery struct {
	Start         int64
	End           int64
	BucketSeconds int64
	Group         string // project|branch|provider|model|session|token_type
	Metric        string // cost|tokens|co2 ("" defaults to cost)
	ScopeField    string // "" = unscoped; else project|branch|provider|model|session
	ScopeValue    string
	Projects      []string // cross-filter: keep only these projects (empty = all)
	Providers     []string // cross-filter: keep only these providers (empty = all)
	TokenTypes    []string // cross-filter: sum only these token kinds (empty = all)
}

// TokenSplit holds the window's aggregate token throughput broken down by kind,
// populated only when SeriesQuery.Metric is "tokens" (nil otherwise). It drives
// the History tab's tokens side panel (in/out/cache).
type TokenSplit struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
	Cache  float64 `json:"cache"` // cache-read + cache-creation tokens
}

// CostSeriesResult is the downsampled incremental time series returned by
// CostTracker.CostSeries. BucketStarts holds each bucket's start timestamp
// (unix seconds); ByKey maps a group key (project/branch/provider/model/session
// per the query) to its per-bucket increment — USD for the cost metric, token
// counts for the tokens metric (each slice has len == len(BucketStarts));
// Totals is each key's sum over [Start, End). TokenSplit is set only for the
// tokens metric.
type CostSeriesResult struct {
	Start         int64                `json:"start"`
	End           int64                `json:"end"`
	BucketSeconds int64                `json:"bucket_seconds"`
	BucketStarts  []int64              `json:"bucket_starts"`
	ByKey         map[string][]float64 `json:"by_key"`
	Totals        map[string]float64   `json:"totals"`
	TokenSplit    *TokenSplit          `json:"token_split,omitempty"`
}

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

// CostTracker persists per-session cost/token snapshots so clients can query
// project-level cost totals over a trailing time window (last day/week/…).
// Implementations must be safe for concurrent use.
type CostTracker interface {
	// RecordSnapshot appends a snapshot row for the session if either
	// estimated cost or any cumulative token count has changed since the
	// last stored row for that session, and at least a minimum debounce
	// interval has elapsed. Implementations may no-op when state lacks
	// metrics or a project name.
	RecordSnapshot(state *session.SessionState) error

	// CostsInWindows returns per-timeframe cost maps in a single pass over
	// each cost file. The returned map keys mirror the caller-supplied
	// windowSeconds keys. byProject keys each inner map by projectName;
	// byProvider keys by billing provider ("anthropic"/"openai"), excluding
	// rows with no known provider. Both axes come from one scan.
	CostsInWindows(windowSeconds map[string]int64) (byProject, byProvider map[string]map[string]float64, err error)

	// CostSeries returns a downsampled incremental time series over the query's
	// [Start, End) window, bucketed into BucketSeconds-wide buckets and keyed by
	// the requested group axis, plus per-key totals. Each interval's increment
	// is attributed to the group value active at the interval's end row, so a
	// session that changes branch/model/provider mid-flight splits cleanly. One
	// pass over every cost file, reusing the same baseline/delta model as
	// CostsInWindows so a cost series' sum matches the corresponding
	// trailing-window total.
	CostSeries(q SeriesQuery) (*CostSeriesResult, error)

	// Prune drops snapshot rows older than the given number of days.
	// Safe to call periodically (e.g. daemon startup).
	Prune(olderThanDays int) error
}
