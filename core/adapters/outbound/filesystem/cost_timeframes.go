package filesystem

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"irrlicht/core/ports/outbound"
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
	costs, err := t.CostsInWindows(windowSeconds)
	return costs.ByProject, err
}

// ProviderCostsInWindows returns per-timeframe cost maps keyed by billing
// provider. Convenience wrapper around CostsInWindows for callers (and tests)
// that only need the provider axis.
func (t *CostTracker) ProviderCostsInWindows(windowSeconds map[string]int64) (map[string]map[string]float64, error) {
	costs, err := t.CostsInWindows(windowSeconds)
	return costs.ByProvider, err
}

// CostsInWindows returns per-timeframe cost maps bucketed by project AND by
// provider in a single pass over each cost file: ByProject keys each inner map
// by project name (falling back to the filename when a row carries no
// project); ByProvider keys by billing provider ("anthropic"/"openai") or ""
// for a session with no confirmed attribution (pre-schema rows, unattributed
// wrappers) — every session contributes to ByProvider now (issue #1996);
// nothing is dropped here. The handler (core/cmd/irrlichd/handlers.go's
// providerCostsByProvider) is what relabels the empty key into its reserved
// "unattributed" bucket rather than displaying a raw "". A project can mix
// providers, so the provider axis can't be re-derived from the project map
// client-side without double-counting — and the sessions handler needs both
// for one response, so computing them together halves the I/O vs. two
// separate scans. O(files × rows) once, regardless of how many windows are
// requested. While a plan price is known the same pass also fills PlanByProject.
func (t *CostTracker) CostsInWindows(windowSeconds map[string]int64) (outbound.WindowCosts, error) {
	planPrice := t.planPrices()
	costs := outbound.WindowCosts{
		ByProject:  newWindowMap(windowSeconds),
		ByProvider: newWindowMap(windowSeconds),
	}
	if planPrice != nil {
		costs.PlanByProject = newWindowMap(windowSeconds)
	}
	if len(windowSeconds) == 0 {
		return costs, nil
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
		agg, err := t.scanWindows(filepath.Join(t.dir, e.Name()), cutoffs, planPrice)
		if err != nil {
			return outbound.WindowCosts{}, err
		}
		fallback := strings.TrimSuffix(e.Name(), costFileExt)
		foldSessionWindows(agg, fallback, costs)
	}
	return costs, nil
}

// foldSessionWindows folds one file's per-session window aggregates into the
// project and provider rollups: ByProject is keyed by project (falling back
// to fallback when a session's rows carried no project); ByProvider is keyed
// by billing provider, or "" for a session with no confirmed attribution.
// Every session contributes to both maps (issue #1996) — ByProvider no
// longer drops a session just because it has no provider; see
// CostsInWindows' doc comment for who relabels the empty key. A session with
// no priced row adds the same amount to PlanByProject as to ByProject.
func foldSessionWindows(agg map[string]*sessionWindows, fallback string, costs outbound.WindowCosts) {
	for _, s := range agg {
		projectKey := s.project
		if projectKey == "" {
			projectKey = fallback
		}
		addContributions(s.windows, projectKey, costs.ByProject)
		addContributions(s.windows, s.provider, costs.ByProvider)
		switch {
		case costs.PlanByProject == nil:
		case s.meter.priced:
			addContributions(s.planWindows, projectKey, costs.PlanByProject)
		default:
			addContributions(s.windows, projectKey, costs.PlanByProject)
		}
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
	// planWindows is windows on the plan basis, kept by meter. Filled only
	// when the scan has a PlanPricer.
	planWindows map[string]*windowAgg
	meter       planMeter
}

// scanWindows streams one cost file once and returns per-session window
// aggregators. The same scan feeds both the per-project and per-provider
// rollups; callers pick which key to bucket by. Each timeframe's contribution
// follows the same rules as the single-window case:
//   - baseline = cost at the row just before cutoff if one exists, otherwise
//     the minimum cost observed inside the window.
//   - contribution = max(0, MAX(cost) − baseline).
func (t *CostTracker) scanWindows(path string, cutoffs map[string]int64, planPrice outbound.PlanPricer) (map[string]*sessionWindows, error) {
	agg := make(map[string]*sessionWindows)
	err := scanCostFile(path, func(r snapshotRow) {
		s := agg[r.Session]
		if s == nil {
			s = &sessionWindows{windows: newWindowAggs(cutoffs), planWindows: newWindowAggs(cutoffs)}
			agg[r.Session] = s
		}
		if r.Project != "" {
			s.project = r.Project
		}
		if r.Provider != "" {
			s.provider = r.Provider
		}
		var planCost float64
		if planPrice != nil {
			planCost = s.meter.advance(r, planPrice)
		}
		for k, cutoff := range cutoffs {
			updateWindowAgg(s.windows[k], r.TS, r.Cost, cutoff)
			if planPrice != nil {
				updateWindowAgg(s.planWindows[k], r.TS, planCost, cutoff)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return agg, nil
}

func newWindowAggs(cutoffs map[string]int64) map[string]*windowAgg {
	aggs := make(map[string]*windowAgg, len(cutoffs))
	for k := range cutoffs {
		aggs[k] = &windowAgg{}
	}
	return aggs
}

// planMeter turns one session's rows into a cumulative cost on the plan basis
// (outbound.PlanPricer has the rule). scanWindows and scanSeries both use it in
// place of the row's own cost. It never falls, so the largest value minus the
// baseline and the sum of the deltas are the same amount.
type planMeter struct {
	seen      bool
	uncovered float64 // API token cost no share stood for at the last row
	share     float64 // plan share at the last row with a price
	priced    bool    // whether any row had a price
	total     float64
}

// advance folds the session's next row in and returns the cost so far.
func (m *planMeter) advance(r snapshotRow, planPrice outbound.PlanPricer) float64 {
	monthly, ok := planPrice(r.Account, r.TS)
	if ok {
		m.priced = true
	} else {
		r.Uncovered, r.Share = r.Cost, m.share
	}
	added := (r.Share-m.share)*monthly + r.Uncovered - m.uncovered
	if m.seen && added > 0 {
		m.total += added
	}
	m.seen = true
	// A session is bound to one account for good (session.AccountBinding), so
	// its shares are one running total.
	m.uncovered, m.share = r.Uncovered, r.Share
	return m.total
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
	return scanCostRows(path, nil, perRow)
}

// scanCostRows is scanCostFile for the lines that contain text. The others are
// not parsed, which is most of the work.
func scanCostRows(path string, text []byte, perRow func(snapshotRow)) error {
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
		if len(line) == 0 || !bytes.Contains(line, text) {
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
func addContributions(windows map[string]*windowAgg, key string, out map[string]map[string]float64) {
	for tf, w := range windows {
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
