package services

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"irrlicht/core/adapters/outbound/filesystem"
	"irrlicht/core/domain/session"
)

// usageRig drives an AccountUsageTracker through a PlanUsageTracker, as the
// daemon does, over a real store and on a clock of its own.
type usageRig struct {
	t      *testing.T
	dir    string
	now    time.Time
	plans  *memPlanStore
	plan   *PlanUsageTracker
	tr     *AccountUsageTracker
	log    *gateLogger
	states map[string]*session.SessionState
}

func newUsageRig(t *testing.T) *usageRig {
	r := &usageRig{t: t, dir: t.TempDir(), now: time.Unix(1_800_000_000, 0), plans: &memPlanStore{}, states: map[string]*session.SessionState{}}
	r.restart()
	return r
}

// restart is a new daemon over what is stored.
func (r *usageRig) restart() {
	clock := func() time.Time { return r.now }
	r.log = &gateLogger{}
	r.tr = NewAccountUsageTracker(filesystem.NewAccountUsageStore(r.dir), r.log, clock)
	r.plan = NewPlanUsageTracker(r.plans, r.log, clock)
	r.plan.SetCostRecorder(r.tr.ObserveCost)
	r.plan.Seed(slices.Collect(maps.Values(r.states)))
}

// limits is a reading of account sampled now: window length in minutes to used
// percent, each ending at resets[length].
func (r *usageRig) limits(account session.PlanAccount, used map[int]float64, resets map[int]time.Time) *session.RateLimitSnapshot {
	s := &session.RateLimitSnapshot{
		Provider: account.Provider, ConfirmedAccountRef: account.Ref, PlanType: "pro", ObservationSource: "hook",
		AttributionQuality: session.AttributionQualityConfirmed, SampledAt: r.now.Unix(),
	}
	for _, minutes := range slices.Sorted(maps.Keys(used)) {
		w := session.RateLimitWindow{WindowMinutes: minutes, UsedPercent: used[minutes]}
		if at, ok := resets[minutes]; ok {
			w.ResetsAt = at.Unix()
		}
		s.Windows = append(s.Windows, w)
	}
	return s
}

// pass is one pass of session id, whose API token cost is now cost. reading is
// the quota it carries, nil for none.
func (r *usageRig) pass(id, parent string, account session.PlanAccount, cost float64, reading *session.RateLimitSnapshot) {
	s := r.states[id]
	if s == nil {
		s = &session.SessionState{SessionID: id, ParentSessionID: parent}
		r.states[id] = s
	}
	s.Metrics = &session.SessionMetrics{EstimatedCostUSD: cost, RateLimit: reading}
	r.plan.Observe(s, account)
	if reading != nil {
		r.tr.ObserveReading(reading)
	}
}

func (r *usageRig) wait(d time.Duration) { r.now = r.now.Add(d) }

// window returns the one window of account with this length.
func (r *usageRig) window(account session.PlanAccount, minutes int) session.UsedWindow {
	r.t.Helper()
	for _, u := range r.tr.Accounts() {
		if u.Account() != account || u.Scope != "" {
			continue
		}
		for _, w := range u.Windows {
			if w.Minutes == minutes {
				return w
			}
		}
	}
	r.t.Fatalf("no window of %d minutes for %+v in %+v", minutes, account, r.tr.Accounts())
	return session.UsedWindow{}
}

// expect checks the used percent, the unattributed points and each session's.
func (r *usageRig) expect(w session.UsedWindow, used, unattributed float64, want map[string]float64) {
	r.t.Helper()
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
	if !near(w.UsedPercent, used) || !near(w.Unattributed(), unattributed) {
		r.t.Errorf("used %v%%, unattributed %v; want %v and %v", w.UsedPercent, w.Unattributed(), used, unattributed)
	}
	if len(w.Sessions) != len(want) {
		r.t.Errorf("sessions = %v, want %v", w.Sessions, want)
	}
	for id, points := range want {
		if !near(w.Sessions[id].Points, points) {
			r.t.Errorf("points of %s = %v, want %v", id, w.Sessions[id].Points, points)
		}
	}
}

func TestAccountUsage_SessionsShareEachWindowByCost(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{300: r.now.Add(4 * time.Hour), 10080: r.now.Add(5 * 24 * time.Hour)}
	r.pass("s1", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 10, 10080: 50}, resets))
	r.pass("s2", "", planAcctA, 0, nil)
	r.wait(time.Minute)
	r.pass("s1", "", planAcctA, 3, nil)
	r.pass("s2", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{300: 18, 10080: 50}, resets))
	// Only the short window rose. The long one still has all the cost to share.
	r.expect(r.window(planAcctA, 300), 18, 10, map[string]float64{"s1": 6, "s2": 2})
	r.expect(r.window(planAcctA, 10080), 50, 50, nil)
	r.wait(time.Minute)
	r.pass("s1a", "s1", planAcctA, 0, nil)
	r.pass("s1a", "s1", planAcctA, 4, r.limits(planAcctA, map[int]float64{300: 20, 10080: 52}, resets))
	r.expect(r.window(planAcctA, 300), 20, 10, map[string]float64{"s1": 6, "s2": 2, "s1a": 2})
	r.expect(r.window(planAcctA, 10080), 52, 50, map[string]float64{"s1": 0.75, "s2": 0.25, "s1a": 1})
	if got := r.window(planAcctA, 300).Sessions["s1a"].ParentID; got != "s1" {
		t.Errorf("parent of the subagent = %q, want s1", got)
	}
}

func TestAccountUsage_ARiseWaitsForItsSession(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{300: r.now.Add(4 * time.Hour)}
	r.pass("s1", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{300: 10}, resets))
	r.wait(time.Second)
	// The quota is there before the turn that used it.
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 13}, resets))
	r.expect(r.window(planAcctA, 300), 13, 13, nil)
	r.wait(planRiseGrace)
	r.pass("s1", "", planAcctA, 2, nil)
	r.expect(r.window(planAcctA, 300), 13, 10, map[string]float64{"s1": 3})

	// Another device's use: nobody here comes for it in time.
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 20}, resets))
	r.wait(planRiseGrace + time.Second)
	r.pass("s1", "", planAcctA, 3, nil)
	r.expect(r.window(planAcctA, 300), 20, 17, map[string]float64{"s1": 3})
}

// A new window starts at 0, without the sessions of the one before and without
// the cost they added in its time.
func TestAccountUsage_ANewWindowStartsAtZero(t *testing.T) {
	r := newUsageRig(t)
	first := map[int]time.Time{300: r.now.Add(time.Hour)}
	r.pass("old", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 60}, first))
	r.pass("new", "", planAcctA, 0, nil)
	r.wait(10 * time.Minute)
	r.pass("old", "", planAcctA, 5, r.limits(planAcctA, map[int]float64{300: 70}, first))
	r.wait(10 * time.Minute)
	r.pass("old", "", planAcctA, 9, nil) // no reading shows it before the window ends

	r.wait(50 * time.Minute) // ten minutes into the next window
	next := map[int]time.Time{300: first[300].Add(5 * time.Hour)}
	r.pass("new", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{300: 4}, next))
	w := r.window(planAcctA, 300)
	r.expect(w, 4, 0, map[string]float64{"new": 4})
	if w.SharedSince != first[300].Unix() {
		t.Errorf("shared since %d, want the window's start %d", w.SharedSince, first[300].Unix())
	}
}

// A seven-day window can end days early. Its last reading is then the start of
// what the next one shares out.
func TestAccountUsage_AWindowThatEndsEarly(t *testing.T) {
	r := newUsageRig(t)
	first := map[int]time.Time{10080: r.now.Add(4 * 24 * time.Hour)}
	r.pass("s1", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{10080: 60}, first))
	r.pass("s1", "", planAcctA, 7, nil)
	r.wait(time.Hour)
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{10080: 60}, first))
	r.wait(time.Hour)
	r.pass("s2", "", planAcctA, 0, nil)
	r.pass("s2", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{10080: 2}, map[int]time.Time{10080: r.now.Add(7 * 24 * time.Hour)}))
	r.expect(r.window(planAcctA, 10080), 2, 0, map[string]float64{"s2": 2})
}

func TestAccountUsage_IdleSessionsChangeNothing(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{300: r.now.Add(4 * time.Hour)}
	r.pass("s1", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 40}, resets))
	before := r.window(planAcctA, 300)
	r.wait(time.Minute)
	for name, reading := range map[string]*session.RateLimitSnapshot{
		"a lower value of the same window": r.limits(planAcctA, map[int]float64{300: 30}, resets),
		"the window before":                r.limits(planAcctA, map[int]float64{300: 90}, map[int]time.Time{300: r.now.Add(30 * time.Minute)}),
		"a window that is over":            r.limits(planAcctA, map[int]float64{300: 90}, map[int]time.Time{300: r.now.Add(-time.Minute)}),
		"a reset in a thousand years":      r.limits(planAcctA, map[int]float64{300: 90}, map[int]time.Time{300: r.now.AddDate(1000, 0, 0)}),
	} {
		r.tr.ObserveReading(reading)
		if got := r.window(planAcctA, 300); got.PlanWindow != before.PlanWindow || got.ConfirmedAt != before.ConfirmedAt {
			t.Errorf("%s: window = %+v, want %+v", name, got, before)
		}
	}
	ahead := r.limits(planAcctA, map[int]float64{300: 90}, resets)
	ahead.SampledAt = r.now.Add(time.Hour).Unix()
	failed := r.limits(planAcctA, map[int]float64{300: 90}, resets)
	failed.RetrievalFailure = "network"
	for _, reading := range []*session.RateLimitSnapshot{ahead, failed, nil} {
		r.tr.ObserveReading(reading)
	}
	if got := r.window(planAcctA, 300); got.ConfirmedAt != before.ConfirmedAt || got.UsedPercent != 40 {
		t.Errorf("a wrong clock or a failed poll changed the window to %+v", got)
	}
}

// An unchanged value is a fresh one: the account stands at 100%, and that is
// known from just now.
func TestAccountUsage_AnUnchangedValueRenewsTheAge(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{300: r.now.Add(4 * time.Hour)}
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 100}, resets))
	r.wait(50 * time.Minute)
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 100}, map[int]time.Time{300: resets[300].Add(3 * time.Second)}))
	if got := r.window(planAcctA, 300).ConfirmedAt; got != r.now.Unix() {
		t.Errorf("confirmed at %d, want now, %d", got, r.now.Unix())
	}
	r.restart()
	if got := r.window(planAcctA, 300).ConfirmedAt; got != r.now.Unix() {
		t.Errorf("after a restart confirmed at %d, want %d", got, r.now.Unix())
	}
}

func TestAccountUsage_ARestartKeepsThePoints(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{300: r.now.Add(4 * time.Hour)}
	r.pass("s1", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{300: 10}, resets))
	r.wait(time.Minute)
	r.pass("s1", "", planAcctA, 2, r.limits(planAcctA, map[int]float64{300: 15}, resets))
	r.restart()
	r.expect(r.window(planAcctA, 300), 15, 10, map[string]float64{"s1": 5})
	// It goes on from there, with the cost the session has added meanwhile.
	r.wait(time.Minute)
	r.pass("s1", "", planAcctA, 3, r.limits(planAcctA, map[int]float64{300: 16}, resets))
	r.expect(r.window(planAcctA, 300), 16, 10, map[string]float64{"s1": 6})
}

// Whatever comes in whatever order, the sessions never have more points than the
// window has percent, so the unattributed part is never a negative number.
func TestAccountUsage_PointsNeverExceedTheWindow(t *testing.T) {
	idle := 0
	for seed := range uint64(200) {
		rnd := rand.New(rand.NewPCG(seed, 2374))
		r := newUsageRig(t)
		end := r.now.Add(3 * time.Hour)
		cost, given := map[string]float64{}, 0
		for range 120 {
			r.wait(time.Duration(rnd.IntN(200)) * time.Second)
			if r.now.After(end) {
				end = end.Add(5 * time.Hour)
			}
			id := fmt.Sprintf("s%d", rnd.IntN(4))
			cost[id] += float64(rnd.IntN(3))
			var reading *session.RateLimitSnapshot
			if rnd.IntN(2) == 0 {
				resets := map[int]time.Time{300: end.Add(time.Duration(rnd.IntN(200)) * time.Second)}
				if rnd.IntN(8) == 0 {
					resets = nil
				}
				reading = r.limits(planAcctA, map[int]float64{300: float64(rnd.IntN(101))}, resets)
				reading.SampledAt -= int64(rnd.IntN(120))
			}
			r.pass(id, "", planAcctA, cost[id], reading)
			if rnd.IntN(20) == 0 {
				r.restart()
			}
			for _, u := range r.tr.Accounts() {
				sum := 0.0
				for id, s := range u.Windows[0].Sessions {
					if s.Points < 0 {
						t.Fatalf("seed %d: %s has %v points", seed, id, s.Points)
					}
					sum += s.Points
					given++
				}
				if sum > u.Windows[0].UsedPercent+1e-6 {
					t.Fatalf("seed %d: the sessions have %v points of a window at %v%%", seed, sum, u.Windows[0].UsedPercent)
				}
			}
		}
		if given == 0 {
			idle++ // a first reading near 100 leaves nothing to rise
		}
	}
	if idle > 10 {
		t.Fatalf("vacuity: %d of 200 seeds gave no session any point", idle)
	}
}

func TestAccountUsage_SeparateLimitsHaveTheirOwnSessions(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{10080: r.now.Add(4 * 24 * time.Hour)}
	scoped := func(used float64) *session.RateLimitSnapshot {
		s := r.limits(planAcctB, map[int]float64{10080: used}, resets)
		s.QuotaScope, s.QuotaID = session.QuotaScopeLimit, "special"
		return s
	}
	r.pass("s1", "", planAcctB, 0, r.limits(planAcctB, map[int]float64{10080: 30}, resets))
	r.pass("s2", "", planAcctB, 0, scoped(5))
	r.wait(time.Minute)
	r.pass("s2", "", planAcctB, 2, scoped(9))
	r.pass("s1", "", planAcctB, 1, r.limits(planAcctB, map[int]float64{10080: 31}, resets))
	r.expect(r.window(planAcctB, 10080), 31, 30, map[string]float64{"s1": 1})
	for _, u := range r.tr.Accounts() {
		if u.Scope == session.QuotaScopeLimit {
			r.expect(u.Windows[0], 9, 5, map[string]float64{"s2": 4})
			return
		}
	}
	t.Error("the separate limit is not listed")
}

func TestAccountUsage_WindowsThatComeAndGo(t *testing.T) {
	r := newUsageRig(t)
	resets := map[int]time.Time{300: r.now.Add(time.Hour), 10080: r.now.Add(4 * 24 * time.Hour)}
	old := r.limits(planAcctB, map[int]float64{300: 30, 10080: 30}, resets)
	lengths := func() string {
		var out []string
		for _, w := range r.tr.Accounts()[0].Windows {
			out = append(out, fmt.Sprint(w.Minutes))
		}
		return strings.Join(out, " ")
	}
	r.tr.ObserveReading(old)
	r.wait(30 * time.Minute)
	r.tr.ObserveReading(r.limits(planAcctB, map[int]float64{10079: 31}, map[int]time.Time{10079: resets[10080]}))
	if got := lengths(); got != "300 10079" {
		t.Errorf("windows = %s, want both: the short one still runs", got)
	}
	r.wait(time.Hour)
	r.tr.ObserveReading(r.limits(planAcctB, map[int]float64{10080: 32}, resets))
	if got := lengths(); got != "10080" {
		t.Errorf("windows = %s, want only the one the newest reading has", got)
	}
	r.tr.ObserveReading(old) // an old session file
	if got := lengths(); got != "10080" {
		t.Errorf("windows = %s: an old reading brought a limit back", got)
	}
}

// Without a reset time nothing tells one window from the next, so the newest
// value holds, also when it is lower.
func TestAccountUsage_WithoutAResetTheNewestReadingHolds(t *testing.T) {
	r := newUsageRig(t)
	r.pass("s1", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 80}, nil))
	r.wait(time.Minute)
	r.pass("s1", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{300: 3}, nil))
	r.expect(r.window(planAcctA, 300), 3, 3, nil)
}

func TestAccountUsage_ForgetsAnAccountWithoutReadings(t *testing.T) {
	r := newUsageRig(t)
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 80}, map[int]time.Time{300: r.now.Add(time.Hour)}))
	r.wait(accountUsageRetention)
	if n := len(r.tr.Accounts()); n != 1 {
		t.Errorf("%d accounts after the retention time, want 1", n)
	}
	r.wait(time.Second)
	r.restart()
	if n := len(r.tr.Accounts()); n != 0 {
		t.Errorf("%d accounts a second later, want none", n)
	}
}

// Costs without readings must not pile up.
func TestAccountUsage_DropsCostOlderThanTheWindow(t *testing.T) {
	r := newUsageRig(t)
	r.pass("s1", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 10}, map[int]time.Time{300: r.now.Add(time.Hour)}))
	for i := range 2000 {
		r.wait(time.Minute)
		r.pass("s1", "", planAcctA, float64(i+1), nil)
	}
	for _, a := range r.tr.subjects {
		if n := len(a.windows[0].costs); n > 302 {
			t.Errorf("%d costs kept for a window of 300 minutes", n)
		}
	}
}

type brokenUsageStore struct{ saves int }

func (*brokenUsageStore) Load() ([]session.SubscriptionUsage, error) {
	return nil, errors.New("not readable")
}
func (s *brokenUsageStore) Save([]session.SubscriptionUsage) error { s.saves++; return nil }

func TestAccountUsage_NeverOverwritesWhatItCouldNotRead(t *testing.T) {
	r := newUsageRig(t)
	store, log := &brokenUsageStore{}, &gateLogger{}
	tr := NewAccountUsageTracker(store, log, func() time.Time { return r.now })
	tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 10}, map[int]time.Time{300: r.now.Add(time.Hour)}))
	if store.saves != 0 {
		t.Errorf("%d saves over a file that could not be read", store.saves)
	}
	if n := len(tr.Accounts()); n != 1 {
		t.Errorf("%d accounts, want the one read since", n)
	}
}

// Irrlicht often cannot tell which login a polled quota is of. Two of them must
// not overwrite each other: the full one would vanish behind the empty one.
func TestAccountUsage_UnconfirmedLoginsStayApart(t *testing.T) {
	type login struct {
		used   float64
		resets time.Duration
	}
	for _, tc := range []struct {
		name   string
		logins []login
	}{
		{"resets hours apart", []login{{95, 2 * time.Hour}, {5, 4 * time.Hour}}},
		{"resets within the hour", []login{{95, 2 * time.Hour}, {5, 2*time.Hour + 20*time.Minute}}},
		{"one of them unused", []login{{95, 2 * time.Hour}, {0, 4 * time.Hour}, {40, 3 * time.Hour}}},
	} {
		r := newUsageRig(t)
		start := r.now
		unconfirmed := session.PlanAccount{Provider: "zai"}
		for range 3 {
			for _, l := range tc.logins {
				r.wait(time.Minute)
				r.tr.ObserveReading(r.limits(unconfirmed, map[int]float64{300: l.used}, map[int]time.Time{300: start.Add(l.resets)}))
			}
			r.restart()
		}
		got := map[float64]bool{}
		for _, a := range session.BuildAccountsDocument(r.tr.Accounts(), r.now).Accounts {
			got[*a.Windows[0].UsedPercent] = true
		}
		if len(r.tr.Accounts()) != len(tc.logins) {
			t.Errorf("%s: %d logins listed, want %d", tc.name, len(r.tr.Accounts()), len(tc.logins))
		}
		for _, l := range tc.logins {
			if !got[l.used] {
				t.Errorf("%s: no login at %v%% in %v", tc.name, l.used, got)
			}
		}
	}
}

// One login stays one entry, whatever its windows do.
func TestAccountUsage_OneUnconfirmedLoginStaysOne(t *testing.T) {
	r := newUsageRig(t)
	unconfirmed := session.PlanAccount{Provider: "zai"}
	week := r.now.Add(6 * 24 * time.Hour)
	read := func(short, long float64, shortEnds time.Time) {
		r.tr.ObserveReading(r.limits(unconfirmed, map[int]float64{300: short, 10080: long}, map[int]time.Time{300: shortEnds, 10080: week}))
	}
	// An unused window begins anew with every reading.
	for range 3 {
		r.wait(20 * time.Minute)
		week = r.now.Add(7 * 24 * time.Hour)
		read(0, 0, r.now.Add(5*time.Hour))
	}
	first := r.now.Add(5 * time.Hour)
	read(10, 2, first)
	r.wait(time.Minute)
	read(8, 2, first.Add(4*time.Minute)) // an idle session, and the drift of one window's reset
	r.wait(time.Hour)
	read(1, 3, r.now.Add(5*time.Hour)) // the short window ended early
	r.wait(8 * 24 * time.Hour)
	week = r.now.Add(7 * 24 * time.Hour)
	read(4, 1, r.now.Add(5*time.Hour)) // both ended long ago
	if got := r.tr.Accounts(); len(got) != 1 {
		t.Errorf("%d logins listed, want 1: %+v", len(got), got)
	}
	// What an old session last saw is no login of its own.
	old := r.limits(unconfirmed, map[int]float64{300: 99}, map[int]time.Time{300: r.now.Add(-time.Hour)})
	old.SampledAt = r.now.Add(-2 * time.Hour).Unix()
	r.tr.ObserveReading(old)
	if got := r.tr.Accounts(); len(got) != 1 || got[0].Windows[0].UsedPercent == 99 {
		t.Errorf("after an old reading: %+v", got)
	}
}

// A reading without a reset time ends a window too: what the sessions did in it
// is not given out in the next one.
func TestAccountUsage_AReadingWithoutAResetEndsTheWindow(t *testing.T) {
	r := newUsageRig(t)
	first := map[int]time.Time{300: r.now.Add(time.Minute)}
	r.pass("old", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 10}, first))
	r.wait(30 * time.Second)
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 50}, first)) // no session yet
	r.wait(40 * time.Second)
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 0}, nil))
	next := map[int]time.Time{300: r.now.Add(5 * time.Hour)}
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 1}, next))
	r.pass("new", "", planAcctA, 0, nil)
	r.pass("new", "", planAcctA, 1, nil)
	r.expect(r.window(planAcctA, 300), 1, 1, nil)
}

func TestAccountUsage_CostFromBeforeAReadingWithoutAReset(t *testing.T) {
	r := newUsageRig(t)
	r.pass("old", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 10}, map[int]time.Time{300: r.now.Add(3 * time.Minute)}))
	r.pass("old", "", planAcctA, 9, nil)
	r.wait(5 * time.Minute)
	r.tr.ObserveReading(r.limits(planAcctA, map[int]float64{300: 0}, nil))
	r.wait(5 * time.Minute)
	next := map[int]time.Time{300: r.now.Add(5 * time.Hour)}
	r.pass("new", "", planAcctA, 0, r.limits(planAcctA, map[int]float64{300: 1}, next))
	r.wait(time.Minute)
	r.pass("new", "", planAcctA, 1, r.limits(planAcctA, map[int]float64{300: 11}, next))
	r.expect(r.window(planAcctA, 300), 11, 1, map[string]float64{"new": 10})
}
