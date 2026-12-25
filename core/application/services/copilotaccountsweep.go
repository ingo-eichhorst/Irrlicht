// copilotaccountsweep.go is issue #2011's live trigger: it shows the Copilot
// plan on the Copilot CLI sessions that Copilot charged, while the permission
// is granted, and takes it away from every other one.
package services

import (
	"context"
	"errors"
	"time"

	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// CopilotAccountSweeperDeps wires a CopilotAccountSweeper. Granted is bound to
// the Copilot account-API permission; Adapter is the Copilot adapter's name,
// passed in because this package must not import an inbound adapter.
type CopilotAccountSweeperDeps struct {
	Sessions  sessionLister
	Writer    ProviderRateLimitWriter
	Poller    *AccountPoller
	Resolver  outbound.CredentialResolver
	Transport outbound.AccountQuotaTransport
	Granted   func() bool
	// Grants counts the grants so far. The log line of a failure asks the user
	// to grant again, so a failure after a new grant is logged anew.
	Grants   func() int64
	Adapter  string
	Log      outbound.Logger
	Interval time.Duration
}

// CopilotAccountSweeper reconciles every live top-level Copilot CLI session
// with the permission, once per Interval. It is level-triggered like
// MistralVibeSweeper: each tick writes the reading a session should show, or
// clears it, so a write that a transcript pass saved over returns on the next.
//
// Two facts decide which session shows it. The user's grant says that the
// Copilot CLI uses the account gh is logged in to. The session's own
// transcript says whether Copilot charged for the model in use
// (session.SessionMetrics.BillingArrangement); without that evidence
// session.AllowanceCovers refuses, so a session on the user's own model key
// never shows the plan. Neither the adapter nor the model name is such
// evidence. A tick with no charged session reads no login and sends nothing.
type CopilotAccountSweeper struct {
	deps CopilotAccountSweeperDeps
	// failing is the kind of the current failure streak and grants the grant it
	// belongs to, listFailing marks a session-listing streak; each streak is
	// logged once. All are touched only from the sweep goroutine.
	failing     failureKind
	grants      int64
	listFailing bool
}

// NewCopilotAccountSweeper builds a sweeper; Run starts it.
func NewCopilotAccountSweeper(deps CopilotAccountSweeperDeps) *CopilotAccountSweeper {
	return &CopilotAccountSweeper{deps: deps}
}

// CopilotSweepStartedMessage is what Run logs, once, before its first tick. The
// daemon's startup smoke test reads it to know that the sweep really runs.
const CopilotSweepStartedMessage = "started the plan sweep for Copilot CLI sessions"

// Run sweeps once immediately, then every Interval, until ctx is done.
func (s *CopilotAccountSweeper) Run(ctx context.Context) {
	s.deps.Log.LogInfo(logComponentCopilotAccountSweep, "", CopilotSweepStartedMessage)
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

// RunOnce runs one sweep tick synchronously.
func (s *CopilotAccountSweeper) RunOnce(ctx context.Context) {
	copilot, ok := s.list()
	if !ok {
		return
	}
	var snap *session.RateLimitSnapshot
	if !s.deps.Granted() || len(copilot) == 0 {
		s.deps.Poller.Forget(CopilotAccountQuotaKey())
	} else if id := chargedSession(copilot); id != "" {
		snap = s.reading(ctx, id)
	}
	// A daemon that stops during the fetch changes nothing.
	if ctx.Err() != nil {
		return
	}
	for _, st := range copilot {
		s.reconcile(st, snap)
	}
}

// list is every live top-level Copilot CLI session. ok is false when the
// sessions could not be listed, which is logged once per streak.
func (s *CopilotAccountSweeper) list() (copilot []*session.SessionState, ok bool) {
	sessions, err := s.deps.Sessions.ListAll()
	if err != nil {
		if !s.listFailing {
			s.listFailing = true
			s.deps.Log.LogError(logComponentCopilotAccountSweep, "", "listing sessions: "+err.Error())
		}
		return nil, false
	}
	s.listFailing = false
	for _, st := range sessions {
		if st != nil && st.Adapter == s.deps.Adapter && st.ParentSessionID == "" {
			copilot = append(copilot, st)
		}
	}
	return copilot, true
}

// chargedSession is the id of one session that Copilot charged, or "".
func chargedSession(copilot []*session.SessionState) string {
	for _, st := range copilot {
		if copilotUse(st).Arrangement == session.BillingArrangementPlanAllowance {
			return st.SessionID
		}
	}
	return ""
}

// reading is the plan as the poller has it now, or nil, for the sessions of
// this tick; it is asked for on behalf of sessionID.
func (s *CopilotAccountSweeper) reading(ctx context.Context, sessionID string) *session.RateLimitSnapshot {
	snap, err := CopilotAccountRefresh(ctx, CopilotAccountRefreshRequest{
		Poller: s.deps.Poller, Resolver: s.deps.Resolver, Transport: s.deps.Transport,
		Granted: s.deps.Granted, SessionID: sessionID,
	})
	s.logOutcome(err)
	return snap
}

// reconcile shows snap on st when the plan covers it, and otherwise clears the
// Copilot reading st carries, wherever that came from.
func (s *CopilotAccountSweeper) reconcile(st *session.SessionState, snap *session.RateLimitSnapshot) {
	listed := listedProviderSnapshot(st, session.ProviderGitHubCopilot)
	switch {
	case session.AllowanceCovers(snap, copilotUse(st)):
		if listed == nil || !sameRateLimitReading(listed, snap) {
			s.deps.Writer.SetProviderRateLimit(st.SessionID, session.ProviderGitHubCopilot, snap)
		}
	case listed != nil:
		s.deps.Writer.SetProviderRateLimit(st.SessionID, session.ProviderGitHubCopilot, nil)
	}
}

// copilotUse is what st's transcript says about who pays for it.
func copilotUse(st *session.SessionState) session.AllowanceUse {
	use := session.AllowanceUse{Provider: session.ProviderGitHubCopilot}
	if st.Metrics != nil {
		use.Arrangement = st.Metrics.BillingArrangement
	}
	return use
}

// logOutcome logs err once per failure streak. A new grant starts a new streak.
// An answer that was refused is told apart from none at all, so a network
// failure first does not hide that the plan is one Irrlicht does not show.
func (s *CopilotAccountSweeper) logOutcome(err error) {
	if n := s.deps.Grants(); n != s.grants {
		s.grants, s.failing = n, ""
	}
	kind := failureKind("")
	switch {
	case errors.Is(err, errResponseRefused):
		kind = failureRefused
	case err != nil:
		kind = failureUnavailable
	}
	if kind != "" && kind != s.failing {
		s.deps.Log.LogInfo(logComponentCopilotAccountSweep, "", "no current Copilot plan reading: "+err.Error())
	}
	s.failing = kind
}

const logComponentCopilotAccountSweep = "copilotaccountsweep"
