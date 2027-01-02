// cost_refs.go is the trailing-window cost of what was spent under given refs
// (#2373).
package filesystem

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// refSpend is one session of one cost file: its last cost, and what it spent
// under the filter in each window.
type refSpend struct {
	cost              float64
	project, provider string
	spent             map[string]float64
	// plan and planSpent are cost and spent on the plan basis. Used only when
	// the scan has a PlanPricer.
	plan      planMeter
	planSpent map[string]float64
}

// RefCostsInWindows is CostsInWindows for a filter of refs. A session's refs can
// change while it runs, so its cost in a window is the sum of the increases that
// a matching row closes, and not one subtraction over all of them. As there, all
// of it belongs to the project and the provider the session had last.
func (t *CostTracker) RefCostsInWindows(windowSeconds map[string]int64, filter session.RefFilter) (outbound.WindowCosts, error) {
	planPrice := t.planPrices()
	costs := outbound.WindowCosts{
		ByProject:  newWindowMap(windowSeconds),
		ByProvider: newWindowMap(windowSeconds),
	}
	if planPrice != nil {
		costs.PlanByProject = newWindowMap(windowSeconds)
	}
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return costs, nil
		}
		return outbound.WindowCosts{}, err
	}
	cutoffs := cutoffsFor(windowSeconds)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), costFileExt) {
			continue
		}
		sessions, err := scanRefSpend(filepath.Join(t.dir, e.Name()), cutoffs, filter, planPrice)
		if err != nil {
			return outbound.WindowCosts{}, err
		}
		fallback := strings.TrimSuffix(e.Name(), costFileExt)
		for _, s := range sessions {
			project := cmp.Or(s.project, fallback)
			for window, usd := range s.spent {
				costs.ByProject[window][project] += usd
				costs.ByProvider[window][s.provider] += usd
			}
			for window, usd := range s.planSpent {
				costs.PlanByProject[window][project] += usd
			}
		}
	}
	return costs, nil
}

// scanRefSpend reads one cost file and returns what each of its sessions spent
// under filter. A row that does not match moves its session's cost on all the
// same, on both bases.
func scanRefSpend(path string, cutoffs map[string]int64, filter session.RefFilter, planPrice outbound.PlanPricer) (map[string]*refSpend, error) {
	sessions := map[string]*refSpend{}
	err := scanCostFile(path, func(r snapshotRow) {
		s := sessions[r.Session]
		if s == nil {
			s = &refSpend{cost: r.Cost, spent: map[string]float64{}, planSpent: map[string]float64{}}
			sessions[r.Session] = s
		}
		s.project, s.provider = cmp.Or(r.Project, s.project), cmp.Or(r.Provider, s.provider)
		spent := r.Cost - s.cost
		s.cost = r.Cost
		var planSpent float64
		if planPrice != nil {
			before := s.plan.total
			planSpent = s.plan.advance(r, planPrice) - before
		}
		if !filter.Match(r.Refs) {
			return
		}
		for window, cutoff := range cutoffs {
			if r.TS < cutoff {
				continue
			}
			if spent > 0 {
				s.spent[window] += spent
			}
			if planSpent > 0 {
				s.planSpent[window] += planSpent
			}
		}
	})
	return sessions, err
}
