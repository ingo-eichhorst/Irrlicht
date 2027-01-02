package filesystem

import (
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

const planTestAccount = "anthropic/acct-a"

// fixedPlanPrice prices planTestAccount at usd, from the given time on at
// later.
func fixedPlanPrice(usd float64, from int64, later float64) func() outbound.PlanPricer {
	return func() outbound.PlanPricer {
		return func(account string, at int64) (float64, bool) {
			switch {
			case account != planTestAccount:
				return 0, false
			case at >= from:
				return later, true
			default:
				return usd, true
			}
		}
	}
}

// planTotals returns one project's day total on both bases, from the windows
// and from the series over the same day.
func planTotals(t *testing.T, tr *CostTracker, project string, now int64) (api, plan, apiSeries, planSeries float64) {
	t.Helper()
	costs, err := tr.CostsInWindows(map[string]int64{"day": 86400})
	if err != nil {
		t.Fatal(err)
	}
	series := func(planBasis bool) float64 {
		s, err := tr.CostSeries(outbound.SeriesQuery{
			Start: now - 86400, End: now + 60, BucketSeconds: 3600, Group: "project", PlanBasis: planBasis})
		if err != nil {
			t.Fatal(err)
		}
		return s.Totals[project]
	}
	return costs.ByProject["day"][project], costs.PlanByProject["day"][project], series(false), series(true)
}

func expectUSD(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// A session with rows before, during and after its time on the account: its
// share at the plan's price, and the API token cost that no share covers.
func TestPlanBasis_MixesRowsWithAndWithoutAShare(t *testing.T) {
	tr := newTestTracker(t)
	now := time.Now().Unix()
	for _, r := range []snapshotRow{
		{TS: now - 30*3600, Cost: 1},
		{TS: now - 9*3600, Cost: 2},
		{TS: now - 8*3600, Cost: 4},
		{TS: now - 7*3600, Cost: 5, Account: planTestAccount, Uncovered: 5}, // the account's first reading
		{TS: now - 6*3600, Cost: 9, Account: planTestAccount, Uncovered: 5, Share: 0.01},
		{TS: now - 5*3600, Cost: 20, Account: planTestAccount, Uncovered: 5, Share: 0.03},
		{TS: now - 4*3600, Cost: 21, Account: planTestAccount, Uncovered: 6, Share: 0.03}, // the login changed
	} {
		r.Session, r.Project = "s1", "proj"
		writeRow(t, tr, "proj", r)
	}
	// Without a price there is no plan basis.
	api, plan, apiSeries, planSeries := planTotals(t, tr, "proj", now)
	expectUSD(t, "API total", api, 20)
	expectUSD(t, "API series", apiSeries, 20)
	expectUSD(t, "plan total without a price", plan, 0)
	expectUSD(t, "plan series without a price", planSeries, 20)

	// Halfway the price goes from 100 to 200: 4 + 0.01×100 + 0.02×200 + 1.
	tr.SetPlanPrices(fixedPlanPrice(100, now-5*3600, 200))
	api, plan, apiSeries, planSeries = planTotals(t, tr, "proj", now)
	expectUSD(t, "API total", api, 20)
	expectUSD(t, "API series", apiSeries, 20)
	expectUSD(t, "plan total", plan, 10)
	expectUSD(t, "plan series", planSeries, 10)
}

// A project without a subscription session costs the same on both bases, even
// where its cumulative cost once fell.
func TestPlanBasis_LeavesAPISessionsAlone(t *testing.T) {
	tr := newTestTracker(t)
	tr.SetPlanPrices(fixedPlanPrice(100, math.MaxInt64, 0))
	now := time.Now().Unix()
	for i, cost := range []float64{2, 5, 3, 9} {
		writeRow(t, tr, "proj", snapshotRow{TS: now - int64(4-i)*3600, Session: "s1", Project: "proj", Cost: cost, Account: "openai/acct-b"})
	}
	costs, err := tr.CostsInWindows(map[string]int64{"day": 86400, "week": 7 * 86400})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(costs.PlanByProject, costs.ByProject) {
		t.Errorf("plan costs %v differ from API costs %v without any priced account", costs.PlanByProject, costs.ByProject)
	}
}

// Random sessions: the series adds up to the window on both bases, and the
// plan basis equals the rule applied row by row.
func TestPlanBasis_SeriesSumEqualsWindow(t *testing.T) {
	rng := rand.New(rand.NewPCG(2369, 3))
	for run := range 40 {
		tr := newTestTracker(t)
		now := time.Now().Unix()
		tr.SetPlanPrices(fixedPlanPrice(20, now-40000, 200))
		price := tr.planPrices()
		var want float64
		for _, id := range []string{"a", "b", "c"} {
			// A session starts without the account, gets it at some row and may
			// lose it again at a later one.
			var cost, share, uncovered float64
			hasAccount, lost := false, false
			for i, ts := 0, now-150000; ts < now; i, ts = i+1, ts+1+rng.Int64N(20000) {
				added, figure := 0.0, 0.0
				if rng.IntN(3) > 0 {
					added = rng.Float64()
				}
				cost += added
				row := snapshotRow{TS: ts, Session: id, Project: "proj", Cost: cost}
				if !hasAccount || lost {
					uncovered += added
					figure = added
				} else {
					rise := float64(rng.IntN(3)) / 100
					usd, _ := price(planTestAccount, ts)
					share += rise
					figure = rise * usd
				}
				lost = lost || (hasAccount && rng.IntN(6) == 0)
				if hasAccount = hasAccount || rng.IntN(3) == 0; hasAccount {
					row.Account, row.Share, row.Uncovered = planTestAccount, share, uncovered
				}
				writeRow(t, tr, "proj", row)
				// The first row, and the last one before the window, are the baseline.
				if i > 0 && ts >= now-86400 {
					want += figure
				}
			}
		}
		api, plan, apiSeries, planSeries := planTotals(t, tr, "proj", now)
		if math.Abs(api-apiSeries) > 1e-9 || math.Abs(plan-planSeries) > 1e-9 {
			t.Fatalf("run %d: windows %v and %v, series %v and %v", run, api, plan, apiSeries, planSeries)
		}
		s, err := tr.CostSeries(outbound.SeriesQuery{
			Start: now - 86400, End: now + 60, BucketSeconds: 3600, Group: "project", PlanBasis: true})
		if err != nil || math.Abs(s.APITotals["proj"]-api) > 1e-9 {
			t.Fatalf("run %d: API total beside the plan series = %v (%v), want %v", run, s.APITotals, err, api)
		}
		if math.Abs(plan-want) > 1e-9 {
			t.Fatalf("run %d: plan total %v, want %v", run, plan, want)
		}
	}
}

// Two owners one after the other in one session on a subscription: each pays for
// the shares that came in under its own label, and both together for all of them.
func TestPlanBasis_FollowsTheLabels(t *testing.T) {
	tr := newTestTracker(t)
	now := time.Now().Unix()
	under := func(run string) map[string]string { return map[string]string{"owner_run": run} }
	for _, r := range []snapshotRow{
		{TS: now - 9*3600, Session: "plan", Cost: 1, Uncovered: 1, Account: planTestAccount, Refs: under("one")},
		{TS: now - 8*3600, Session: "plan", Cost: 5, Uncovered: 1, Share: 0.01, Account: planTestAccount, Refs: under("one")},
		{TS: now - 7*3600, Session: "plan", Cost: 20, Uncovered: 1, Share: 0.04, Account: planTestAccount, Refs: under("two")},
		{TS: now - 6*3600, Session: "plan", Cost: 30, Uncovered: 3, Share: 0.06, Account: planTestAccount, Refs: under("one")},
		{TS: now - 9*3600, Session: "api", Cost: 1, Refs: under("two")},
		{TS: now - 8*3600, Session: "api", Cost: 1.5, Refs: under("two")},
	} {
		r.Project = "proj"
		writeRow(t, tr, "proj", r)
	}
	windows := map[string]int64{"day": 86400}
	costs, err := tr.RefCostsInWindows(windows, session.RefFilter{"owner_run": "one"})
	if err != nil {
		t.Fatal(err)
	}
	if costs.PlanByProject != nil {
		t.Errorf("plan costs %v without a price, want none", costs.PlanByProject)
	}

	tr.SetPlanPrices(fixedPlanPrice(100, math.MaxInt64, 0))
	var sumAPI, sumPlan float64
	// one: 0.01×100, then 0.02×100 and the 2 USD no share covers. two: 0.03×100
	// and what the API session spent.
	for run, want := range map[string]struct{ api, plan float64 }{"one": {14, 5}, "two": {15.5, 3.5}} {
		filter := session.RefFilter{"owner_run": run}
		costs, err := tr.RefCostsInWindows(windows, filter)
		if err != nil {
			t.Fatal(err)
		}
		series, err := tr.CostSeries(outbound.SeriesQuery{
			Start: now - 86400, End: now + 60, BucketSeconds: 3600, Group: "project", PlanBasis: true, Refs: filter})
		if err != nil {
			t.Fatal(err)
		}
		expectUSD(t, run+": API window", costs.ByProject["day"]["proj"], want.api)
		expectUSD(t, run+": API series", series.APITotals["proj"], want.api)
		expectUSD(t, run+": plan window", costs.PlanByProject["day"]["proj"], want.plan)
		expectUSD(t, run+": plan series", series.Totals["proj"], want.plan)
		sumAPI, sumPlan = sumAPI+costs.ByProject["day"]["proj"], sumPlan+costs.PlanByProject["day"]["proj"]
	}
	api, plan, _, _ := planTotals(t, tr, "proj", now)
	expectUSD(t, "API cost of both", sumAPI, api)
	expectUSD(t, "plan cost of both", sumPlan, plan)
}

// A question about one model leaves out the session's rows with another one. The
// price of the share they added still holds for that share: 10% at $100, then 5%
// at $200.
func TestPlanBasis_RowsLeftOutStillMoveTheShare(t *testing.T) {
	tr := newTestTracker(t)
	now := time.Now().Unix()
	tr.SetPlanPrices(fixedPlanPrice(100, now-3*3600, 200))
	for _, r := range []snapshotRow{
		{TS: now - 6*3600, Model: "opus", Cost: 1},
		{TS: now - 5*3600, Model: "sonnet", Cost: 5, Share: 0.10},
		{TS: now - 2*3600, Model: "opus", Cost: 8, Share: 0.15},
	} {
		r.Session, r.Project, r.Account, r.Uncovered = "s1", "proj", planTestAccount, 1
		writeRow(t, tr, "proj", r)
	}
	s, err := tr.CostSeries(outbound.SeriesQuery{
		Start: now - 86400, End: now, BucketSeconds: 3600, Group: "project", ScopeField: "model", ScopeValue: "opus", PlanBasis: true})
	if err != nil {
		t.Fatal(err)
	}
	expectUSD(t, "plan total of one model", s.Totals["proj"], 20)
	expectUSD(t, "API total of one model", s.APITotals["proj"], 7)
}

func planState(cost, share float64) *session.SessionState {
	return &session.SessionState{
		SessionID: "s1", ProjectName: "proj", FirstSeen: time.Now().Unix() - 3600,
		Metrics:   &session.SessionMetrics{EstimatedCostUSD: cost},
		PlanUsage: &session.PlanUsage{PlanAccount: session.PlanAccount{Provider: "anthropic", Ref: "acct-a"}, MonthShare: share},
	}
}

// A new share is a change of its own and does not wait for the write interval,
// which holds back a cost change as before.
func TestRecordSnapshot_WritesANewShareAtOnce(t *testing.T) {
	tr := newTestTracker(t)
	if err := tr.RecordBaseline(planState(1, 0)); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*session.SessionState{
		planState(1, 0),       // nothing new
		planState(2, 0),       // an hour after the baseline's FirstSeen
		planState(3, 0),       // cost alone waits
		planState(3, 0.01),    // the share does not
		planState(3, 0.01),    // nothing new
		planState(3.5, 0.015), // again at once
	} {
		if err := tr.RecordSnapshot(s); err != nil {
			t.Fatal(err)
		}
	}
	var got []float64
	for _, r := range readRows(t, tr.filePath("proj")) {
		if r.Account != planTestAccount {
			t.Errorf("row account = %q, want %q", r.Account, planTestAccount)
		}
		got = append(got, r.Share)
	}
	if want := []float64{0, 0, 0.01, 0.015}; !reflect.DeepEqual(got, want) {
		t.Errorf("shares written = %v, want %v", got, want)
	}
}

func TestRecordPlanUsage_RepeatsTheLastRow(t *testing.T) {
	tr := newTestTracker(t)
	usage := session.PlanUsage{PlanAccount: session.PlanAccount{Provider: "anthropic", Ref: "acct-a"}, MonthShare: 0.04, UncoveredUSD: 1.5}
	if err := tr.RecordPlanUsage("s1", usage); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tr.Dir()); !os.IsNotExist(err) {
		t.Errorf("a session without a row got one (stat error %v)", err)
	}
	if err := tr.RecordSnapshot(planState(7, 0.01)); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second call has nothing new
		if err := tr.RecordPlanUsage("s1", usage); err != nil {
			t.Fatal(err)
		}
	}
	rows := readRows(t, tr.filePath("proj"))
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	want := rows[0]
	want.TS, want.Share, want.Uncovered = rows[1].TS, 0.04, 1.5
	if !reflect.DeepEqual(rows[1], want) {
		t.Errorf("row = %+v, want the last one with the new usage: %+v", rows[1], want)
	}
}

// What a session used in an earlier run of the daemon comes back from its rows,
// with each share on the day of its row.
func TestPlanUsageOf_ReadsTheRowsOfAnEarlierRun(t *testing.T) {
	tr := newTestTracker(t)
	day := func(n int) int64 { return time.Date(2027, 1, n, 12, 0, 0, 0, time.Local).Unix() }
	for _, r := range []snapshotRow{
		{TS: day(1), Cost: 2},
		{TS: day(1), Cost: 3, Account: planTestAccount, Uncovered: 3},
		{TS: day(1), Cost: 5, Account: planTestAccount, Uncovered: 3, Share: 0.25},
		{TS: day(2), Cost: 9, Account: planTestAccount, Uncovered: 3, Share: 0.75},
	} {
		r.Session, r.Project = "s1", "proj"
		writeRow(t, tr, "proj", r)
	}
	writeRow(t, tr, "proj", snapshotRow{TS: day(2), Session: "other", Project: "proj", Cost: 50, Account: planTestAccount, Share: 0.5})

	got, err := tr.PlanUsageOf(planState(11, 0)) // 2 more since the last row
	want := &session.PlanUsage{PlanAccount: session.PlanAccount{Provider: "anthropic", Ref: "acct-a"}, MonthShare: 0.75, UncoveredUSD: 5,
		Days: []session.PlanDayShare{{Day: "2027-01-01", Share: 0.25}, {Day: "2027-01-02", Share: 0.5}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("usage = %+v, %v, want %+v", got, err, want)
	}

	// A last row without an account: the session turned out to be on a key.
	writeRow(t, tr, "proj", snapshotRow{TS: day(3), Session: "s1", Project: "proj", Cost: 11})
	if got, err := tr.PlanUsageOf(planState(11, 0)); got != nil || err != nil {
		t.Errorf("usage after a row without an account = %+v, %v, want none", got, err)
	}
}

func TestPlanStore_RoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	store := NewPlanStore(dir)
	if plans, err := store.Load(); err != nil || plans != nil {
		t.Fatalf("no file = %v, %v, want no plans", plans, err)
	}
	want := []session.Plan{{
		PlanAccount: session.PlanAccount{Provider: "anthropic", Ref: "acct-a"}, Product: "claude_max",
		Prices: session.PlanPrices{{From: "2026-12-01", MonthlyUSD: 100}, {From: "2027-01-01", MonthlyUSD: 200}},
		Window: session.PlanWindow{Minutes: 10080, ResetsAt: 1_800_000_000, UsedPercent: 41.5, SampledAt: 1_799_000_000},
	}}
	if err := store.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("plans = %+v, %v, want %+v", got, err, want)
	}
	path := filepath.Join(dir, "plans.json")
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, %v, want 0600", info, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(); err == nil {
		t.Error("a broken file loaded without an error")
	}
}
