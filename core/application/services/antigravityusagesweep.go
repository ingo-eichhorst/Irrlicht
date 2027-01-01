// antigravityusagesweep.go is issue #2366's live trigger: it shows the Antigravity
// plan's windows on the agy sessions whose model draws on them, while the
// permission is granted, and takes them away from every other one.
package services

import (
	"context"
	"errors"
	"slices"
	"time"

	"irrlicht/core/adapters/outbound/antigravityusage"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// AntigravityUsageKey is the one key the Antigravity plan is polled under, so a
// daemon makes one run of agy however many sessions it watches. The account is
// "the login agy has": the answer names none.
func AntigravityUsageKey() AccountQuotaKey {
	return AccountQuotaKey{
		Provider: session.ProviderGoogle,
		Account:  "agy-login",
		Scope:    antigravityusage.DestinationKey,
	}
}

// AntigravityUsageSweeperDeps wires an AntigravityUsageSweeper. Granted is bound
// to the Antigravity plan-quota permission. Adapter is the Antigravity adapter's
// name and IsCLI its test for a transcript of the agy CLI, both passed in because
// this package must not import an inbound adapter.
type AntigravityUsageSweeperDeps struct {
	Sessions  sessionLister
	Writer    ProviderRateLimitWriter
	Poller    *AccountPoller
	Transport outbound.AccountQuotaTransport
	Granted   func() bool
	// Grants counts the grants so far. Turning the permission off and on is how a
	// user asks for a new try, so a failure after a new grant is logged anew.
	Grants   func() int64
	Adapter  string
	IsCLI    func(transcriptPath string) bool
	Log      outbound.Logger
	Interval time.Duration
}

// AntigravityUsageSweeper reconciles every live top-level Antigravity session with
// the permission, once per Interval. It is level-triggered like
// CopilotAccountSweeper: each tick writes the reading a session should show, or
// clears it, so a write that a transcript pass saved over returns on the next.
//
// Three facts decide which session shows a reading. The user's grant says that agy
// is logged in to the account that pays for its sessions. The session runs in an
// agy process, which a conversation of the desktop app never does (that one has no
// process of its own, and nothing says that it uses agy's login). And its model is
// one of a pool the answer has a limit for. A tick without such a session does not
// run agy.
//
// Nor does a tick on which none of them was in use lately: a limit changes when it
// is used, and an answer in Google's forum calls automated polling a risk
// (docs/providers/catalog.md). Only the first run after a grant or a start of the
// daemon needs no use (PollRequest.Idle).
type AntigravityUsageSweeper struct {
	deps AntigravityUsageSweeperDeps
	// used is every session of the last tick, nil before the first. Like the rest
	// it is touched only from the sweep goroutine.
	used map[string]sessionUse
	// failing is the kind of each pool's current failure streak and grants the
	// grant they belong to, listFailing marks a session-listing streak; each
	// streak is logged once. All are touched only from the sweep goroutine.
	failing     map[antigravityusage.Pool]failureKind
	grants      int64
	listFailing bool
}

// sessionUse is when the sweep saw a session's transcript grow. events is the
// session's EventCount then, which rises with each pass that found the transcript
// grown and with nothing else (finalizeActivityPass). UpdatedAt would not do: a
// start of the daemon renews it on an idle session (PIDManager.backfillRoute, while
// the endpoint permission is not granted).
type sessionUse struct {
	events int
	at     time.Time
}

// antigravityUseWindow is how long after its last growth a session counts as in use.
// It is longer than pollFreshWindow, so that agy runs at least once more after the
// last turn.
const antigravityUseWindow = 10 * time.Minute

// NewAntigravityUsageSweeper builds a sweeper; Run starts it.
func NewAntigravityUsageSweeper(deps AntigravityUsageSweeperDeps) *AntigravityUsageSweeper {
	return &AntigravityUsageSweeper{deps: deps, failing: map[antigravityusage.Pool]failureKind{}}
}

// AntigravitySweepStartedMessage is what Run logs, once, before its first tick.
// The daemon's startup smoke test reads it to know that the sweep really runs.
const AntigravitySweepStartedMessage = "started the plan sweep for agy sessions"

// Run sweeps once immediately, then every Interval, until ctx is done.
func (s *AntigravityUsageSweeper) Run(ctx context.Context) {
	s.deps.Log.LogInfo(logComponentAntigravityUsageSweep, "", AntigravitySweepStartedMessage)
	ticker := time.NewTicker(s.deps.Interval)
	defer ticker.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce runs one sweep tick synchronously. The last answer stays cached while no
// session needs it, so closing one conversation and opening the next does not run
// agy again within the poller's fresh window.
func (s *AntigravityUsageSweeper) RunOnce(ctx context.Context) {
	sessions, ok := s.list()
	if !ok {
		return
	}
	if !s.deps.Granted() {
		s.deps.Poller.Forget(AntigravityUsageKey())
	}
	s.noteUse(sessions)
	idle := !slices.ContainsFunc(sessions, func(st *session.SessionState) bool {
		return s.inUse(st) && s.poolOf(st) != antigravityusage.PoolNone
	})
	readings := map[antigravityusage.Pool]*session.RateLimitSnapshot{antigravityusage.PoolNone: nil}
	for _, st := range sessions {
		pool := s.poolOf(st)
		if _, asked := readings[pool]; !asked {
			readings[pool] = s.reading(ctx, pool, st.SessionID, idle)
		}
		// A daemon that stops during the run changes nothing.
		if ctx.Err() != nil {
			return
		}
		s.reconcile(st, pool, readings[pool])
	}
}

// noteUse compares each session's EventCount with the last tick's. A session that was
// not there then was just opened or begun, which is use. On the first tick nothing is:
// the daemon may have started long after the last turn.
func (s *AntigravityUsageSweeper) noteUse(sessions []*session.SessionState) {
	now, used := s.deps.Poller.now(), make(map[string]sessionUse, len(sessions))
	for _, st := range sessions {
		use, known := s.used[st.SessionID]
		if s.used != nil && (!known || use.events != st.EventCount) {
			use.at = now
		}
		use.events = st.EventCount
		used[st.SessionID] = use
	}
	s.used = used
}

func (s *AntigravityUsageSweeper) inUse(st *session.SessionState) bool {
	return s.deps.Poller.now().Sub(s.used[st.SessionID].at) < antigravityUseWindow
}

// list is every live top-level Antigravity session, of the CLI and of the desktop
// app. ok is false when the sessions could not be listed, which is logged once per
// streak.
func (s *AntigravityUsageSweeper) list() (sessions []*session.SessionState, ok bool) {
	all, err := s.deps.Sessions.ListAll()
	if err != nil {
		if !s.listFailing {
			s.listFailing = true
			s.deps.Log.LogError(logComponentAntigravityUsageSweep, "", "listing sessions: "+err.Error())
		}
		return nil, false
	}
	s.listFailing = false
	for _, st := range all {
		if st != nil && st.Adapter == s.deps.Adapter && st.ParentSessionID == "" {
			sessions = append(sessions, st)
		}
	}
	return sessions, true
}

// poolOf is the allowance st draws on, or PoolNone when it may show none: without
// the grant, for a conversation that is not open in an agy process, for one of the
// desktop app, and for a model that belongs to no pool. The desktop app's get no
// process today; the path is asked as well because a daemon before 0.6.13 could
// give one the process of an agy in the same folder (#2332), and a session stored
// then may still have it.
func (s *AntigravityUsageSweeper) poolOf(st *session.SessionState) antigravityusage.Pool {
	if !s.deps.Granted() || st.PID <= 0 || !s.deps.IsCLI(st.TranscriptPath) || st.Metrics == nil {
		return antigravityusage.PoolNone
	}
	return antigravityusage.PoolOf(st.Metrics.ModelName)
}

// reading is what the poller has now for pool, or nil. sessionID is the session it
// is asked for, carried for attribution only. idle is PollRequest.Idle.
func (s *AntigravityUsageSweeper) reading(ctx context.Context, pool antigravityusage.Pool, sessionID string, idle bool) *session.RateLimitSnapshot {
	snap, err := refreshPlan(ctx, s.deps.Poller, PollRequest{
		Key:            AntigravityUsageKey(),
		SessionID:      sessionID,
		Granted:        s.deps.Granted,
		Resolver:       antigravityusage.NoCredential{},
		Transport:      s.deps.Transport,
		DestinationKey: antigravityusage.DestinationKey,
		Idle:           idle,
	}, "the Antigravity plan usage", func(body []byte, fetchedAt time.Time) (session.RateLimitSnapshot, error) {
		return antigravityusage.BuildSnapshot(body, pool, fetchedAt)
	})
	s.logOutcome(pool, err)
	return snap
}

// reconcile shows snap, the reading of st's pool, on st, or with no snap clears the
// Google reading st carries, wherever that came from. A session that is not in use
// keeps a reading of its pool until there is a good one: a failed run was not about
// it. If a window resets meanwhile, the clients draw the reading as out of date.
func (s *AntigravityUsageSweeper) reconcile(st *session.SessionState, pool antigravityusage.Pool, snap *session.RateLimitSnapshot) {
	listed := listedProviderSnapshot(st, session.ProviderGoogle)
	if snap == nil && listed == nil {
		return
	}
	failed := snap == nil || snap.RetrievalFailure != ""
	if failed && pool != antigravityusage.PoolNone && listed != nil && listed.QuotaID == string(pool) && !s.inUse(st) {
		return
	}
	if snap != nil && listed != nil && sameRateLimitReading(listed, snap) {
		return
	}
	s.deps.Writer.SetProviderRateLimit(st.SessionID, session.ProviderGoogle, snap)
}

// logOutcome logs err once per pool and failure streak. A new grant starts a new
// streak. An answer without a window for the pool is told apart from no answer, so
// a failed run first does not hide that the plan names no limit for the model.
func (s *AntigravityUsageSweeper) logOutcome(pool antigravityusage.Pool, err error) {
	if n := s.deps.Grants(); n != s.grants {
		s.grants = n
		clear(s.failing)
	}
	kind := failureKind("")
	switch {
	case errors.Is(err, errResponseRefused):
		kind = failureRefused
	case err != nil:
		kind = failureUnavailable
	}
	if kind != "" && kind != s.failing[pool] {
		s.deps.Log.LogInfo(logComponentAntigravityUsageSweep, "",
			"no current Antigravity plan reading for "+string(pool)+" models: "+err.Error())
	}
	s.failing[pool] = kind
}

const logComponentAntigravityUsageSweep = "antigravityusagesweep"
