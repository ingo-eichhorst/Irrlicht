package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/application/services"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// planSetter stands in for the SessionDetector, which adds only the stored
// sessions to a price change.
type planSetter struct{ *services.PlanUsageTracker }

func (p planSetter) SetPlanPrice(account session.PlanAccount, usd *float64) error {
	return p.SetPrice(account, usd)
}

// planMux serves the session routes over one project whose session used 2% of
// acct-a's month and added $5 of API token cost within the last day, plus the
// given cost rows.
func planMux(t *testing.T, more ...map[string]any) *http.ServeMux {
	t.Helper()
	now := time.Now().Unix()
	plans := services.NewPlanUsageTracker(filesystem.NewPlanStore(t.TempDir()), e2eLog{}, nil)
	costDir := filepath.Join(t.TempDir(), "cost")
	seedCostRows(t, costDir, "proj", append([]map[string]any{
		{"ts": now - 7200, "project": "proj", "session": "s1", "model": "m1", "provider": "anthropic", "cost": 1.0, "account": "anthropic/acct-a"},
		{"ts": now - 3600, "project": "proj", "session": "s1", "model": "m1", "provider": "anthropic", "cost": 6.0, "account": "anthropic/acct-a", "share": 0.02},
	}, more...))
	costs := filesystem.NewCostTrackerWithDir(costDir)
	costs.SetPlanPrices(plans.Pricer)
	repo := filesystem.NewWithDir(t.TempDir())
	account := session.PlanAccount{Provider: session.ProviderAnthropic, Ref: "acct-a"}
	s := &session.SessionState{
		SessionID: "s1", ProjectName: "proj", State: session.StateReady, YieldState: session.YieldProductive, UpdatedAt: now - 60,
		Metrics: &session.SessionMetrics{EstimatedCostUSD: 6, RateLimit: &session.RateLimitSnapshot{
			Provider: account.Provider, ConfirmedAccountRef: account.Ref, Product: "claude_max", SampledAt: now,
			Windows: []session.RateLimitWindow{{WindowMinutes: 10080, ResetsAt: now + 86400, UsedPercent: 20}},
		}},
	}
	plans.Observe(s, account)
	usd := 2.0
	s.PlanUsage = &session.PlanUsage{Provider: account.Provider, AccountRef: account.Ref, MonthShare: 0.02, CostUSD: &usd}
	if err := repo.Save(s); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerSessionRoutes(mux, registerSessionRoutesDeps{
		CachedRepo: repo, OrchMonitor: services.NewOrchestratorMonitor(nil, services.NewPushService(), nil),
		CostTracker: costs, PlanUsage: plans, PlanPrices: planSetter{plans},
		SockPath: filepath.Join(t.TempDir(), "irrlichd.sock"), Logger: e2eLog{},
	})
	return mux
}

func planRequest(h http.Handler, method, path, body string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:54321"
	for _, c := range change {
		c(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const planPricesPath = "/api/v1/plan-prices"

func putPrice(h http.Handler, value string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	return planRequest(h, http.MethodPut, planPricesPath,
		`{"provider":"anthropic","account_ref":"acct-a","monthly_usd":`+value+`}`, change...)
}

func TestPlanPrices_ListSetAndRemove(t *testing.T) {
	mux := planMux(t)
	const unpriced = `{"accounts":[{"provider":"anthropic","account_ref":"acct-a","product":"claude_max"}]}`
	const priced = `{"accounts":[{"provider":"anthropic","account_ref":"acct-a","product":"claude_max","monthly_usd":99.5}]}`
	expect := func(what string, rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != want {
			t.Errorf("%s = %d %s, want 200 %s", what, rec.Code, got, want)
		}
	}
	groupCosts := func() (costs, planCosts map[string]float64) {
		t.Helper()
		var resp sessionsResponse
		if err := json.Unmarshal(planRequest(mux, http.MethodGet, "/api/v1/sessions", "").Body.Bytes(), &resp); err != nil || len(resp.Groups) != 1 {
			t.Fatalf("sessions: %v, groups %+v", err, resp.Groups)
		}
		return resp.Groups[0].Costs, resp.Groups[0].PlanCosts
	}

	expect("GET", planRequest(mux, http.MethodGet, planPricesPath, ""), unpriced)
	if costs, planCosts := groupCosts(); costs["day"] != 5 || planCosts != nil {
		t.Errorf("group costs without a price = %v and %v, want 5 and none", costs, planCosts)
	}
	expect("PUT", putPrice(mux, "99.5"), priced)
	expect("GET after PUT", planRequest(mux, http.MethodGet, planPricesPath, ""), priced)
	// At once, although the cost scan is cached for costAttachTTL.
	if costs, planCosts := groupCosts(); costs["day"] != 5 || math.Abs(planCosts["day"]-0.02*99.5) > 1e-9 {
		t.Errorf("group costs with a price = %v and %v, want 5 and 1.99", costs, planCosts)
	}
	expect("PUT null", putPrice(mux, "null"), unpriced)
	if _, planCosts := groupCosts(); planCosts != nil {
		t.Errorf("plan costs after removing the price = %v, want none", planCosts)
	}
}

func TestPlanPrices_Refusals(t *testing.T) {
	mux := planMux(t)
	for name, tc := range map[string]struct {
		rec  *httptest.ResponseRecorder
		want int
	}{
		"another machine": {putPrice(mux, "100", func(r *http.Request) { r.RemoteAddr = "192.0.2.10:54321" }), http.StatusForbidden},
		"another site":    {putPrice(mux, "100", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }), http.StatusForbidden},
		"zero":            {putPrice(mux, "0"), http.StatusBadRequest},
		"negative":        {putPrice(mux, "-20"), http.StatusBadRequest},
		"NaN":             {putPrice(mux, "NaN"), http.StatusBadRequest},
		"too large":       {putPrice(mux, "1e999"), http.StatusBadRequest},
		"text":            {putPrice(mux, `"100"`), http.StatusBadRequest},
		"no price":        {planRequest(mux, http.MethodPut, planPricesPath, `{"provider":"anthropic","account_ref":"acct-a"}`), http.StatusBadRequest},
		"no JSON":         {planRequest(mux, http.MethodPut, planPricesPath, "price"), http.StatusBadRequest},
		"unknown account": {planRequest(mux, http.MethodPut, planPricesPath, `{"provider":"anthropic","account_ref":"acct-x","monthly_usd":100}`), http.StatusNotFound},
	} {
		if tc.rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", name, tc.rec.Code, tc.want)
		}
	}
	if body := planRequest(mux, http.MethodGet, planPricesPath, "").Body.String(); strings.Contains(body, "monthly_usd") {
		t.Errorf("a refused request set a price: %s", body)
	}
}

// ?cost_basis=plan measures the cost charts by the plan's price. Without it a
// known price changes no answer.
func TestHistory_CostBasis(t *testing.T) {
	mux := planMux(t)
	// A fixed range, so that two answers can be compared byte by byte.
	now := time.Now().Unix()
	get := func(chart, basis string) string {
		t.Helper()
		rec := planRequest(mux, http.MethodGet, "/api/v1/history?"+historyRange(now)+"&chart="+chart+basis, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("chart %s%s: status %d: %s", chart, basis, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	total := func(body string) float64 {
		t.Helper()
		var resp struct {
			Total     float64 `json:"total"`
			TotalCost float64 `json:"total_cost"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Total + resp.TotalCost
	}
	apiTotal := func(body string) float64 {
		t.Helper()
		var resp struct {
			APITotal *float64 `json:"api_total"`
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.APITotal == nil {
			return math.NaN()
		}
		return *resp.APITotal
	}
	before := map[string]string{}
	for _, chart := range []string{"cost", "models", "providers", "yield", "tokens", "co2"} {
		before[chart] = get(chart, "")
	}
	if got := get("cost", "&cost_basis=plan"); got != before["cost"] {
		t.Errorf("the plan basis without a price:\n%s\nwant\n%s", got, before["cost"])
	}
	if rec := putPrice(mux, "100"); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d", rec.Code)
	}
	for chart, want := range before {
		if got := get(chart, ""); got != want {
			t.Errorf("chart %s changed with a price set:\n%s\nwas\n%s", chart, got, want)
		}
	}
	for chart, want := range map[string]float64{"cost": 2, "models": 2, "providers": 2, "yield": 2} {
		body := get(chart, "&cost_basis=plan")
		if got := total(body); math.Abs(got-want) > 1e-9 {
			t.Errorf("chart %s on the plan basis = %v, want %v", chart, got, want)
		}
		if got, want := apiTotal(body), total(before[chart]); math.Abs(got-want) > 1e-9 || math.IsNaN(got) {
			t.Errorf("chart %s names %v as the total at the API token price, want %v", chart, got, want)
		}
	}
	for _, chart := range []string{"tokens", "co2"} {
		if got := get(chart, "&cost_basis=plan"); got != before[chart] {
			t.Errorf("chart %s changed on the plan basis", chart)
		}
	}
	if rec := planRequest(mux, http.MethodGet, "/api/v1/history?cost_basis=api", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown cost_basis: status %d, want 400", rec.Code)
	}
}

// The providers chart leaves a small part without a provider out of total, and
// then out of api_total too: the two are read side by side.
func TestHistory_APITotalLeavesOutTheSameUnknownPart(t *testing.T) {
	now := time.Now().Unix()
	row := func(ts int64, id, provider string, cost float64) map[string]any {
		return map[string]any{"ts": ts, "project": "proj", "session": id, "provider": provider, "cost": cost}
	}
	for unknown, want := range map[float64][2]float64{5: {97, 100}, 50: {147, 150}} {
		mux := planMux(t,
			row(now-7200, "s2", "deepseek", 0), row(now-3600, "s2", "deepseek", 95),
			row(now-7200, "s3", "", 0), row(now-3600, "s3", "", unknown))
		if rec := putPrice(mux, "100"); rec.Code != http.StatusOK {
			t.Fatalf("PUT: %d", rec.Code)
		}
		var resp struct {
			Total    float64 `json:"total"`
			APITotal float64 `json:"api_total"`
		}
		rec := planRequest(mux, http.MethodGet, "/api/v1/history?"+historyRange(now)+"&chart=providers&cost_basis=plan", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if math.Abs(resp.Total-want[0]) > 1e-9 || math.Abs(resp.APITotal-want[1]) > 1e-9 {
			t.Errorf("with $%v of no known provider: total %v, api_total %v, want %v and %v", unknown, resp.Total, resp.APITotal, want[0], want[1])
		}
	}
}

// historyRange is the day up to now as an explicit range.
func historyRange(now int64) string {
	return fmt.Sprintf("start=%d&end=%d", now-86400, now+1)
}

// One session through its whole life: its row, the yield chart and the project
// total name the same amount. It costs its API token price before its account's
// first reading and after it lost the account, and its share in between.
func TestPlanCost_RowYieldAndTotalAgree(t *testing.T) {
	now := time.Now()
	plans := services.NewPlanUsageTracker(filesystem.NewPlanStore(t.TempDir()), e2eLog{}, nil)
	account := session.PlanAccount{Provider: session.ProviderAnthropic, Ref: "acct-a"}
	repo := filesystem.NewWithDir(t.TempDir())
	costDir := filepath.Join(t.TempDir(), "cost")
	s := &session.SessionState{
		SessionID: "s1", ProjectName: "proj", State: session.StateReady, YieldState: session.YieldProductive, UpdatedAt: now.Unix() - 60,
	}
	for i, step := range []struct {
		what    string
		cost    float64 // API token cost so far
		percent float64 // of a monthly window; 0 is no reading
		lost    bool    // the login is not confirmed any more
		want    float64 // on a $100 plan
	}{
		{"at its start", 0, 0, false, 0},
		{"before the first reading", 3, 0, false, 3},
		{"at the first reading", 5, 10, false, 5},
		{"after a rise of 4%", 7, 14, false, 9},
		{"with a cost no rise covers yet", 8, 0, false, 9},
		{"when it lost the account", 8, 0, true, 10},
		{"after further cost", 11, 0, true, 13},
	} {
		s.Metrics = &session.SessionMetrics{EstimatedCostUSD: step.cost}
		if step.percent > 0 {
			s.Metrics.RateLimit = &session.RateLimitSnapshot{
				Provider: account.Provider, ConfirmedAccountRef: account.Ref, SampledAt: now.Unix() - 100 + int64(i),
				Windows: []session.RateLimitWindow{{WindowMinutes: 43200, ResetsAt: now.Unix() + 86400, UsedPercent: step.percent}},
			}
		}
		on := account
		if step.lost {
			on = session.PlanAccount{}
		}
		plans.Observe(s, on)
		if usd := 100.0; step.percent > 0 {
			if err := plans.SetPrice(account, &usd); err != nil {
				t.Fatal(err)
			}
			priced := plans.Price(*s.PlanUsage)
			s.PlanUsage = &priced
		}
		if err := repo.Save(s); err != nil {
			t.Fatal(err)
		}
		// A tracker of its own for every step, because one holds rows back that
		// follow each other within a minute.
		costs := filesystem.NewCostTrackerWithDir(costDir)
		costs.SetPlanPrices(plans.Pricer)
		if err := costs.RecordSnapshot(s); err != nil {
			t.Fatal(err)
		}
		row := step.cost
		if s.PlanUsage != nil && s.PlanUsage.CostUSD != nil {
			row = *s.PlanUsage.CostUSD
		}
		windows, err := costs.CostsInWindows(map[string]int64{"day": 86400})
		if err != nil {
			t.Fatal(err)
		}
		byProject := windows.PlanByProject
		if byProject == nil { // no price yet
			byProject = windows.ByProject
		}
		total := byProject["day"]["proj"]
		yield := buildYieldResponse("day", "project", now.Unix()-86400, now.Unix(), true, repo).ProductiveCost
		for what, got := range map[string]float64{"row": row, "yield": yield, "project total": total} {
			if math.Abs(got-step.want) > 1e-9 {
				t.Errorf("%s: %s = %v, want %v", step.what, what, got, step.want)
			}
		}
	}
}

// A group whose sessions have no share yet costs 0 on the plan basis. Without a
// price it has no plan_costs at all: a client tells the two apart.
func TestAttachGroupCosts_ZeroShareIsNotAMissingPrice(t *testing.T) {
	g := &session.AgentGroup{Name: "proj", Agents: []*session.Agent{gtAgent("proj")}}
	costs := outbound.WindowCosts{ByProject: map[string]map[string]float64{"day": {"proj": 3}, "week": {"proj": 9}}}

	attachGroupCosts([]*session.AgentGroup{g}, costs)
	if g.PlanCosts != nil {
		t.Errorf("plan_costs without a price = %v, want none", g.PlanCosts)
	}
	costs.PlanByProject = map[string]map[string]float64{"day": {}, "week": {"proj": 1}}
	attachGroupCosts([]*session.AgentGroup{g}, costs)
	if want := map[string]float64{"day": 0, "week": 1}; !maps.Equal(g.PlanCosts, want) {
		t.Errorf("plan_costs = %v, want %v", g.PlanCosts, want)
	}
	costs.PlanByProject = map[string]map[string]float64{"day": {}, "week": {}}
	attachGroupCosts([]*session.AgentGroup{g}, costs)
	if want := map[string]float64{"day": 0, "week": 0}; !maps.Equal(g.PlanCosts, want) {
		t.Errorf("plan_costs without any share = %v, want %v", g.PlanCosts, want)
	}
}
