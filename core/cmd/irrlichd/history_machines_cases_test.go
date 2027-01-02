package main

import (
	"encoding/json"
	"math"
	"net/url"
	"os"
	"reflect"
	"testing"

	"irrlicht/core/adapters/inbound/history"
	"irrlicht/core/ports/outbound"
)

// historyMachinesCases is platforms/web/snapshots/historyMachinesCases.json, which
// the dashboard and the macOS app are tested with (#2385). Both add the selected
// machines up themselves, and then have to finish the sum as this daemon finishes
// its own answer.
type historyMachinesCases struct {
	TrailingDays map[string]int64 `json:"trailing_days"`
	Cases        []struct {
		Name       string                    `json:"name"`
		Head       history.ByMachineResponse `json:"head"`
		Own        *history.Machine          `json:"own"`
		Relay      struct{ Machines []history.Machine }
		Forecast   bool     `json:"forecast"`
		Deselected []string `json:"deselected"`
		Want       struct {
			Data historyResponse `json:"data"`
		} `json:"want"`
	} `json:"cases"`
}

// TestHistoryMachinesCasesFollowTheDaemon adds the machines of each case up and
// gives the sum to buildHistoryResponse.
func TestHistoryMachinesCasesFollowTheDaemon(t *testing.T) {
	raw, err := os.ReadFile("../../../platforms/web/snapshots/historyMachinesCases.json")
	if err != nil {
		t.Fatal(err)
	}
	var table historyMachinesCases
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	days := map[string]int64{}
	for name, seconds := range history.TrailingSeconds {
		days[name] = seconds / 86400
	}
	if !reflect.DeepEqual(table.TrailingDays, days) {
		t.Errorf("the clients' ranges are %v days, the daemon's are %v", table.TrailingDays, days)
	}

	checked := 0
	for _, c := range table.Cases {
		sum := &outbound.CostSeriesResult{
			Start: c.Head.Start, End: c.Head.End, BucketSeconds: c.Head.BucketSeconds, BucketStarts: c.Head.BucketStarts,
			ByKey: map[string][]float64{}, Totals: map[string]float64{},
		}
		machines := c.Relay.Machines
		if c.Own != nil {
			machines = append([]history.Machine{*c.Own}, machines...)
		}
		seen := map[string]bool{}
		for _, id := range c.Deselected {
			seen[id] = true
		}
		for _, m := range machines {
			if seen[m.DaemonID] || m.State != history.StateIncluded {
				continue
			}
			seen[m.DaemonID] = true
			addMachine(sum, m, c.Head.Group == "session" && m.DaemonID != c.Own.DaemonID)
		}
		got := buildHistoryResponse("week", c.Head.Chart, c.Head.Group, c.Head.Scope, sum, url.Values{"forecast": {map[bool]string{true: "1", false: "0"}[c.Forecast]}})
		compareHistoryMachinesCase(t, c.Name, got, c.Want.Data, c.Head.Group == "session")
		checked++
	}
	if checked < 25 {
		t.Errorf("only %d cases: historyMachinesCases.json lost some", checked)
	}
}

// addMachine adds m to sum. A session with a number that the sum has already is
// another session: keepApart gives the keys of m a mark.
func addMachine(sum *outbound.CostSeriesResult, m history.Machine, keepApart bool) {
	name := func(key string) string {
		if keepApart {
			return key + "*"
		}
		return key
	}
	for key, v := range m.Totals {
		sum.Totals[name(key)] += v
	}
	for _, p := range m.Series {
		key := name(p.Key)
		if sum.ByKey[key] == nil {
			sum.ByKey[key] = make([]float64, len(sum.BucketStarts))
		}
		sum.ByKey[key][(p.TS-sum.Start)/sum.BucketSeconds] += p.Value
	}
	if m.TokenSplit != nil {
		if sum.TokenSplit == nil {
			sum.TokenSplit = &outbound.TokenSplit{}
		}
		sum.TokenSplit.Input += m.TokenSplit.Input
		sum.TokenSplit.Output += m.TokenSplit.Output
		sum.TokenSplit.Cache += m.TokenSplit.Cache
	}
}

// compareHistoryMachinesCase compares everything but the window, which is an input
// of the case. The names of sessions are the clients' own, so there only the
// values count.
func compareHistoryMachinesCase(t *testing.T, name string, got, want historyResponse, valuesOnly bool) {
	t.Helper()
	want.Start, want.End, want.BucketSeconds, want.BucketStarts = got.Start, got.End, got.BucketSeconds, got.BucketStarts
	if valuesOnly {
		for _, r := range []*historyResponse{&got, &want} {
			for i := range r.Series {
				r.Series[i].Project = ""
			}
			for i := range r.TopContributors {
				r.TopContributors[i].Label = ""
			}
		}
	}
	if got.Forecast != nil && want.Forecast != nil && math.Abs(got.Forecast.Projected-want.Forecast.Projected) < 1e-9 {
		want.Forecast.Projected = got.Forecast.Projected
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("%s:\n the daemon's rules give %s\n the case wants          %s", name, g, w)
	}
}
