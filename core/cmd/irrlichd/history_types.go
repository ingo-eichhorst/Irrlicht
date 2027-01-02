package main

import (
	"context"

	"irrlicht/core/domain/dora"
	"irrlicht/core/domain/session"
)

// History tab (issues #369 / #750). Phase 1 served chart=cost grouped by
// project; Phase 2 adds the tokens/models/providers chart types and the
// branch/provider/model/session group axes plus drilldown scoping, all computed
// from the cost snapshot files via CostTracker.CostSeries. Phase 3 (#751) adds
// chart=agents, a concurrent-agents series reconstructed from the lifecycle
// recordings via ConcurrencyReader.AgentsSeries; chart=state stays a 501 stub.

type historyPoint struct {
	TS int64 `json:"ts"`
	// Project carries the group key for the point — a project, branch,
	// provider, model, or session id depending on ?group. The json tag stays
	// "project" for Phase 1 wire compatibility (web + macOS decoders).
	Project string  `json:"project"`
	Value   float64 `json:"value"`
}

type historyContributor struct {
	Label string  `json:"label"`
	Value float64 `json:"value"`
}

// historyTokenSplit mirrors outbound.TokenSplit on the wire: the window's
// aggregate token throughput by kind, present only for chart=tokens. Drives the
// tokens side panel (in/out/cache).
type historyTokenSplit struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
	Cache  float64 `json:"cache"`
}

// historyConcurrency is the concurrent-agents summary, present only for
// chart=agents (#751). Peak is the window's max simultaneous agents, Average the
// time-weighted mean, Current the count still active at the window's end edge.
// Drives the agents side panel.
type historyConcurrency struct {
	Peak    float64 `json:"peak"`
	Average float64 `json:"average"`
	Current float64 `json:"current"`
}

// historyStateResponse is the chart=state payload (#981, the Activity
// Matrix): a per-project, per-state agent-count grid, unlike every other
// chart's single-value-per-point series. Projects is row order (busiest
// first, by total activity across every state and bucket); ByState mirrors
// outbound.StateSeriesResult.ByState directly (state -> project -> per-bucket
// counts, each slice aligned to BucketStarts) — the matrix is dense, not the
// sparse [{ts,project,value}] shape the canvas time-series charts use, since
// every cell needs a value to render a grid. Concurrency reuses the agents
// side panel's peak/average/current shape (working+waiting combined).
type historyStateResponse struct {
	Range         string                          `json:"range"`
	Chart         string                          `json:"chart"`
	Group         string                          `json:"group"`
	Start         int64                           `json:"start"`
	End           int64                           `json:"end"`
	BucketSeconds int64                           `json:"bucket_seconds"`
	BucketStarts  []int64                         `json:"bucket_starts"`
	Projects      []string                        `json:"projects"`
	ByState       map[string]map[string][]float64 `json:"by_state"`
	Concurrency   *historyConcurrency             `json:"concurrency,omitempty"`
	Scope         string                          `json:"scope,omitempty"`
}

type historyForecastPoint struct {
	TS    int64   `json:"ts"`
	Value float64 `json:"value"`
}

type historyForecast struct {
	Projected      float64                `json:"projected"`
	Basis          string                 `json:"basis"`
	HorizonBuckets int                    `json:"horizon_buckets"`
	Series         []historyForecastPoint `json:"series"`
}

type historyResponse struct {
	Range           string               `json:"range"`
	Chart           string               `json:"chart"`
	Group           string               `json:"group"` // effective stacking axis (pinned to model/provider for chart=models|providers)
	Start           int64                `json:"start"`
	End             int64                `json:"end"`
	BucketSeconds   int64                `json:"bucket_seconds"`
	BucketStarts    []int64              `json:"bucket_starts"`
	Total           float64              `json:"total"`
	Series          []historyPoint       `json:"series"`
	TopContributors []historyContributor `json:"top_contributors"`
	Forecast        *historyForecast     `json:"forecast,omitempty"`
	TokenSplit      *historyTokenSplit   `json:"token_split,omitempty"` // chart=tokens only
	Concurrency     *historyConcurrency  `json:"concurrency,omitempty"` // chart=agents only
	Scope           string               `json:"scope,omitempty"`       // active drilldown filter "field:value"
	Ref             []string             `json:"ref,omitempty"`         // active ?ref= filters "name:value" (#2373)
	APITotal        *float64             `json:"api_total,omitempty"`   // total at the API token price; only with cost_basis=plan and a known price (#2369)
}

// historyYieldProject is one project's productive/reverted/unknown cost split
// and the resulting yield ratio (#373).
type historyYieldProject struct {
	Project        string  `json:"project"`
	ProductiveCost float64 `json:"productive_cost"`
	RevertedCost   float64 `json:"reverted_cost"`
	UnknownCost    float64 `json:"unknown_cost"`
	TotalCost      float64 `json:"total_cost"` // productive + reverted (yield denominator)
	Yield          float64 `json:"yield"`      // productive / total; 0 when total == 0
	RevertedCount  int     `json:"reverted_count"`
}

// historyYieldResponse is the chart=yield payload (#373): per-project productive
// vs reverted spend and the headline ratio over the selected window. Unlike the
// cost chart it is a per-project aggregate, not a time series — it reads
// completed (ready) sessions directly, since yield is a per-session property.
type historyYieldResponse struct {
	Range          string                `json:"range"`
	Chart          string                `json:"chart"`
	Group          string                `json:"group"`
	Start          int64                 `json:"start"`
	End            int64                 `json:"end"`
	ProductiveCost float64               `json:"productive_cost"`
	RevertedCost   float64               `json:"reverted_cost"`
	UnknownCost    float64               `json:"unknown_cost"`
	TotalCost      float64               `json:"total_cost"`
	Yield          float64               `json:"yield"`
	Projects       []historyYieldProject `json:"projects"`
	APITotal       *float64              `json:"api_total,omitempty"` // total_cost at the API token price; only when a share was counted (#2369)
}

// historySessionLister is the narrow read the yield aggregation needs over the
// session repository.
type historySessionLister interface {
	ListAll() ([]*session.SessionState, error)
}

// historyDoraResponse is the chart=dora payload (#951): DORA metrics for one
// project's git repo over the selected window. Unlike the cost chart it's a
// period summary, not a time series — computed fresh per request, no
// persistence (see services.ComputeDoraMetrics).
type historyDoraResponse struct {
	Range               string     `json:"range"`
	Chart               string     `json:"chart"`
	Project             string     `json:"project"`
	Start               int64      `json:"start"`
	End                 int64      `json:"end"`
	Available           bool       `json:"available"`
	Message             string     `json:"message,omitempty"`
	DeploymentFrequency doraMetric `json:"deployment_frequency"`
	LeadTime            doraMetric `json:"lead_time"`
	ChangeFailureRate   doraMetric `json:"change_failure_rate"`
	MTTR                doraMetric `json:"mttr"`
}

// doraMetric mirrors dora.Metric for the wire as its own type, so a JSON tag
// change here never has to touch the domain package.
type doraMetric struct {
	Value      float64 `json:"value"`
	Unit       string  `json:"unit"`
	SampleSize int     `json:"sample_size"`
	Available  bool    `json:"available"`
	Message    string  `json:"message,omitempty"`
}

func toDoraMetric(m dora.Metric) doraMetric {
	return doraMetric{Value: m.Value, Unit: m.Unit, SampleSize: m.SampleSize, Available: m.Available, Message: m.Message}
}

// historyGitReader is the narrow git surface chart=dora needs, matching the
// historySessionLister convention of small per-consumer interfaces.
type historyGitReader interface {
	GetGitRoot(ctx context.Context, dir string) (root string, answered bool)
	ListReleaseTags(ctx context.Context, dir string) (tags []dora.TagInfo, answered bool)
	CommitsInRange(ctx context.Context, dir, fromRef, toRef string) (commits []dora.CommitInfo, answered bool)
	TagContaining(ctx context.Context, dir, hash string) (tag string, answered bool)
}
