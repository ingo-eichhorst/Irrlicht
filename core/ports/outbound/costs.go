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
	// Refs keeps only what was spent under these refs (empty = all). A row whose
	// refs do not match still moves its session's baseline, because a session's
	// refs can change while it runs (#2373).
	Refs session.RefFilter
	// PlanBasis measures the cost metric on the plan basis (issue #2369): the
	// share of a subscription's price wherever a session has one. Tokens and
	// CO2 ignore it, and so does a tracker without a PlanPricer.
	PlanBasis bool
}

// PlanPricer returns the monthly price of a subscription account at a Unix
// time. account is session.PlanAccount.Key, "" for a row without one. ok is
// false when no price is known.
//
// It defines the plan basis: between two rows of a session counts the share of
// the plan used since, at the later row's price, plus the API token cost since
// that no share covers (session.PlanUsage.UncoveredUSD); where ok is false, the
// whole API token cost.
type PlanPricer func(account string, at int64) (monthlyUSD float64, ok bool)

// WindowCosts is CostTracker.CostsInWindows' answer: USD per timeframe and
// key. PlanByProject is ByProject on the plan basis, nil while no plan price
// is known.
type WindowCosts struct {
	ByProject     map[string]map[string]float64
	ByProvider    map[string]map[string]float64
	PlanByProject map[string]map[string]float64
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
	// APITotals is Totals at the API token cost. Set on the plan basis while a
	// plan price is known, nil otherwise (issue #2369).
	APITotals map[string]float64 `json:"api_totals,omitempty"`
}

// CostTracker persists per-session cost/token snapshots so clients can query
// project-level cost totals over a trailing time window (last day/week/…).
// Implementations must be safe for concurrent use.
type CostTracker interface {
	// RecordSnapshot appends a snapshot row for the session if either
	// estimated cost or any cumulative token count has changed since the
	// last stored row for that session, and at least a minimum debounce
	// interval has elapsed. A changed share of a subscription (PlanUsage) is
	// written at once. Implementations may no-op when state lacks metrics or a
	// project name.
	RecordSnapshot(state *session.SessionState) error

	// FlushSnapshot is RecordSnapshot without the debounce interval. It is for
	// the moment before a session's refs change, so that what it has cost so far
	// stays with the refs it had (#2373).
	FlushSnapshot(state *session.SessionState) error

	// RefCostsInWindows is CostsInWindows for what was spent under the refs of
	// filter. A share of a subscription counts under the refs the session has
	// when the share comes in, which is after the cost that caused it.
	RefCostsInWindows(windowSeconds map[string]int64, filter session.RefFilter) (WindowCosts, error)

	// RecordPlanUsage appends a row for a session the daemon has already
	// removed, which got a share of its subscription afterwards (issue #2369).
	// Everything but the plan usage repeats the session's last row; without one
	// it is a no-op.
	RecordPlanUsage(sessionID string, usage session.PlanUsage) error

	// PlanUsageOf returns what the rows of an earlier run say state has used of
	// its subscription, nil when they name none (issue #2369). The API token
	// cost state has added since the last of them counts as uncovered.
	PlanUsageOf(state *session.SessionState) (*session.PlanUsage, error)

	// CostsInWindows returns per-timeframe cost maps in a single pass over
	// each cost file. The returned map keys mirror the caller-supplied
	// windowSeconds keys. ByProject keys each inner map by projectName;
	// ByProvider keys by billing provider ("anthropic"/"openai"), with ""
	// for rows with no known provider. All axes come from one scan.
	CostsInWindows(windowSeconds map[string]int64) (WindowCosts, error)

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
