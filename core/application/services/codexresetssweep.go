// codexresetssweep.go is issue #2380's live trigger: it has the limit resets of each
// Codex subscription read, rarely, and keeps them current on the sessions of that
// subscription.
package services

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"irrlicht/core/adapters/outbound/codexresets"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// How long the sweep waits after one run of codex before the next for the same
// account, whether that one worked or not: while the account is in use (useWindow),
// and otherwise. An offer lasts for days and resets change rarely.
const (
	codexResetsInUseInterval = time.Hour
	codexResetsIdleInterval  = 12 * time.Hour
)

// CodexResetsKey is the key account's resets are polled under, so a daemon makes one
// run of codex however many sessions the account has.
func CodexResetsKey(account string) AccountQuotaKey {
	return AccountQuotaKey{Provider: session.ProviderOpenAI, Account: account, Scope: codexresets.DestinationKey}
}

// LimitResetsRefresher is the slice of SessionDetector the sweep writes through.
type LimitResetsRefresher interface {
	RefreshLimitResets(sessionID string) bool
}

// CodexResetsSweeperDeps wires a CodexResetsSweeper. Adapter is the Codex adapter's
// name, passed in because this package must not import an inbound adapter.
type CodexResetsSweeperDeps struct {
	Sessions sessionLister
	Writer   LimitResetsRefresher
	Poller   *AccountPoller
	// Logins says which account the home of a session is logged in to now.
	Logins outbound.SessionAccountReader
	// Program is codex in the home folder codexHome, asked about account.
	Program func(codexHome, account string) outbound.AccountQuotaTransport
	Resets  *AccountLimitResets
	Granted func() bool
	// Grants counts the grants so far. Turning the permission off and on is how a
	// user asks for a new try, so a new grant forgets what was known and logs anew.
	Grants   func() int64
	Adapter  string
	Log      outbound.Logger
	Interval time.Duration
}

// CodexResetsSweeper polls each account that a listed Codex session has a confirmed
// reading of, and then brings every session's resets up to date, once per Interval.
// That second half needs no answer: it is what makes an expired reset disappear, and
// one that a revoke or a day without an answer took away.
type CodexResetsSweeper struct {
	deps CodexResetsSweeperDeps
	// The rest is touched only from the sweep goroutine. failing is the accounts with
	// a failure streak and grants the grant they belong to, listFailing marks a
	// session-listing streak; each streak is logged once.
	use         useLog
	failing     map[string]bool
	grants      int64
	listFailing bool
}

// NewCodexResetsSweeper builds a sweeper; Run starts it.
func NewCodexResetsSweeper(deps CodexResetsSweeperDeps) *CodexResetsSweeper {
	return &CodexResetsSweeper{deps: deps, failing: map[string]bool{}}
}

// CodexResetsSweepStartedMessage is what Run logs, once, before its first tick.
// The daemon's startup smoke test reads it to know that the sweep really runs.
const CodexResetsSweepStartedMessage = "started the limit resets sweep for Codex accounts"

// Run sweeps once immediately, then every Interval, until ctx is done.
func (s *CodexResetsSweeper) Run(ctx context.Context) {
	s.deps.Log.LogInfo(logComponentCodexResetsSweep, "", CodexResetsSweepStartedMessage)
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
func (s *CodexResetsSweeper) RunOnce(ctx context.Context) {
	sessions, ok := s.list()
	if !ok {
		return
	}
	if s.deps.Granted() {
		s.noteGrant()
		for account, login := range s.accounts(sessions) {
			s.poll(ctx, account, login)
			// A daemon that stops during the run changes nothing.
			if ctx.Err() != nil {
				return
			}
		}
	} else {
		s.deps.Resets.Forget()
	}
	for _, st := range sessions {
		if st.Metrics != nil && st.Metrics.RateLimit != nil {
			s.refresh(st)
		}
	}
}

// noteGrant starts anew when the permission was granted again since the last tick: with
// nothing known, also when no tick saw the revoke before it, and with a new failure
// streak.
func (s *CodexResetsSweeper) noteGrant() {
	if n := s.deps.Grants(); n != s.grants {
		s.grants = n
		clear(s.failing)
		s.deps.Resets.Forget()
	}
}

// refresh has the detector update st when the resets st was listed with are not the
// ones to show now. The detector decides again, on the session it then loads.
func (s *CodexResetsSweeper) refresh(st *session.SessionState) {
	listed := *st
	metrics := *st.Metrics
	listed.Metrics = &metrics
	if s.deps.Resets.Stamp(&listed) {
		s.deps.Writer.RefreshLimitResets(st.SessionID)
	}
}

// list is every live session. ok is false when they could not be listed, which is
// logged once per streak.
func (s *CodexResetsSweeper) list() (sessions []*session.SessionState, ok bool) {
	all, err := s.deps.Sessions.ListAll()
	if err != nil {
		if !s.listFailing {
			s.listFailing = true
			s.deps.Log.LogError(logComponentCodexResetsSweep, "", "listing sessions: "+err.Error())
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

// codexLogin is where codex can be asked about an account.
type codexLogin struct {
	home      string // the CODEX_HOME that is logged in to the account
	sessionID string // a session of it, for attribution only
	inUse     bool   // whether any session of the account was in use lately
}

// accounts are the accounts to ask about: each one that a Codex session's reading is
// confirmed for, if a home of such a session is logged in to it now. A home that was
// switched to another account cannot answer for the old one, and codex must not run
// for a home without a ChatGPT login, where it would create its files.
func (s *CodexResetsSweeper) accounts(sessions []*session.SessionState) map[string]codexLogin {
	now := s.deps.Poller.now()
	s.use.note(sessions, now)
	accounts := map[string]codexLogin{}
	for _, st := range sessions {
		account := confirmedOpenAIAccount(st)
		if account == "" || st.Adapter != s.deps.Adapter {
			continue
		}
		login := accounts[account]
		login.inUse = login.inUse || s.use.inUse(st, now)
		if login.home == "" {
			if seen, ok := s.deps.Logins.ReadHomeAccount(st); ok && seen.Ref == account {
				login.home, login.sessionID = filepath.Dir(seen.Home), st.SessionID
			}
		}
		accounts[account] = login
	}
	return accounts
}

// confirmedOpenAIAccount is the account st's reading is confirmed for, or "".
func confirmedOpenAIAccount(st *session.SessionState) string {
	if rl := listedProviderSnapshot(st, session.ProviderOpenAI); rl != nil {
		return rl.ConfirmedAccountRef
	}
	return ""
}

// poll asks the one AccountPoller for account's resets, which runs codex when it is
// time, and keeps a good answer. A failure keeps the earlier one: how long that is
// shown is LimitResets.At's.
func (s *CodexResetsSweeper) poll(ctx context.Context, account string, login codexLogin) {
	if login.home == "" {
		return
	}
	interval := codexResetsIdleInterval
	if login.inUse {
		interval = codexResetsInUseInterval
	}
	obs, err := s.deps.Poller.Poll(ctx, PollRequest{
		Key:            CodexResetsKey(account),
		SessionID:      login.sessionID,
		Granted:        s.deps.Granted,
		Resolver:       codexresets.NoCredential{},
		Transport:      s.deps.Program(login.home, account),
		DestinationKey: codexresets.DestinationKey,
		MinInterval:    interval,
	})
	// A daemon that stops during the run, and a revoke during it, end codex. That is
	// no failure, and the answer the poller may still hand back is not kept.
	if ctx.Err() != nil || !s.deps.Granted() || s.deps.Grants() != s.grants {
		return
	}
	if err == nil && obs.FailureReason != "" {
		err = errors.New(obs.FailureReason)
	}
	if obs.HasValue {
		resets, unreadable := codexresets.Build(obs.Body, obs.FetchedAt)
		if unreadable == nil {
			s.deps.Resets.Learn(account, resets)
		} else {
			err = unreadable
		}
	}
	s.logOutcome(account, err)
}

// logOutcome logs err once per account and failure streak. The line does not name the
// account.
func (s *CodexResetsSweeper) logOutcome(account string, err error) {
	if err != nil && !s.failing[account] {
		s.deps.Log.LogInfo(logComponentCodexResetsSweep, "", "no current limit resets for a Codex account: "+err.Error())
	}
	s.failing[account] = err != nil
}

const logComponentCodexResetsSweep = "codexresetssweep"
