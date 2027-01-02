// cost_refs.go is the trailing-window cost of what was spent under given refs
// (#2373).
package filesystem

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"

	"irrlicht/core/domain/session"
)

// refSpend is one session of one cost file: its last cost, and what it spent
// under the filter in each window.
type refSpend struct {
	cost              float64
	project, provider string
	spent             map[string]float64
}

// RefCostsInWindows is CostsInWindows for a filter of refs. A session's refs can
// change while it runs, so its cost in a window is the sum of the increases that
// a matching row closes, and not one subtraction over all of them. As there, all
// of it belongs to the project and the provider the session had last.
func (t *CostTracker) RefCostsInWindows(windowSeconds map[string]int64, filter session.RefFilter) (byProject, byProvider map[string]map[string]float64, err error) {
	byProject, byProvider = newWindowMap(windowSeconds), newWindowMap(windowSeconds)
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return byProject, byProvider, nil
		}
		return nil, nil, err
	}
	cutoffs := cutoffsFor(windowSeconds)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), costFileExt) {
			continue
		}
		fallback := strings.TrimSuffix(e.Name(), costFileExt)
		sessions := map[string]*refSpend{}
		err := scanCostFile(filepath.Join(t.dir, e.Name()), func(r snapshotRow) {
			s := sessions[r.Session]
			if s == nil {
				s = &refSpend{cost: r.Cost, project: fallback, spent: map[string]float64{}}
				sessions[r.Session] = s
			}
			s.project, s.provider = cmp.Or(r.Project, s.project), cmp.Or(r.Provider, s.provider)
			spent := r.Cost - s.cost
			s.cost = r.Cost
			if spent <= 0 || !filter.Match(r.Refs) {
				return
			}
			for window, cutoff := range cutoffs {
				if r.TS >= cutoff {
					s.spent[window] += spent
				}
			}
		})
		if err != nil {
			return nil, nil, err
		}
		for _, s := range sessions {
			for window, usd := range s.spent {
				byProject[window][s.project] += usd
				byProvider[window][s.provider] += usd
			}
		}
	}
	return byProject, byProvider, nil
}
