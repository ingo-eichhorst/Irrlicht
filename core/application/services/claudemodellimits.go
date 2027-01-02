// claudemodellimits.go is issue #2410's live trigger: it has the weekly limits that a
// Claude plan has for single models read, and shows each on the sessions of that
// account that run on its model.
package services

import (
	"context"
	"slices"
	"time"

	"irrlicht/core/adapters/outbound/claudeusage"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

const (
	// claudeRunInterval is the least time between two runs of claude for one account,
	// whether the first one worked or not. The poller alone would try again 30 seconds
	// after a failure, and Claude Code's documentation says that the address behind the
	// request is itself rate limited.
	claudeRunInterval = 5 * time.Minute
	// claudeUseWindow is how long after its last growth a session counts as in use. It
	// is longer than claudeRunInterval, so that claude runs once more after the last
	// turn.
	claudeUseWindow = 10 * time.Minute
	// claudeRestampAge is how old the time of a limit on a session gets before an equal
	// answer is written. Every write goes to all clients, and the time only says how long
	// the limit may be shown without another answer (session.ModelLimitMaxAge).
	claudeRestampAge = time.Hour
)

// ClaudeModelLimitsKey is the key account's limits are polled under.
func ClaudeModelLimitsKey(account string) AccountQuotaKey {
	return AccountQuotaKey{Provider: session.ProviderAnthropic, Account: account, Scope: claudeusage.DestinationKey}
}

// ModelLimitsWriter is the slice of SessionDetector the sweep writes through.
type ModelLimitsWriter interface {
	SetModelLimits(sessionID string, limits []session.ModelLimit) bool
}

// ClaudeModelLimitsSweeperDeps wires a ClaudeModelLimitsSweeper. Adapter is the Claude
// Code adapter's name, passed in because this package must not import an inbound
// adapter.
type ClaudeModelLimitsSweeperDeps struct {
	Sessions sessionLister
	Writer   ModelLimitsWriter
	Poller   *AccountPoller
	// Logins says which account the folder of a session is signed in to now.
	Logins outbound.SessionAccountReader
	// Program is claude, asked with the login that identityFile names, which is the
	// Home of what Logins said.
	Program func(identityFile string) outbound.AccountQuotaTransport
	Granted func() bool
	// Grants counts the grants so far. A new grant forgets what was known and logs a
	// failure anew.
	Grants   func() int64
	Adapter  string
	Log      outbound.Logger
	Interval time.Duration
}

// ClaudeModelLimitsSweeper reconciles every live session with the permission, once per
// Interval. It is level-triggered: each tick writes the limits a session should show,
// or takes them away, so a write that a transcript pass saved over returns on the next.
//
// Whose limits a session shows is decided by its own reading of the plan. The status
// line gives that only to a session that the subscription pays for, and the
// AccountBinder names the account on it. So a session on an API key, one without a
// status line, and one whose account is not confirmed show none, and claude does not
// run for them.
type ClaudeModelLimitsSweeper struct {
	deps ClaudeModelLimitsSweeperDeps
	// The rest is touched only from the sweep goroutine.
	used   map[string]sessionUse           // every session of the last tick, nil before the first
	ran    map[string]time.Time            // when the last run of claude for an account ended
	known  map[string][]session.ModelLimit // what the last answers said about an account
	failed map[string]string               // what was last logged about an account
	grants int64                           // the grant that known and failed belong to
	// listFailing marks a session-listing streak, which is logged once.
	listFailing bool
}

// NewClaudeModelLimitsSweeper builds a sweeper; Run starts it.
func NewClaudeModelLimitsSweeper(deps ClaudeModelLimitsSweeperDeps) *ClaudeModelLimitsSweeper {
	return &ClaudeModelLimitsSweeper{deps: deps, ran: map[string]time.Time{}, known: map[string][]session.ModelLimit{}, failed: map[string]string{}}
}

// ClaudeModelLimitsSweepStartedMessage is what Run logs, once, before its first tick.
// The daemon's startup smoke test reads it to know that the sweep really runs.
const ClaudeModelLimitsSweepStartedMessage = "started the sweep for Claude's weekly limits per model"

// Run sweeps once immediately, then every Interval, until ctx is done.
func (s *ClaudeModelLimitsSweeper) Run(ctx context.Context) {
	s.deps.Log.LogInfo(logComponentClaudeModelLimits, "", ClaudeModelLimitsSweepStartedMessage)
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
func (s *ClaudeModelLimitsSweeper) RunOnce(ctx context.Context) {
	sessions, ok := s.list()
	if !ok {
		return
	}
	first := s.used == nil
	s.noteUse(sessions)
	if n := s.deps.Grants(); !s.deps.Granted() || n != s.grants {
		s.grants = n
		clear(s.known)
		clear(s.failed)
	}
	if s.deps.Granted() {
		if first {
			s.takeOver(sessions)
		}
		for account, st := range s.accountsInUse(sessions) {
			s.ask(ctx, account, st)
			// A daemon that stops during the run changes nothing.
			if ctx.Err() != nil {
				return
			}
		}
	}
	for _, st := range sessions {
		s.show(st)
	}
}

// takeOver makes known what the sessions show when the daemon starts. An idle session
// is no reason to run claude, so nothing else would bring its limit back.
func (s *ClaudeModelLimitsSweeper) takeOver(sessions []*session.SessionState) {
	for _, st := range sessions {
		if account := s.accountOf(st); account != "" {
			s.known[account] = newerLimits(s.known[account], st.Metrics.ModelLimits)
		}
	}
}

// newerLimits is known with more put over it, by name, where more is not older.
func newerLimits(known, more []session.ModelLimit) []session.ModelLimit {
	all := slices.Clone(known)
	for _, l := range more {
		switch i := slices.IndexFunc(all, func(k session.ModelLimit) bool { return k.Name == l.Name }); {
		case i < 0:
			all = append(all, l)
		case all[i].SampledAt <= l.SampledAt:
			all[i] = l
		}
	}
	return all
}

// list is every live session. ok is false when they could not be listed, which is
// logged once per streak.
func (s *ClaudeModelLimitsSweeper) list() (sessions []*session.SessionState, ok bool) {
	all, err := s.deps.Sessions.ListAll()
	if err != nil {
		if !s.listFailing {
			s.listFailing = true
			s.deps.Log.LogError(logComponentClaudeModelLimits, "", "listing sessions: "+err.Error())
		}
		return nil, false
	}
	s.listFailing = false
	for _, st := range all {
		if st != nil {
			sessions = append(sessions, st)
		}
	}
	return sessions, true
}

// noteUse compares each session's EventCount with the last tick's, as the Antigravity
// sweep does. A session that was not there then was just opened or begun, which is
// use. On the first tick nothing is: the daemon may have started long after the last
// turn.
func (s *ClaudeModelLimitsSweeper) noteUse(sessions []*session.SessionState) {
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

// accountsInUse are the accounts to ask about, each with one of its sessions. A
// subagent has no reading of the plan, so its use counts for the session it belongs to.
func (s *ClaudeModelLimitsSweeper) accountsInUse(sessions []*session.SessionState) map[string]*session.SessionState {
	byID := make(map[string]*session.SessionState, len(sessions))
	for _, st := range sessions {
		byID[st.SessionID] = st
	}
	now, accounts := s.deps.Poller.now(), map[string]*session.SessionState{}
	for _, st := range sessions {
		if now.Sub(s.used[st.SessionID].at) >= claudeUseWindow {
			continue
		}
		if parent := byID[st.ParentSessionID]; parent != nil {
			st = parent
		}
		if account := s.accountOf(st); account != "" {
			accounts[account] = st
		}
	}
	return accounts
}

// accountOf is the account whose limits st can show, or "". A session that changed to an
// API key keeps its last reading. But that it was on a key is never taken back either, so
// this counts only until the status line gives a reading again.
func (s *ClaudeModelLimitsSweeper) accountOf(st *session.SessionState) string {
	if st.Adapter != s.deps.Adapter {
		return ""
	}
	reading := listedProviderSnapshot(st, session.ProviderAnthropic)
	if reading == nil || reading.AttributionQuality != session.AttributionQualityConfirmed {
		return ""
	}
	if st.Metrics.BillingArrangement == session.BillingArrangementBYOK &&
		s.deps.Poller.now().Sub(time.Unix(reading.SampledAt, 0)) >= claudeUseWindow {
		return ""
	}
	return reading.ConfirmedAccountRef
}

// ask has claude run for account when it is time, and keeps a good answer. A failure
// keeps the earlier one, and so does an answer that is understood in part, for the rest
// of it: how long that is shown is session.ModelLimitsOf's. st is a session of the
// account. Its folder must be signed in to the account before and after the run, because
// the answer does not say whose it is.
func (s *ClaudeModelLimitsSweeper) ask(ctx context.Context, account string, st *session.SessionState) {
	if last, ran := s.ran[account]; ran && s.deps.Poller.now().Sub(last) < claudeRunInterval {
		return
	}
	login, ok := s.deps.Logins.ReadHomeAccount(st)
	if !ok || login.Ref != account {
		return // the folder was signed in to another account since
	}
	obs, err := s.deps.Poller.Poll(ctx, PollRequest{
		Key:            ClaudeModelLimitsKey(account),
		SessionID:      st.SessionID,
		Granted:        s.deps.Granted,
		Resolver:       claudeusage.NoCredential{},
		Transport:      s.deps.Program(login.Home),
		DestinationKey: claudeusage.DestinationKey,
		CheckBody: func([]byte) error {
			if after, ok := s.deps.Logins.ReadHomeAccount(st); !ok || after.Ref != account {
				return &outbound.QuotaError{Reason: outbound.QuotaFailureProvider,
					Detail: "the folder was signed in to another account during the run"}
			}
			return nil
		},
	})
	if err == nil && obs.FailureReason != "" {
		return // claude did not run: the poller waits longer after each failure
	}
	// The end of the run and not its start, or the poller would still hold the answer
	// for a moment when the next run is due, and serve that for another interval.
	s.ran[account] = s.deps.Poller.now()
	// A daemon that stops during the run, and a revoke during it, end claude. That is no
	// failure, and the answer the poller may still hand back is not kept.
	if ctx.Err() != nil || !s.deps.Granted() || s.deps.Grants() != s.grants {
		return
	}
	var limits []session.ModelLimit
	if err == nil {
		limits, err = claudeusage.Limits(obs.Body, obs.FetchedAt)
	}
	if err != nil {
		limits = newerLimits(s.known[account], limits)
	}
	s.known[account] = limits
	s.logOutcome(account, err)
}

// logOutcome logs err unless it is what was last logged about the account. The line
// does not name the account.
func (s *ClaudeModelLimitsSweeper) logOutcome(account string, err error) {
	if err == nil {
		delete(s.failed, account)
		return
	}
	if reason := err.Error(); s.failed[account] != reason {
		s.failed[account] = reason
		s.deps.Log.LogInfo(logComponentClaudeModelLimits, "", "no current weekly limits per model for a Claude account: "+reason)
	}
}

// show brings st's limits up to date. The detector decides again which of them are for
// the session's model, on the state it loads.
func (s *ClaudeModelLimitsSweeper) show(st *session.SessionState) {
	if st.Metrics == nil {
		return
	}
	limits := s.known[s.accountOf(st)]
	if !sameModelLimits(st.Metrics.ModelLimits, session.ModelLimitsOf(limits, st.Metrics.ModelName, s.deps.Poller.now())) {
		s.deps.Writer.SetModelLimits(st.SessionID, limits)
	}
}

// sameModelLimits reports whether a session that shows stored need not be given next.
func sameModelLimits(stored, next []session.ModelLimit) bool {
	return slices.EqualFunc(stored, next, func(a, b session.ModelLimit) bool {
		if b.SampledAt-a.SampledAt < int64(claudeRestampAge/time.Second) {
			a.SampledAt = b.SampledAt
		}
		return a == b
	})
}

const logComponentClaudeModelLimits = "claudemodellimits"

// SetModelLimits puts those of limits that are for sessionID's model on the session,
// and takes the others away. It reports whether it saved (and broadcast) a change. It
// runs under the lock of the transcript passes, as SetProviderRateLimit does and for
// the same reasons, and leaves UpdatedAt alone: this is not session activity.
func (d *SessionDetector) SetModelLimits(sessionID string, limits []session.ModelLimit) bool {
	var saved *session.SessionState
	d.pidMgr.WithSessionStateLock(func() {
		state, err := d.repo.Load(sessionID)
		if err != nil || state == nil || state.Metrics == nil {
			return
		}
		shown := session.ModelLimitsOf(limits, state.Metrics.ModelName, time.Now())
		if sameModelLimits(state.Metrics.ModelLimits, shown) {
			return
		}
		state.Metrics.ModelLimits = shown
		if err := d.repo.Save(state); err != nil {
			d.log.LogError(logComponentSessionDetector, sessionID, "saving model limits: "+err.Error())
			return
		}
		saved = state
	})
	if saved == nil {
		return false
	}
	d.broadcast(outbound.PushTypeUpdated, saved)
	return true
}
