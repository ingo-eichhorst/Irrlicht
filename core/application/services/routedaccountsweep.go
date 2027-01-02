// routedaccountsweep.go is the provider-neutral sweep of a routed account:
// the live trigger that walks the daemon's sessions on a ticker, binds one
// provider's reading to each session whose observed route names that
// provider's host, and hands it to the detector. It is MuseAccountSweeper's
// shape with the binding decided by route evidence instead of the adapter
// name. Extracted from the Z.ai sweep (issue #2010 phase 3) for issue #2009.
//
// An agent that names its provider in its own transcript and keeps the login
// for it has no route. Its sessions are bound by that name instead
// (RoutedLogin, issue #2396).
package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"irrlicht/core/adapters/outbound/routedkey"
	"irrlicht/core/domain/session"
	outbound "irrlicht/core/ports/outbound"
)

// RoutedCredentialReader is the slice of routedkey.Reader the sweep reads a
// session's key through.
type RoutedCredentialReader interface {
	Read(route *session.RouteObservation) (routedkey.Credential, error)
}

// RoutedLogin is an agent's own login for the provider: the second place, next
// to a routed session's settings file, that a key can come from.
type RoutedLogin struct {
	// Adapter is the agent whose sessions use the login.
	Adapter string
	// Granted is bound to the permission of this login, not to the one of the
	// settings-file key.
	Granted func() bool
	// Read returns the login of the session whose transcript it is given.
	Read func(transcriptPath string) (routedkey.Credential, error)
}

// RoutedAccountSweeperDeps wires a RoutedAccountSweeper. Granted is bound to
// the provider's own account-API permission.
type RoutedAccountSweeperDeps struct {
	Sessions    sessionLister
	Writer      ProviderRateLimitWriter
	Poller      *AccountPoller
	Credentials RoutedCredentialReader
	Transport   outbound.AccountQuotaTransport
	Granted     func() bool
	Logins      []RoutedLogin
	Log         outbound.Logger
	Interval    time.Duration
}

// RoutedAccountSweeper reconciles every top-level session routed to one
// provider with that provider's reading and the permission state, once per
// Interval. It is level-triggered for the same reason as MuseAccountSweeper:
// a transcript pass can save over a write, and re-applying each tick restores
// it.
//
// A session qualifies by its route: Status observed and the endpoint's parsed
// hostname exactly one of the provider's (routedkey.Provider.Routes). A session
// of an agent in Logins qualifies by the provider that its transcript names, and
// by nothing else (binding). The adapter name alone never qualifies a session,
// and neither does the transcript's model, which on such a route can still be
// the requested Claude model (#2010 probe §2).
//
// The permission is checked before any key is read, and a key is read only
// from the settings file that set the route, or from the agent's own login under
// a permission of its own. A session whose key cannot be
// read gets no reading, any it had is cleared, and one log line per streak
// names the reason (routedkey.UnavailableError).
//
// Every balance the sweep attaches passes through session.BalanceCovers
// (reading).
type RoutedAccountSweeper struct {
	account *routedAccount
	deps    RoutedAccountSweeperDeps
	// keys is every poll key the previous sweep polled under, so a key no
	// session uses any more is forgotten. failing holds the sessions in a
	// failure streak with the streak's kind, each logged once. Touched only
	// from the sweep goroutine.
	keys    map[AccountQuotaKey]bool
	failing map[string]failureKind
	// listFailing marks a session-listing failure streak, logged once.
	listFailing bool
}

// failureKind tells the failure streaks apart that are logged once each.
type failureKind string

const (
	// failureUnavailable: no key, or no response.
	failureUnavailable failureKind = "unavailable"
	// failureRefused: the provider answered, and the answer was refused as a
	// reading for this session (errResponseRefused). It is logged even inside
	// an unavailable streak: a user whose first poll failed on the network
	// would otherwise never be told that their balance is held in two
	// currencies.
	failureRefused failureKind = "refused"
	// failureIncomplete: like failureRefused, but the session still shows a
	// reading, one that says less than it could. A refusal that then takes
	// the reading away is news and is logged.
	failureIncomplete failureKind = "incomplete"
)

func newRoutedAccountSweeper(account *routedAccount, deps RoutedAccountSweeperDeps) *RoutedAccountSweeper {
	return &RoutedAccountSweeper{account: account, deps: deps, keys: map[AccountQuotaKey]bool{}, failing: map[string]failureKind{}}
}

// SweepStartedMessage is what Run logs, once, before its first sweep of the
// sessions routed to one of the provider's hosts. The daemon's startup smoke
// test reads it to know that the sweep really runs.
func SweepStartedMessage(hosts ...string) string {
	return "started the account sweep for sessions routed to " + strings.Join(hosts, " or ")
}

// Run sweeps once immediately, then every Interval, until ctx is done.
func (s *RoutedAccountSweeper) Run(ctx context.Context) {
	s.deps.Log.LogInfo(s.account.logComponent, "", SweepStartedMessage(s.account.key.Hosts()...))
	ticker := time.NewTicker(s.deps.Interval)
	defer ticker.Stop()
	for {
		s.sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// keySource is where a bound session's key comes from, and the permission that
// covers reading it there and sending it.
type keySource struct {
	granted func() bool
	read    func() (routedkey.Credential, error)
	// ownLogin is routedPoll.ownLogin.
	ownLogin bool
}

// binding returns the key source of st when st is bound to the provider, which
// only a top-level session can be: by an observed route that names one of the
// provider's hosts, or, for an agent with a login of its own, by the provider
// that its transcript names.
//
// A session of such an agent on any other provider gets a source that is never
// granted, so that the sweep clears what it still shows of this one: when a
// restarted daemon no longer knows what the transcript said, nothing else would.
func (s *RoutedAccountSweeper) binding(st *session.SessionState) (src keySource, bound bool) {
	if st == nil || st.ParentSessionID != "" {
		return keySource{}, false
	}
	for _, login := range s.deps.Logins {
		if login.Adapter != st.Adapter {
			continue
		}
		if st.Metrics == nil || st.Metrics.TranscriptProvider != s.account.key.ID {
			return keySource{granted: func() bool { return false }}, true
		}
		return keySource{login.Granted, func() (routedkey.Credential, error) { return login.Read(st.TranscriptPath) }, true}, true
	}
	if st.Route == nil || st.Route.Status != session.RouteObserved || !s.account.key.Routes(st.Route.Endpoint) {
		return keySource{}, false
	}
	return keySource{s.deps.Granted, func() (routedkey.Credential, error) { return s.deps.Credentials.Read(st.Route) }, false}, true
}

func (s *RoutedAccountSweeper) sweep(ctx context.Context) {
	sessions, err := s.deps.Sessions.ListAll()
	if err != nil {
		if !s.listFailing {
			s.listFailing = true
			s.deps.Log.LogError(s.account.logComponent, "", "listing sessions: "+err.Error())
		}
		return
	}
	s.listFailing = false
	prev := s.keys
	s.keys = map[AccountQuotaKey]bool{}
	seen := map[string]bool{}
	for _, st := range sessions {
		if ctx.Err() != nil {
			return
		}
		src, bound := s.binding(st)
		if !bound {
			continue
		}
		seen[st.SessionID] = true
		listed := listedProviderSnapshot(st, s.account.key.ID)
		// Read live for every session, immediately before its key read: a
		// fetch can block for the transport timeout, and a revoke that lands
		// meanwhile must stop the next key read, not the next sweep's
		// (#2161 review; TestZaiAccountSweep_RevokeMidSweepStopsTheNextKeyRead
		// was seen red against a once-per-sweep read).
		if !src.granted() {
			s.clear(st.SessionID, listed)
			continue
		}
		s.reconcile(ctx, st, src, listed)
	}
	for key := range prev {
		if !s.keys[key] {
			s.deps.Poller.Forget(key)
		}
	}
	maps.DeleteFunc(s.failing, func(id string, _ failureKind) bool { return !seen[id] })
}

// reconcile reads st's key and brings the session's reading in line with the
// poller's. The caller has just checked the grant.
func (s *RoutedAccountSweeper) reconcile(ctx context.Context, st *session.SessionState, src keySource, listed *session.RateLimitSnapshot) {
	cred, err := src.read()
	if err != nil {
		s.logFailure(st.SessionID, err, false)
		s.clear(st.SessionID, listed)
		return
	}
	snap, err := s.reading(ctx, st.SessionID, src, cred)
	if err != nil {
		s.logFailure(st.SessionID, err, snap != nil)
	} else {
		delete(s.failing, st.SessionID)
	}
	switch {
	case snap != nil:
		if listed == nil || !sameRateLimitReading(listed, snap) {
			s.deps.Writer.SetProviderRateLimit(st.SessionID, s.account.key.ID, snap)
		}
	case listed != nil:
		// There is no reading for this key, so whatever the session shows
		// was not fetched with it: the key changed, the reading predates
		// this daemon's salt, or the provider's newest answer was refused.
		// Clear it rather than show it as this key's (#2161 review;
		// TestZaiAccountSweep_KeyChangeNeverKeepsTheOldKeysReading was seen
		// red before this branch existed). A stale reading under the same
		// key is not this case: routedPoll.snapshot returns it, marked.
		s.clear(st.SessionID, listed)
	}
}

// reading polls the provider under cred, the key just read from src for this
// session, and returns the snapshot the session may show, or nil.
//
// A snapshot carrying Credits is a balance, and a balance is attached only
// when session.BalanceCovers says it covers this session. The two sides come
// from different places: the snapshot's QuotaID names the key its body was
// fetched with (routedPoll.snapshot, or readOpenRouter for its two bodies),
// and the use's ScopeRef names cred.
func (s *RoutedAccountSweeper) reading(ctx context.Context, sessionID string, src keySource, cred routedkey.Credential) (*session.RateLimitSnapshot, error) {
	r, err := s.account.read(ctx, routedPoll{
		account:   s.account,
		poller:    s.deps.Poller,
		transport: s.deps.Transport,
		granted:   src.granted,
		sessionID: sessionID,
		cred:      cred,
		ownLogin:  src.ownLogin,
		polled:    func(key AccountQuotaKey) { s.keys[key] = true },
	})
	if r.snapshot == nil || r.snapshot.Credits == nil {
		return r.snapshot, err
	}
	use := session.BalanceUse{
		Provider:    s.account.key.ID,
		Arrangement: r.arrangement,
		Scope:       session.BalanceScopeAPIKey,
		ScopeRef:    cred.Ref(),
	}
	if !session.BalanceCovers(r.snapshot, use) {
		why := r.notCovered
		if why == "" {
			why = fmt.Sprintf("billing arrangement %q", r.arrangement)
		}
		return nil, refusal(fmt.Errorf("services: the %s does not cover this session's key: %s", s.account.label, why))
	}
	return r.snapshot, err
}

// clear removes the session's reading from this provider, if the listed copy
// holds one.
func (s *RoutedAccountSweeper) clear(sessionID string, listed *session.RateLimitSnapshot) {
	if listed != nil {
		s.deps.Writer.SetProviderRateLimit(sessionID, s.account.key.ID, nil)
	}
}

// logFailure logs err unless the session's streak of that kind already was.
// shown is whether the session has a reading all the same.
func (s *RoutedAccountSweeper) logFailure(sessionID string, err error, shown bool) {
	kind := failureUnavailable
	switch {
	case errors.Is(err, errResponseRefused) && shown:
		kind = failureIncomplete
	case errors.Is(err, errResponseRefused):
		kind = failureRefused
	}
	if s.failing[sessionID] == kind {
		return
	}
	s.failing[sessionID] = kind
	s.deps.Log.LogInfo(s.account.logComponent, sessionID, "no current "+s.account.label+" reading: "+err.Error())
}
