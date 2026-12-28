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
func buildYieldResponse(rangeKey, group string, start, end int64, lister historySessionLister) historyYieldResponse {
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

	byProject := aggregateYieldBySession(sessions, start, end)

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

	for _, p := range names {
		a := byProject[p]
		resp.Projects = append(resp.Projects, yieldProjectRow(p, a))
		resp.ProductiveCost += a.productive
		resp.RevertedCost += a.reverted
		resp.UnknownCost += a.unknown
	}
	resp.TotalCost = resp.ProductiveCost + resp.RevertedCost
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
}

// aggregateYieldBySession folds completed (ready) sessions within [start,end)
// into per-project productive/reverted/unknown spend, the core windowing and
// bucketing step of buildYieldResponse. Sessions are windowed by UpdatedAt —
// their completion time — so a revert detected later never moves a session
// into a newer window. Only sessions that have gone ready (non-empty
// YieldState) are counted; spend from sessions still in flight is excluded.
func aggregateYieldBySession(sessions []*session.SessionState, start, end int64) map[string]*yieldAgg {
	byProject := make(map[string]*yieldAgg)
	for _, st := range sessions {
		if st == nil || st.YieldState == "" {
			continue // not a completed, ready-captured session
		}
		if st.UpdatedAt < start || st.UpdatedAt >= end {
			continue
		}
		cost := 0.0
		if st.Metrics != nil {
			cost = st.Metrics.EstimatedCostUSD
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
