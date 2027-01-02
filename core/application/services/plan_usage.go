package services

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"irrlicht/core/domain/session"
	"irrlicht/core/ports/outbound"
)

// planRiseGrace is how long a rise waits for a session that added cost: an
// agent may report its quota before it writes the turn to its transcript.
// After that the rise counts as use outside Irrlicht.
const planRiseGrace = 2 * time.Minute

// planClockSkew is how far ahead of the clock a reading may be sampled. One
// from a wrong clock would otherwise be its account's newest for good.
const planClockSkew = 5 * time.Minute

// ErrUnknownPlanAccount is SetPrice's answer for an account the tracker has
// never had a reading of.
var ErrUnknownPlanAccount = errors.New("unknown account")

// PlanUsageTracker splits the quota rises of each subscription account among
// the sessions that caused them, and holds the plans' prices (issue #2369).
// session.PlanWindow has the rule for a rise, session.SplitPlanShare the one
// for the split.
//
// The weights and the rises that wait are in memory only. A restart loses what
// was open then, as a rule no more than the one step up to the next reading.
type PlanUsageTracker struct {
	store outbound.PlanStore
	log   outbound.Logger
	now   func() time.Time
	// onCost takes the cost each session adds on an account (#2374).
	onCost CostRecorder

	mu       sync.Mutex
	loadErr  error // set when the stored plans could not be read
	accounts map[session.PlanAccount]*planAccount
	// sessions keeps its entries when a session ends: one that is continued
	// later goes on from its share and from the cost already counted.
	sessions map[string]*planSession
}

type planAccount struct {
	product string
	prices  session.PlanPrices
	window  session.PlanWindow
	// costs is the API token cost each session added since the last split.
	costs map[string]float64
	// rises are the shares no session has been found for yet, oldest first.
	rises []planRise
}

// planRise is one rise of a window: a share of a month here, points of the window
// in AccountUsageTracker.
type planRise struct {
	share float64
	at    time.Time
}

// recentRises drops the rises that have waited for a session for too long.
func recentRises(rises []planRise, now time.Time) []planRise {
	return slices.DeleteFunc(rises, func(r planRise) bool { return now.Sub(r.at) > planRiseGrace })
}

// splitRises divides rises among the sessions in costs.
func splitRises(rises []planRise, costs map[string]float64) map[string]float64 {
	var share float64
	for _, r := range rises {
		share += r.share
	}
	return session.SplitPlanShare(share, costs)
}

type planSession struct {
	cost float64 // API token cost at the last pass that had one
	// usage names no account until the session's own has had a reading. Until
	// then its UncoveredUSD is the session's whole cost.
	usage session.PlanUsage
}

// PlanAward is a share that went to a session other than the one observed.
type PlanAward struct {
	SessionID string
	Usage     session.PlanUsage
}

// PlanPriceInfo is one account as GET /api/v1/plan-prices lists it.
type PlanPriceInfo struct {
	session.PlanAccount
	Product    string   `json:"product,omitempty"`
	MonthlyUSD *float64 `json:"monthly_usd,omitempty"`
}

// NewPlanUsageTracker loads the stored plans. now may be nil.
func NewPlanUsageTracker(store outbound.PlanStore, log outbound.Logger, now func() time.Time) *PlanUsageTracker {
	if now == nil {
		now = time.Now
	}
	t := &PlanUsageTracker{
		store: store, log: log, now: now,
		accounts: map[session.PlanAccount]*planAccount{},
		sessions: map[string]*planSession{},
	}
	plans, err := store.Load()
	if err != nil {
		t.loadErr = fmt.Errorf("stored plans not readable: %w", err)
		log.LogError("plan-usage", "", t.loadErr.Error())
	}
	for _, p := range plans {
		t.accounts[p.PlanAccount] = &planAccount{
			product: p.Product, prices: p.Prices, window: p.Window, costs: map[string]float64{},
		}
	}
	return t
}

// CostRecorder takes usd of API token cost that a session has just added on
// account.
type CostRecorder func(state *session.SessionState, account session.PlanAccount, usd float64)

// SetCostRecorder wires what else needs the cost each session adds on an account
// (#2374). r runs under the tracker's lock and must not call it back. nil (the
// default) is none. Call before the first Observe.
func (t *PlanUsageTracker) SetCostRecorder(r CostRecorder) { t.onCost = r }

// Seed takes the stored sessions as starting points, so that what a session
// adds while the daemon is down still counts as added.
func (t *PlanUsageTracker) Seed(states []*session.SessionState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, state := range states {
		t.session(state)
	}
}

// session returns the entry of state. A session seen for the first time
// starts from the cost and the share it has now.
func (t *PlanUsageTracker) session(state *session.SessionState) *planSession {
	s := t.sessions[state.SessionID]
	if s == nil {
		s = &planSession{cost: apiCostOf(state)}
		if state.PlanUsage != nil {
			s.usage = *state.PlanUsage
		} else {
			s.usage.UncoveredUSD = s.cost
		}
		t.sessions[state.SessionID] = s
	}
	return s
}

// Knows reports whether the tracker has seen the session.
func (t *PlanUsageTracker) Knows(sessionID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sessions[sessionID] != nil
}

// BeginNew enters a session seen for the first time when it began, at the Unix
// time began, no earlier than its account's last counted reading: all the cost
// it already has was added since. Both times are whole seconds, and within one
// a session can hardly have cost anything. It reports false for any other
// session, which Observe starts from its current cost.
func (t *PlanUsageTracker) BeginNew(sessionID string, account session.PlanAccount, began int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.accounts[account]
	if a == nil || a.window.Minutes == 0 || began < a.window.SampledAt {
		return false
	}
	t.sessions[sessionID] = &planSession{}
	return true
}

func apiCostOf(state *session.SessionState) float64 {
	if state.Metrics == nil {
		return 0
	}
	return state.Metrics.EstimatedCostUSD
}

// Observe takes in the cost and the quota reading state has after a pass, and
// sets state.PlanUsage. account is the subscription the session runs on, zero
// for none: a session that loses its account keeps the share it has, and costs
// its API token price from there. The awards are the shares that went to other
// sessions; the caller stores them.
func (t *PlanUsageTracker) Observe(state *session.SessionState, account session.PlanAccount) []PlanAward {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	s := t.session(state)
	added := 0.0
	if cost := apiCostOf(state); cost > 0 {
		added, s.cost = cost-s.cost, cost
	}

	if account.IsZero() {
		if a := t.accounts[s.usage.Account()]; a != nil {
			added += a.costs[state.SessionID] // no share will come for it
			delete(a.costs, state.SessionID)
		}
		s.addUncovered(added)
		if s.usage.MonthShare == 0 {
			// It never used the plan, such as one that an API key pays for.
			s.usage = session.PlanUsage{UncoveredUSD: s.usage.UncoveredUSD}
		}
		state.PlanUsage = t.priced(s.usage)
		return nil
	}
	if t.onCost != nil && added > 0 {
		t.onCost(state, account, added)
	}
	a := t.accounts[account]
	if a == nil {
		a = &planAccount{costs: map[string]float64{}}
		t.accounts[account] = a
	}
	a.rises = recentRises(a.rises, now)
	if a.window.Minutes == 0 {
		// Until the first reading, this one included, there is nothing to take
		// a share of.
		s.addUncovered(added)
	} else if added > 0 {
		a.costs[state.SessionID] += added
	}
	t.takeReading(a, account, state, now)
	if a.window.Minutes == 0 {
		state.PlanUsage = nil
		return nil
	}

	day := session.PlanDay(now.Unix())
	var awards []PlanAward
	for id, share := range a.split() {
		to := t.sessions[id]
		to.usage = to.usageOn(account).Add(day, share)
		if id != state.SessionID {
			awards = append(awards, PlanAward{SessionID: id, Usage: to.usage.Priced(a.prices)})
		}
	}
	slices.SortFunc(awards, func(x, y PlanAward) int { return strings.Compare(x.SessionID, y.SessionID) })

	s.usage = s.usageOn(account)
	state.PlanUsage = t.priced(s.usage)
	return awards
}

// usageOn is the session's usage of account so far.
func (s *planSession) usageOn(account session.PlanAccount) session.PlanUsage {
	if s.usage.Account() == account {
		return s.usage
	}
	return session.PlanUsage{PlanAccount: account, UncoveredUSD: s.usage.UncoveredUSD}
}

// addUncovered counts API token cost that no share will stand for. usd is
// negative after the session's cost fell.
func (s *planSession) addUncovered(usd float64) {
	s.usage.UncoveredUSD = max(0, s.usage.UncoveredUSD+usd)
}

// priced is usage at the prices known now, nil while it names no account. The
// caller holds t.mu.
func (t *PlanUsageTracker) priced(usage session.PlanUsage) *session.PlanUsage {
	if usage.Account().IsZero() {
		return nil
	}
	var prices session.PlanPrices
	if a := t.accounts[usage.Account()]; a != nil {
		prices = a.prices
	}
	usage = usage.Priced(prices)
	return &usage
}

// takeReading folds the quota reading on state into a, when it is one of
// account and its times can be right.
func (t *PlanUsageTracker) takeReading(a *planAccount, account session.PlanAccount, state *session.SessionState, now time.Time) {
	if state.Metrics == nil || state.Metrics.RateLimit == nil {
		return
	}
	rl := state.Metrics.RateLimit
	reading, ok := session.PlanWindowOf(rl)
	if !ok || rl.ConfirmedAccount() != account {
		return
	}
	if reading.SampledAt > now.Add(planClockSkew).Unix() || session.ResetTooFarAhead(reading.ResetsAt, now) {
		return
	}
	window, rise := a.window.Advance(reading)
	product := cmp.Or(rl.Product, rl.PlanType, a.product)
	if window == a.window && product == a.product {
		return
	}
	a.window, a.product = window, product
	if rise > 0 {
		a.rises = append(a.rises, planRise{share: rise, at: now})
	}
	if err := t.save(); err != nil {
		t.log.LogError("plan-usage", state.SessionID, err.Error())
	}
}

// split hands out the waiting rises, or nothing while no session has added
// cost.
func (a *planAccount) split() map[string]float64 {
	if len(a.rises) == 0 || len(a.costs) == 0 {
		return nil
	}
	parts := splitRises(a.rises, a.costs)
	a.rises = nil
	clear(a.costs)
	return parts
}

// save stores the plans. The caller holds t.mu. Plans that could not be read
// are never overwritten.
func (t *PlanUsageTracker) save() error {
	if t.loadErr != nil {
		return t.loadErr
	}
	plans := make([]session.Plan, 0, len(t.accounts))
	for _, account := range t.sortedAccounts() {
		a := t.accounts[account]
		plans = append(plans, session.Plan{PlanAccount: account, Product: a.product, Prices: a.prices, Window: a.window})
	}
	return t.store.Save(plans)
}

// sortedAccounts returns the accounts with a reading, by provider and ref.
// The caller holds t.mu.
func (t *PlanUsageTracker) sortedAccounts() []session.PlanAccount {
	var out []session.PlanAccount
	for account, a := range t.accounts {
		if a.window.Minutes > 0 {
			out = append(out, account)
		}
	}
	slices.SortFunc(out, func(x, y session.PlanAccount) int { return strings.Compare(x.Key(), y.Key()) })
	return out
}

// Prices lists the known accounts with their current price.
func (t *PlanUsageTracker) Prices() []PlanPriceInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []PlanPriceInfo{}
	for _, account := range t.sortedAccounts() {
		info := PlanPriceInfo{PlanAccount: account, Product: t.accounts[account].product}
		if usd, ok := t.accounts[account].prices.Current(); ok {
			info.MonthlyUSD = &usd
		}
		out = append(out, info)
	}
	return out
}

// SetPrice sets the account's monthly price from today on. With usd nil it
// removes all the account's prices, those of earlier days too, so the next
// price entered holds for every day. usd must be a session.ValidPlanPrice.
func (t *PlanUsageTracker) SetPrice(account session.PlanAccount, usd *float64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	a := t.accounts[account]
	if a == nil || a.window.Minutes == 0 {
		return ErrUnknownPlanAccount
	}
	before := a.prices
	if current, ok := before.Current(); usd == nil {
		a.prices = nil
	} else if !ok || current != *usd {
		a.prices = before.Set(session.PlanDay(t.now().Unix()), *usd)
	}
	if err := t.save(); err != nil {
		a.prices = before
		return err
	}
	return nil
}

// Price returns usage at the prices known now.
func (t *PlanUsageTracker) Price(usage session.PlanUsage) session.PlanUsage {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.priced(usage); p != nil {
		return *p
	}
	return usage
}

// Pricer returns the prices for a cost query, nil while there are none.
func (t *PlanUsageTracker) Pricer() outbound.PlanPricer {
	t.mu.Lock()
	defer t.mu.Unlock()
	byKey := map[string]session.PlanPrices{}
	for account, a := range t.accounts {
		if len(a.prices) > 0 {
			byKey[account.Key()] = a.prices
		}
	}
	if len(byKey) == 0 {
		return nil
	}
	return func(account string, at int64) (float64, bool) { return byKey[account].At(at) }
}
