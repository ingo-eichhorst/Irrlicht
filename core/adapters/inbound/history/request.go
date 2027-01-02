// Package history reads the requests of GET /api/v1/history that the daemon and
// the relay have in common, and answers them machine by machine (#2385).
package history

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"irrlicht/core/ports/outbound"
)

// TrailingSeconds maps the trailing ranges to their length. They are rolling
// windows, not aligned to the calendar.
var TrailingSeconds = map[string]int64{
	"day":   24 * 3600,
	"week":  7 * 24 * 3600,
	"month": 30 * 24 * 3600,
	"year":  365 * 24 * 3600,
}

// Axis resolves what chart measures and by what it is stacked. It returns an
// error for an unknown group, or one that the chart's metric cannot be split by.
//
// chart picks the measured metric for tokens/co2; models/providers/agents are
// presets that pin the stacking axis to that dimension (one-click "cost by X";
// agents is reconstructed per project only), overriding whatever ?group=
// requested.
func Axis(chart, group string) (metric, effectiveGroup string, err error) {
	switch group {
	case "":
		group = "project"
	case "project", "branch", "provider", "model", "session", "token_type":
	default:
		return "", "", errors.New("unknown group: " + group)
	}
	metric = "cost"
	switch chart {
	case "tokens", "co2":
		metric = chart
	case "models":
		group = "model"
	case "providers":
		group = "provider"
	case "agents", "state":
		// Recordings carry no branch/provider/model axis. The metric is unused:
		// neither chart touches CostTracker.
		group = "project"
	}
	// token_type is inherently a token concept — it can't slice cost (we store
	// no per-token-type cost on disk).
	if group == "token_type" && metric != "tokens" {
		return "", "", errors.New("group=token_type requires chart=tokens")
	}
	return metric, group, nil
}

// Scope parses a ?scope=field:value drilldown filter, used to re-scope the
// series to one contributor. echo is its wire form again. All three are empty
// for an empty, malformed, or unknown-field scope. The value may itself contain
// colons (split on the first only).
func Scope(s string) (field, value, echo string) {
	i := strings.IndexByte(s, ':')
	if i <= 0 || i == len(s)-1 {
		return "", "", ""
	}
	switch f := s[:i]; f {
	case "project", "branch", "provider", "model", "session":
		return f, s[i+1:], s
	}
	return "", "", ""
}

// SetCrossFilters reads the orthogonal ?project=/?provider=/?token_type=
// cross-filters (comma-separated, multi-value) into query. The active group
// dimension is never filtered — drop whichever matches it — so a dimension is
// never both a stacking axis and a filter. An unknown ?token_type= is an error
// rather than silently ignored.
func SetCrossFilters(q url.Values, query *outbound.SeriesQuery) error {
	query.Projects = csvParam(q.Get("project"))
	query.Providers = csvParam(q.Get("provider"))
	query.TokenTypes = csvParam(q.Get("token_type"))
	for _, t := range query.TokenTypes {
		if !isTokenType(t) {
			return errors.New("invalid token_type: use input|output|cache_read|cache_creation")
		}
	}
	switch query.Group {
	case "project":
		query.Projects = nil
	case "provider":
		query.Providers = nil
	case "token_type":
		query.TokenTypes = nil
	}
	return nil
}

func isTokenType(s string) bool {
	for _, k := range outbound.TokenTypeKeys {
		if s == k {
			return true
		}
	}
	return false
}

// csvParam splits a comma-separated multi-value filter param into its trimmed,
// non-empty values. Returns nil (no constraint) for an empty param.
func csvParam(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Window resolves the requested window to [start, end) unix seconds and its
// bucket width. Precedence: explicit start&end → calendar shorthand / trailing
// window via range. Missing range defaults to "day". A malformed explicit range
// or an unknown range key is an error.
func Window(q url.Values) (rangeKey string, start, end, bucketSeconds int64, err error) {
	rangeKey, start, end, ok := window(q, time.Now())
	if !ok {
		return "", 0, 0, 0, errors.New("invalid range: use range=day|week|month|year|this-month or start&end (unix seconds)")
	}
	return rangeKey, start, end, windowBucketSeconds(q, end-start), nil
}

func window(q url.Values, now time.Time) (rangeKey string, start, end int64, ok bool) {
	if s := q.Get("start"); s != "" {
		startN, err1 := strconv.ParseInt(s, 10, 64)
		endN, err2 := strconv.ParseInt(q.Get("end"), 10, 64)
		// The second comparison refuses a span that does not fit an int64.
		if err1 != nil || err2 != nil || endN <= startN || endN-startN <= 0 {
			return "", 0, 0, false
		}
		return "custom", startN, endN, true
	}
	rk := q.Get("range")
	if rk == "" {
		rk = "day"
	}
	if rk == "this-month" {
		first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		return rk, first.Unix(), now.Unix(), true
	}
	length, known := TrailingSeconds[rk]
	return rk, now.Unix() - length, now.Unix(), known
}

// windowBucketSeconds picks a bucket width: an explicit positive ?bucket=
// override, else downsampled by span — 1 m for ≤2 d, 1 h for ≤14 d, else 1 d.
func windowBucketSeconds(q url.Values, span int64) int64 {
	if v, err := strconv.ParseInt(q.Get("bucket"), 10, 64); err == nil && v > 0 {
		return v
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
