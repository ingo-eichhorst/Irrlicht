package history

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"irrlicht/core/ports/outbound"
)

// States of a machine in an answer by machine. Only StateIncluded comes with
// values. Every other state says why the machine is missing.
const (
	StateIncluded  = "included"
	StateLoading   = "loading"    // the relay has only a part of its history yet
	StateOffline   = "offline"    // not connected to the relay
	StateNotShared = "not_shared" // its history switch is off
	StateTooOld    = "too_old"    // its daemon does not know how to share
	StateTooMuch   = "too_much"   // more history than the relay keeps
)

// Point is one bucket of one contributor. The json name of the contributor is
// "project" for every group, as in the daemon's own answer.
type Point struct {
	TS    int64   `json:"ts"`
	Key   string  `json:"project"`
	Value float64 `json:"value"`
}

// Machine is one machine's share of the answer. Its values are what its own
// cost log adds up to, before anything that depends on the sum of all machines:
// "" is the key of the rows without a value on the group axis, however small
// they are, and no list is cut to the largest.
type Machine struct {
	DaemonID    string               `json:"daemon_id"`
	DaemonLabel string               `json:"daemon_label"`
	Self        bool                 `json:"self,omitempty"` // the machine whose daemon answers; never in a relay's answer
	State       string               `json:"state"`
	LastContact int64                `json:"last_contact,omitempty"` // StateOffline only, unix seconds
	Series      []Point              `json:"series"`
	Totals      map[string]float64   `json:"totals"`
	TokenSplit  *outbound.TokenSplit `json:"token_split,omitempty"` // chart=tokens only
}

// ByMachineResponse is the answer to a request with by_machine=1. The window
// and the buckets are the same for every machine in it.
type ByMachineResponse struct {
	Range         string    `json:"range"`
	Chart         string    `json:"chart"`
	Group         string    `json:"group"`
	Start         int64     `json:"start"`
	End           int64     `json:"end"`
	BucketSeconds int64     `json:"bucket_seconds"`
	BucketStarts  []int64   `json:"bucket_starts"`
	Scope         string    `json:"scope,omitempty"`
	Machines      []Machine `json:"machines"`
}

// usageCharts are the charts that can be added up over machines.
var usageCharts = []string{"cost", "tokens", "co2", "models", "providers"}

// byMachineParams are the parameters a request by machine may have. Any other
// is refused: left out of the calculation, it would make the answer wrong
// without a trace. "token" is the relay's bearer token.
var byMachineParams = map[string]bool{
	"by_machine": true, "chart": true, "group": true, "range": true, "start": true, "end": true,
	"bucket": true, "scope": true, "project": true, "provider": true, "token_type": true, "token": true,
}

// AsksByMachine reports whether the request wants the answer machine by machine.
func AsksByMachine(r *http.Request) bool { return r.URL.Query().Get("by_machine") == "1" }

// ByMachine serves GET /api/v1/history?by_machine=1. calculate answers the query
// for every machine the caller may see.
func ByMachine(calculate func(r *http.Request, query outbound.SeriesQuery) ([]Machine, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resp, query, err := parseByMachine(r.URL.Query())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp.Machines, err = calculate(r, query)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		resp.Start, resp.End = query.Start, query.End
		resp.BucketSeconds, resp.BucketStarts = query.Buckets()
		body, err := json.Marshal(resp)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}
}

// parseByMachine reads the request into the query and the answer's head.
func parseByMachine(q url.Values) (resp ByMachineResponse, query outbound.SeriesQuery, err error) {
	for name := range q {
		if !byMachineParams[name] {
			return resp, query, errors.New("by_machine=1 does not work with the parameter " + name)
		}
	}
	chart := q.Get("chart")
	if chart == "" {
		chart = "cost"
	}
	if !slices.Contains(usageCharts, chart) {
		return resp, query, errors.New("by_machine=1 works for the charts " + strings.Join(usageCharts, ", ") +
			": the values of any other chart cannot be added up over machines")
	}
	if query.Metric, query.Group, err = Axis(chart, q.Get("group")); err != nil {
		return resp, query, err
	}
	query.ScopeField, query.ScopeValue, resp.Scope = Scope(q.Get("scope"))
	if resp.Range, query.Start, query.End, query.BucketSeconds, err = Window(q); err != nil {
		return resp, query, err
	}
	if err = SetCrossFilters(q, &query); err != nil {
		return resp, query, err
	}
	resp.Chart, resp.Group = chart, query.Group
	return resp, query, nil
}

// SetValues fills m with what series adds up to.
func (m *Machine) SetValues(series *outbound.CostSeriesResult) {
	m.State = StateIncluded
	m.Totals = series.Totals
	m.TokenSplit = series.TokenSplit
	m.Series = []Point{}
	for _, k := range slices.Sorted(maps.Keys(series.ByKey)) {
		for i, v := range series.ByKey[k] {
			if v != 0 {
				m.Series = append(m.Series, Point{TS: series.BucketStarts[i], Key: k, Value: v})
			}
		}
	}
}
