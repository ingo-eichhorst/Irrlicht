// cost_refs.go is the trailing-window cost of what was spent under given refs
// (#2373).
package filesystem

import (
	"os"
	"path/filepath"
	"strings"

	"irrlicht/core/domain/session"
)

// RefCostsInWindows is CostsInWindows for a filter of refs. A session's refs can
// change while it runs, so its cost in a window is the sum of the increases that
// a matching row closes, and not one subtraction over all of them.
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
		last := map[string]snapshotRow{}
		err := scanCostFile(filepath.Join(t.dir, e.Name()), func(r snapshotRow) {
			prev, seen := last[r.Session]
			last[r.Session] = r
			spent := r.Cost - prev.Cost
			if !seen || spent <= 0 || !filter.Match(r.Refs) {
				return
			}
			for window, cutoff := range cutoffs {
				if r.TS >= cutoff {
					byProject[window][rowKey(r, "project", fallback)] += spent
					byProvider[window][r.Provider] += spent
				}
			}
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return byProject, byProvider, nil
}
