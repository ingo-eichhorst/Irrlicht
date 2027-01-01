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

// A session with rows before and after its first share: API token cost up to
// the first row with the account, the plan's price from there.
func TestPlanBasis_MixesRowsWithAndWithoutAShare(t *testing.T) {
	tr := newTestTracker(t)
	now := time.Now().Unix()
	for _, r := range []snapshotRow{
		{TS: now - 30*3600, Cost: 1},
		{TS: now - 9*3600, Cost: 2},
		{TS: now - 8*3600, Cost: 4},
		{TS: now - 7*3600, Cost: 4, Account: planTestAccount},
		{TS: now - 6*3600, Cost: 9, Account: planTestAccount, Share: 0.01},
		{TS: now - 5*3600, Cost: 20, Account: planTestAccount, Share: 0.03},
		{TS: now - 4*3600, Cost: 21}, // the login changed: no account any more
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

	// Halfway the price goes from 100 to 200: 3 + 0.01×100 + 0.02×200 + 1.
	tr.SetPlanPrices(fixedPlanPrice(100, now-5*3600, 200))
	api, plan, apiSeries, planSeries = planTotals(t, tr, "proj", now)
	expectUSD(t, "API total", api, 20)
	expectUSD(t, "API series", apiSeries, 20)
	expectUSD(t, "plan total", plan, 9)
	expectUSD(t, "plan series", planSeries, 9)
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
			var cost, share, counted, prevCost float64
			for i, ts := 0, now-150000; ts < now; i, ts = i+1, ts+1+rng.Int64N(20000) {
				if rng.IntN(3) > 0 {
					cost += rng.Float64()
				}
				row := snapshotRow{TS: ts, Session: id, Project: "proj", Cost: cost}
				if rng.IntN(4) > 0 {
					share += float64(rng.IntN(3)) / 100
					row.Account, row.Share = planTestAccount, share
				}
				writeRow(t, tr, "proj", row)
				added := cost - prevCost
				if usd, ok := price(row.Account, ts); ok {
					added = (share - counted) * usd
					counted = share
				}
				prevCost = cost
				// The first row, and the last one before the window, are the baseline.
				if i > 0 && ts >= now-86400 {
					want += added
				}
			}
		}
		api, plan, apiSeries, planSeries := planTotals(t, tr, "proj", now)
		if math.Abs(api-apiSeries) > 1e-9 || math.Abs(plan-planSeries) > 1e-9 {
			t.Fatalf("run %d: windows %v and %v, series %v and %v", run, api, plan, apiSeries, planSeries)
		}
		s, err := tr.CostSeries(outbound.SeriesQuery{
			Start: now - 86400, End: now + 60, BucketSeconds: 3600, Group: "project", PlanBasis: true})
		if err != nil || s.APITotal == nil || math.Abs(*s.APITotal-api) > 1e-9 {
			t.Fatalf("run %d: API total beside the plan series = %v (%v), want %v", run, s.APITotal, err, api)
		}
		if math.Abs(plan-want) > 1e-9 {
			t.Fatalf("run %d: plan total %v, want %v", run, plan, want)
		}
	}
}

func planState(cost, share float64) *session.SessionState {
	return &session.SessionState{
		SessionID: "s1", ProjectName: "proj", FirstSeen: time.Now().Unix() - 3600,
		Metrics:   &session.SessionMetrics{EstimatedCostUSD: cost},
		PlanUsage: &session.PlanUsage{Provider: "anthropic", AccountRef: "acct-a", MonthShare: share},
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
	usage := session.PlanUsage{Provider: "anthropic", AccountRef: "acct-a", MonthShare: 0.04}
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
	want.TS, want.Share = rows[1].TS, 0.04
	if rows[1] != want {
		t.Errorf("row = %+v, want the last one with the new share: %+v", rows[1], want)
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
