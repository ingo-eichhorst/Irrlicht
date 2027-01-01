package services

import (
	"errors"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/agent"
	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// memPlanStore is a PlanStore in memory that can fail to load.
type memPlanStore struct {
	mu      sync.Mutex
	plans   []session.Plan
	saves   int
	loadErr error
}

func (m *memPlanStore) Load() ([]session.Plan, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.plans), m.loadErr
}

func (m *memPlanStore) Save(plans []session.Plan) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.plans, m.saves = slices.Clone(plans), m.saves+1
	return nil
}

var (
	planAcctA = session.PlanAccount{Provider: session.ProviderAnthropic, Ref: "acct-a"}
	planAcctB = session.PlanAccount{Provider: session.ProviderOpenAI, Ref: "acct-b"}
)

// planRig drives a PlanUsageTracker on a clock of its own. Every account has
// a monthly window, so 1% is 0.01 of the plan.
type planRig struct {
	t      *testing.T
	store  *memPlanStore
	now    time.Time
	tr     *PlanUsageTracker
	states map[string]*session.SessionState
}

func newPlanRig(t *testing.T) *planRig {
	r := &planRig{t: t, store: &memPlanStore{}, now: time.Unix(1_800_000_000, 0), states: map[string]*session.SessionState{}}
	r.restart()
	return r
}

func (r *planRig) restart() {
	r.tr = NewPlanUsageTracker(r.store, &gateLogger{}, func() time.Time { return r.now })
	var stored []*session.SessionState
	for _, s := range r.states {
		stored = append(stored, s)
	}
	r.tr.Seed(stored)
}

// observe runs one pass: the session's API token cost is now cost, and it
// carries a reading of percent sampled now (none when percent < 0). Awards
// land on the other sessions as the detector would put them there.
func (r *planRig) observe(id string, account session.PlanAccount, cost, percent float64) {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	s := r.states[id]
	if s == nil {
		s = &session.SessionState{SessionID: id}
		r.states[id] = s
	}
	s.Metrics = &session.SessionMetrics{EstimatedCostUSD: cost}
	if percent >= 0 {
		s.Metrics.RateLimit = planLimit(account, r.now.Unix(), percent)
	}
	for _, a := range r.tr.Observe(s, account) {
		r.states[a.SessionID].PlanUsage = &a.Usage
	}
}

func planLimit(account session.PlanAccount, sampledAt int64, percent float64) *session.RateLimitSnapshot {
	return &session.RateLimitSnapshot{
		Provider: account.Provider, ConfirmedAccountRef: account.Ref, PlanType: "pro", SampledAt: sampledAt,
		Windows: []session.RateLimitWindow{{WindowMinutes: 43200, ResetsAt: 1_800_000_000 + 20*86400, UsedPercent: percent}},
	}
}

func (r *planRig) expectShare(id string, want float64) {
	r.t.Helper()
	u := r.states[id].PlanUsage
	if u == nil {
		r.t.Errorf("%s has no plan usage, want a share of %v", id, want)
		return
	}
	if math.Abs(u.MonthShare-want) > 1e-9 {
		r.t.Errorf("share of %s = %v, want %v", id, u.MonthShare, want)
	}
}

func TestPlanUsage_TwoSessionsOfOneAccountSplitARise(t *testing.T) {
	r := newPlanRig(t)
	r.observe("s1", planAcctA, 0, 10)
	r.observe("s2", planAcctA, 0, 10)
	r.expectShare("s1", 0)
	r.observe("s1", planAcctA, 3, 10)
	r.observe("s2", planAcctA, 1, 14)
	r.expectShare("s1", 0.03)
	r.expectShare("s2", 0.01)
	// The next split weighs only what was added since this one.
	r.observe("s2", planAcctA, 2, 15)
	r.expectShare("s1", 0.03)
	r.expectShare("s2", 0.02)
}

func TestPlanUsage_TwoAccountsNeverMix(t *testing.T) {
	r := newPlanRig(t)
	r.observe("a", planAcctA, 0, 10)
	r.observe("b", planAcctB, 0, 50)
	r.observe("b", planAcctB, 9, 50)
	r.observe("a", planAcctA, 1, 12)
	r.expectShare("a", 0.02)
	r.expectShare("b", 0)
	r.observe("b", planAcctB, 9, 51)
	r.expectShare("a", 0.02)
	r.expectShare("b", 0.01)
}

// A cost that arrives up to two minutes after the rise still gets it; later
// the rise counts as use outside Irrlicht and goes to nobody.
func TestPlanUsage_RiseWaitsForALateTranscript(t *testing.T) {
	for _, tc := range []struct {
		late  time.Duration
		share float64
	}{{100 * time.Second, 0.02}, {130 * time.Second, 0}} {
		r := newPlanRig(t)
		r.observe("s1", planAcctA, 1, 10)
		r.observe("s1", planAcctA, 1, 12)
		r.expectShare("s1", 0)
		r.now = r.now.Add(tc.late)
		r.observe("s1", planAcctA, 2, -1)
		r.expectShare("s1", tc.share)
	}
}

// What a session spent before its account's first reading is no weight for
// the rises after it.
func TestPlanUsage_CostBeforeTheFirstReadingHasNoWeight(t *testing.T) {
	r := newPlanRig(t)
	r.observe("early", planAcctA, 0, -1)
	r.observe("early", planAcctA, 50, -1)
	if u := r.states["early"].PlanUsage; u != nil {
		t.Errorf("plan usage before the first reading = %+v, want none", u)
	}
	r.observe("s1", planAcctA, 0, 10)
	r.observe("s1", planAcctA, 1, 12)
	r.expectShare("s1", 0.02)
	r.observe("early", planAcctA, 50, -1)
	r.expectShare("early", 0)
}

func TestPlanUsage_SessionWithoutAnAccountHasNone(t *testing.T) {
	r := newPlanRig(t)
	r.observe("s1", planAcctA, 0, 10)
	r.observe("gone", planAcctA, 0, 10)
	r.observe("gone", planAcctA, 5, 10)
	r.observe("gone", session.PlanAccount{}, 5, -1)
	if u := r.states["gone"].PlanUsage; u != nil {
		t.Errorf("plan usage without an account = %+v, want none", u)
	}
	r.observe("s1", planAcctA, 1, 12)
	r.expectShare("s1", 0.02)
	if u := r.states["gone"].PlanUsage; u != nil {
		t.Errorf("a session without an account got a share: %+v", u)
	}
}

// A reading counts only for the account it is confirmed against.
func TestPlanUsage_IgnoresAnUnconfirmedReading(t *testing.T) {
	r := newPlanRig(t)
	r.observe("s1", planAcctA, 0, 10)
	s := r.states["s1"]
	s.Metrics = &session.SessionMetrics{EstimatedCostUSD: 1, RateLimit: planLimit(session.PlanAccount{Provider: planAcctA.Provider}, r.now.Unix()+60, 30)}
	r.tr.Observe(s, planAcctA)
	r.expectShare("s1", 0)
}

// A restart neither counts a rise again nor loses a share, and what a session
// added while the daemon was down still weighs.
func TestPlanUsage_SurvivesARestart(t *testing.T) {
	r := newPlanRig(t)
	r.observe("s1", planAcctA, 0, 10)
	r.observe("idle", planAcctA, 0, 10)
	r.observe("s1", planAcctA, 1, 15)
	r.restart()
	// The idle session reports the old value once more, then a new session
	// the current one.
	r.observe("idle", planAcctA, 0, 10)
	r.observe("s1", planAcctA, 2, 15)
	r.expectShare("s1", 0.05)
	r.observe("s1", planAcctA, 3, 16)
	r.expectShare("s1", 0.06)
	r.expectShare("idle", 0)
}

// A session's API token cost can fall: after a daemon restart a Claude Code
// session comes back without its last message. What it adds from there weighs
// at once. A 0 is a cost not worked out yet, not a fall.
func TestPlanUsage_CostAddedAfterAFallWeighs(t *testing.T) {
	r := newPlanRig(t)
	r.observe("s1", planAcctA, 0, 10)
	r.observe("s1", planAcctA, 8, 11)
	r.observe("s1", planAcctA, 3, 11)
	r.observe("s1", planAcctA, 4, 12)
	r.expectShare("s1", 0.02)

	r.observe("s1", planAcctA, 0, 12)
	r.observe("s1", planAcctA, 4, 12)
	r.observe("s2", planAcctA, 0, 12)
	r.observe("s2", planAcctA, 1, 13)
	r.expectShare("s1", 0.02)
	r.expectShare("s2", 0.01)
}

// Plans that could not be read hold prices a person typed in: they are never
// overwritten, and a new price is refused rather than lost.
func TestPlanUsage_NeverOverwritesUnreadablePlans(t *testing.T) {
	r := newPlanRig(t)
	r.store.loadErr = errors.New("broken")
	r.restart()
	r.observe("s1", planAcctA, 0, 10)
	usd := 100.0
	if err := r.tr.SetPrice(planAcctA, &usd); err == nil {
		t.Error("SetPrice reported success without storing the price")
	}
	if r.store.saves != 0 {
		t.Errorf("unreadable plans were overwritten %d times", r.store.saves)
	}
	if prices := r.tr.Prices(); len(prices) != 1 || prices[0].MonthlyUSD != nil {
		t.Errorf("prices = %+v, want the account without a price", prices)
	}
}

func TestPlanUsage_Prices(t *testing.T) {
	r := newPlanRig(t)
	usd := 100.0
	if err := r.tr.SetPrice(planAcctA, &usd); !errors.Is(err, ErrUnknownPlanAccount) {
		t.Errorf("price of an unknown account: %v, want ErrUnknownPlanAccount", err)
	}
	r.observe("s1", planAcctA, 0, 10)
	if r.tr.Pricer() != nil {
		t.Error("a pricer without any price")
	}
	if err := r.tr.SetPrice(planAcctA, &usd); err != nil {
		t.Fatal(err)
	}
	r.observe("s1", planAcctA, 1, 12)
	if u := r.states["s1"].PlanUsage; u.CostUSD == nil || math.Abs(*u.CostUSD-2) > 1e-9 {
		t.Errorf("cost of 2%% of a $100 plan = %v, want 2", u.CostUSD)
	}
	if got := r.tr.Prices(); len(got) != 1 || got[0].PlanAccount != planAcctA || got[0].Product != "pro" || *got[0].MonthlyUSD != 100 {
		t.Errorf("prices = %+v, want acct-a pro at 100", got)
	}
	price := r.tr.Pricer()
	if got, ok := price(planAcctA.Key(), r.now.Unix()); !ok || got != 100 {
		t.Errorf("price of acct-a = %v, %v, want 100", got, ok)
	}
	if got, ok := price("", r.now.Unix()); ok {
		t.Errorf("a row without an account got the price %v", got)
	}
	// A restart keeps the price.
	r.restart()
	if got := r.tr.Prices(); len(got) != 1 || got[0].MonthlyUSD == nil {
		t.Errorf("prices after a restart = %+v, want 100", got)
	}
	if err := r.tr.SetPrice(planAcctA, nil); err != nil {
		t.Fatal(err)
	}
	if r.tr.Pricer() != nil {
		t.Error("the removed price is still in the pricer")
	}
}

// Random passes over three sessions per account: while some session adds cost
// with every reading, the shares add up to the rises, account by account. A
// second goroutine reads the prices all the time, for -race.
func TestPlanUsage_Property(t *testing.T) {
	rng := rand.New(rand.NewPCG(2369, 2))
	for range 50 {
		r := newPlanRig(t)
		stop, done := make(chan struct{}), make(chan struct{})
		tracker := r.tr
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				default:
					tracker.Prices()
					tracker.Pricer()
				}
			}
		}()
		accounts := []session.PlanAccount{planAcctA, planAcctB}
		percent, cost := map[session.PlanAccount]float64{}, map[string]float64{}
		for _, a := range accounts {
			r.observe(a.Ref+"0", a, 0, 0)
		}
		for range 80 {
			a := accounts[rng.IntN(2)]
			id := a.Ref + string(rune('0'+rng.IntN(3)))
			if r.states[id] == nil {
				r.observe(id, a, 0, -1)
			}
			cost[id] += 0.01 + rng.Float64()
			if rng.IntN(3) == 0 && percent[a] < 99 {
				percent[a]++
				r.observe(id, a, cost[id], percent[a])
			} else {
				r.observe(id, a, cost[id], float64(rng.IntN(int(percent[a])+1)))
			}
		}
		close(stop)
		<-done
		got := map[session.PlanAccount]float64{}
		for id, s := range r.states {
			if s.PlanUsage.MonthShare < 0 {
				t.Fatalf("negative share of %s: %v", id, s.PlanUsage.MonthShare)
			}
			got[s.PlanUsage.Account()] += s.PlanUsage.MonthShare
		}
		for _, a := range accounts {
			if math.Abs(got[a]-percent[a]/100) > 1e-9 {
				t.Fatalf("shares of %s = %v, want %v", a.Ref, got[a], percent[a]/100)
			}
		}
	}
}

// --- through the detector ---

// planMetrics hands out the metrics a test set for a transcript.
type planMetrics struct {
	emptyMetrics
	mu     sync.Mutex
	byPath map[string]session.SessionMetrics
}

func (m *planMetrics) set(path string, cost float64, rl *session.RateLimitSnapshot) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byPath[path] = session.SessionMetrics{EstimatedCostUSD: cost, RateLimit: rl}
}

func (m *planMetrics) ComputeMetrics(path, _ string) (*session.SessionMetrics, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.byPath[path]
	return &cp, nil
}

type planDetectorRig struct {
	t       *testing.T
	d       *SessionDetector
	repo    *filesystem.SessionRepository
	costs   *filesystem.CostTracker
	metrics *planMetrics
	push    outbound.PushBroadcaster
	now     time.Time
}

func newPlanDetectorRig(t *testing.T) *planDetectorRig {
	t.Helper()
	r := &planDetectorRig{
		t: t, repo: filesystem.NewWithDir(t.TempDir()), push: NewPushService(), now: time.Now(),
		costs:   filesystem.NewCostTrackerWithDir(filepath.Join(t.TempDir(), "cost")),
		metrics: &planMetrics{byPath: map[string]session.SessionMetrics{}},
	}
	clock := func() time.Time { return r.now }
	r.d = NewSessionDetector(nil, SessionDetectorDeps{
		Repo: r.repo, Log: bornLog{}, Git: lostUpdateGit{}, Metrics: r.metrics, Broadcaster: r.push})
	reader := &fakeAccountReader{granted: true, start: r.now.Unix()}
	reader.set(planAcctA.Ref, r.now.Unix()-3600)
	r.d.SetAccountBinder(NewAccountBinder(map[string]outbound.SessionAccountReader{"claude-code": reader}, &memHomeStore{}, bornLog{}, clock))
	plans := NewPlanUsageTracker(filesystem.NewPlanStore(t.TempDir()), bornLog{}, clock)
	r.d.SetPlanUsageTracker(plans)
	r.costs.SetPlanPrices(plans.Pricer)
	r.d.SetCostTracker(r.costs)
	return r
}

func (r *planDetectorRig) path(id string) string { return "/transcripts/" + id + ".jsonl" }

// add stores a running session.
func (r *planDetectorRig) add(id string) {
	r.t.Helper()
	if err := r.repo.Save(&session.SessionState{
		SessionID: id, Adapter: "claude-code", State: session.StateWorking, ProjectName: "proj",
		FirstSeen: r.now.Unix(), TranscriptPath: r.path(id),
	}); err != nil {
		r.t.Fatal(err)
	}
}

// pass runs one activity pass with the given API token cost and a reading of
// percent.
func (r *planDetectorRig) pass(id string, cost, percent float64) {
	r.now = r.now.Add(time.Second)
	rl := planLimit(session.PlanAccount{Provider: planAcctA.Provider}, r.now.Unix(), percent)
	rl.Windows[0].ResetsAt = r.now.Unix() + 20*86400
	r.metrics.set(r.path(id), cost, rl)
	r.d.processActivity(agent.Identity{Name: "claude-code"}, agent.Event{SessionID: id, TranscriptPath: r.path(id)}, passOrigin{})
}

func (r *planDetectorRig) usage(id string) *session.PlanUsage {
	r.t.Helper()
	s, err := r.repo.Load(id)
	if err != nil {
		r.t.Fatalf("load %s: %v", id, err)
	}
	return s.PlanUsage
}

func (r *planDetectorRig) expectCost(id string, want float64) {
	r.t.Helper()
	u := r.usage(id)
	if u == nil || u.CostUSD == nil || math.Abs(*u.CostUSD-want) > 1e-9 {
		r.t.Errorf("plan usage of %s = %+v, want a cost of %v", id, u, want)
	}
}

func (r *planDetectorRig) planTotal() float64 {
	r.t.Helper()
	costs, err := r.costs.CostsInWindows(map[string]int64{"day": 86400})
	if err != nil {
		r.t.Fatal(err)
	}
	return costs.PlanByProject["day"]["proj"]
}

func TestDetector_StoresTheSharesOfAllSessions(t *testing.T) {
	r := newPlanDetectorRig(t)
	r.add("s1")
	r.add("s2")
	r.pass("s1", 0, 10)
	r.pass("s2", 0, 10)
	price := 100.0
	if err := r.d.SetPlanPrice(planAcctA, &price); err != nil {
		t.Fatal(err)
	}
	r.expectCost("s1", 0) // priced without a pass of its own

	r.pass("s1", 3, 10)
	updates := r.push.Subscribe()
	defer r.push.Unsubscribe(updates)
	r.pass("s2", 1, 14)
	r.expectCost("s1", 3)
	r.expectCost("s2", 1)
	if got := r.planTotal(); math.Abs(got-4) > 1e-9 {
		t.Errorf("plan total = %v, want the whole rise of 4", got)
	}
	told := map[string]bool{}
	for len(updates) > 0 {
		if m := <-updates; m.Session != nil {
			told[m.Session.SessionID] = true
		}
	}
	if !told["s1"] || !told["s2"] {
		t.Errorf("clients were told about %v, want s1 and s2", told)
	}

	if err := r.d.SetPlanPrice(planAcctA, nil); err != nil {
		t.Fatal(err)
	}
	if u := r.usage("s1"); u == nil || u.CostUSD != nil {
		t.Errorf("plan usage without a price = %+v, want a share and no cost", u)
	}
}

// A session that is gone when its rise arrives keeps its part in the cost log.
func TestDetector_WritesTheShareOfAnEndedSession(t *testing.T) {
	r := newPlanDetectorRig(t)
	r.add("s1")
	r.add("ended")
	r.pass("s1", 0, 10)
	r.pass("ended", 0, 10)
	price := 100.0
	if err := r.d.SetPlanPrice(planAcctA, &price); err != nil {
		t.Fatal(err)
	}
	r.pass("ended", 3, 10)
	if err := r.repo.Delete("ended"); err != nil {
		t.Fatal(err)
	}
	r.pass("s1", 1, 14)
	r.expectCost("s1", 1)
	if got := r.planTotal(); math.Abs(got-4) > 1e-9 {
		t.Errorf("plan total = %v, want 4 with the ended session's 3", got)
	}
	if s, _ := r.repo.Load("ended"); s != nil {
		t.Error("the share brought the ended session back")
	}
}

// A session's very first pass already carries its plan usage.
func TestDetector_NewSessionGetsPlanUsage(t *testing.T) {
	r := newPlanDetectorRig(t)
	r.add("s1")
	r.pass("s1", 0, 10)
	r.metrics.set(r.path("new"), 0, nil)
	state := &session.SessionState{
		SessionID: "new", Adapter: "claude-code", State: session.StateReady, ProjectName: "proj",
		AccountBinding: &session.AccountBinding{Decided: true, Ref: planAcctA.Ref},
	}
	if !r.d.finalizeNewSession(agent.Identity{Name: "claude-code"}, agent.Event{SessionID: "new"}, state, false) {
		t.Fatal("the new session was not stored")
	}
	if u := r.usage("new"); u.Account() != planAcctA {
		t.Errorf("plan usage of a new session = %+v, want one of acct-a", u)
	}
}

func TestAccountBinder_PlanAccountOf(t *testing.T) {
	g := newBinderRig(90)
	g.now = 200
	bound := &session.AccountBinding{Decided: true, Ref: "acct-a"}
	quota := func(provider string) *session.SessionMetrics {
		return &session.SessionMetrics{RateLimit: &session.RateLimitSnapshot{Provider: provider}}
	}
	override := &session.RouteObservation{Status: session.RouteObserved}
	for name, tc := range map[string]struct {
		state session.SessionState
		want  string
	}{
		"own quota":                     {session.SessionState{Adapter: "claude-code", AccountBinding: bound, Metrics: quota(session.ProviderAnthropic)}, "acct-a"},
		"own quota behind an override":  {session.SessionState{Adapter: "claude-code", AccountBinding: bound, Metrics: quota(session.ProviderAnthropic), Route: override}, "acct-a"},
		"no quota of its own":           {session.SessionState{Adapter: "claude-code", AccountBinding: bound}, "acct-a"},
		"no quota, other endpoint":      {session.SessionState{Adapter: "claude-code", AccountBinding: bound, Route: override}, ""},
		"quota of another provider":     {session.SessionState{Adapter: "claude-code", AccountBinding: bound, Metrics: quota(session.ProviderZai)}, ""},
		"not bound":                     {session.SessionState{Adapter: "claude-code"}, ""},
		"bound without a confirmed ref": {session.SessionState{Adapter: "claude-code", AccountBinding: &session.AccountBinding{Decided: true}}, ""},
		"login changed":                 {session.SessionState{Adapter: "claude-code", AccountBinding: &session.AccountBinding{Decided: true, Ref: "acct-a", ClearedAt: 150}}, ""},
		"adapter without a reader":      {session.SessionState{Adapter: "aider", AccountBinding: bound}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got := g.b.PlanAccountOf(&tc.state)
			if got.IsZero() != (tc.want == "") || (tc.want != "" && got.Ref != tc.want) {
				t.Errorf("PlanAccountOf = %+v, want ref %q", got, tc.want)
			}
		})
	}
	var none *AccountBinder
	if got := none.PlanAccountOf(&session.SessionState{AccountBinding: bound}); !got.IsZero() {
		t.Errorf("nil binder gave %+v", got)
	}
}
