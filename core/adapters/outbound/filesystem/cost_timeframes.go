package filesystem

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// projectCostsInWindow is a test convenience around ProjectCostsInWindows
// for a single trailing window. Not part of the CostTracker port — the
// handler uses the plural form directly.
func (t *CostTracker) projectCostsInWindow(windowSeconds int64) (map[string]float64, error) {
	const k = "w"
	all, err := t.ProjectCostsInWindows(map[string]int64{k: windowSeconds})
	if err != nil {
		return nil, err
	}
	return all[k], nil
}

// ProjectCostsInWindows returns per-timeframe cost maps keyed by project name.
// Convenience wrapper around CostsInWindows for callers (and tests) that only
// need the project axis.
func (t *CostTracker) ProjectCostsInWindows(windowSeconds map[string]int64) (map[string]map[string]float64, error) {
	byProject, _, err := t.CostsInWindows(windowSeconds)
	return byProject, err
}

// ProviderCostsInWindows returns per-timeframe cost maps keyed by billing
// provider. Convenience wrapper around CostsInWindows for callers (and tests)
// that only need the provider axis.
func (t *CostTracker) ProviderCostsInWindows(windowSeconds map[string]int64) (map[string]map[string]float64, error) {
	_, byProvider, err := t.CostsInWindows(windowSeconds)
	return byProvider, err
}

// CostsInWindows returns per-timeframe cost maps bucketed by project AND by
// provider in a single pass over each cost file: byProject keys each inner map
// by project name (falling back to the filename when a row carries no
// project); byProvider keys by billing provider ("anthropic"/"openai") or ""
// for a session with no confirmed attribution (pre-schema rows, unattributed
// wrappers) — every session contributes to byProvider now (issue #1996);
// nothing is dropped here. The handler (core/cmd/irrlichd/handlers.go's
// providerCostsByProvider) is what relabels the empty key into its reserved
// "unattributed" bucket rather than displaying a raw "". A project can mix
// providers, so the provider axis can't be re-derived from the project map
// client-side without double-counting — and the sessions handler needs both
// for one response, so computing them together halves the I/O vs. two
// separate scans. O(files × rows) once, regardless of how many windows are
// requested.
func (t *CostTracker) CostsInWindows(windowSeconds map[string]int64) (byProject, byProvider map[string]map[string]float64, err error) {
	byProject = newWindowMap(windowSeconds)
	byProvider = newWindowMap(windowSeconds)
	if len(windowSeconds) == 0 {
		return byProject, byProvider, nil
	}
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
		agg, err := t.scanWindows(filepath.Join(t.dir, e.Name()), cutoffs)
		if err != nil {
			return nil, nil, err
		}
		fallback := strings.TrimSuffix(e.Name(), costFileExt)
		foldSessionWindows(agg, fallback, byProject, byProvider)
	}
	return byProject, byProvider, nil
}

// foldSessionWindows folds one file's per-session window aggregates into the
// project and provider rollups: byProject is keyed by project (falling back
// to fallback when a session's rows carried no project); byProvider is keyed
// by billing provider, or "" for a session with no confirmed attribution.
// Every session contributes to both maps (issue #1996) — byProvider no
// longer drops a session just because it has no provider; see
// CostsInWindows' doc comment for who relabels the empty key.
func foldSessionWindows(agg map[string]*sessionWindows, fallback string, byProject, byProvider map[string]map[string]float64) {
	for _, s := range agg {
		projectKey := s.project
		if projectKey == "" {
			projectKey = fallback
		}
		addContributions(s, projectKey, byProject)
		addContributions(s, s.provider, byProvider)
	}
}

// newWindowMap allocates an outer timeframe→inner-map structure with one empty
// inner map per requested window.
func newWindowMap(windowSeconds map[string]int64) map[string]map[string]float64 {
	out := make(map[string]map[string]float64, len(windowSeconds))
	for k := range windowSeconds {
		out[k] = make(map[string]float64)
	}
	return out
}

// cutoffsFor converts trailing-window durations into absolute cutoff
// timestamps anchored at a single `now`.
func cutoffsFor(windowSeconds map[string]int64) map[string]int64 {
	now := time.Now().Unix()
	cutoffs := make(map[string]int64, len(windowSeconds))
	for k, secs := range windowSeconds {
		cutoffs[k] = now - secs
	}
	return cutoffs
}

// windowAgg accumulates the baseline/max needed to compute one session's
// contribution to one trailing window. Shared by the project and provider
// rollups via scanWindows.
type windowAgg struct {
	baseline       float64
	hasBaseline    bool
	baselineInside bool
	max            float64
	hasMax         bool
}

// sessionWindows holds a single session's per-timeframe aggregators plus the
// project and provider it belongs to (both constant across a session's rows).
type sessionWindows struct {
	project  string
	provider string
	windows  map[string]*windowAgg
}

// scanWindows streams one cost file once and returns per-session window
// aggregators. The same scan feeds both the per-project and per-provider
// rollups; callers pick which key to bucket by. Each timeframe's contribution
// follows the same rules as the single-window case:
//   - baseline = cost at the row just before cutoff if one exists, otherwise
//     the minimum cost observed inside the window.
//   - contribution = max(0, MAX(cost) − baseline).
func (t *CostTracker) scanWindows(path string, cutoffs map[string]int64) (map[string]*sessionWindows, error) {
	agg := make(map[string]*sessionWindows)
	err := scanCostFile(path, func(r snapshotRow) {
		s := agg[r.Session]
		if s == nil {
			s = &sessionWindows{windows: make(map[string]*windowAgg, len(cutoffs))}
			for k := range cutoffs {
				s.windows[k] = &windowAgg{}
			}
			agg[r.Session] = s
		}
		if r.Project != "" {
			s.project = r.Project
		}
		if r.Provider != "" {
			s.provider = r.Provider
		}
		for k, cutoff := range cutoffs {
			updateWindowAgg(s.windows[k], r.TS, r.Cost, cutoff)
		}
	})
	if err != nil {
		return nil, err
	}
	return agg, nil
}

// updateWindowAgg folds one row into one window's baseline/max aggregator,
// implementing scanWindows' rule: baseline = cost at the row just before
// cutoff if one exists, otherwise the minimum cost observed inside the
// window; max = running maximum cost observed at/after the cutoff.
func updateWindowAgg(w *windowAgg, ts int64, cost float64, cutoff int64) {
	if ts < cutoff {
		w.baseline = cost
		w.hasBaseline = true
		w.baselineInside = false
		return
	}
	if !w.hasBaseline {
		w.baseline = cost
		w.hasBaseline = true
		w.baselineInside = true
	} else if w.baselineInside && cost < w.baseline {
		w.baseline = cost
	}
	if !w.hasMax || cost > w.max {
		w.max = cost
		w.hasMax = true
	}
}

// scanCostFile streams one cost file, invoking perRow for each parsed snapshot
// row. A missing file and malformed lines are skipped. Shared by scanWindows
// (trailing-window baseline/max) and scanSeries (per-bucket deltas) so the
// on-disk format, line-buffer sizing, and skip policy live in one place — the
// two row folds must stay in lockstep for a series' sum to match its window
// total.
func scanCostFile(path string, perRow func(snapshotRow)) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var r snapshotRow
		if err := json.Unmarshal(line, &r); err != nil {
			continue
		}
		perRow(r)
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil
}

// addContributions folds one session's per-window deltas into out under key.
func addContributions(s *sessionWindows, key string, out map[string]map[string]float64) {
	for tf, w := range s.windows {
		if !w.hasMax {
			continue
		}
		d := w.max - w.baseline
		if d <= 0 {
			continue
		}
		out[tf][key] += d
	}
}
