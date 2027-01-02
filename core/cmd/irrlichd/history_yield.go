package main

import (
	"sort"

	"irrlicht/core/domain/session"
)

// buildYieldResponse aggregates completed (ready) sessions into per-project
// productive/reverted/unknown spend and the resulting yield ratio over
// [start,end) (#373). Sessions are windowed by UpdatedAt — their completion
// time — so a revert detected later never moves a session into a newer window.
// Only sessions that have gone ready (non-empty YieldState) are counted; spend
// from sessions still in flight is excluded. Unknown (non-git) spend is reported
// separately and kept out of the ratio's denominator.
func buildYieldResponse(rangeKey, group string, start, end int64, planBasis bool, lister historySessionLister) historyYieldResponse {
	resp := historyYieldResponse{
		Range:    rangeKey,
		Chart:    "yield",
		Group:    group,
		Start:    start,
		End:      end,
		Projects: []historyYieldProject{},
	}
	if lister == nil {
		return resp
	}
	sessions, err := lister.ListAll()
	if err != nil {
		return resp
	}

	byProject := aggregateYieldBySession(sessions, start, end, planBasis)

	// Project order: total (productive+reverted) desc, then name.
	names := make([]string, 0, len(byProject))
	for p := range byProject {
		names = append(names, p)
	}
	sort.Slice(names, func(i, j int) bool {
		ti := byProject[names[i]].productive + byProject[names[i]].reverted
		tj := byProject[names[j]].productive + byProject[names[j]].reverted
		if ti != tj {
			return ti > tj
		}
		return names[i] < names[j]
	})

	var apiTotal float64
	shares := false
	for _, p := range names {
		a := byProject[p]
		apiTotal += a.api
		shares = shares || a.shares
		resp.Projects = append(resp.Projects, yieldProjectRow(p, a))
		resp.ProductiveCost += a.productive
		resp.RevertedCost += a.reverted
		resp.UnknownCost += a.unknown
	}
	resp.TotalCost = resp.ProductiveCost + resp.RevertedCost
	if shares {
		resp.APITotal = &apiTotal
	}
	if resp.TotalCost > 0 {
		resp.Yield = resp.ProductiveCost / resp.TotalCost
	}
	return resp
}

// yieldAgg accumulates one project's productive/reverted/unknown spend while
// aggregateYieldBySession walks completed sessions.
type yieldAgg struct {
	productive, reverted, unknown float64
	revertedCount                 int
	api                           float64 // productive + reverted at the API token price
	shares                        bool    // a session counted with its share of a plan
}

// aggregateYieldBySession folds completed (ready) sessions within [start,end)
// into per-project productive/reverted/unknown spend, the core windowing and
// bucketing step of buildYieldResponse. Sessions are windowed by UpdatedAt —
// their completion time — so a revert detected later never moves a session
// into a newer window. Only sessions that have gone ready (non-empty
// YieldState) are counted; spend from sessions still in flight is excluded.
// On the plan basis (#2369) a session with a priced share counts with that.
func aggregateYieldBySession(sessions []*session.SessionState, start, end int64, planBasis bool) map[string]*yieldAgg {
	byProject := make(map[string]*yieldAgg)
	for _, st := range sessions {
		if st == nil || st.YieldState == "" {
			continue // not a completed, ready-captured session
		}
		if st.UpdatedAt < start || st.UpdatedAt >= end {
			continue
		}
		apiCost := 0.0
		if st.Metrics != nil {
			apiCost = st.Metrics.EstimatedCostUSD
		}
		cost := apiCost
		share := planBasis && st.PlanUsage != nil && st.PlanUsage.CostUSD != nil
		if share {
			cost = *st.PlanUsage.CostUSD
		}
		project := st.ProjectName
		if project == "" {
			project = "unknown"
		}
		a := byProject[project]
		if a == nil {
			a = &yieldAgg{}
			byProject[project] = a
		}
		a.shares = a.shares || share
		if st.YieldState != session.YieldUnknown {
			a.api += apiCost
		}
		switch st.YieldState {
		case session.YieldReverted:
			a.reverted += cost
			a.revertedCount++
		case session.YieldProductive:
			a.productive += cost
		default: // YieldUnknown
			a.unknown += cost
		}
	}
	return byProject
}

// yieldProjectRow builds one project's row of the chart=yield response —
// unknown (non-git) spend is reported separately and kept out of the ratio's
// denominator.
func yieldProjectRow(project string, a *yieldAgg) historyYieldProject {
	total := a.productive + a.reverted
	y := 0.0
	if total > 0 {
		y = a.productive / total
	}
	return historyYieldProject{
		Project:        project,
		ProductiveCost: a.productive,
		RevertedCost:   a.reverted,
		UnknownCost:    a.unknown,
		TotalCost:      total,
		Yield:          y,
		RevertedCount:  a.revertedCount,
	}
}
